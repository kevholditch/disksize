# Disk Size

A small Windows program that shows where your disk space is going.

**[Download disksize.exe](https://github.com/kevholditch/disksize/releases/latest/download/disksize.exe)** and run it. There's nothing to install.

Windows may show a "Windows protected your PC" warning because the program isn't code-signed. Choose **More info**, then **Run anyway**.

## What it looks at

It measures the usual places rather than crawling the whole disk:

| Category | Where |
|---|---|
| Games | Steam (every library, with last played dates and leftovers from uninstalled games), Epic, Xbox, GOG, EA, Ubisoft, Battle.net, Riot, Rockstar, iRacing, Roblox, Minecraft |
| Apps | Program Files, per-user installs and anything else in the installed apps list |
| Your files | Downloads, Documents, Pictures, Videos, OneDrive, Recycle Bin and so on |
| Developer | Docker, WSL, Hyper-V, Go, npm, NuGet, Gradle, AI models and similar |
| App data | AppData and ProgramData, by app |
| Windows | Windows itself, update downloads, page file, hibernation file |

Other top-level folders are listed but only measured when you ask. Click any row to see what's inside it.

## Removing things

Rows and quick wins have a button to remove them. It always asks first.

- Folders of yours go to the Recycle Bin, unless you tick **Delete permanently**.
- Caches and temp files are deleted for good. Anything in use is left alone.
- Installed games and apps are handed to Steam, Epic or Windows Settings, because deleting the folder leaves a broken install behind.
- There's no button for anything Windows needs, OneDrive files, virtual machine disks, or a folder that has other listed items inside it. Click the row to see why.

## Good to know

- Nothing leaves your PC. The window is a local page served on 127.0.0.1, behind a key generated for each run.
- No folder is counted twice. A game inside a folder is taken off that folder's total.
- Totals can come out a few per cent high, because some installers and Windows itself store one file under several names (hard links), and each name is counted.
- The first scan after a restart is the slowest, as Windows has to read the folder listings from disk.
- Files that OneDrive keeps online only count as zero, and compressed files count at their compressed size.
- "Not accounted for" is the gap between what Windows says is used and what was measured. It covers folders that weren't looked at, protected folders, restore points and the WinSxS component store. Running as administrator narrows it.

## Building

    go build -ldflags "-H windowsgui" -o disksize.exe .

Every push to `main` is tested and built on Windows by GitHub Actions. To publish a release, change `VERSION`.

To work on it away from Windows, see `scripts/fakepc.py`. After changing `winres/`, run `go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64`.
