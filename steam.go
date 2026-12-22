package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// vdf is a node in Valve's KeyValues text format.
type vdf struct {
	Value string
	Kids  map[string]*vdf
}

func (v *vdf) get(k string) *vdf {
	if v == nil {
		return nil
	}
	return v.Kids[strings.ToLower(k)]
}

func (v *vdf) str(k string) string {
	if n := v.get(k); n != nil {
		return n.Value
	}
	return ""
}

// parseVDF is lenient: truncated input yields whatever was read so far.
func parseVDF(s string) *vdf {
	root := &vdf{Kids: map[string]*vdf{}}
	stack := []*vdf{root}
	var pending *string
	take := func(tok string) {
		top := stack[len(stack)-1]
		if pending == nil {
			pending = &tok
			return
		}
		top.Kids[strings.ToLower(*pending)] = &vdf{Value: tok}
		pending = nil
	}
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '"':
			var b strings.Builder
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					switch s[i] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[i])
					}
					continue
				}
				b.WriteByte(s[i])
			}
			i++
			take(b.String())
		case c == '{':
			n := &vdf{Kids: map[string]*vdf{}}
			if pending != nil {
				stack[len(stack)-1].Kids[strings.ToLower(*pending)] = n
				pending = nil
			}
			stack = append(stack, n)
			i++
		case c == '}':
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			pending = nil
			i++
		case c == '/' && i+1 < len(s) && s[i+1] == '/':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		default:
			j := i
			for j < len(s) && !strings.ContainsRune(" \t\r\n{}\"", rune(s[j])) {
				j++
			}
			take(s[i:j])
			i = j
		}
	}
	return root
}

// steamLibraries returns every library folder Steam knows about.
func steamLibraries(steam string) []string {
	if steam == "" {
		return nil
	}
	libs := []string{steam}
	seen := map[string]bool{key(steam): true}
	b, err := os.ReadFile(filepath.Join(steam, "steamapps", "libraryfolders.vdf"))
	if err != nil {
		return libs
	}
	for id, n := range parseVDF(string(b)).get("libraryfolders").kids() {
		if _, err := strconv.Atoi(id); err != nil {
			continue
		}
		p := n.str("path")
		if p == "" {
			p = n.Value // pre-2021 format
		}
		if p != "" && !seen[key(p)] {
			seen[key(p)] = true
			libs = append(libs, filepath.Clean(p))
		}
	}
	return libs
}

func (v *vdf) kids() map[string]*vdf {
	if v == nil {
		return nil
	}
	return v.Kids
}

type steamApp struct {
	ID, Name, Dir string
	LastPlayed    int64
}

func steamApps(lib string) []steamApp {
	files, _ := filepath.Glob(filepath.Join(globEscape(lib), "steamapps", "appmanifest_*.acf"))
	var out []steamApp
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := parseVDF(string(b)).get("appstate")
		a := steamApp{ID: s.str("appid"), Name: s.str("name"), Dir: s.str("installdir")}
		a.LastPlayed, _ = strconv.ParseInt(s.str("lastplayed"), 10, 64)
		if a.Dir != "" && !strings.ContainsAny(a.Dir, `/\`) && a.Dir != ".." {
			out = append(out, a)
		}
	}
	return out
}

// globEscape stops brackets in a real path being read as a pattern.
// Windows has no escape character in filepath.Match, so use ? there.
func globEscape(p string) string {
	return strings.NewReplacer("[", "?", "]", "?").Replace(p)
}
