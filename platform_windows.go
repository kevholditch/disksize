package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func loadMachine() (*machine, error) {
	folder := func(id *windows.KNOWNFOLDERID) string {
		p, err := windows.KnownFolderPath(id, windows.KF_FLAG_DONT_VERIFY)
		if err != nil {
			return ""
		}
		return p
	}
	m := &machine{
		Home:        folder(windows.FOLDERID_Profile),
		Local:       folder(windows.FOLDERID_LocalAppData),
		Roaming:     folder(windows.FOLDERID_RoamingAppData),
		ProgramData: folder(windows.FOLDERID_ProgramData),
		Windows:     folder(windows.FOLDERID_Windows),
		Elevated:    windows.GetCurrentProcessToken().IsElevated(),
		Drives:      fixedDrives(),
	}
	if len(m.Drives) == 0 {
		return nil, errors.New("no hard drives found")
	}
	seen := map[string]bool{}
	for _, p := range []string{os.Getenv("ProgramW6432"), folder(windows.FOLDERID_ProgramFiles), folder(windows.FOLDERID_ProgramFilesX86)} {
		if p != "" && !seen[key(p)] {
			seen[key(p)] = true
			m.ProgramFiles = append(m.ProgramFiles, p)
		}
	}
	m.UserFolders = []installed{
		{Name: "Downloads", Path: folder(windows.FOLDERID_Downloads)},
		{Name: "Documents", Path: folder(windows.FOLDERID_Documents)},
		{Name: "Desktop", Path: folder(windows.FOLDERID_Desktop)},
		{Name: "Pictures", Path: folder(windows.FOLDERID_Pictures)},
		{Name: "Videos", Path: folder(windows.FOLDERID_Videos)},
		{Name: "Music", Path: folder(windows.FOLDERID_Music)},
		{Name: "Saved Games", Path: folder(windows.FOLDERID_SavedGames)},
		{Name: "OneDrive", Path: os.Getenv("OneDriveConsumer")},
		{Name: "OneDrive (work)", Path: os.Getenv("OneDriveCommercial")},
	}
	m.Steam = filepath.FromSlash(regString(registry.CURRENT_USER, `SOFTWARE\Valve\Steam`, "SteamPath", 0))
	if m.Steam == "" || m.Steam == "." {
		m.Steam = regString(registry.LOCAL_MACHINE, `SOFTWARE\Valve\Steam`, "InstallPath", registry.WOW64_32KEY)
	}

	eachSubkey(registry.LOCAL_MACHINE, `SOFTWARE\GOG.com\Games`, registry.WOW64_32KEY, func(k registry.Key, _ string) {
		m.Games = append(m.Games, installed{Name: value(k, "gameName"), Path: value(k, "path"), Publisher: "GOG"})
	})
	eachSubkey(registry.LOCAL_MACHINE, `SOFTWARE\Ubisoft\Launcher\Installs`, registry.WOW64_32KEY, func(k registry.Key, _ string) {
		if p := value(k, "InstallDir"); p != "" {
			p = filepath.Clean(filepath.FromSlash(p))
			m.Games = append(m.Games, installed{Name: filepath.Base(p), Path: p, Publisher: "Ubisoft"})
		}
	})
	const uninstall = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`
	for _, r := range []struct {
		root registry.Key
		view uint32
	}{{registry.LOCAL_MACHINE, registry.WOW64_64KEY}, {registry.LOCAL_MACHINE, registry.WOW64_32KEY}, {registry.CURRENT_USER, 0}} {
		eachSubkey(r.root, uninstall, r.view, func(k registry.Key, _ string) {
			p := strings.TrimSpace(strings.Trim(value(k, "InstallLocation"), `" `))
			name := value(k, "DisplayName")
			if p == "" || name == "" || !filepath.IsAbs(p) {
				return
			}
			if n, _, err := k.GetIntegerValue("SystemComponent"); err == nil && n == 1 {
				return
			}
			m.Installed = append(m.Installed, installed{Name: name, Publisher: value(k, "Publisher"), Path: filepath.Clean(p)})
		})
	}
	return m, nil
}

