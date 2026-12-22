package main

import (
	"encoding/binary"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// Categories, in the order they are drawn.
const (
	catGames   = "games"
	catApps    = "apps"
	catFiles   = "files"
	catDev     = "dev"
	catData    = "appdata"
	catOther   = "other"
	catWindows = "windows"
)

type drive struct {
	Root  string `json:"root"`
	Label string `json:"label"`
	Total int64  `json:"total"`
	Free  int64  `json:"free"`
}

type installed struct{ Name, Publisher, Path string }

// machine is everything discovery needs to know about the PC. The Windows
// build fills it from the registry and shell; tests point it at a fake tree.
type machine struct {
	Drives       []drive
	Home         string
	Local        string // AppData\Local
	Roaming      string // AppData\Roaming
	ProgramData  string
	ProgramFiles []string
	Windows      string
	UserFolders  []installed // Downloads, Documents... at their real locations
	Steam        string
	Games        []installed // from GOG and Ubisoft registry keys; Publisher is the store
	Installed    []installed // from the uninstall registry keys
	Elevated     bool
}

type target struct {
	Name, Path, Cat, Source string
	Tip                     string // what it is, or how to shrink it
	Safe                    bool   // a cache or leftovers: normally fine to clear
	LastPlayed              int64
	IsFile                  bool
	Size                    int64  // for files, known up front
	OnDemand                bool   // only measured if asked
	AppID                   string // Steam app, if Steam has it installed
	EpicManaged             bool   // the Epic launcher has it installed
	Leftover                bool   // no launcher claims it
	Removal                 removal
}

type finder struct {
	m       *machine
	targets []target
	claimed claims
}

func discover(m *machine) ([]target, claims) {
	f := &finder{m: m, claimed: claims{}}
	f.games()
	f.userFolders()
	f.devAndCaches()
	f.installedApps()
	f.appData()
	f.home()
	f.windows()
	f.driveRoots()
	for i := range f.targets {
		f.targets[i].Removal = howToRemove(m, f.claimed, f.targets[i])
	}
	return f.targets, f.claimed
}

// add claims a path. The first claim on a path wins, so the most specific
// finders run first.
func (f *finder) add(t target) bool {
	if t.Path == "" {
		return false
	}
	t.Path = filepath.Clean(t.Path)
	if f.claimed.has(t.Path) || f.tooBroad(t.Path) {
		return false
	}
	st, err := os.Stat(t.Path)
	if err != nil || st.IsDir() == t.IsFile {
		return false
	}
	f.claimed[key(t.Path)] = struct{}{}
	f.targets = append(f.targets, t)
	return true
}

// tooBroad rejects paths such as C:\ or C:\Program Files, which badly
// written installers sometimes register as their install location.
func (f *finder) tooBroad(p string) bool {
	broad := append([]string{f.m.Home, f.m.Local, f.m.Roaming, f.m.ProgramData}, f.m.ProgramFiles...)
	for _, d := range f.m.Drives {
		broad = append(broad, d.Root)
	}
	for _, b := range broad {
		if b != "" && (key(b) == key(p) || under(b, p)) {
			return true
		}
	}
	return f.m.Windows != "" && under(f.m.Windows, p)
}

func subdirs(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if e.IsDir() { // false for links and junctions
			out = append(out, e.Name())
		}
	}
	return out
}

