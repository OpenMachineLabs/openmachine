"""bubblewrap confinement for Code's lifetimes on Linux: which bubblewrap, the instance's filesystem,
the read denials and a process's identity across the instance's PID namespace."""

import collections
import ctypes
import fnmatch
import functools
import glob
import os
from pathlib import Path
import re
import socket
import stat
import struct
import subprocess
import sys

from openmachine_access.foundation.sanitize import Fault

SYSTEM_BWRAP = Path("/usr/bin/bwrap")  # Tried first: Ubuntu's AppArmor rules attach to this path.
# Unreadable in restricted sessions, relative to the account home: credentials, histories, keyrings, browsers.
# Each is hidden by its name (snapshots): the files among them with the names that begin with theirs; the
# others, directories, as an empty directory.
HOME_FILES = (".netrc", ".git-credentials", ".npmrc", ".pypirc", ".bash_history", ".zsh_history", ".sh_history",
              ".python_history", ".local/share/fish/fish_history")
HOME_DENIED = (".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config/gh", ".config/gcloud", ".local/share/keyrings",
               ".password-store", ".mozilla", ".config/google-chrome", ".config/chromium", *HOME_FILES)
# The system secrets a root session could read. Where this user can replace them, each is hidden by its name as
# the home's are; the files among them with every name beside them that holds theirs: shadow-utils' shadow+ and
# shadow-, pam_unix's nshadow and .pwdXXXXXX, systemd's .#shadowXXXXXX, visudo's sudoers.tmp, ssh-keygen's copies
# and the host keys' .pub files, and pam_pwhistory's nopasswd. A copy in another directory, such as
# /var/backups or etckeeper's /etc/.git, is not. Their directories are then views as of the instance's start: a
# file the host renames over, as /etc/resolv.conf or /etc/hosts, keeps its old content there. Elsewhere they are
# left to a mount.
SYSTEM_FILES = ("/etc/shadow", "/etc/gshadow", "/etc/.pwd", "/etc/sudoers", "/etc/ssh/ssh_host_*_key",
                "/etc/security/opasswd")
SYSTEM_DENIED = (*SYSTEM_FILES, "/etc/sudoers.d")
# No Workspace folder lies in or holds one of these.
SYSTEM = ("/etc", "/usr", "/bin", "/sbin", "/lib*", "/boot", "/var", "/dev", "/proc", "/sys", "/run", "/tmp")
OWN = ("/dev", "/proc", "/tmp", "/run")  # Each instance's own: nothing of the machine's there is seen.
GPU = ("/dev/nvidia*", "/dev/dri", "/dev/kfd")
# What the owner's tools later run outside any sandbox, at the top of a Workspace folder or worktree. A
# live instance's mount holds each, but leaves with its name when the owner removes it or renames over it.
PROTECTED = (".vscode", ".idea", ".claude", ".codex", ".agents", ".cursor", ".gemini", ".husky")
MCP = ".mcp.json"  # And the one file of them; the rest are directories.
DEPTH = 4
MAX_ENTRIES = 100_000
MAX_REPOSITORIES = 500  # In one folder or worktree.
MAX_ARGUMENTS = 8990  # bubblewrap takes 9000 in all, with the spawner's command.
MAX_PROTECTION = 6000  # Of them; the rest are mostly the snapshots.
PROBE_SECONDS = 10


class TooLarge(Exception):
    """A folder holds more entries than the search for its repositories reads, or more repositories than
    one instance protects."""


def home(account: Path) -> Path:
    """The default persistent sandbox home of the OS user whose home is account."""
    return account / ".local/share/openmachine-sandbox"


def runtime(account: Path) -> Path:
    """Core's runtime tree: its copy of the om client and each lifetime's directory."""
    return account / ".local/state/openmachine-sandbox"


def read_denials(home: Path) -> list[Path]:
    """The unreadable areas, as physical paths."""
    system = [path for pattern in SYSTEM_DENIED for path in glob.glob(pattern)]
    return list(dict.fromkeys(Path(os.path.realpath(path)) for path in [*(home / item for item in HOME_DENIED), *system]))


def _system(path: Path, home: Path, system: list[Path]) -> bool:
    """Whether a path outside the account home is the root or in a system directory."""
    return not path.is_relative_to(home) and (path == Path("/") or any(path.is_relative_to(item) for item in system))


def _check_size(account: Path, count: int) -> None:
    if count > MAX_ARGUMENTS - MAX_PROTECTION:
        raise Fault("scope_unsupported", f"{account} or a directory holding one of its denied areas has too many "
                    "entries for a restricted session. Move some entries into a directory.", effect="known_no_effect")


