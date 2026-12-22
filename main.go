// Disk Size shows where a Windows PC's disk space is going.
//
// It only removes things when asked to and after confirmation; see remove.go
// for what it will and won't touch.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"
)

// windowProfilePrefix names the temporary folder the window runs from.
const windowProfilePrefix = "disksize-window-"

var version = "dev" // set at build time

func main() {
	jsonOut := flag.String("json", "", "scan without a window and write the results to this file")
	noWindow := flag.String("serve", "", "don't open a window; write the page address to this file")
	flag.Parse()
	if err := run(*jsonOut, *noWindow); err != nil {
		fatal(err)
		os.Exit(1)
	}
}

func run(jsonOut, serveFile string) error {
	s := &scanner{load: loadMachine}
	if err := s.start(); err != nil {
		return err
	}
	if jsonOut != "" {
		for {
			if sn, _ := s.snapshot(); !sn.Scanning {
				b, err := json.MarshalIndent(sn, "", "  ")
				if err != nil {
					return err
				}
				return os.WriteFile(jsonOut, b, 0o644)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	srv := newServer(s)
	l, url, err := srv.listen()
	if err != nil {
		return fmt.Errorf("couldn't start: %w", err)
	}
	go http.Serve(l, srv.handler())
	if serveFile != "" {
		if err := os.WriteFile(serveFile, []byte(url), 0o600); err != nil {
			return err
		}
		<-srv.quit
		return nil
	}
	cleanup, err := openWindow(url)
	if err != nil {
		return fmt.Errorf("couldn't open a window: %w", err)
	}
	defer cleanup()
	go srv.watchViewers(90*time.Second, 5*time.Second)
	<-srv.quit
	return nil
}