func (f *finder) games() {
	add := func(name, path, source string) {
		f.add(target{Name: name, Path: path, Cat: catGames, Source: source})
	}

	libs := steamLibraries(f.m.Steam)
	for _, d := range f.m.Drives { // libraries on drives Steam has forgotten
		if p := filepath.Join(d.Root, "SteamLibrary"); exists(filepath.Join(p, "steamapps")) {
			libs = append(libs, p)
		}
	}
	names := map[string]string{}
	for _, lib := range libs {
		for _, a := range steamApps(lib) {
			names[a.ID] = a.Name
			f.add(target{Name: a.Name, Path: filepath.Join(lib, "steamapps", "common", a.Dir),
				Cat: catGames, Source: "Steam", LastPlayed: a.LastPlayed, AppID: digits(a.ID)})
		}
	}
	for _, lib := range libs {
		apps := filepath.Join(lib, "steamapps")
		for _, d := range subdirs(filepath.Join(apps, "common")) {
			f.add(target{Name: d, Path: filepath.Join(apps, "common", d), Cat: catGames, Source: "Steam", Leftover: true,
				Tip: "Steam doesn't list this as installed, so it may be left over from an uninstalled game."})
		}
		for _, id := range subdirs(filepath.Join(apps, "workshop", "content")) {
			n := names[id]
			if n == "" {
				n = "app " + id
			}
			add(n+" (Workshop content)", filepath.Join(apps, "workshop", "content", id), "Steam")
		}
		f.add(target{Name: "Steam shader cache", Path: filepath.Join(apps, "shadercache"), Cat: catGames,
			Source: "Steam", Safe: true, Tip: "Rebuilt automatically. Best cleared with Steam closed."})
		f.add(target{Name: "Steam downloads in progress", Path: filepath.Join(apps, "downloading"),
			Cat: catGames, Source: "Steam"})
		if key(lib) != key(f.m.Steam) {
			add("Steam library files", lib, "Steam")
		}
	}

	manifests, _ := filepath.Glob(filepath.Join(globEscape(f.m.ProgramData), "Epic",
		"EpicGamesLauncher", "Data", "Manifests", "*.item"))
	for _, p := range manifests {
		var it struct{ DisplayName, InstallLocation string }
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &it) == nil {
			f.add(target{Name: it.DisplayName, Path: filepath.FromSlash(it.InstallLocation), Cat: catGames,
				Source: "Epic", EpicManaged: true})
		}
	}
	for _, g := range f.m.Games {
		add(g.Name, g.Path, g.Publisher)
	}
	for _, a := range f.m.Installed {
		if gamePublisher(a.Publisher) {
			add(a.Name, a.Path, a.Publisher)
		}
	}

	type shelf struct{ dir, source string }
	var shelves []shelf
	for _, pf := range f.m.ProgramFiles {
		for _, s := range []shelf{{"EA Games", "EA"}, {"Origin Games", "EA"}, {"Epic Games", "Epic"},
			{"GOG Galaxy/Games", "GOG"}, {"Rockstar Games", "Rockstar"},
			{"Ubisoft/Ubisoft Game Launcher/games", "Ubisoft"}, {"ModifiableWindowsApps", "Xbox"}} {
			shelves = append(shelves, shelf{filepath.Join(pf, filepath.FromSlash(s.dir)), s.source})
		}
		add("iRacing", filepath.Join(pf, "iRacing"), "iRacing")
	}
	for _, d := range f.m.Drives {
		if p := gamingRoot(d.Root); p != "" {
			shelves = append(shelves, shelf{p, "Xbox"})
		}
		for _, s := range []shelf{{"XboxGames", "Xbox"}, {"Epic Games", "Epic"}, {"EpicGames", "Epic"},
			{"GOG Games", "GOG"}, {"EA Games", "EA"}, {"Riot Games", "Riot"},
			{"Ubisoft Games", "Ubisoft"}, {"Games", ""}} {
			shelves = append(shelves, shelf{filepath.Join(d.Root, s.dir), s.source})
		}
	}
	epicOwn := map[string]bool{"launcher": true, "directxredist": true, "epic online services": true}
	for _, s := range shelves {
		for _, d := range subdirs(s.dir) {
			// Epic and unbranded folders that nothing above recognised have no uninstaller.
			f.add(target{Name: d, Path: filepath.Join(s.dir, d), Cat: catGames, Source: s.source,
				Leftover: s.source == "" || s.source == "Epic" && !epicOwn[strings.ToLower(d)]})
		}
	}
	add("Roblox", filepath.Join(f.m.Local, "Roblox"), "Roblox")
	add("Minecraft", filepath.Join(f.m.Roaming, ".minecraft"), "Minecraft")
}

// digits guards against odd manifests, as the ID ends up in a steam:// link.
func digits(s string) string {
	if strings.Trim(s, "0123456789") != "" {
		return ""
	}
	return s
}

func gamePublisher(p string) bool {
	p = strings.ToLower(p)
	for _, s := range []string{"blizzard entertainment", "electronic arts", "ubisoft", "riot games",
		"rockstar games", "iracing", "mojang", "gog.com", "bethesda", "wargaming", "cloud imperium"} {
		if strings.Contains(p, s) {
			return true
		}
	}
	return false
}