def _replaceable(path: Path) -> bool:
    """Whether this user can replace what a directory holds: the owner can restore write permission."""
    return os.access(path, os.W_OK | os.X_OK, effective_ids=True) or path.stat().st_uid == os.getuid()


def snapshots(account: Path, exposed: list[Path], control: list[Path],
              binds: dict[Path, str]) -> tuple[list[str], list[Path]]:
    """The mounts that hide by name each denied area of the account home and where a link there leads, the
    system's denied areas and control, Core's control paths, and the paths they hide. exposed are the
    physical paths an instance needs; binds, how each of them is mounted inside a control path.

    A mount holds a dentry, and the host's rename over its name, as an atomic save does, or its removal
    detaches every mount on it in every namespace. So each directory that holds such a name is a read-only
    tmpfs. Omit a denied file and names beginning with it, including locks and backups, and a system file
    and names holding it. Show a denied directory or a control path as empty, whether or not it exists,
    with what is exposed inside a control path bound there as _masks binds it. Hide a missing parent by
    its exact name in the nearest existing directory. Snapshot the ancestors within the home and any
    outside it where this user can replace a directory. Links on the way to a denied area or a control
    path, and a link that is a control path, keep their initial physical destination.

    Bind other entries live or recreate their links. A replacement or addition appears only in a new
    instance. A save in progress under an unrelated temporary name at start can still be visible under
    that name. A session's HOME is its sandbox home, bound live.

    Where this user cannot write the root or a system directory, an area there is left to a mount, and so
    are the system's areas and control paths in the root or in any directory outside the home that this
    user cannot replace. Where it can, those are hidden all the same, and the home's are a Fault, as for a
    directory that cannot be listed and for an exposed path in what is hidden."""
    home, system = Path(os.path.realpath(account)), system_directories()
    directories, covered, pinned = set(), [], {}
    files, patterns, empty, missing, kept = [], set(), set(), set(), set()
    # Each area, whether it is a file, and whose it is: the system's and Core's may lie in a system directory.
    areas = [*((account / item, item in HOME_FILES, "home") for item in HOME_DENIED),
             *((Path(item), item in SYSTEM_FILES, "system") for item in SYSTEM_DENIED),
             *((path, False, "control") for path in control)]
    for path, file, owner in areas:
        # Core reaches a control path through its own link, which stays as it leads.
        parts = (path, *path.parents) if owner == "control" else path.parents
        links = {Path(os.path.realpath(part.parent)) / part.name for part in parts
                 if part.is_relative_to(account) and part != account and os.path.islink(part)}
        for link in links:
            # A second link in a live directory can change after the snapshot.
            dest = os.path.realpath(link)
            pinned[str(link)] = dest if os.path.isabs(os.readlink(link)) else os.path.relpath(dest, link.parent)
        targets = [Path(os.path.realpath(path.parent)) / path.name, Path(os.path.realpath(path)), *sorted(links)]
        # Resolving a wildcard itself misses the physical destination of each linked host key.
        if owner == "system" and "*" in path.name:
            targets.extend(Path(os.path.realpath(item)) for item in glob.glob(str(path)) if os.path.islink(item))
        for target in dict.fromkeys(targets):
            if any(target.is_relative_to(own) for own in OWN):
                continue
            directory, name = target.parent, target.name
            while not os.path.lexists(directory):
                directory, name = directory.parent, directory.name
            if not stat.S_ISDIR(directory.lstat().st_mode):
                directory, name = directory.parent, directory.name  # The host can replace it with a directory.
            if owner != "home" and (directory == Path("/") or
                                    not directory.is_relative_to(home) and not _replaceable(directory)):
                continue  # Leave the root and non-replaceable directories to _masks.
            if owner == "home" and (directory == Path("/") or _system(directory, home, system)):
                if not os.access(directory, os.W_OK | os.X_OK, effective_ids=True):
                    continue
                raise Fault("scope_unsupported", f"A restricted session cannot hide {target} while {directory} is "
                            "a system directory. Move it, or remove the link that leads there.", effect="known_no_effect")
            directories.add(directory)  # A link's directory holds it as it is.
            if target not in links:
                covered.append(target)
                if not file:
                    empty.add(directory / name)
                    if owner == "control":
                        kept.add(directory / name)
                elif owner == "home":
                    files.append(str(target))
                    if directory != target.parent:
                        missing.add(directory / name)  # A missing parent hides only its exact name.
                elif directory != target.parent:
                    missing.add(directory / name)
                else:
                    # Only the configured name is a pattern. A link's destination is literal.
                    pattern = name if name == path.name else glob.escape(name)
                    patterns.add((directory, f"*{pattern}*"))
                    if "*" in pattern:
                        covered.extend(directory.glob(pattern))
    prefixes = tuple(files)
    omitted = empty | missing

    def matched(path: Path) -> bool:
        return any(path.parent == directory and fnmatch.fnmatchcase(path.name, pattern) for directory, pattern in patterns)

    def hidden(path: Path) -> bool:
        return (str(path).startswith(prefixes) or any(path.is_relative_to(item) for item in omitted)
                or any(matched(part) for part in (path, *path.parents)))

    for path in exposed:
        inside = path in binds and any(path.is_relative_to(item) and path != item for item in kept)
        if hidden(path) and not inside:
            raise Fault("scope_unsupported", f"A restricted session hides {path}. Move it.", effect="known_no_effect")
    for directory in list(directories):
        if directory.is_relative_to(home):
            directories.update(parent for parent in directory.parents if parent.is_relative_to(home) and parent != Path("/"))
        else:
            # A read-only parent can itself be replaced higher up.
            directories.update(parent for parent in directory.parents if parent != Path("/") and _replaceable(parent))
    # A link may lead into a hidden entry. Never mount a snapshot back inside it.
    directories = {path for path in directories if not hidden(path)}
    found = []
    for directory in sorted(directories, key=lambda path: path.parts):  # Parents first.
        found += ["--tmpfs", str(directory)]
        entries = []
        try:
            with os.scandir(directory) as listing:
                for entry in listing:
                    path = Path(entry.path)
                    if entry.path.startswith(prefixes) or path in omitted or path in directories or matched(path):
                        continue  # Hidden, or its own snapshot.
                    entries.append(entry)
                    _check_size(account, len(found) + 3 * len(entries))
        except OSError as error:
            raise Fault("scope_unsupported", f"{directory} cannot be listed, so a restricted session cannot hide "
                        "what it holds. Make it readable.", effect="known_no_effect") from error
        for entry in sorted(entries, key=lambda entry: entry.name):
            # An entry the host removes meanwhile is just not there.
            if entry.path in pinned or entry.is_symlink():
                found += ["--symlink", pinned.get(entry.path) or os.readlink(entry.path), entry.path]
            else:
                found += ["--ro-bind-try", entry.path, entry.path]
        for path in sorted(empty):
            if path.parent == directory and not str(path).startswith(prefixes):
                found += ["--dir", str(path)]
                if path in kept:
                    found += [item for inner in sorted(binds) if inner.is_relative_to(path) and inner != path
                              for item in (binds[inner], str(inner), str(inner))]
    # Read-only once every mount point in them is made.
    return found + [item for directory in sorted(directories) for item in ("--remount-ro", str(directory))], covered


