package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

//go:embed web/index.html
var page []byte

// server is the window's back end. It listens on loopback only, and every API
// call needs a per-run token so that other web pages can't reach it.
type server struct {
	scan  *scanner
	token string
	host  string

	mu       sync.Mutex
	viewers  int
	lastSeen time.Time
	quit     chan struct{}
	once     sync.Once
}

func newServer(s *scanner) *server {
	return &server{scan: s, token: rand.Text(), lastSeen: time.Now(), quit: make(chan struct{})}
}

func (s *server) stop() { s.once.Do(func() { close(s.quit) }) }

func (s *server) listen() (net.Listener, string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	s.host = l.Addr().String()
	// The token goes in the fragment, which browsers never send or log.
	return l, "http://" + s.host + "/#" + s.token, nil
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; img-src data:; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(page)
	})
	api := http.NewServeMux()
	api.HandleFunc("GET /api/events", s.events)
	api.HandleFunc("GET /api/breakdown", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.scan.breakdown(r.Context(), r.URL.Query().Get("path"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(b)
	})
	api.HandleFunc("POST /api/measure", func(w http.ResponseWriter, r *http.Request) {
		var ids []int
		if err := json.NewDecoder(r.Body).Decode(&ids); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.scan.measureOnDemand(ids)
	})
	api.HandleFunc("POST /api/rescan", func(w http.ResponseWriter, r *http.Request) { reply(w, s.scan.start()) })
	api.HandleFunc("POST /api/open", func(w http.ResponseWriter, r *http.Request) {
		var p string
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, s.reveal(p))
	})
	api.HandleFunc("POST /api/remove", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID        int
			Path      string
			Permanent bool
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := s.scan.remove(q.ID, q.Path, q.Permanent)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	api.HandleFunc("POST /api/elevate", func(w http.ResponseWriter, r *http.Request) {
		err := relaunchElevated()
		reply(w, err)
		if err == nil {
			time.AfterFunc(500*time.Millisecond, s.stop)
		}
	})
	mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("t")), []byte(s.token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		api.ServeHTTP(w, r)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != s.host { // DNS rebinding
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// reveal shows a path in Explorer. Files are selected, never opened.
func (s *server) reveal(p string) error {
	sn, _ := s.scan.snapshot()
	if !filepath.IsAbs(p) || driveOf(&machine{Drives: sn.Drives}, p) == "" {
		return errOutside
	}
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	return showInExplorer(filepath.Clean(p), st.IsDir())
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.viewers++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.viewers--
		s.lastSeen = time.Now()
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w)
	last, beat := -1, time.Now()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if sn, rev := s.scan.snapshot(); rev != last {
			b, _ := json.Marshal(sn)
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			last, beat = rev, time.Now()
			flush.Flush()
		} else if time.Since(beat) > 5*time.Second {
			if _, err := fmt.Fprint(w, ": still here\n\n"); err != nil {
				return
			}
			beat = time.Now()
			flush.Flush()
		}
		select {
		case <-tick.C:
		case <-r.Context().Done():
			return
		case <-s.quit:
			return
		}
	}
}

// watchViewers ends the program once its window has been closed.
func (s *server) watchViewers(startup, grace time.Duration) {
	opened := false
	for {
		select {
		case <-s.quit:
			return
		case <-time.After(250 * time.Millisecond):
		}
		s.mu.Lock()
		if s.viewers > 0 {
			opened = true
		}
		limit := startup
		if opened {
			limit = grace
		}
		gone := s.viewers == 0 && time.Since(s.lastSeen) > limit && !s.scan.busy() // finish removals first
		s.mu.Unlock()
		if gone {
			s.stop()
			return
		}
	}
}
