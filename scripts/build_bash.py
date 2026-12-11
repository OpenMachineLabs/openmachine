#!/usr/bin/env python3
"""Build om's bash for Windows from the pinned inputs in bash-inputs.json: the part of Portable Git that agents use,
with MSYS2's rsync and the libraries it needs, unmodified. Runs on Windows with Python 3.14 or newer, whose tarfile
reads the packages' zstd; Portable Git unpacks itself. bash-inputs.json also names each kept package and pins the
source archive of each GPL or LGPL one, which the installer ships beside the bash.
"""

import argparse
import hashlib
import json
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

INPUTS = json.loads(Path(__file__).with_name("bash-inputs.json").read_text())

# usr/bin's programs: bash, the packages of the commands agents commonly run (coreutils, findutils, diffutils, grep,
# sed, gawk, tar and gzip), less for git's pager, what /etc/profile runs, the MSYS runtime's console helper and rsync.
PROGRAMS = """
[ arch b2sum base32 base64 basename basenc cat chcon chgrp chmod chown chroot cksum comm cp csplit cut date dd df dir
dircolors dirname du echo env expand expr factor false fmt fold groups head hostid hostname id install join link ln
logname ls md5sum mkdir mkfifo mknod mktemp mv nice nl nohup nproc numfmt od paste pathchk pinky pr printenv printf ptx
pwd readlink realpath rm rmdir runcon seq sha1sum sha224sum sha256sum sha384sum sha512sum shred shuf sleep sort split
stat stdbuf stty sum sync tac tail tee test timeout touch tr true truncate tsort tty uname unexpand uniq unlink users
vdir wc who whoami yes
find xargs diff cmp diff3 sdiff grep sed awk gawk tar gzip
bash sh less cygpath locale which kill ps cygwin-console-helper rsync
""".split()
# git-core's shell commands; its GUI, Tcl/Tk, Perl and updater commands are left out.
GIT_SCRIPTS = """
git-difftool--helper git-filter-branch git-merge-octopus git-merge-one-file git-merge-resolve git-mergetool
git-mergetool--lib git-quiltimport git-request-pull git-sh-i18n git-sh-setup git-submodule git-subtree git-web--browse
""".split()
# Each pattern must match a file. The DLLs that kept programs import are kept too.
KEEP = (
    "LICENSE.txt", "usr/share/licenses/**/*", "ucrt64/share/licenses/**/*",
    "etc/fstab", "etc/profile", "etc/msystem", "etc/msystem.d/*", "etc/bash.bashrc", "etc/inputrc", "etc/nsswitch.conf",
    "etc/gitconfig", "etc/profile.d/aliases.sh", "etc/profile.d/bash_profile.sh", "etc/profile.d/env.sh",
    "etc/profile.d/gawk.sh", "etc/profile.d/git-prompt.sh", "etc/profile.d/lang.sh",
    *(f"usr/bin/{name}.exe" for name in PROGRAMS), "usr/bin/egrep", "usr/bin/fgrep", "usr/bin/gunzip", "usr/bin/zcat",
    "usr/libexec/getprocaddr64.exe",  # how the MSYS runtime sends Ctrl+C to Windows programs
    "usr/share/terminfo/**/*", "usr/lib/ssh/sftp-server.exe",
    "ucrt64/bin/git.exe", "ucrt64/bin/git-lfs.exe", "ucrt64/bin/git-receive-pack.exe", "ucrt64/bin/git-upload-pack.exe",
    "ucrt64/bin/git-upload-archive.exe", "ucrt64/bin/curl.exe",
    "ucrt64/libexec/git-core/git.exe", "ucrt64/libexec/git-core/git-*.exe", "ucrt64/libexec/git-core/mergetools/*",
    *(f"ucrt64/libexec/git-core/{name}" for name in GIT_SCRIPTS),
    "ucrt64/share/git-core/templates/**/*", "ucrt64/share/git/completion/git-completion.bash",
    "ucrt64/share/git/completion/git-prompt.sh",
)
# Sourced by login shells and, through BASH_ENV, by om's other shells. Prints bash's usual line, then how to run a
# PowerShell or cmd command.
OM_SH = r"""command_not_found_handle() {
	printf 'bash: %s: command not found\n' "$1" >&2
	if [[ $1 =~ ^[[:upper:]][[:lower:]]+-[[:upper:]][[:alpha:]]+$ ]]; then
		printf "%s is a PowerShell command. Run: powershell -NoProfile -Command '%s'\n" "$1" "$*" >&2
	else
		case $1 in
		cls | copy | del | md | rd | ren) printf '%s is a cmd command. Run: cmd //c %s\n' "$1" "$*" >&2 ;;
		esac
	fi
	return 127
}
"""
# As on macOS and Linux: no credential helper, long paths and files checked out as committed.
GIT_CONFIG = (("credential.helper", ""), ("core.longpaths", "true"), ("core.autocrlf", "false"))