def system_directories() -> list[Path]:
    """The system directories, as physical paths: /bin and /lib are often links into /usr."""
    return list(dict.fromkeys(Path(os.path.realpath(path)) for pattern in SYSTEM for path in glob.glob(pattern)))


def _base() -> list[str]:
    """What every instance and the probe share: new user (unless root), PID and IPC namespaces, a read-only root,
    a private /dev, /proc, /tmp, and /run that holds only the lifetime's own runtime directory."""
    root = os.getuid() == 0
    # The kernel's controls in /proc belong to root, whose ownership alone writes many of them, with no
    # capability: everything there but the processes is the machine's own, read-only.
    kernel = sorted(entry.path for entry in os.scandir("/proc")
                    if not entry.name.isdigit() and not entry.is_symlink()) if root else []
    return [*(["--cap-drop", "ALL"] if root else ["--unshare-user"]), "--unshare-pid", "--unshare-ipc", "--as-pid-1",
            "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
            *(item for path in kernel for item in ("--ro-bind", path, path)),
            "--tmpfs", "/tmp", "--tmpfs", "/run",
            "--perms", "0700", "--dir", f"/run/user/{os.getuid()}", "--chdir", "/"]


def _candidates() -> tuple[Path, Path]:
    return SYSTEM_BWRAP, Path(sys.base_prefix).parent / "bwrap"