func value(k registry.Key, name string) string {
	s, typ, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	if typ == registry.EXPAND_SZ {
		if e, err := registry.ExpandString(s); err == nil {
			s = e
		}
	}
	return s
}

func regString(root registry.Key, path, name string, view uint32) string {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE|view)
	if err != nil {
		return ""
	}
	defer k.Close()
	return value(k, name)
}

func eachSubkey(root registry.Key, path string, view uint32, fn func(registry.Key, string)) {
	k, err := registry.OpenKey(root, path, registry.READ|view)
	if err != nil {
		return
	}
	defer k.Close()
	names, _ := k.ReadSubKeyNames(-1)
	for _, n := range names {
		if s, err := registry.OpenKey(k, n, registry.QUERY_VALUE|view); err == nil {
			fn(s, n)
			s.Close()
		}
	}
}

func fixedDrives() []drive {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var out []drive
	for i := range 26 {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, _ := windows.UTF16PtrFromString(root)
		if windows.GetDriveType(p) != windows.DRIVE_FIXED {
			continue
		}
		var avail, total, free uint64
		if windows.GetDiskFreeSpaceEx(p, &avail, &total, &free) != nil || total == 0 {
			continue // e.g. locked by BitLocker
		}
		var label [windows.MAX_PATH + 1]uint16
		windows.GetVolumeInformation(p, &label[0], uint32(len(label)), nil, nil, nil, nil, 0)
		name := windows.UTF16ToString(label[:])
		if name == "Google Drive" {
			continue // a virtual drive that claims to be a real one
		}
		out = append(out, drive{Root: root, Label: name, Total: int64(total), Free: int64(free)})
	}
	return out
}

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetCompressedFileLen = kernel32.NewProc("GetCompressedFileSizeW")
)

// sizeOnDisk is the space a file really uses. That differs from its length for
// compressed and sparse files, and for cloud files that aren't downloaded.
func sizeOnDisk(path string, info fs.FileInfo) int64 {
	d, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return info.Size()
	}
	const special = windows.FILE_ATTRIBUTE_COMPRESSED | windows.FILE_ATTRIBUTE_SPARSE_FILE |
		windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS
	if d.FileAttributes&special == 0 {
		return info.Size()
	}
	if len(path) >= windows.MAX_PATH && !strings.HasPrefix(path, `\\`) {
		path = `\\?\` + path
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return info.Size()
	}
	var high uint32
	low, _, err := procGetCompressedFileLen.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&high)))
	if uint32(low) == 0xFFFFFFFF && err != windows.ERROR_SUCCESS {
		if d.FileAttributes&(windows.FILE_ATTRIBUTE_RECALL_ON_OPEN|windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS) != 0 {
			return 0
		}
		return info.Size()
	}
	return int64(high)<<32 | int64(uint32(low))
}

func showInExplorer(p string, isDir bool) error {
	arg := `/select,"` + p + `"`
	if isDir {
		arg = `"` + p + `"`
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "explorer.exe")
	cmd := exec.Command(exe)
	// Explorer parses its own command line, so bypass Go's quoting.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + exe + `" ` + arg}
	return cmd.Start()
}

func relaunchElevated() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

func fatal(err error) {
	text, _ := windows.UTF16PtrFromString(err.Error())
	title, _ := windows.UTF16PtrFromString("Disk Size")
	windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONERROR)
}

