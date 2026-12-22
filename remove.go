package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What the Remove button does for an item.
const (
	actNone    = ""        // no button; removal.Why says why
	actClear   = "clear"   // delete the contents of a cache for good, keeping the folder
	actEmpty   = "empty"   // empty the Recycle Bin
	actRecycle = "recycle" // move to the Recycle Bin, or delete for good if asked
	actOpen    = "open"    // hand over to the program that knows how to uninstall it
)

type removal struct {
	Action   string `json:"action,omitempty"`
	Contents bool   `json:"contents,omitempty"` // empty the folder but keep it
	Warn     string `json:"warn,omitempty"`     // shown when confirming
	Why      string `json:"why,omitempty"`      // why there's no button
	Via      string `json:"via,omitempty"`      // who does it, for actOpen
	uri      string
}

const (
	uriInstalledApps = "ms-settings:appsfeatures"
	uriStorage       = "ms-settings:storagesense"
	uriEpicLibrary   = "com.epicgames.launcher://apps"
)

func blocked(why string) removal { return removal{Why: why} }

func settingsApps() removal {
	return removal{Action: actOpen, Via: "Windows Settings", uri: uriInstalledApps}
}

// howToRemove decides what may be done with a target. Anything not positively
// recognised as fine to delete is refused or passed to its own uninstaller.
func howToRemove(m *machine, claimed claims, t target) removal {
	name := strings.ToLower(filepath.Base(t.Path))
	for _, u := range m.UserFolders {
		if strings.HasPrefix(u.Name, "OneDrive") && u.Path != "" && (key(t.Path) == key(u.Path) || under(t.Path, u.Path)) {
			return blocked("This is synced by OneDrive, so deleting it here would delete it from the cloud and your other devices too. Manage it in OneDrive.")
		}
	}

	switch { // things with their own way out
	case name == "$recycle.bin":
		return removal{Action: actEmpty}
	case t.AppID != "":
		return removal{Action: actOpen, Via: "Steam", uri: "steam://uninstall/" + t.AppID}
	case t.EpicManaged:
		return removal{Action: actOpen, Via: "the Epic Games Launcher", uri: uriEpicLibrary}
	case t.Cat == catWindows && t.Safe && (name == "download" || name == "windows.old"):
		return removal{Action: actOpen, Via: "Windows Settings", uri: uriStorage}
	}

	if claimed.anyUnder(t.Path) {
		return blocked("Other items in this list are stored inside this folder, so removing it would take them too. Remove those first, then scan again.")
	}
	if t.Safe {
		if m.Windows != "" && under(t.Path, m.Windows) && !m.Elevated {
			return blocked("Run Disk Size as administrator to clear this.")
		}
		return removal{Action: actClear, Contents: true}
	}

	switch t.Cat {
	case catWindows:
		return blocked("Windows needs this.")
	case catApps:
		if name == "common files" || name == "windowsapps" {
			return blocked("Shared by several apps. Uninstall the apps themselves instead.")
		}
		return settingsApps()
	case catGames:
		switch {
		case t.Leftover:
			return removal{Action: actRecycle}
		case name == ".minecraft":
			return removal{Action: actRecycle, Warn: "This includes your saved worlds."}
		case strings.Contains(key(t.Path), key("/workshop/content/")):
			return removal{Action: actRecycle, Warn: "Steam will download it again if you're still subscribed to it in the Workshop."}
		case t.Source == "Steam":
			return blocked("Steam manages this folder.")
		}
		return settingsApps()
	case catFiles:
		if t.Source == "" { // Downloads, Documents and so on
			return removal{Action: actRecycle, Contents: true}
		}
		return removal{Action: actRecycle}
	case catDev:
		switch name {
		case "docker", "wsl", "virtual hard disks", "hyper-v", "virtualbox vms", "visualstudio", "android":
			return blocked("Remove these from the program that made them, so it doesn't lose track.")
		case ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config":
			return blocked("This holds sign-ins, keys or settings.")
		}
		if under(t.Path, m.Local) && under(t.Path, filepath.Join(m.Local, "Packages")) {
			return blocked("Remove this with wsl --unregister, which deletes the Linux system inside it.")
		}
		return removal{Action: actRecycle, Warn: "Programs may lose settings kept here, and any code that isn't backed up will go."}
	case catData:
		switch {
		case m.ProgramData != "" && under(t.Path, m.ProgramData):
			return blocked("Shared program data. Uninstall the app it belongs to instead.")
		case under(t.Path, filepath.Join(m.Local, "Packages")):
			return settingsApps()
		case name == "microsoft" || name == "packages":
			return blocked("Windows and other Microsoft software need this.")
		}
		return removal{Action: actRecycle, Warn: "The app this belongs to will lose its settings and sign-ins. Close it first."}
	case catOther:
		if strings.HasPrefix(t.Name, "User: ") {
			return blocked("This is another person's account. Remove it in Settings > Accounts.")
		}
		if strings.HasPrefix(name, "$") || strings.HasSuffix(name, ".sys") || slices.Contains([]string{
			"recovery", "boot", "efi", "config.msi", "perflogs", "inetpub", "msocache", "windowsapps", "wpsystem",
			"wudownloadcache", "program files", "program files (x86)", "programdata", "windows", "users", "xboxgames"}, name) {
			return blocked("Windows needs this.")
		}
		return removal{Action: actRecycle, Warn: "Disk Size doesn't know what this is, so check inside first."}
	}
	return blocked("Disk Size doesn't know how to remove this safely.")
}