@functools.cache
def bubblewrap() -> Path | None:
    """The first bubblewrap that builds the sandbox here: the system's, else the payload's static copy."""
    for candidate in _candidates():
        try:
            if subprocess.run([candidate, *_base(), "true"], stdin=subprocess.DEVNULL, capture_output=True,
                              timeout=PROBE_SECONDS).returncode == 0:
                return candidate
        except (OSError, subprocess.SubprocessError):
            continue
    return None


def unavailable() -> Fault:
    """Why no bubblewrap builds the sandbox, with the cause when it is known."""
    try:
        restricted = Path("/proc/sys/kernel/apparmor_restrict_unprivileged_userns").read_text().strip() == "1"
    except OSError:
        restricted = False
    cause = ("Ubuntu restricts user namespaces here. An administrator can run `apt install bubblewrap`, and on Ubuntu "
             "24.04 also `apt install apparmor-profiles`, copy /usr/share/apparmor/extra-profiles/bwrap-userns-restrict "
             "to /etc/apparmor.d and run `apparmor_parser -r` on the copy."
             if restricted and os.getuid() else
             "None is installed; an administrator can install the system's bubblewrap package."
             if not any(candidate.exists() for candidate in _candidates()) else
             "The one installed is older than 0.5, or this machine does not allow the namespaces the sandbox needs, "
             "as a container that forbids them does not.")
    return Fault("scope_unsupported", f"Read only and Workspace sessions need bubblewrap. {cause}", effect="known_no_effect")


def git_entries(root: Path) -> list[Path]:
    """What a search of root and of the directories up to four levels below it holds read-only: every .git
    entry, none of which is looked into, and every directory that cannot be read. Its owner can restore
    its mode, and so could restricted work that may write it."""
    found, pending, read = [], [(root, 0)], 0
    while pending:
        directory, depth = pending.pop()
        try:
            with os.scandir(directory) as entries:
                for entry in entries:
                    read += 1
                    if read > MAX_ENTRIES:
                        raise TooLarge(str(root))
                    if entry.name == ".git":
                        found.append(Path(entry.path))
                        if len(found) > MAX_REPOSITORIES:
                            raise TooLarge(str(root))
                    elif depth < DEPTH and entry.is_dir(follow_symlinks=False):
                        pending.append((Path(entry.path), depth + 1))
        except OSError:
            found.append(directory)
    return found


def _fixed(path: Path) -> bool:
    """Whether to mount a protected path. Refuse links even at names reserved at startup."""
    try:
        if not stat.S_ISLNK(path.lstat().st_mode):
            return True
    except FileNotFoundError:
        # Count the placeholder even during folder selection. If it disappears before the bind, fail closed.
        return path.name == MCP
    except OSError:
        pass  # Its directory cannot be searched now; its owner can restore that mode.
    # A mount lands on a link's target and leaves the name free to be replaced.
    raise Fault("scope_unsupported", f"{path} is a link or cannot be examined, so a Workspace session cannot "
                "protect it. Make it a real file or directory, or change the folder in the Console.",
                effect="known_no_effect")


def _masks(paths: list[Path], exposed: dict[Path, str]) -> list[str]:
    """Hide each path that exists behind an empty read-only directory or /dev/null, but for what is exposed
    inside it."""
    found, masked = [], []
    for path in sorted(set(paths)):
        cover = next((item for item in masked if path.is_relative_to(item)), None)
        if cover and not any(item.is_relative_to(cover) and path.is_relative_to(item) for item in exposed):
            continue  # Already hidden with its parent.
        try:
            directory = stat.S_ISDIR(path.stat().st_mode)
        except OSError:
            continue
        if not directory:
            found += ["--ro-bind", "/dev/null", str(path)]
            continue
        masked.append(path)
        found += ["--tmpfs", str(path)]
        for item in sorted(exposed):
            if item.is_relative_to(path):
                found += [exposed[item], str(item), str(item)]
        found += ["--remount-ro", str(path)]
    return found


def protection(roots: dict[Path, list[Path]]) -> list[str]:
    """Read-only mounts over what the owner's tools later run outside a sandbox: at the top of each root
    the protected names and .mcp.json, and each entry of git_entries. A link among them is a Fault; more
    mounts than one instance takes is TooLarge.

    A mount holds a path, not a name. So each .git, a repository's directory or a worktree's or submodule's
    file, is wholly read-only, and every directory between it and its root is bound onto itself: a directory
    above a mount can otherwise be renamed and replaced.
    """
    pinned, readonly = set(), []
    for root, entries in roots.items():
        readonly += [path for path in (*(root / name for name in (*PROTECTED, MCP)), *entries) if _fixed(path)]
        for entry in entries:
            pinned.update(parent for parent in entry.parents if parent != root and parent.is_relative_to(root))
    if 3 * (len(pinned) + len(readonly)) > MAX_PROTECTION:
        raise TooLarge
    return ([item for path in sorted(pinned) for item in ("--bind", str(path), str(path))]
            + [item for path in readonly for item in ("--ro-bind", str(path), str(path))])


