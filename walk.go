package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// usage is what a walk adds up to.
type usage struct {
	Bytes  int64
	Files  int64
	Denied int64 // folders we were not allowed to open
}

// claims is the set of paths that are reported as items in their own right.
// A walk never descends into a claimed path below its own root, which is what
// guarantees that no byte is counted under two items.
type claims map[string]struct{}

func key(p string) string { return strings.ToLower(filepath.Clean(p)) }

// under reports whether child is strictly below parent.
func under(child, parent string) bool {
	c, p := key(child), key(parent)
	if !strings.HasSuffix(p, string(filepath.Separator)) {
		p += string(filepath.Separator)
	}
	return len(c) > len(p) && strings.HasPrefix(c, p)
}

func (c claims) has(p string) bool { _, ok := c[key(p)]; return ok }

func (c claims) anyUnder(p string) bool {
	for k := range c {
		if under(k, p) {
			return true
		}
	}
	return false
}

// walkSlots bounds the number of directories being read at once, process-wide.
var walkSlots = make(chan struct{}, min(16, 2*runtime.NumCPU()))

// measure totals everything below root. Links and junctions are not followed,
// so a folder reached by two routes is only counted at its real location.
func measure(ctx context.Context, root string, skip claims) usage {
	var bytes, files, denied atomic.Int64
	var wg sync.WaitGroup
	check := skip.anyUnder(root)

	var walk func(dir string)
	walk = func(dir string) {
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			denied.Add(1) // ReadDir may still have returned a partial listing
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if check && skip.has(p) {
					continue
				}
				select {
				case walkSlots <- struct{}{}:
					wg.Add(1)
					go func() {
						defer func() { <-walkSlots; wg.Done() }()
						walk(p)
					}()
				default:
					walk(p)
				}
				continue
			}
			if isLink(e.Type()) {
				continue
			}
			info, err := e.Info()
			if err != nil || (check && skip.has(p)) {
				continue
			}
			bytes.Add(sizeOnDisk(p, info))
			files.Add(1)
		}
	}
	walk(root)
	wg.Wait()
	return usage{bytes.Load(), files.Load(), denied.Load()}
}

func isLink(m fs.FileMode) bool {
	return m&fs.ModeSymlink != 0
}
