#!/usr/bin/env python3
"""Builds a fake PC out of sparse files, for working on Disk Size away from Windows.

    python3 scripts/fakepc.py /tmp/fakepc
    DISKSIZE_FAKE=/tmp/fakepc/machine.json go run . -serve /tmp/url
"""
import json, os, sys, time

root = os.path.abspath(sys.argv[1])
GB = 1 << 30
C, D = f"{root}/C", f"{root}/D"
home = f"{C}/Users/sam"


def put(path, gb, parts=("data.pak",)):
    os.makedirs(path, exist_ok=True)
    for i, p in enumerate(parts):
        f = os.path.join(path, p)
        os.makedirs(os.path.dirname(f), exist_ok=True)
        with open(f, "wb") as h:
            h.truncate(int(gb * GB * 2 ** -(i + 1)))


def steam(lib, apps):
    for n, (name, folder, gb, played) in enumerate(apps):
        put(f"{lib}/steamapps/common/{folder}", gb, ("Content/world.pak", "Content/audio.pak", "Bin/game.exe", "readme.txt"))
        app = str(1000 + n + len(lib))
        with open(f"{lib}/steamapps/appmanifest_{app}.acf", "w") as h:
            h.write(f'"AppState"\n{{\n\t"appid"\t\t"{app}"\n\t"name"\t\t"{name}"\n\t"installdir"\t\t"{folder}"\n'
                    f'\t"LastPlayed"\t\t"{int(time.time()) - played * 86400}"\n}}\n')


st = f"{C}/Program Files (x86)/Steam"
steam(st, [("Orbital Freight", "Orbital Freight", 92, 40), ("Hedge Knights II", "HedgeKnights2", 61, 400)])
steam(f"{D}/SteamLibrary", [("Endurance GT", "Endurance GT", 148, 2), ("Rally Unlimited", "Rally Unlimited", 97, 700),
                            ("Tiny Harbour", "Tiny Harbour", 3, 90)])
put(f"{D}/SteamLibrary/steamapps/common/Forgotten Game", 34)
put(f"{D}/SteamLibrary/steamapps/shadercache/1", 6)
with open(f"{st}/steamapps/libraryfolders.vdf", "w") as h:
    h.write(f'"libraryfolders"\n{{\n"0"\n{{\n"path" "{st}"\n}}\n"1"\n{{\n"path" "{D}/SteamLibrary"\n}}\n}}\n')
put(f"{D}/XboxGames/Coastline 5", 118)
put(f"{D}/Epic Games/Block Party", 41)
man = f"{C}/ProgramData/Epic/EpicGamesLauncher/Data/Manifests"
os.makedirs(man, exist_ok=True)
json.dump({"DisplayName": "Block Party", "InstallLocation": f"{D}/Epic Games/Block Party"}, open(f"{man}/a.item", "w"))
for name, gb in [("Photo Editor", 5.5), ("Office Suite", 4.1), ("Web Browser", 1.2), ("Graphics Driver", 2.4), ("Video Tools", .8)]:
    put(f"{C}/Program Files/{name}", gb)
for i in range(30):
    put(f"{C}/Program Files/Utility {i:02}", .02 * (i + 1))
for name, gb in [("Downloads", 38), ("Documents", 12), ("Pictures", 27), ("Videos", 64), ("Desktop", 2)]:
    put(f"{home}/{name}", gb, ("holiday.zip", "Old/setup.iso", "notes.pdf"))
local = f"{home}/AppData/Local"
for p, gb in [("Docker/wsl", 44), ("go-build", 6), ("npm-cache", 3), ("Temp", 7.5), ("D3DSCache", 1.4),
              ("Chat App", 1.9), ("Web Browser", 4.4), ("Packages/Terminal_8wek", .2), ("Programs/Code Editor", .9)]:
    put(f"{local}/{p}", gb)
put(f"{home}/go/pkg/mod", 9)
put(f"{home}/source/repos", 5)
put(f"{home}/AppData/Roaming/Music App", 3.2)
put(f"{C}/$Recycle.Bin/S-1", 11)
put(f"{C}/Windows/System32", 19)
put(f"{C}/Windows/WinSxS", 14)
put(f"{C}/Windows/SoftwareDistribution/Download", 3)
put(f"{C}/Drivers", 2)
put(f"{D}/Backups", 210, ("2024.bak", "2025.bak"))
put(f"{D}/Footage <raw>", 85)
put(C, 32, ("pagefile.sys", "hiberfil.sys"))
json.dump({
    "Drives": [{"root": C, "label": "System", "total": 931 * GB, "free": 402 * GB},
               {"root": D, "label": "Games", "total": 1863 * GB, "free": 1021 * GB}],
    "Home": home, "Local": local, "Roaming": f"{home}/AppData/Roaming", "ProgramData": f"{C}/ProgramData",
    "ProgramFiles": [f"{C}/Program Files", f"{C}/Program Files (x86)"], "Windows": f"{C}/Windows", "Steam": st,
    "UserFolders": [{"Name": n, "Path": f"{home}/{n}"} for n in ("Downloads", "Documents", "Desktop", "Pictures", "Videos")],
}, open(f"{root}/machine.json", "w"))