def arguments(*, account: Path, home: Path, roots: dict[Path, list[Path]], hidden: list[Path], control: list[Path],
              private: Path, client: Path, routing: list[Path]) -> list[str]:
    """One instance's bubblewrap arguments: read the machine except what is hidden, the denied areas and
    the other sandbox homes, and control, Core's control paths, and write only the sandbox home, the
    Workspace roots, the lifetime's directory in the runtime tree and its own /tmp and /run. account is the
    account home, whose snapshots come before every other mount there; roots maps each writable folder and
    worktree to its .git entries; client is the directory of Core's copy of the om client; routing, the
    host's routing folders, are read only. More arguments than bubblewrap takes beside protection's are a
    Fault, and so is a folder or an exposed path that a snapshot hides."""
    found = _base()
    for path in (path for pattern in GPU for path in glob.glob(pattern)):
        found += ["--dev-bind", path, path]
    resolver = os.path.realpath("/etc/resolv.conf")
    if resolver.startswith("/run/") and os.path.exists(resolver):
        found += ["--ro-bind", resolver, resolver]
    # What stays inside what is hidden: of the runtime tree, the lifetime's directory and the client; a home
    # of a key, among the others; and Core's own Python and packages, wherever they live, so that the
    # spawner can run.
    python = [Path(os.path.realpath(item)) for item in (sys.prefix, sys.base_prefix, *sys.path) if os.path.isdir(item)]
    exposed = dict.fromkeys(python, "--ro-bind") | {client: "--ro-bind", private: "--bind", home: "--bind"}
    exposed |= dict.fromkeys(routing, "--ro-bind")
    required = [Path(os.path.realpath(path)) for path in (*exposed, *roots)]
    snapshot, covered = snapshots(account, required, control,
                                  {Path(os.path.realpath(path)): kind for path, kind in exposed.items()})
    found += snapshot
    # A later bind of an ancestor would replace the snapshot with the host's live directory.
    for path in required:
        if any(target.is_relative_to(path) for target in covered):
            raise Fault("scope_unsupported", f"A restricted session cannot mount {path} because it contains a hidden "
                        "path. Move it or remove the link to it.", effect="known_no_effect")
    for path in sorted(exposed):
        if path.is_relative_to("/tmp") or path.is_relative_to("/run"):
            found += [exposed[path], str(path), str(path)]
    control = [Path(os.path.realpath(path)) for path in control]
    found += _masks([*(path for path in (*hidden, *control) if path not in covered), private.parent], exposed)
    for path in (home, *roots):
        found += ["--bind", str(path), str(path)]
    _check_size(account, len(found))
    return found + protection(roots)


def mounts(pid: int | str = "self") -> list[tuple[str, str, str]]:
    """Each mount a process sees, in order: its mount point, its device and its root within that device."""
    def text(field: bytes) -> str:
        return os.fsdecode(re.sub(rb"\\([0-7]{3})", lambda escape: bytes([int(escape[1], 8)]), field))

    return [(text(fields[4]), text(fields[2]), text(fields[3]))
            for fields in (line.split(b" ") for line in Path(f"/proc/{pid}/mountinfo").read_bytes().split(b"\n") if line)]


def _held(path: str, machine: list[tuple[str, str, str]]) -> tuple[str, str]:
    """The device and the root within it of what the machine has at a path."""
    point, device, root = max((mount for mount in reversed(machine)
                               if path == mount[0] or path.startswith(mount[0].rstrip("/") + "/")),
                              key=lambda mount: len(mount[0]))
    return device, "/" + "/".join(part for part in f"{root}/{path[len(point):]}".split("/") if part)


