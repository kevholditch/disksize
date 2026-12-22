package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type item struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Cat        string `json:"cat"`
	Source     string `json:"source,omitempty"`
	Tip        string `json:"tip,omitempty"`
	Safe       bool   `json:"safe,omitempty"`
	LastPlayed int64  `json:"lastPlayed,omitempty"`
	Drive      string `json:"drive"`
	IsFile     bool   `json:"isFile,omitempty"`
	State      string `json:"state"` // idle, queued, scanning, done, removing, gone
	Size       int64  `json:"size"`
	Files      int64  `json:"files"`
	Denied     int64  `json:"denied,omitempty"`
	removal
}

type snapshot struct {
	Scanning  bool    `json:"scanning"`
	ElapsedMS int64   `json:"elapsedMs"`
	Elevated  bool    `json:"elevated"`
	Version   string  `json:"version"`
	Drives    []drive `json:"drives"`
	Items     []item  `json:"items"`
}

type scanner struct {
	load func() (*machine, error)

	mu       sync.Mutex
	cancel   context.CancelFunc
	ctx      context.Context
	m        *machine
	items    []item
	claimed  claims
	active   int
	removing bool
	started  time.Time
	elapsed  time.Duration
	rev      int
}

func (s *scanner) start() error {
	m, err := s.load()
	if err != nil {
		return err
	}
	targets, claimed := discover(m)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removing {
		return errors.New("Something is still being removed. Scan again when it's finished.")
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.m, s.claimed, s.items = m, claimed, nil
	s.started, s.active = time.Now(), 0
	var ids []int
	for i, t := range targets {
		it := item{ID: i, Name: t.Name, Path: t.Path, Cat: t.Cat, Source: t.Source, Tip: t.Tip, Safe: t.Safe,
			LastPlayed: t.LastPlayed, Drive: driveOf(m, t.Path), IsFile: t.IsFile, State: "queued", removal: t.Removal}
		switch {
		case t.IsFile:
			it.State, it.Size, it.Files = "done", t.Size, 1
		case t.OnDemand:
			it.State = "idle"
		default:
			ids = append(ids, i)
		}
		s.items = append(s.items, it)
	}
	s.enqueue(ids)
	return nil
}

// enqueue starts measuring items. Callers hold s.mu.
func (s *scanner) enqueue(ids []int) {
	if len(ids) == 0 {
		s.rev++
		return
	}
	if s.active == 0 {
		s.started = time.Now()
	}
	s.active += len(ids)
	s.rev++
	ctx, claimed := s.ctx, s.claimed
	queue := make(chan int, len(ids))
	for _, id := range ids {
		s.items[id].State = "queued"
		queue <- id
	}
	close(queue)
	for range 6 {
		go func() {
			for id := range queue {
				s.mu.Lock()
				if ctx.Err() != nil { // superseded by a rescan
					s.mu.Unlock()
					return
				}
				s.items[id].State = "scanning"
				path := s.items[id].Path
				s.rev++
				s.mu.Unlock()

				u := measure(ctx, path, claimed)

				s.mu.Lock()
				if ctx.Err() != nil {
					s.mu.Unlock()
					return
				}
				it := &s.items[id]
				it.State, it.Size, it.Files, it.Denied = "done", u.Bytes, u.Files, u.Denied
				s.active--
				s.elapsed = time.Since(s.started)
				s.rev++
				s.mu.Unlock()
			}
		}()
	}
}

// busy reports whether files are being removed.
func (s *scanner) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removing
}

// measureOnDemand measures the given idle items.
func (s *scanner) measureOnDemand(ids []int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ok []int
	for _, id := range ids {
		if id >= 0 && id < len(s.items) && s.items[id].State == "idle" {
			s.items[id].State = "queued"
			ok = append(ok, id)
		}
	}
	s.enqueue(ok)
}

func (s *scanner) snapshot() (snapshot, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sn := snapshot{Scanning: s.active > 0, ElapsedMS: s.elapsed.Milliseconds(), Version: version,
		Items: append([]item{}, s.items...)}
	if s.m != nil {
		sn.Drives, sn.Elevated = s.m.Drives, s.m.Elevated
	}
	return sn, s.rev
}

func driveOf(m *machine, p string) string {
	best := ""
	for _, d := range m.Drives {
		if under(p, d.Root) && len(d.Root) > len(best) {
			best = d.Root
		}
	}
	return best
}

type child struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	IsDir bool   `json:"isDir"`
}

type breakdown struct {
	Children  []child `json:"children"`
	RestCount int     `json:"restCount"`
	RestSize  int64   `json:"restSize"`
}

const maxChildren = 15

var errOutside = errors.New("not a folder on a scanned drive")

// breakdown measures the immediate contents of a folder.
func (s *scanner) breakdown(ctx context.Context, dir string) (breakdown, error) {
	s.mu.Lock()
	m, claimed := s.m, s.claimed
	s.mu.Unlock()
	if m == nil || !filepath.IsAbs(dir) || driveOf(m, dir) == "" {
		return breakdown{}, errOutside
	}
	entries, err := os.ReadDir(dir)
	if err != nil && len(entries) == 0 {
		return breakdown{}, err
	}
	var kids []child
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if claimed.has(p) || isLink(e.Type()) {
			continue
		}
		c := child{Name: e.Name(), Path: p, IsDir: e.IsDir()}
		if !c.IsDir {
			info, err := e.Info()
			if err != nil {
				continue
			}
			c.Size = sizeOnDisk(p, info)
		}
		kids = append(kids, c)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range kids {
		if !kids[i].IsDir {
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			kids[i].Size = measure(ctx, kids[i].Path, claimed).Bytes
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return breakdown{}, ctx.Err()
	}
	sort.Slice(kids, func(a, b int) bool {
		if kids[a].Size != kids[b].Size {
			return kids[a].Size > kids[b].Size
		}
		return strings.ToLower(kids[a].Name) < strings.ToLower(kids[b].Name)
	})
	b := breakdown{Children: kids}
	if len(kids) > maxChildren {
		b.Children = kids[:maxChildren]
		b.RestCount = len(kids) - maxChildren
		for _, k := range kids[maxChildren:] {
			b.RestSize += k.Size
		}
	}
	if b.Children == nil {
		b.Children = []child{}
	}
	return b, nil
}