def run(arguments: list, **options) -> None:
    subprocess.run([str(argument) for argument in arguments], check=True, stdin=subprocess.DEVNULL, timeout=600, **options)


def fetch(item: dict, destination: Path) -> None:
    if not destination.exists():
        with urllib.request.urlopen(item["url"], timeout=120) as source, destination.open("xb") as output:
            shutil.copyfileobj(source, output)
    with destination.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != item["sha256"]:
            raise ValueError(f"{destination} differs from its pinned digest; keep it for diagnosis")


def imports(program: Path) -> list[str]:
    """The DLLs a PE32+ program or DLL imports."""
    data = program.read_bytes()
    header = struct.unpack_from("<I", data, 0x3C)[0]
    count, size = struct.unpack_from("<H", data, header + 6)[0], struct.unpack_from("<H", data, header + 20)[0]
    sections = [struct.unpack_from("<IIII", data, header + 24 + size + index * 40 + 8) for index in range(count)]
    offset = lambda address: next(address - start + raw for length, start, stored, raw in sections
                                  if start <= address < start + max(length, stored))
    names, entry = [], struct.unpack_from("<I", data, header + 24 + 120)[0]  # the import directory
    entry = entry and offset(entry)
    while entry and (name := struct.unpack_from("<I", data, entry + 12)[0]):
        name = offset(name)
        names.append(data[name:data.index(b"\0", name)].decode())
        entry += 20
    return names


def select(root: Path) -> set[Path]:
    """The files KEEP names, and every DLL they import from the tree, found where Windows looks: the program's own
    folder, then the folders of PATH."""
    kept = set()
    for pattern in KEEP:
        found = {path for path in root.glob(pattern) if path.is_file()}
        if not found:
            raise ValueError(f"{pattern} matches no file")
        kept |= found
    pending = [path for path in kept if path.suffix.lower() in {".exe", ".dll"}]
    while pending:
        program = pending.pop()
        for name in imports(program):
            dll = next((folder / name for folder in (program.parent, root / "ucrt64/bin", root / "usr/bin")
                        if (folder / name).is_file()), None)  # else a Windows DLL
            if dll and dll not in kept:
                kept.add(dll)
                pending.append(dll)
    return kept


def build(output: Path, cache: Path) -> None:
    output.mkdir(parents=True)
    cache.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output.parent) as directory:
        root = Path(directory) / "git"
        archive = cache / (INPUTS["portable_git"]["sha256"] + ".7z.exe")
        fetch(INPUTS["portable_git"], archive)
        run([archive, "-y", f"-o{root}"])
        shipped = set((root / "etc/package-versions.txt").read_text().splitlines())
        stale = [f"{item['name']} {item['version']}" for item in INPUTS["portable_git"]["packages"]
                 if f"{item['name']} {item['version']}" not in shipped]
        if stale:
            raise ValueError(f"Portable Git does not hold {', '.join(stale)}; update bash-inputs.json")
        for item in INPUTS["packages"]:
            archive = cache / (item["sha256"] + ".pkg.tar.zst")
            fetch(item, archive)
            with tarfile.open(archive) as package:
                described = set(package.extractfile(".PKGINFO").read().decode().splitlines())
                if not {f"pkgname = {item['name']}", f"pkgver = {item['version']}", f"license = spdx:{item['license']}"} <= described:
                    raise ValueError(f"{item['name']}: bash-inputs.json differs from the package")
                package.extractall(root, filter="data")
        for path in select(root):
            target = output / path.relative_to(root)
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(path, target)
    (output / "etc/profile.d/om.sh").write_text(OM_SH, newline="\n")
    for key, value in GIT_CONFIG:
        run([output / "ucrt64/bin/git.exe", "config", "--file", output / "etc/gitconfig", key, value])


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True, help="A new directory for the bash")
    parser.add_argument("--cache", type=Path, required=True, help="Directory for checksum-verified input archives")
    args = parser.parse_args()
    if sys.platform != "win32" or sys.version_info < (3, 14):
        parser.error("Build on Windows, with Python 3.14 or newer.")
    build(args.output.resolve(), args.cache.resolve())
    print(args.output.resolve())


if __name__ == "__main__":
    main()
