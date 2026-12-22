package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, size int, parts ...string) {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, s string, parts ...string) {
	t.Helper()
	write(t, 0, parts...)
	if err := os.WriteFile(filepath.Join(parts...), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func esc(p string) string { return strings.ReplaceAll(p, `\`, `\\`) }

// fakePC lays out two drives with one of most things.
func fakePC(t *testing.T) *machine {
	c, d := filepath.Join(t.TempDir(), "C"), filepath.Join(t.TempDir(), "D")
	home := filepath.Join(c, "Users", "sam")
	pf, steam := filepath.Join(c, "Program Files"), filepath.Join(c, "Program Files (x86)", "Steam")
	lib := filepath.Join(d, "SteamLibrary")
	text(t, fmt.Sprintf(`"libraryfolders" { "0" { "path" "%s" } "1" { "path" "%s" } }`, esc(steam), esc(lib)),
		steam, "steamapps", "libraryfolders.vdf")
	text(t, `"AppState" { "appid" "42" "name" "Big \"Game\"" "installdir" "BigGame" "LastPlayed" "1700000000" }`,
		lib, "steamapps", "appmanifest_42.acf")
	write(t, 1000, lib, "steamapps", "common", "BigGame", "sub", "data.pak")
	write(t, 300, lib, "steamapps", "common", "Leftover", "data.pak")
	write(t, 70, steam, "steam.exe")
	epic := filepath.Join(d, "Stuff", "EpicOne")
	write(t, 500, epic, "x.bin")
	b, _ := json.Marshal(map[string]string{"DisplayName": "Epic One", "InstallLocation": epic})
	text(t, string(b), c, "ProgramData", "Epic", "EpicGamesLauncher", "Data", "Manifests", "1.item")
	write(t, 40, d, "Stuff", "notes.txt")
	write(t, 200, pf, "Editor", "editor.exe")
	write(t, 60, home, "Downloads", "a.zip")
	write(t, 80, home, "AppData", "Local", "Temp", "junk")
	write(t, 90, c, "Windows", "System32", "a.dll")
	write(t, 9999, c, "Windows", "WinSxS", "a.dll")
	write(t, 25, c, "pagefile.sys")
	return &machine{
		Drives: []drive{{Root: c, Total: 1 << 20}, {Root: d, Total: 1 << 20}},
		Home:   home, Local: filepath.Join(home, "AppData", "Local"), Roaming: filepath.Join(home, "AppData", "Roaming"),
		ProgramData: filepath.Join(c, "ProgramData"), ProgramFiles: []string{pf, filepath.Dir(steam)},
		Windows: filepath.Join(c, "Windows"), Steam: steam,
		UserFolders: []installed{{Name: "Downloads", Path: filepath.Join(home, "Downloads")}},
		Installed: []installed{
			{Name: "Bad installer", Path: pf},
			{Name: "Worse installer", Path: c},
			{Name: "Steam App 42", Path: filepath.Join(lib, "steamapps", "common", "BigGame")},
			{Name: "Redist", Path: filepath.Join(lib, "steamapps", "common", "BigGame", "sub")},
		},
	}
}

func scanned(t *testing.T, m *machine) (*scanner, map[string]item) {
	t.Helper()
	s := &scanner{load: func() (*machine, error) { return m, nil }}
	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	return s, finished(t, s)
}

func finished(t *testing.T, s *scanner) map[string]item {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if sn, _ := s.snapshot(); !sn.Scanning {
			got := map[string]item{}
			for _, i := range sn.Items {
				if _, dup := got[i.Name]; dup {
					t.Errorf("two items called %q", i.Name)
				}
				got[i.Name] = i
			}
			return got
		}
	}
	t.Fatal("scan didn't finish")
	return nil
}

func TestScanFindsAndSizesThings(t *testing.T) {
	_, got := scanned(t, fakePC(t))
	for _, w := range []struct {
		name, cat, state string
		size             int64
	}{
		{`Big "Game"`, catGames, "done", 1000},
		{"Leftover", catGames, "done", 300},
		{"Epic One", catGames, "done", 500},
		{"Editor", catApps, "done", 200},
		{"Downloads", catFiles, "done", 60},
		{"Your temp files", catData, "done", 80},
		{"Windows", catWindows, "done", 90}, // without WinSxS
		{"Page file", catWindows, "done", 25},
		{"Stuff", catOther, "idle", 0},
	} {
		i, ok := got[w.name]
		if !ok {
			t.Errorf("%s: not found", w.name)
		} else if i.Cat != w.cat || i.Size != w.size || i.State != w.state {
			t.Errorf("%s: got %s %d %s, want %s %d %s", w.name, i.Cat, i.Size, i.State, w.cat, w.size, w.state)
		}
	}
	if got[`Big "Game"`].LastPlayed != 1700000000 {
		t.Error("last played not read")
	}
	for _, n := range []string{"Bad installer", "Worse installer", "Steam App 42", "Redist"} {
		if _, ok := got[n]; ok {
			t.Errorf("%s should not be listed", n)
		}
	}
}

func TestNothingIsCountedTwice(t *testing.T) {
	s, got := scanned(t, fakePC(t))
	s.measureOnDemand([]int{got["Stuff"].ID})
	got = finished(t, s)
	if got["Stuff"].Size != 40 { // the Epic game inside is reported separately
		t.Errorf("Stuff = %d, want 40", got["Stuff"].Size)
	}
	b, err := s.breakdown(context.Background(), got["Stuff"].Path)
	if err != nil || len(b.Children) != 1 || b.Children[0].Name != "notes.txt" {
		t.Errorf("breakdown of Stuff = %+v, %v", b, err)
	}
}

func TestLinksAreNotFollowed(t *testing.T) {
	dir := t.TempDir()
	write(t, 100, dir, "real", "f")
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Skip("can't create links here:", err)
	}
	if u := measure(context.Background(), dir, claims{}); u.Bytes != 100 || u.Files != 1 {
		t.Errorf("got %+v", u)
	}
}

func TestRescanReplacesResults(t *testing.T) {
	m := fakePC(t)
	s, _ := scanned(t, m)
	write(t, 1, m.Home, "Downloads", "b.zip")
	for range 5 { // overlapping rescans must not corrupt the count
		if err := s.start(); err != nil {
			t.Fatal(err)
		}
	}
	if got := finished(t, s)["Downloads"].Size; got != 61 {
		t.Errorf("Downloads = %d, want 61", got)
	}
}

func TestBreakdownStaysOnScannedDrives(t *testing.T) {
	s, _ := scanned(t, fakePC(t))
	if _, err := s.breakdown(context.Background(), t.TempDir()); err == nil {
		t.Error("read a folder outside the scanned drives")
	}
}

func TestGamingRoot(t *testing.T) {
	dir := t.TempDir()
	b := []byte("RGBX\x01\x00\x00\x00")
	for _, r := range "My Games" {
		b = append(b, byte(r), 0)
	}
	os.WriteFile(filepath.Join(dir, ".GamingRoot"), append(b, 0, 0), 0o644)
	if got := gamingRoot(dir); got != filepath.Join(dir, "My Games") {
		t.Errorf("got %q", got)
	}
}

func TestParseVDFSurvivesRubbish(t *testing.T) {
	for _, s := range []string{"", "{", "}", `"`, `"a`, `"a" {`, `}}} "a" "b"`, `"a" "b\`, "// hi"} {
		parseVDF(s)
	}
}

func TestServerRejectsStrangers(t *testing.T) {
	s, _ := scanned(t, fakePC(t))
	srv := newServer(s)
	srv.host = "127.0.0.1:1234"
	for _, c := range []struct {
		host, url string
		want      int
	}{
		{srv.host, "/", 200},
		{"evil.example", "/", 403},
		{srv.host, "/api/breakdown?path=x", 403},
		{srv.host, "/api/breakdown?path=x&t=wrong", 403},
		{srv.host, "/api/breakdown?path=x&t=" + srv.token, 400},
	} {
		r := httptest.NewRequest(http.MethodGet, c.url, nil)
		r.Host = c.host
		w := httptest.NewRecorder()
		srv.handler().ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s: got %d, want %d", c.host, c.url, w.Code, c.want)
		}
	}
}