// openWindow shows the page in a plain Edge app window, which every supported
// Windows has, or failing that in the default browser.
func openWindow(url string) (func(), error) {
	if edge := findEdge(); edge != "" {
		// A throwaway profile keeps this apart from the user's own browsing.
		if profile, err := os.MkdirTemp("", windowProfilePrefix); err == nil {
			cmd := exec.Command(edge, "--app="+url, "--user-data-dir="+profile, "--window-size=1240,900",
				"--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-extensions",
				"--disable-background-mode", "--disable-features=msEdgeStartupBoost")
			if cmd.Start() == nil {
				return func() {
					for range 20 { // Edge takes a moment to let go of its files
						if os.RemoveAll(profile) == nil {
							return
						}
						time.Sleep(250 * time.Millisecond)
					}
				}, nil
			}
			os.RemoveAll(profile)
		}
	}
	u, err := windows.UTF16PtrFromString(url)
	if err != nil {
		return nil, err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	return func() {}, windows.ShellExecute(0, verb, u, nil, nil, windows.SW_SHOWNORMAL)
}

func findEdge() string {
	const appPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`
	candidates := []string{regString(registry.LOCAL_MACHINE, appPath, "", 0)}
	for _, v := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		candidates = append(candidates, filepath.Join(os.Getenv(v), "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	for _, c := range candidates {
		if c != "" && filepath.IsAbs(c) && exists(c) {
			return c
		}
	}
	return ""
}

var (
	shell32              = windows.NewLazySystemDLL("shell32.dll")
	procSHFileOperation  = shell32.NewProc("SHFileOperationW")
	procSHEmptyBin       = shell32.NewProc("SHEmptyRecycleBinW")
	errBinAlreadyEmptied = uintptr(0x8000FFFF) // E_UNEXPECTED: there was nothing in it
)

// shFileOp is SHFILEOPSTRUCTW as laid out on 64-bit Windows.
type shFileOp struct {
	hwnd          uintptr
	fn            uint32
	from, to      *uint16
	flags         uint16
	aborted       int32
	nameMappings  uintptr
	progressTitle *uint16
}

// recycle moves paths to the Recycle Bin. If something can't go there, such as
// when it's too big, Windows asks before deleting it for good.
func recycle(paths []string) error {
	var list []uint16 // NUL-separated, with an extra NUL at the end
	for _, p := range paths {
		u, err := windows.UTF16FromString(p)
		if err != nil {
			return err
		}
		list = append(list, u...)
	}
	list = append(list, 0)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED) == nil {
		defer windows.CoUninitialize()
	}
	const deleteFiles = 3
	const allowUndo, noConfirmation, noErrorUI, wantNukeWarning = 0x40, 0x10, 0x400, 0x4000
	op := shFileOp{fn: deleteFiles, from: &list[0], flags: allowUndo | noConfirmation | noErrorUI | wantNukeWarning}
	code, _, _ := procSHFileOperation.Call(uintptr(unsafe.Pointer(&op)))
	runtime.KeepAlive(list)
	switch {
	case op.aborted != 0 || code == uintptr(windows.ERROR_CANCELLED):
		return errCancelled
	case code != 0:
		return fmt.Errorf("Windows couldn't move all of it to the Recycle Bin (code 0x%X). Something in it may be open or need administrator rights.", code)
	}
	return nil
}

func emptyRecycleBin(drive string) error {
	p, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return err
	}
	if drive == "" { // would mean every drive
		return errOutside
	}
	const noConfirmation, noProgressUI, noSound = 1, 2, 4
	hr, _, _ := procSHEmptyBin.Call(0, uintptr(unsafe.Pointer(p)), noConfirmation|noProgressUI|noSound)
	if uint32(hr) != 0 && uint32(hr) != uint32(errBinAlreadyEmptied) {
		return fmt.Errorf("Windows couldn't empty the Recycle Bin (code 0x%X).", uint32(hr))
	}
	return nil
}

func freeSpace(root string) (int64, bool) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return 0, false
	}
	var avail, total, free uint64
	if windows.GetDiskFreeSpaceEx(p, &avail, &total, &free) != nil {
		return 0, false
	}
	return int64(free), true
}

// openURI is only ever given links built in remove.go.
func openURI(uri string) error {
	u, err := windows.UTF16PtrFromString(uri)
	if err != nil {
		return err
	}
	verb, _ := windows.UTF16PtrFromString("open")
	return windows.ShellExecute(0, verb, u, nil, nil, windows.SW_SHOWNORMAL)
}
