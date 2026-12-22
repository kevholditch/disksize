package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestWhatCanBeRemoved(t *testing.T) {
	m := fakePC(t)
	c := m.Drives[0].Root
	oneDrive := filepath.Join(m.Home, "OneDrive")
	m.UserFolders = append(m.UserFolders, installed{Name: "OneDrive", Path: oneDrive})
	write(t, 1, oneDrive, "a")
	for _, d := range []string{"Recovery", "inetpub", "$WinREAgent", "Backups"} {
		write(t, 1, c, d, "a")
	}
	write(t, 1, m.Home, ".ssh", "id")
	write(t, 1, m.Local, "Microsoft", "a")
	write(t, 1, m.Local, "Chat", "a")
	write(t, 1, m.ProgramData, "Vendor", "a")
	write(t, 1, m.Windows, "Temp", "a")
	_, got := scanned(t, m)
	for name, want := range map[string]string{
		`Big "Game"`: actOpen, "Epic One": actOpen, "Editor": actOpen,
		"Leftover": actRecycle, "Downloads": actRecycle, "Backups": actRecycle, "Chat": actRecycle,
		"Your temp files": actClear,
		"Windows":         actNone, "Page file": actNone, "OneDrive": actNone, "Recovery": actNone, "inetpub": actNone,
		"$WinREAgent": actNone, ".ssh": actNone, "Microsoft": actNone, "Vendor": actNone,
		"Windows temp files": actNone, // not elevated
		"Stuff":              actNone, // has a game inside
		"Steam":              actOpen, "Steam library files": actNone,
	} {
		i, ok := got[name]
		if !ok {
			t.Errorf("%s: not found", name)
		} else if i.Action != want {
			t.Errorf("%s: action %q, want %q (%s)", name, i.Action, want, i.Why)
		} else if i.Action == actNone && i.Why == "" {
			t.Errorf("%s: no reason given", name)
		}
	}
	if u := got[`Big "Game"`].uri; u != "steam://uninstall/42" {
		t.Errorf("uri = %q", u)
	}
}

func TestClearKeepsFolderAndRecentFiles(t *testing.T) {
	m := fakePC(t)
	temp := filepath.Join(m.Local, "Temp")
	old := time.Now().Add(-48 * time.Hour)
	write(t, 30, temp, "sub", "old")
	os.Chtimes(filepath.Join(temp, "sub", "old"), old, old)
	write(t, 5, temp, windowProfilePrefix+"1", "old")
	os.Chtimes(filepath.Join(temp, windowProfilePrefix+"1", "old"), old, old)
	s, got := scanned(t, m)
	i := got["Your temp files"]
	out, err := s.remove(i.ID, i.Path, false)
	if err != nil || out.Freed != 30 || out.Kept != 1 {
		t.Errorf("got %+v, %v", out, err)
	}
	if exists(filepath.Join(temp, "sub")) || !exists(filepath.Join(temp, "junk")) || !exists(filepath.Join(temp, windowProfilePrefix+"1", "old")) {
		t.Error("removed the wrong things")
	}
	if size := finished(t, s)["Your temp files"].Size; size != 85 {
		t.Errorf("remeasured as %d", size)
	}
}

func TestDeletePermanently(t *testing.T) {
	s, got := scanned(t, fakePC(t))
	i := got["Leftover"]
	if _, err := s.remove(i.ID, "somewhere else", true); err == nil {
		t.Error("accepted a path that doesn't match")
	}
	if out, err := s.remove(i.ID, i.Path, true); err != nil || out.Freed != 300 || exists(i.Path) {
		t.Errorf("got %+v, %v", out, err)
	}
	if got := finished(t, s)["Leftover"]; got.State != "gone" {
		t.Errorf("state %q", got.State)
	}
	d := got["Downloads"]
	if _, err := s.remove(d.ID, d.Path, true); err != nil || !exists(d.Path) || exists(filepath.Join(d.Path, "a.zip")) {
		t.Errorf("Downloads should be emptied but kept: %v", err)
	}
	w := got["Windows"]
	if _, err := s.remove(w.ID, w.Path, true); err == nil || !exists(filepath.Join(w.Path, "System32", "a.dll")) {
		t.Error("removed Windows")
	}
}

func TestDeleteDoesNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	write(t, 10, dir, "precious", "f")
	write(t, 10, dir, "junk", "f")
	os.Chmod(filepath.Join(dir, "junk", "f"), 0o444) // as Go's module cache does
	link := filepath.Join(dir, "junk", "link")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Join(dir, "precious")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	} else if err := os.Symlink(filepath.Join(dir, "precious"), link); err != nil {
		t.Fatal(err)
	}
	if u := measure(t.Context(), filepath.Join(dir, "junk"), claims{}); u.Bytes != 10 {
		t.Errorf("measured %d through a link", u.Bytes)
	}
	c := deleteTree(filepath.Join(dir, "junk"), false, time.Time{})
	if c.Kept != 0 || exists(filepath.Join(dir, "junk")) {
		t.Errorf("not deleted: %+v", c)
	}
	if !exists(filepath.Join(dir, "precious", "f")) {
		t.Fatal("deleted through a link")
	}
}

func TestRecycle(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS != "windows" {
		os.Mkdir(filepath.Join(dir, "$Recycle.Bin"), 0o755)
	}
	write(t, 10, dir, "one", "f")
	write(t, 10, dir, "two é", "f")
	write(t, 10, dir, "keep", "f")
	if err := recycle([]string{filepath.Join(dir, "one"), filepath.Join(dir, "two é")}); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "one")) || exists(filepath.Join(dir, "two é")) || !exists(filepath.Join(dir, "keep", "f")) {
		t.Error("recycled the wrong things")
	}
}
