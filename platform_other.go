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
	"path/filepath"
	"time"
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

func openURI(uri string) error       { fmt.Println("open", uri); return nil }
func freeSpace(string) (int64, bool) { return 0, false }

func emptyRecycleBin(drive string) error {
	deleteTree(filepath.Join(drive, "$Recycle.Bin"), true, time.Time{})
	return nil
}

// recycle moves things into the fake bin of whichever drive they're on.
func recycle(paths []string) error {
	for _, p := range paths {
		bin := ""
		for d := filepath.Dir(p); d != filepath.Dir(d); d = filepath.Dir(d) {
			if exists(filepath.Join(d, "$Recycle.Bin")) {
				bin = filepath.Join(d, "$Recycle.Bin")
			}
		}
		if bin == "" {
			return errors.New("this drive has no Recycle Bin")
		}
		if err := os.Rename(p, filepath.Join(bin, fmt.Sprintf("%d-%s", time.Now().UnixNano(), filepath.Base(p)))); err != nil {
			return err
		}
	}
	return nil
}