def foreign(instance: list[tuple[str, str, str]], arguments: list[str], *machine: list[tuple[str, str, str]]) -> list[str]:
    """The mount points where an instance holds something else than its arguments ask for.

    bubblewrap follows links when it mounts, and another instance that writes the same folder can swap a
    directory for a link meanwhile: the mount then holds the link's target, at the folder's path or at the
    target's own, over what hides it. So the instance's mounts on the machine's devices are counted
    against the arguments. Each bind that cannot be missing is there, its source at its destination; and
    nothing is there more often than the binds, the machine's mounts below their sources and the devices
    bubblewrap puts in /dev account for. machine is the machine's mounts before and after the instance
    started, since they change. A filesystem the instance creates can reuse the device number of one
    unmounted in the meantime, but only at its own mount point and with its own root.
    """
    binds, tried = [], []
    private = {"/", "/dev/pts", "/dev/shm"}
    items = iter(arguments)
    for option in items:
        if option == "--symlink":
            next(items)  # Link text may itself be an option. All mount paths are absolute.
        elif option in ("--tmpfs", "--proc", "--dev"):
            private.add(next(items))
        elif option in ("--bind", "--ro-bind", "--dev-bind", "--ro-bind-try"):
            (tried if option == "--ro-bind-try" else binds).append((next(items), next(items)))
    nodes = [(f"/dev/{name}",) * 2 for name in ("null", "zero", "full", "random", "urandom", "tty")]
    asked, most = [], []
    for mounts in machine:
        asked.append(collections.Counter((point, *_held(source, mounts)) for source, point in binds))
        most.append(asked[-1] + collections.Counter((point, *_held(source, mounts))
                                                    for source, point in (*nodes, *tried)))
        for source, point in (*binds, *tried):
            below = source.rstrip("/") + "/"
            most[-1].update((point.rstrip("/") + "/" + inner[len(below):], device, root)
                            for inner, device, root in mounts if inner.startswith(below))
    devices = {mount[1] for mounts in machine for mount in mounts}
    removed = devices - {mount[1] for mount in machine[-1]}
    found = collections.Counter((point, device, root) for point, device, root in instance if device in devices
                                and not (device in removed and point in private and root == "/"))
    return sorted({mount[0] for mount, count in found.items() if count > max(expected[mount] for expected in most)}
                  | {mount[0] for expected in asked for mount in expected
                     if found[mount] < min(other[mount] for other in asked)})


def scope() -> None:
    """Where the kernel offers it (Landlock ABI 6), deny this process and its descendants signals and
    abstract-socket connections to processes outside it. Its absence leaves the instance as it is."""
    libc = ctypes.CDLL(None, use_errno=True)
    create, restrict = 444, 446  # landlock_create_ruleset, landlock_restrict_self
    if libc.syscall(ctypes.c_long(create), None, ctypes.c_size_t(0), ctypes.c_uint32(1)) < 6:
        return
    attributes = (ctypes.c_uint64 * 3)(0, 0, 3)  # handled_access_fs, handled_access_net, scoped: abstract sockets, signals
    ruleset = libc.syscall(ctypes.c_long(create), attributes, ctypes.c_size_t(ctypes.sizeof(attributes)), ctypes.c_uint32(0))
    if ruleset >= 0:
        libc.syscall(ctypes.c_long(restrict), ctypes.c_int(ruleset), ctypes.c_uint32(0))
        os.close(ruleset)


def start(pid: int) -> int | None:
    """The kernel start time of a live pid, or None once it is gone or a zombie. It is the same number in
    every PID namespace."""
    try:
        fields = Path(f"/proc/{pid}/stat").read_bytes().rsplit(b")", 1)[1].split()
        return None if fields[0] in (b"Z", b"X") else int(fields[19])
    except (OSError, IndexError, ValueError):
        return None


def namespace(pid: int) -> str:
    """The name of a process's PID namespace."""
    return os.readlink(f"/proc/{pid}/ns/pid")


def member(pid: int, marker: str) -> bool | None:
    """True for a process in the instance's PID namespace, which the marker names, False for any other, None
    when it vanished mid-check. A namespace's name is reused once it ends, so the caller also holds the
    instance's spawner to its birth."""
    try:
        return namespace(pid) == marker
    except FileNotFoundError:
        return None
    except OSError:
        return False  # Another user's process.


def peer(connection: socket.socket) -> int:
    """The PID, in this namespace, of the process that listens on a connected Unix socket."""
    return struct.unpack("3i", connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i")))[0]


def sender(ancillary: list) -> int | None:
    """The PID, in this namespace, of the process that sent a message, from the credentials the kernel
    attached to it; a process can send only its own."""
    for level, kind, data in ancillary:
        if level == socket.SOL_SOCKET and kind == socket.SCM_CREDENTIALS:
            return struct.unpack("3i", data[:struct.calcsize("3i")])[0] or None
    return None