// gamingRoot reads the .GamingRoot file the Xbox app leaves on each drive it
// installs to: "RGBX", a uint32 count, then a NUL-terminated UTF-16 path.
func gamingRoot(root string) string {
	b, err := os.ReadFile(filepath.Join(root, ".GamingRoot"))
	if err != nil || len(b) < 10 || string(b[:4]) != "RGBX" {
		return ""
	}
	var u []uint16
	for i := 8; i+1 < len(b); i += 2 {
		c := binary.LittleEndian.Uint16(b[i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	rel := string(utf16.Decode(u))
	if rel == "" || strings.Contains(rel, "..") {
		return ""
	}
	return filepath.Join(root, rel)
}

func (f *finder) userFolders() {
	for _, u := range f.m.UserFolders {
		f.add(target{Name: u.Name, Path: u.Path, Cat: catFiles})
	}
	for _, d := range f.m.Drives {
		f.add(target{Name: "Recycle Bin", Path: filepath.Join(d.Root, "$Recycle.Bin"), Cat: catFiles, Safe: true,
			Tip: "Deleted files still taking up space. Empty the bin to get the space back."})
	}
}

func (f *finder) devAndCaches() {
	h, l, pd := f.m.Home, f.m.Local, f.m.ProgramData
	cache := "Re-downloaded or rebuilt when next needed."
	for _, t := range []target{
		{Name: "Docker disk images", Path: filepath.Join(l, "Docker"), Tip: "Run docker system prune first. The virtual disk file doesn't shrink by itself afterwards."},
		{Name: "WSL distributions", Path: filepath.Join(l, "wsl"), Tip: "Linux virtual disks. They grow but don't shrink by themselves."},
		{Name: "Hyper-V virtual disks", Path: filepath.Join(pd, "Microsoft", "Windows", "Virtual Hard Disks")},
		{Name: "Hyper-V virtual disks (shared)", Path: filepath.Join(filepath.Dir(orDot(h)), "Public", "Documents", "Hyper-V")},
		{Name: "Hyper-V machines", Path: filepath.Join(pd, "Microsoft", "Windows", "Hyper-V")},
		{Name: "VirtualBox machines", Path: filepath.Join(h, "VirtualBox VMs")},
		{Name: "Go modules", Path: filepath.Join(h, "go", "pkg", "mod"), Safe: true, Tip: cache + " Clear with go clean -modcache."},
		{Name: "Go build cache", Path: filepath.Join(l, "go-build"), Safe: true, Tip: cache + " Clear with go clean -cache."},
		{Name: "npm cache", Path: filepath.Join(l, "npm-cache"), Safe: true, Tip: cache + " Clear with npm cache clean --force."},
		{Name: "pnpm store", Path: filepath.Join(l, "pnpm"), Tip: "Clear unused packages with pnpm store prune."},
		{Name: "Yarn cache", Path: filepath.Join(l, "Yarn"), Tip: "Clear with yarn cache clean."},
		{Name: "pip cache", Path: filepath.Join(l, "pip"), Safe: true, Tip: cache + " Clear with pip cache purge."},
		{Name: "uv cache", Path: filepath.Join(l, "uv", "cache"), Safe: true, Tip: cache + " Clear with uv cache clean."},
		{Name: "NuGet packages", Path: filepath.Join(h, ".nuget", "packages"), Safe: true, Tip: cache + " Clear with dotnet nuget locals all --clear."},
		{Name: "Gradle caches", Path: filepath.Join(h, ".gradle", "caches"), Safe: true, Tip: cache},
		{Name: "Cargo registry", Path: filepath.Join(h, ".cargo", "registry"), Safe: true, Tip: cache},
		{Name: "Maven repository", Path: filepath.Join(h, ".m2", "repository"), Tip: "Mostly downloads, but it can also hold artefacts you built locally."},
		{Name: "Hugging Face models", Path: filepath.Join(h, ".cache", "huggingface"), Tip: "Downloaded AI models."},
		{Name: "Ollama models", Path: filepath.Join(h, ".ollama"), Tip: "See them with ollama list, remove with ollama rm."},
		{Name: "LM Studio models", Path: filepath.Join(h, ".lmstudio"), Tip: "Downloaded AI models."},
		{Name: "Playwright browsers", Path: filepath.Join(l, "ms-playwright"), Safe: true, Tip: cache},
		{Name: "JetBrains", Path: filepath.Join(l, "JetBrains"), Tip: "Indexes and caches, often kept for old IDE versions too."},
		{Name: "Android SDK", Path: filepath.Join(l, "Android")},
		{Name: "Visual Studio installer cache", Path: filepath.Join(pd, "Microsoft", "VisualStudio")},
	} {
		t.Cat = catDev
		f.add(t)
	}
	for _, d := range subdirs(filepath.Join(l, "Packages")) {
		// Store-installed WSL distros keep their disk inside the package.
		if exists(filepath.Join(l, "Packages", d, "LocalState", "ext4.vhdx")) {
			f.add(target{Name: "WSL: " + packageName(d), Path: filepath.Join(l, "Packages", d), Cat: catDev,
				Tip: "A Linux virtual disk. It grows but doesn't shrink by itself."})
		}
	}
	f.add(target{Name: "Your temp files", Path: filepath.Join(l, "Temp"), Cat: catData, Safe: true,
		Tip: "Files changed in the last day are kept, as something may be using them."})
	f.add(target{Name: "Graphics shader cache (DirectX)", Path: filepath.Join(l, "D3DSCache"), Cat: catData, Safe: true,
		Tip: "Rebuilt automatically. Games may stutter briefly the first time."})
	f.add(target{Name: "Graphics shader cache (NVIDIA)", Path: filepath.Join(l, "NVIDIA", "DXCache"), Cat: catData, Safe: true,
		Tip: "Rebuilt automatically. Games may stutter briefly the first time."})
	f.add(target{Name: "Crash dumps", Path: filepath.Join(l, "CrashDumps"), Cat: catData, Safe: true,
		Tip: "Only useful if you're debugging a crash."})
}

func (f *finder) installedApps() {
	for _, a := range f.m.Installed {
		if a.Path == "" || f.insideGame(a.Path) || (f.m.Windows != "" && under(a.Path, f.m.Windows)) {
			continue
		}
		f.add(target{Name: a.Name, Path: a.Path, Cat: catApps, Source: a.Publisher})
	}
	for _, pf := range append(append([]string{}, f.m.ProgramFiles...), filepath.Join(f.m.Local, "Programs")) {
		for _, d := range subdirs(pf) {
			t := target{Name: d, Path: filepath.Join(pf, d), Cat: catApps, Source: filepath.Base(pf)}
			switch strings.ToLower(d) {
			case "windowsapps":
				t.Name, t.Tip = "Microsoft Store apps", "Protected by Windows, so this is only complete when run as administrator."
			case "common files":
				t.Name = "Common Files (" + filepath.Base(pf) + ")"
			}
			f.add(t)
		}
	}
}

func (f *finder) insideGame(p string) bool {
	for _, t := range f.targets {
		if t.Cat == catGames && under(p, t.Path) {
			return true
		}
	}
	return false
}

func (f *finder) appData() {
	for _, d := range subdirs(filepath.Join(f.m.Local, "Packages")) {
		f.add(target{Name: packageName(d), Path: filepath.Join(f.m.Local, "Packages", d), Cat: catData, Source: "Store app data"})
	}
	roots := []struct{ dir, source string }{
		{f.m.Local, "AppData Local"}, {f.m.Roaming, "AppData Roaming"}, {f.m.ProgramData, "ProgramData"}}
	if f.m.Local != "" {
		roots = append(roots, struct{ dir, source string }{filepath.Join(filepath.Dir(f.m.Local), "LocalLow"), "AppData LocalLow"})
	}
	for _, r := range roots {
		for _, d := range subdirs(r.dir) {
			if key(filepath.Join(r.dir, d)) == key(filepath.Join(f.m.Local, "Programs")) {
				continue // its children are listed as apps
			}
			t := target{Name: d, Path: filepath.Join(r.dir, d), Cat: catData, Source: r.source}
			if r.dir == f.m.ProgramData && strings.EqualFold(d, "Package Cache") {
				t.Tip = "Installers kept for repairs and uninstalls. Best left alone."
			}
			f.add(t)
		}
	}
}

// home picks up whatever else sits in the user's profile folder.
func (f *finder) home() {
	dev := map[string]bool{"go": true, "source": true, "src": true, "repos": true, "code": true, "dev": true,
		"git": true, "projects": true, "workspace": true, "scoop": true, "miniconda3": true, "anaconda3": true}
	for _, d := range subdirs(f.m.Home) {
		if strings.EqualFold(d, "AppData") {
			continue
		}
		cat := catFiles
		if strings.HasPrefix(d, ".") || dev[strings.ToLower(d)] {
			cat = catDev
		}
		f.add(target{Name: d, Path: filepath.Join(f.m.Home, d), Cat: cat, Source: "Home folder"})
	}
}

func (f *finder) windows() {
	w := f.m.Windows
	if w == "" {
		return
	}
	for _, t := range []target{
		{Name: "Windows Update downloads", Path: filepath.Join(w, "SoftwareDistribution", "Download"), Safe: true,
			Tip: "Clear it from Settings > System > Storage rather than by hand."},
		{Name: "Windows temp files", Path: filepath.Join(w, "Temp"), Safe: true,
			Tip: "Files changed in the last day are kept, as something may be using them."},
		{Name: "Windows Installer cache", Path: filepath.Join(w, "Installer"),
			Tip: "Needed to repair or uninstall programs. Don't delete it."},
		{Name: "Memory dumps", Path: filepath.Join(w, "LiveKernelReports"), Safe: true, Tip: "Only useful for diagnosing blue screens."},
		{Name: "Previous Windows version", Path: filepath.Join(filepath.Dir(w), "Windows.old"), Safe: true,
			Tip: "Lets you roll back an upgrade. Remove it from Settings > System > Storage once you're happy."},
		{Name: "Windows", Path: w,
			Tip: "Leaves out the WinSxS component store, which is mostly second links to files already counted here."},
	} {
		t.Cat = catWindows
		f.add(t)
	}
	f.claimed[key(filepath.Join(w, "WinSxS"))] = struct{}{} // skipped, not reported
}

// driveRoots reports big loose files at the top of each drive and lists the
// remaining folders, which are only measured if the user asks.
func (f *finder) driveRoots() {
	known := claims{}
	for _, p := range append([]string{f.m.ProgramData, f.m.Windows, filepath.Dir(orDot(f.m.Home))}, f.m.ProgramFiles...) {
		known[key(p)] = struct{}{}
	}
	system := map[string][2]string{
		"pagefile.sys": {"Page file", "Virtual memory, managed by Windows."},
		"swapfile.sys": {"Swap file", "Virtual memory for Store apps, managed by Windows."},
		"hiberfil.sys": {"Hibernation file", "Used by hibernate and Fast Startup. powercfg /h off removes it and disables both."},
	}
	for _, d := range f.m.Drives {
		entries, _ := os.ReadDir(d.Root)
		for _, e := range entries {
			p := filepath.Join(d.Root, e.Name())
			if e.IsDir() {
				if !known.has(p) && !strings.EqualFold(e.Name(), "System Volume Information") {
					f.add(target{Name: e.Name(), Path: p, Cat: catOther, OnDemand: true})
				}
				continue
			}
			info, err := e.Info()
			if err != nil || !regular(e) {
				continue
			}
			size := sizeOnDisk(p, info)
			t := target{Name: e.Name(), Path: p, Cat: catOther, IsFile: true, Size: size}
			if s, ok := system[strings.ToLower(e.Name())]; ok {
				t.Name, t.Tip, t.Cat = s[0], s[1], catWindows
			} else if size < 10<<20 {
				continue
			}
			// Not via add: Windows keeps these files locked, so Stat can fail.
			f.claimed[key(p)] = struct{}{}
			f.targets = append(f.targets, t)
		}
	}
	if f.m.Home != "" {
		users := filepath.Dir(f.m.Home)
		for _, u := range subdirs(users) {
			if p := filepath.Join(users, u); key(p) != key(f.m.Home) {
				f.add(target{Name: "User: " + u, Path: p, Cat: catOther, OnDemand: true})
			}
		}
	}
}

func regular(e fs.DirEntry) bool { return !isLink(e.Type()) }

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func orDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}

// packageName turns "Microsoft.WindowsTerminal_8wekyb3d8bbwe" into something readable.
func packageName(d string) string {
	d, _, _ = strings.Cut(d, "_")
	return d
}
