//go:build !windows

// Development build: scans a fake Windows-like tree given by DISKSIZE_FAKE,
// so the UI and logic can be worked on away from a Windows PC.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

func loadMachine() (*machine, error) {
	b, err := os.ReadFile(os.Getenv("DISKSIZE_FAKE"))
	if err != nil {
		return nil, errors.New("Disk Size only scans Windows PCs; set DISKSIZE_FAKE to a machine description for development")
	}
	m := &machine{}
	return m, json.Unmarshal(b, m)
}

func sizeOnDisk(_ string, info fs.FileInfo) int64 { return info.Size() }
func showInExplorer(p string, _ bool) error       { fmt.Println("open", p); return nil }
func relaunchElevated() error                     { return errors.New("not supported here") }
func fatal(err error)                             { fmt.Fprintln(os.Stderr, "disksize:", err) }
func openWindow(url string) (func(), error)       { fmt.Println(url); return func() {}, nil }