// cleared is the result of deleting files for good.
type cleared struct {
	Freed int64 // bytes
	Kept  int64 // files left because they were in use, protected or too new
}

// deleteTree deletes everything below root, and root itself unless keepRoot.
// Links are deleted but never followed. Files changed after newest are kept.
func deleteTree(root string, keepRoot bool, newest time.Time) cleared {
	var c cleared
	var walk func(dir string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			c.Kept++
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if strings.HasPrefix(e.Name(), windowProfilePrefix) {
				continue // our own window is using this
			}
			if e.IsDir() {
				walk(p)
				os.Remove(p) // only succeeds once it's empty
				continue
			}
			info, err := e.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil || (!newest.IsZero() && info.ModTime().After(newest)) {
				c.Kept++
				continue
			}
			var size int64
			if info.Mode().IsRegular() {
				size = sizeOnDisk(p, info)
			}
			if err := os.Remove(p); err != nil {
				c.Kept++
				continue
			}
			c.Freed += size
		}
	}
	if st, err := os.Lstat(root); err != nil || !st.IsDir() {
		if err == nil && os.Remove(root) == nil {
			c.Freed = st.Size()
		} else {
			c.Kept++
		}
		return c
	}
	walk(root)
	if !keepRoot {
		os.Remove(root)
	}
	return c
}

type outcome struct {
	Result string `json:"result"` // deleted, recycled, opened
	Freed  int64  `json:"freed"`
	Kept   int64  `json:"kept"`
	Via    string `json:"via,omitempty"`
}

var errCancelled = errors.New("Cancelled. Nothing more was removed.")

// remove carries out the item's action. The path must match the ID, so that a
// click made just before a rescan can't land on something else.
func (s *scanner) remove(id int, path string, permanent bool) (outcome, error) {
	s.mu.Lock()
	if id < 0 || id >= len(s.items) || s.items[id].Path != path || s.items[id].State != "done" {
		s.mu.Unlock()
		return outcome{}, errors.New("That has changed since it was measured. Scan again and retry.")
	}
	it := s.items[id]
	if it.Action == actOpen {
		s.mu.Unlock()
		return outcome{Result: "opened", Via: it.Via}, openURI(it.uri)
	}
	if it.Action == actNone {
		s.mu.Unlock()
		return outcome{}, errors.New(it.Why)
	}
	if s.removing {
		s.mu.Unlock()
		return outcome{}, errors.New("Something else is still being removed. Try again in a moment.")
	}
	s.removing = true
	s.items[id].State = "removing"
	s.rev++
	s.mu.Unlock()

	out, err := carryOut(it, permanent)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.removing = false
	m := *s.m
	m.Drives = slices.Clone(m.Drives)
	for i := range m.Drives {
		if free, ok := freeSpace(m.Drives[i].Root); ok {
			m.Drives[i].Free = free
		}
	}
	s.m = &m
	var again []int
	if _, statErr := os.Lstat(path); errors.Is(statErr, fs.ErrNotExist) {
		s.items[id].State, s.items[id].Size = "gone", 0
	} else {
		again = append(again, id)
	}
	for i, o := range s.items {
		if i != id && o.Action == actEmpty && o.State == "done" {
			again = append(again, i)
		}
	}
	s.enqueue(again)
	return out, err
}

func carryOut(it item, permanent bool) (outcome, error) {
	switch {
	case it.Action == actEmpty:
		return outcome{Result: "deleted", Freed: it.Size}, emptyRecycleBin(it.Drive)
	case it.Action == actClear:
		var newest time.Time
		if strings.EqualFold(filepath.Base(it.Path), "Temp") {
			newest = time.Now().Add(-24 * time.Hour) // running installers use recent ones
		}
		c := deleteTree(it.Path, true, newest)
		return outcome{Result: "deleted", Freed: c.Freed, Kept: c.Kept}, nil
	case it.Action == actRecycle && permanent && !it.Contents:
		c := deleteTree(it.Path, false, time.Time{})
		return outcome{Result: "deleted", Freed: c.Freed, Kept: c.Kept}, nil
	case it.Action == actRecycle:
		paths := []string{it.Path}
		if it.Contents {
			entries, err := os.ReadDir(it.Path)
			if err != nil {
				return outcome{}, err
			}
			paths = nil
			for _, e := range entries {
				// Skip the folder's icon settings and Windows' compatibility links.
				if !strings.EqualFold(e.Name(), "desktop.ini") && e.Type()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
					paths = append(paths, filepath.Join(it.Path, e.Name()))
				}
			}
		}
		if permanent {
			var o = outcome{Result: "deleted"}
			for _, p := range paths {
				c := deleteTree(p, false, time.Time{})
				o.Freed, o.Kept = o.Freed+c.Freed, o.Kept+c.Kept
			}
			return o, nil
		}
		if len(paths) == 0 {
			return outcome{Result: "recycled"}, nil
		}
		return outcome{Result: "recycled"}, recycle(paths)
	}
	return outcome{}, fmt.Errorf("unknown action %q", it.Action)
}
