"""The bubblewrap sandbox as arguments: which bubblewrap, what is hidden, and what is protected in a folder."""

from contextlib import contextmanager
import os
from pathlib import Path
import shutil
import socket
import struct
import sys
import tempfile
import unittest
from unittest.mock import patch

from openmachine_access.linux import sandbox
from openmachine_access.foundation.sanitize import Fault


def pairs(arguments, flag):
    """The destination of each mount an argument list makes with flag, in order."""
    return [arguments[index + 2 if "bind" in flag else index + 1]
            for index, item in enumerate(arguments) if item == flag]


@unittest.skipIf(sys.platform == "win32", "Unix only")
class SandboxArgumentTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="om-sandbox-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()

    def test_the_first_bubblewrap_that_builds_the_sandbox_is_used(self):
        system, prefix = self.root / "system-bwrap", self.root / "payload/python"
        prefix.mkdir(parents=True)
        payload = prefix.parent / "bwrap"
        self.enterContext(patch.object(sandbox, "SYSTEM_BWRAP", system))
        self.enterContext(patch.object(sys, "base_prefix", str(prefix)))
        self.addCleanup(sandbox.bubblewrap.cache_clear)

        def probe(**programs):
            for path, text in ((system, programs.get("system")), (payload, programs.get("payload"))):
                path.unlink(missing_ok=True)
                if text:
                    path.write_text(f"#!/bin/sh\n{text}\n")
                    path.chmod(0o755)
            sandbox.bubblewrap.cache_clear()
            return sandbox.bubblewrap()

        self.assertIsNone(probe())
        self.assertIsNone(probe(system="exit 1", payload="echo 'setting up uid map: Permission denied' >&2; exit 1"))
        self.assertEqual(probe(system="exit 0", payload="exit 0"), system)
        self.assertEqual(probe(system="exit 1", payload="exit 0"), payload)
        self.assertEqual(probe(payload="exit 0"), payload)
        # The probe builds what an instance is built on: namespaces, a read-only root and the private mounts.
        arguments = self.root / "arguments"
        self.assertEqual(probe(system=f'echo "$@" > {arguments}'), system)
        probed = arguments.read_text().split()
        self.assertEqual(probed[-1], "true")
        for expected in (["--unshare-pid"], ["--ro-bind", "/", "/"], ["--proc", "/proc"], ["--dev", "/dev"], ["--tmpfs", "/tmp"],
                         ["--tmpfs", "/run"], ["--cap-drop", "ALL"] if os.getuid() == 0 else ["--unshare-user"]):
            self.assertIn(" ".join(expected), " ".join(probed))
        # Root keeps its user and gets no capability; what /proc holds beside the processes is read-only.
        proc = self.root / "proc"
        for name in ("sys", "42", "acpi"):
            (proc / name).mkdir(parents=True)
        (proc / "sysrq-trigger").write_text("")
        (proc / "self").symlink_to("42")
        scandir = os.scandir
        with patch.object(sandbox.os, "getuid", return_value=0), patch.object(sandbox.os, "scandir", lambda path: scandir(proc)):
            base = sandbox._base()
        self.assertEqual(base[:2], ["--cap-drop", "ALL"])
        self.assertNotIn("--unshare-user", base)
        self.assertEqual(pairs(base, "--ro-bind"), ["/", *(str(proc / name) for name in ("acpi", "sys", "sysrq-trigger"))])
        self.assertLess(base.index("/proc"), base.index(str(proc / "acpi")))

    def test_read_denials_are_physical_paths(self):
        home, elsewhere = self.root / "home", self.root / "elsewhere"
        for path in (home, elsewhere):
            path.mkdir()
        (home / ".aws").symlink_to(elsewhere)
        denied = sandbox.read_denials(home)
        self.assertIn(elsewhere, denied)
        self.assertNotIn(home / ".aws", denied)
        for name in (".ssh", ".gnupg", ".config/gh", ".netrc", ".bash_history", ".local/share/fish/fish_history",
                     ".local/share/keyrings"):
            self.assertIn(home / name, denied)

    @contextmanager
    def fixture(self, **patches):
        """A fixture that may lie in /tmp, which an instance otherwise has as its own and is a system directory,
        above which this user can rename nothing, and with no system areas but those patched in."""
        access = os.access
        # Model directories this user can write but does not own, including when running as root.
        with patch.object(sandbox.os, "getuid", return_value=-1), patch.multiple(
                sandbox, **{"OWN": ("/dev",), "SYSTEM": (), "SYSTEM_DENIED": (), **patches}), patch.object(
                sandbox.os, "access", lambda path, mode, **kwargs: Path(path).is_relative_to(self.root) and access(path, mode, **kwargs)):
            yield

    def snapshots(self, home, exposed=(), control=(), **patches):
        """sandbox.snapshots of the fixture; exposed maps a path to its bind, or lists read-only ones."""
        exposed = exposed if isinstance(exposed, dict) else dict.fromkeys(exposed, "--ro-bind")
        with self.fixture(**patches):
            return sandbox.snapshots(home, list(exposed), list(control), exposed)

    def test_a_snapshot_hides_each_denied_file_by_name_down_from_the_home(self):
        home = self.root / "home"
        share = home / ".local/share"
        for path in (home / ".config", share / "app", share / "fish"):
            path.mkdir(parents=True)
        for name in (".bashrc", ".netrc", ".netrc.swp", ".netrc~", ".git-credentials.lock", ".bash_history-12.tmp",
                     ".local/share/fish/fish_history", ".local/share/fish/fish_history.tmp", ".local/share/fish/fish_variables"):
            (home / name).write_text("x\n")
        (home / "link").symlink_to(".bashrc")
        os.mkfifo(home / "fifo")
        found, covered = self.snapshots(home)
        # Each directory from the home down to one that holds a denied file, parents first: a tmpfs made
        # inside its parent's, where no host rename reaches it.
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in (
            "", ".config", ".local", ".local/share", ".local/share/fish")])
        # Every other entry as it is, bound onto itself so that the instance's mounts verify, or the same link.
        # An entry the host removes meanwhile is just not there.
        self.assertNotIn("--ro-bind", found)
        self.assertEqual(pairs(found, "--ro-bind-try"), [str(home / name) for name in (
            ".bashrc", "fifo", ".local/share/app", ".local/share/fish/fish_variables")])
        binds = [found[index + 1:index + 3] for index, item in enumerate(found) if item == "--ro-bind-try"]
        self.assertTrue(all(source == destination for source, destination in binds))
        self.assertEqual(found[found.index("--symlink"):][:3], ["--symlink", ".bashrc", str(home / "link")])
        # Read-only once every mount point in them is made.
        last = found[-10:]
        self.assertEqual((set(last[::2]), sorted(last[1::2])), ({"--remount-ro"}, sorted(pairs(found, "--tmpfs"))))
        self.assertEqual(sorted(covered), sorted(home / item for item in sandbox.HOME_DENIED))
        # A missing directory is hidden by its name in the nearest that exists: one made later never shows.
        shutil.rmtree(share / "fish")
        found, covered = self.snapshots(home)
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in ("", ".config", ".local", ".local/share")])
        self.assertEqual(pairs(found, "--ro-bind-try")[-1], str(share / "app"))
        self.assertIn(share / "fish/fish_history", covered)
        # So is one that is something else, which the host can replace with a directory.
        (share / "fish").write_text("x\n")
        self.assertEqual(self.snapshots(home)[0], found)
        # A missing parent hides only its own name, not unrelated applications beside it.
        (share / "fisher").mkdir()
        self.assertIn(str(share / "fisher"), pairs(self.snapshots(home)[0], "--ro-bind-try"))
        # A link on the way is held as it is, and where it leads is hidden too.
        (share / "fish").unlink()
        (home / "dotfiles/fish").mkdir(parents=True)
        (home / "dotfiles/fish/fish_history").write_text("x\n")
        (share / "fish").symlink_to("../../dotfiles/fish")
        found, covered = self.snapshots(home)
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in (
            "", ".config", ".local", ".local/share", "dotfiles", "dotfiles/fish")])
        self.assertIn(["--symlink", "../../dotfiles/fish", str(share / "fish")], [found[index:index + 3] for index in range(len(found))])
        self.assertIn(home / "dotfiles/fish/fish_history", covered)
        shutil.rmtree(home / "dotfiles")
        (share / "fish").unlink()
        # A directory that cannot be listed cannot be shown without them.
        with patch.object(sandbox.os, "scandir", side_effect=PermissionError), self.assertRaises(Fault) as refused:
            self.snapshots(home)
        self.assertEqual((refused.exception.code, refused.exception.effect), ("scope_unsupported", "known_no_effect"))
        self.assertIn(str(home), str(refused.exception))

    def test_a_snapshot_shows_each_denied_directory_as_an_empty_one_by_its_exact_name(self):
        home = self.root / "home"
        directories = [item for item in sandbox.HOME_DENIED if item not in sandbox.HOME_FILES]
        for item in [*directories, ".docker-compose", ".config/app", ".config/ghost", ".local/share/app"]:
            (home / item).mkdir(parents=True)
            (home / item / "file").write_text("x\n")
        (home / ".sshrc").write_text("x\n")
        found, covered = self.snapshots(home)
        # The home and each directory down to one that holds a denied directory, parents first.
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in ("", ".config", ".local", ".local/share")])
        # At each name an empty directory made in the snapshot, whatever the host has there, and nothing of
        # it; no name that only begins with one is hidden.
        self.assertEqual(sorted(pairs(found, "--dir")), sorted(str(home / item) for item in directories))
        self.assertEqual(pairs(found, "--ro-bind-try"), [str(home / name) for name in (
            ".docker-compose", ".sshrc", ".config/app", ".config/ghost", ".local/share/app")])
        self.assertLess(max(index for index, item in enumerate(found) if item == "--dir"), found.index("--remount-ro"))
        self.assertEqual(sorted(covered), sorted(home / item for item in sandbox.HOME_DENIED))
        # A missing one, or a missing directory that would hold one, is made empty all the same.
        for item in directories:
            shutil.rmtree(home / item)
        shutil.rmtree(home / ".config")
        found, _ = self.snapshots(home)
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in ("", ".local", ".local/share")])
        self.assertEqual(sorted(pairs(found, "--dir")), sorted([*(str(home / item) for item in directories if "/" not in item),
                                                                str(home / ".config"), str(home / ".local/share/keyrings")]))
        # A denied directory that is a link: its name, and where it leads, are empty; links on the way stay links.
        (home / "dotfiles/kube").mkdir(parents=True)
        (home / "dotfiles/vimrc").write_text("x\n")
        (home / "dotfiles/config/gh").mkdir(parents=True)
        (home / ".kube").symlink_to("dotfiles/kube")
        (home / ".config").symlink_to("dotfiles/config")
        found, covered = self.snapshots(home)
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in (
            "", ".local", ".local/share", "dotfiles", "dotfiles/config")])
        self.assertTrue({str(home / path) for path in (".kube", "dotfiles/kube", "dotfiles/config/gh")} <= set(pairs(found, "--dir")))
        self.assertIn(["--symlink", "dotfiles/config", str(home / ".config")], [found[index:index + 3] for index in range(len(found))])
        self.assertIn(str(home / "dotfiles/vimrc"), pairs(found, "--ro-bind-try"))
        self.assertTrue({home / "dotfiles/kube", home / "dotfiles/config/gh"} <= set(covered))
        # Nothing in an empty one is shown, though a denied file's link leads there.
        (home / ".ssh").mkdir()
        (home / ".ssh/netrc").write_text("x\n")
        (home / ".ssh/id").write_text("x\n")
        (home / ".netrc").symlink_to(".ssh/netrc")
        found, _ = self.snapshots(home)
        self.assertNotIn(str(home / ".ssh"), pairs(found, "--tmpfs"))
        self.assertFalse(any(item.startswith(f"{home}/.ssh/") for item in found))
        # What an instance needs cannot be in what is hidden.
        self.snapshots(home, [home / ".sshrc", home / "dotfiles"])
        with self.assertRaises(Fault) as refused:
            self.snapshots(home, [home / ".ssh/python"])
        self.assertEqual((refused.exception.code, refused.exception.effect), ("scope_unsupported", "known_no_effect"))
        self.assertIn(str(home / ".ssh/python"), str(refused.exception))
        with self.assertRaises(Fault) as refused:
            self.snapshots(home, [home / ".ssh"])
        self.assertEqual(str(refused.exception), f"A restricted session hides {home / '.ssh'}. Move it.")
        # Even with a bind of its own: only what lies in a control path is bound there.
        with self.assertRaises(Fault):
            self.snapshots(home, {home / ".ssh/python": "--ro-bind"})
        # Where one leads into a system directory this user can write, a restricted session cannot hide it;
        # one it cannot write is left to a mount over what is there.
        system = self.root / "system"
        system.mkdir()
        (home / ".aws").symlink_to(system / "aws")
        with self.assertRaises(Fault) as refused:
            self.snapshots(home, SYSTEM=(str(system),))
        self.assertIn(str(system / "aws"), str(refused.exception))
        with patch.object(sandbox.os, "access", return_value=False):
            found, covered = self.snapshots(home, SYSTEM=(str(system),))
        self.assertNotIn(str(system / "aws"), found)
        self.assertNotIn(system / "aws", covered)
        self.assertIn(home / ".aws", covered)

    def test_a_denied_file_that_is_a_link_is_hidden_by_its_name_and_where_it_leads(self):
        home, dotfiles, outside = self.root / "home", self.root / "home/dotfiles/git", self.root / "outside"
        for path in (dotfiles, outside / "keep"):
            path.mkdir(parents=True)
        for path in (dotfiles / "netrc", dotfiles / "vimrc", outside / "npmrc"):
            path.write_text("x\n")
        (home / ".netrc").symlink_to("dotfiles/git/netrc")
        (home / ".npmrc").symlink_to(outside / "npmrc")
        (home / ".pypirc").symlink_to(outside / "missing/pypirc")  # Dangling: hidden where it would be made.
        (home / ".bash_history").symlink_to("/dev/null")  # The instance's own /dev: nothing to hide there.
        found, covered = self.snapshots(home)
        # Inside the home, the chain down to the target's directory; outside it, each above that directory up
        # to the first that this user cannot rename, which the host could otherwise replace with what it holds.
        self.assertEqual(pairs(found, "--tmpfs"), [str(path) for path in (self.root, home, home / "dotfiles", dotfiles, outside)])
        self.assertEqual(pairs(found, "--ro-bind-try"), [str(dotfiles / "vimrc"), str(outside / "keep")])
        self.assertNotIn("--symlink", found)
        self.assertTrue({dotfiles / "netrc", outside / "npmrc", outside / "missing/pypirc", home / ".netrc"} <= set(covered))
        self.assertNotIn(Path("/dev/null"), covered)
        with patch.object(sandbox.os, "access", lambda path, mode, **kwargs: Path(path) != self.root):
            found, _ = self.snapshots(home)
        self.assertEqual(pairs(found, "--tmpfs"), [str(path) for path in (home, home / "dotfiles", dotfiles, outside)])
        # Where it leads into a system directory this user can write, a restricted session cannot hide it.
        system = self.root / "system"
        system.mkdir()
        (home / ".npmrc").unlink()
        (home / ".npmrc").symlink_to(system / "npmrc")
        with self.assertRaises(Fault) as refused:
            self.snapshots(home, SYSTEM=(str(system),))
        self.assertEqual((refused.exception.code, refused.exception.effect), ("scope_unsupported", "known_no_effect"))
        self.assertIn(str(system), str(refused.exception))
        # One it cannot write is left to a mount over what is there.
        with patch.object(sandbox.os, "access", return_value=False):
            found, covered = self.snapshots(home, SYSTEM=(str(system),))
        self.assertNotIn(str(system), found)
        self.assertNotIn(system / "npmrc", covered)

    def test_another_snapshot_cannot_restore_a_hidden_name_or_its_backups(self):
        home = self.root / "home"
        backup = home / ".netrc.backup"
        backup.mkdir(parents=True)
        (backup / "other").touch()
        (home / ".npmrc").symlink_to(".netrc.backup/config")
        found, _ = self.snapshots(home)
        self.assertFalse(any(item.startswith(str(backup)) for item in found))

    def test_a_snapshot_shows_each_control_path_as_an_empty_one_whether_or_not_it_exists(self):
        home = self.root / "home"
        state, config = home / ".local/state", home / ".config/openmachine"
        python = state / "openmachine/service/payloads/x/python"
        for path in (python / "lib", state / "openmachine-sandbox/lifetime", state / "app", config):
            path.mkdir(parents=True)
        (config / "config.toml").write_text("x\n")
        control = [state / "openmachine", config, state / "openmachine-om", state / "openmachine-connector"]
        exposed = {python: "--ro-bind", python / "lib": "--ro-bind", state / "openmachine-sandbox/lifetime": "--bind"}
        found, covered = self.snapshots(home, exposed, control)
        self.assertEqual(pairs(found, "--tmpfs"), [str(home / path) for path in ("", ".config", ".local", ".local/state")])
        # Each by its exact name, existing or not, with what the instance needs inside it, as a mask binds it.
        self.assertTrue(set(map(str, control)) <= set(pairs(found, "--dir")))
        empty = found.index(str(state / "openmachine"))
        self.assertEqual(found[empty - 1:empty + 7], ["--dir", str(state / "openmachine"), "--ro-bind", str(python), str(python),
                                                      "--ro-bind", str(python / "lib"), str(python / "lib")])
        self.assertLess(empty, found.index("--remount-ro"))
        self.assertTrue(set(control) <= set(covered))
        # The runtime tree's name only begins with one: it stays, bound live for its own mask.
        self.assertEqual(pairs(found, "--ro-bind-try")[-2:], [str(state / "app"), str(state / "openmachine-sandbox")])
        self.assertNotIn(str(state / "openmachine-sandbox/lifetime"), found)
        self.assertNotIn(str(config / "config.toml"), found)
        # Nothing the instance needs is at a control path's own name, and no folder lies in one.
        for exposed in ([state / "openmachine"], {state / "openmachine": "--ro-bind"}):
            with self.subTest(exposed=exposed), self.assertRaises(Fault) as refused:
                self.snapshots(home, exposed, control)
            self.assertEqual(str(refused.exception), f"A restricted session hides {state / 'openmachine'}. Move it.")
        with self.fixture(), self.assertRaises(Fault):
            sandbox.snapshots(home, [python], control, {})  # A folder there, which nothing binds.
        # Outside the account home, the directory that holds one is a snapshot up to the first this user cannot
        # rename; in a system directory it can write too, while one it cannot write is left to a mask.
        custom = self.root / "custom/state"
        custom.parent.mkdir()
        found, _ = self.snapshots(home, {}, [custom], SYSTEM=(str(self.root / "custom"),))
        self.assertTrue({str(self.root), str(self.root / "custom")} <= set(pairs(found, "--tmpfs")))
        self.assertIn(str(custom), pairs(found, "--dir"))
        with patch.object(sandbox.os, "access", lambda path, mode, **kwargs: Path(path).is_relative_to(home)):
            found, covered = self.snapshots(home, {}, [custom], SYSTEM=(str(self.root / "custom"),))
        self.assertNotIn(str(custom), found)
        self.assertNotIn(custom, covered)
        # One in the root is left to a mask: the root is never a snapshot.
        with patch.object(sandbox.os, "access", return_value=True), patch.object(sandbox, "SYSTEM_DENIED", ()):
            found, covered = sandbox.snapshots(home, [], [Path("/openmachine-state")], {})
        self.assertNotIn("/", pairs(found, "--tmpfs"))
        self.assertNotIn(Path("/openmachine-state"), covered)

    def test_links_on_the_way_to_a_control_path_and_one_that_is_one_keep_their_initial_destination(self):
        """Core resolves its paths afresh: a link the host retargets later must not lead an instance elsewhere."""
        home, first = self.root / "home", self.root / "v1"
        for path in (home / "a", first / "state/openmachine", first / "om"):
            path.mkdir(parents=True)
        (home / "a/b").symlink_to(first)
        (home / ".local").mkdir()
        (home / ".local/state").symlink_to("../a/b/state")  # Through a second link, in a directory bound live.
        (first / "state/openmachine-om").symlink_to(first / "om")  # A control path that is itself a link.
        found, covered = self.snapshots(home, {}, [home / ".local/state/openmachine", home / ".local/state/openmachine-om"])
        links = {found[index + 2]: found[index + 1] for index in range(len(found)) if found[index] == "--symlink"}
        self.assertEqual(links[str(home / ".local/state")], "../../v1/state")
        self.assertEqual(links[str(first / "state/openmachine-om")], str(first / "om"))
        self.assertTrue({str(first / "state/openmachine"), str(first / "om")} <= set(pairs(found, "--dir")))
        self.assertTrue({first / "state/openmachine", first / "om"} <= set(covered))

    def test_a_linked_secret_or_control_path_where_this_user_cannot_replace_it_is_left_to_a_mask(self):
        etc, patches = self.system()
        store, home = self.root / "store", self.root / "home"
        for path in (etc, store / "state", home / ".local/state"):
            path.mkdir(parents=True)
        for name in range(3):
            (store / f"entry-{name}").write_text("x\n")
        (store / "sudoers").write_text("x\n")
        (etc / "sudoers").symlink_to(store / "sudoers")
        (home / ".local/state/openmachine").symlink_to(store / "state")
        with patch.object(sandbox.os, "access", lambda path, mode, **kwargs: Path(path).is_relative_to(home)):
            found, covered = self.snapshots(home, {}, [home / ".local/state/openmachine"], **patches)
        self.assertFalse([path for path in pairs(found, "--tmpfs") if not Path(path).is_relative_to(home)])
        self.assertFalse([path for path in covered if not path.is_relative_to(home)])
        self.assertNotIn(str(store / "entry-0"), found)

    def system(self):
        """The system's denied areas, in a fixture's etc that is a system directory."""
        etc = self.root / "etc"
        files = tuple(str(etc / item) for item in ("shadow", "gshadow", ".pwd", "sudoers", "ssh/ssh_host_*_key", "security/opasswd"))
        return etc, {"SYSTEM": (str(etc),), "SYSTEM_FILES": files, "SYSTEM_DENIED": (*files, str(etc / "sudoers.d"))}

    def test_where_this_user_can_replace_them_the_systems_secrets_are_hidden_by_name(self):
        etc, patches = self.system()
        for path in (etc / "ssh", etc / "sudoers.d", etc / "security", self.root / "home"):
            path.mkdir(parents=True)
        (etc / "sudoers.d/admins").write_text("x\n")
        keys = self.root / "keys"
        keys.mkdir()
        (keys / "host[1]").write_text("secret")
        (keys / "host1").write_text("ordinary")
        (etc / "ssh/ssh_host_link_key").symlink_to(keys / "host[1]")
        for name in ("shadow", "shadow-", "shadow+", "shadow.lock", "gshadow", "gshadow-", "nshadow", ".#shadowAb12Cd", ".pwd.lock",
                     ".pwdA1b2C3", "sudoers", "sudoers.tmp", "sudoers.dpkg-old", ".sudoers.tmp.swp", ".ansible_tmpAb12sudoers",
                     "passwd", "hosts", "ssh/ssh_host_ed25519_key", "ssh/ssh_host_ed25519_key.pub",
                     "ssh/ssh_host_rsa_key.Ab12Cd34Ef", "ssh/sshd_config", "ssh/moduli", "security/opasswd",
                     "security/nopasswd", "security/limits.conf"):
            (etc / name).write_text("x\n")
        (etc / "resolv.conf").symlink_to("../run/systemd/resolve/stub-resolv.conf")
        found, covered = self.snapshots(self.root / "home", **patches)
        # Each directory that holds one, up to the first this user cannot rename, and every other entry as it is.
        self.assertTrue({str(etc), str(etc / "security"), str(etc / "ssh")} <= set(pairs(found, "--tmpfs")))
        self.assertEqual([path for path in pairs(found, "--ro-bind-try") if path.startswith(f"{etc}/")],
                         [str(etc / name) for name in ("hosts", "passwd", "security/limits.conf", "ssh/moduli", "ssh/sshd_config")])
        self.assertIn(["--symlink", "../run/systemd/resolve/stub-resolv.conf", str(etc / "resolv.conf")],
                      [found[index:index + 3] for index in range(len(found))])
        # sudoers.d an empty directory; no name that holds a file's, as a save, a backup or a swap file has.
        self.assertIn(str(etc / "sudoers.d"), pairs(found, "--dir"))
        self.assertFalse([item for item in found if item.startswith(f"{etc}/") and ("shadow" in item or ".pwd" in item
                          or "sudoers" in item and item != str(etc / "sudoers.d") or "ssh_host" in item or "passwd" in item
                          and item != str(etc / "passwd"))])
        self.assertIn(keys / "host[1]", covered)
        self.assertNotIn(str(keys / "host[1]"), found)
        self.assertIn(str(keys / "host1"), pairs(found, "--ro-bind-try"))
        # No mask over what the snapshot hides, which bubblewrap could not make in it.
        self.assertTrue({etc / "shadow", etc / "ssh/ssh_host_ed25519_key", etc / "security/opasswd"} <= set(covered))
        # Where there is none yet, as before openssh-server is installed, the name of what would hold them.
        shutil.rmtree(etc / "ssh")
        found, _ = self.snapshots(self.root / "home", **patches)
        self.assertNotIn(str(etc / "ssh"), found)
        # Where this user cannot replace them, as when it is not root, they are left to masks.
        with patch.object(sandbox.os, "access", lambda path, mode, **kwargs: not Path(path).is_relative_to(etc)):
            found, covered = self.snapshots(self.root / "home", **patches)
        self.assertNotIn(str(etc), found)
        self.assertFalse([path for path in covered if path.is_relative_to(etc)])

    def test_masks_hide_the_systems_secrets_that_no_snapshot_hides(self):
        etc, patches = self.system()
        (etc / "ssh").mkdir(parents=True)
        for name in ("shadow", "ssh/ssh_host_rsa_key"):
            (etc / name).write_text("x\n")
        home, private = self.root / "sandbox-home", self.root / "runtime/lifetime"
        for path in (home, private, private.parent / "client", self.root / "account"):
            path.mkdir(parents=True, exist_ok=True)

        def instance():
            with self.fixture(**patches):
                return sandbox.arguments(account=self.root / "account", home=home, roots={},
                                         hidden=sandbox.read_denials(self.root / "account"), control=[], private=private,
                                         client=private.parent / "client", routing=[])

        self.assertFalse([path for path in pairs(instance(), "--ro-bind") if path.startswith(f"{etc}/")])
        with patch.object(sandbox.os, "access", lambda path, mode, **kwargs: not Path(path).is_relative_to(etc)):
            masked = instance()
        self.assertEqual([path for path in pairs(masked, "--ro-bind") if path.startswith(f"{etc}/")],
                         [str(etc / "shadow"), str(etc / "ssh/ssh_host_rsa_key")])
        self.assertNotIn(str(etc), pairs(masked, "--tmpfs"))

    def test_a_home_at_the_root_is_never_a_snapshot(self):
        # It would bring back the machine's /dev, /proc, /tmp and /run over the instance's own.
        with patch.object(sandbox.os, "access", return_value=True), self.assertRaises(Fault) as refused:
            sandbox.snapshots(Path("/"), [], [], {})
        self.assertEqual((refused.exception.code, refused.exception.effect), ("scope_unsupported", "known_no_effect"))
        with patch.object(sandbox.os, "access", return_value=False):
            self.assertNotIn("/", pairs(sandbox.snapshots(Path("/"), [], [], {})[0], "--tmpfs"))

    def test_what_is_hidden_is_an_empty_read_only_directory_or_an_empty_file(self):
        state, secret, missing = self.root / "state", self.root / "secret", self.root / "missing"
        runtime = state / "service/python"
        nested = state / "code"
        for path in (runtime, nested):
            path.mkdir(parents=True)
        secret.write_text("x\n")
        found = sandbox._masks([nested, state, secret, missing, state], {runtime: "--ro-bind"})
        # A path that does not exist is not mounted over; one inside a hidden directory is hidden with it.
        self.assertEqual(found, ["--ro-bind", "/dev/null", str(secret), "--tmpfs", str(state),
                                 "--ro-bind", str(runtime), str(runtime), "--remount-ro", str(state)])
        # A path inside what stays exposed in a hidden directory is hidden again.
        inner = runtime / "private"
        inner.mkdir()
        found = sandbox._masks([state, inner], {runtime: "--ro-bind"})
        self.assertEqual(found[-4:], ["--tmpfs", str(inner), "--remount-ro", str(inner)])

    def test_the_search_for_repositories_is_bounded_and_enters_no_git_directory(self):
        folder = self.root / "folder"
        expected = []
        for path in ("", "a", "a/b/c/d"):
            (folder / path / ".git/modules/sub/.git").mkdir(parents=True)
            expected.append(folder / path / ".git")
        (folder / "worktree").mkdir()
        (folder / "worktree/.git").write_text("gitdir: /elsewhere\n")
        expected.append(folder / "worktree/.git")
        (folder / "a/b/c/d/e/.git").mkdir(parents=True)  # Five levels below the folder.
        outside = self.root / "outside"
        (outside / ".git").mkdir(parents=True)
        (folder / "link").symlink_to(outside, target_is_directory=True)
        self.assertEqual(sorted(sandbox.git_entries(folder)), sorted(expected))
        for limit in ("MAX_ENTRIES", "MAX_REPOSITORIES"):
            with self.subTest(limit=limit), patch.object(sandbox, limit, 3), self.assertRaises(sandbox.TooLarge):
                sandbox.git_entries(folder)

    def instance(self, roots):
        home, private = self.root / "sandbox-home", self.root / "runtime/lifetime"
        for path in (home, private, private.parent / "client", self.root / "account"):
            path.mkdir(parents=True, exist_ok=True)
        with self.fixture():
            return sandbox.arguments(account=self.root / "account", home=home, roots=roots, hidden=[],
                                     control=[self.root / "state"], private=private, client=private.parent / "client",
                                     routing=[])

    def test_an_instance_writes_only_its_home_its_folders_and_its_lifetime_directory(self):
        folder, state = self.root / "folder", self.root / "state"
        for path in (folder / "vendor/lib/.git", folder / ".git", folder / ".claude", state):
            path.mkdir(parents=True)
        (folder / ".mcp.json").write_text("{}\n")
        arguments = self.instance({folder: sandbox.git_entries(folder)})
        runtime = self.root / "runtime"
        with self.fixture():
            base = sandbox._base()
        self.assertEqual(arguments[:len(base)], base)
        # The control path is an empty directory in a snapshot of what holds it; the runtime tree, a tmpfs.
        self.assertEqual(pairs(arguments[len(base):], "--tmpfs"), [str(self.root), str(self.root / "account"), str(runtime)])
        self.assertIn(str(state), pairs(arguments, "--dir"))
        writable = list(dict.fromkeys(pairs(arguments, "--bind")))  # Bound again where the fixture is in /tmp.
        # The lifetime's directory inside the hidden runtime tree, then the home and the folder, then
        # every directory between a .git and its folder, parents first.
        self.assertEqual(writable, [str(runtime / "lifetime"), str(self.root / "sandbox-home"), str(folder),
                                    str(folder / "vendor"), str(folder / "vendor/lib")])
        readonly = pairs(arguments, "--ro-bind")
        self.assertIn(str(runtime / "client"), readonly)
        # Read-only last, over what exists: the protected names, .mcp.json and each .git.
        self.assertEqual(sorted(readonly[-4:]), sorted(str(folder / name) for name in (".claude", ".mcp.json", ".git", "vendor/lib/.git")))
        bind = next(index for index in range(len(arguments)) if arguments[index:index + 3] == ["--bind", str(folder), str(folder)])
        self.assertGreater(bind, max(index for index, item in enumerate(arguments) if item == "--remount-ro"))
        # More mounts than one bubblewrap takes are refused, not passed on for it to fail.
        with patch.object(sandbox, "MAX_PROTECTION", 3 * 6 - 1), self.assertRaises(sandbox.TooLarge):
            self.instance({folder: sandbox.git_entries(folder)})
        # Those beside protection's, mostly the snapshots, have the rest.
        rest = len(arguments) - len(sandbox.protection({folder: sandbox.git_entries(folder)}))
        with patch.object(sandbox, "MAX_ARGUMENTS", sandbox.MAX_PROTECTION + rest - 1), self.assertRaises(Fault) as refused:
            self.instance({folder: sandbox.git_entries(folder)})
        self.assertEqual((refused.exception.code, refused.exception.effect), ("scope_unsupported", "known_no_effect"))
        self.assertIn(str(self.root / "account"), str(refused.exception))

    def test_the_account_homes_snapshots_come_before_every_other_mount_there(self):
        account = self.root / "account"
        folder, home, runtime = account / "code", account / ".local/share/sandbox", sandbox.runtime(account)
        state = account / ".local/state/openmachine"  # Missing, as before Core's first install.
        for path in (account / ".ssh", folder, home, runtime / "lifetime", runtime / "client"):
            path.mkdir(parents=True)
        (account / ".netrc").write_text("x\n")
        with self.fixture():
            arguments = sandbox.arguments(account=account, home=home, roots={folder: []}, private=runtime / "lifetime",
                                          hidden=sandbox.read_denials(account), control=[state], client=runtime / "client",
                                          routing=[])
        snapshot = arguments.index(str(account))
        self.assertEqual(arguments[snapshot - 1], "--tmpfs")
        readonly = arguments.index("--remount-ro")
        self.assertEqual(arguments[readonly + 1:readonly + 8:2], [str(account / path) for path in (
            "", ".local", ".local/share", ".local/state")])
        # Every other mount there lands inside an entry bound live, once the snapshot is read-only: the runtime
        # tree too, though its name begins with the control path's.
        self.assertIn(str(runtime), pairs(arguments, "--ro-bind-try"))
        for path in (runtime, home, folder):
            self.assertLess(snapshot, arguments.index(str(path)))
            self.assertIn(str(path), arguments[readonly + 8:])
        # Not there to mount over: an empty directory in the snapshot, whether or not it exists, and no name at all.
        for path in (account / ".ssh", state):
            self.assertEqual(arguments[arguments.index(str(path)) - 1], "--dir")
            self.assertNotIn(str(path), arguments[readonly:])
        self.assertNotIn(str(account / ".netrc"), arguments)

    def test_a_protected_name_that_is_a_link_cannot_be_held_in_place(self):
        folder, target = self.root / "folder", self.root / "target"
        for path in (folder, target):
            path.mkdir()
        # Even before the placeholder exists the mount must be counted and required.
        self.assertIn(str(folder / ".mcp.json"), pairs(self.instance({folder: []}), "--ro-bind"))
        for name in (".vscode", ".mcp.json", ".git"):
            with self.subTest(name=name):
                (folder / name).symlink_to(target)
                with self.assertRaises(Fault) as caught:
                    self.instance({folder: sandbox.git_entries(folder)})
                self.assertEqual((caught.exception.code, caught.exception.effect), ("scope_unsupported", "known_no_effect"))
                self.assertIn(str(folder / name), str(caught.exception))
                (folder / name).unlink()

    @unittest.skipUnless(sys.platform == "linux", "credentials are a Linux socket message")
    def test_a_message_names_its_sender_by_the_kernels_credentials(self):
        credentials = struct.pack("3i", 4242, 1000, 1000)
        self.assertEqual(sandbox.sender([(socket.SOL_SOCKET, socket.SCM_CREDENTIALS, credentials)]), 4242)
        unseen = struct.pack("3i", 0, 1000, 1000)  # A sender this namespace cannot see.
        self.assertIsNone(sandbox.sender([(socket.SOL_SOCKET, socket.SCM_CREDENTIALS, unseen)]))
        self.assertIsNone(sandbox.sender([(socket.SOL_SOCKET, socket.SCM_RIGHTS, credentials)]))
        self.assertIsNone(sandbox.sender([]))

    def test_an_instance_mount_that_holds_another_path_is_found(self):
        machine = [("/", "8:1", "/"), ("/dev", "0:5", "/"), ("/home", "8:2", "/"), ("/mnt/data", "8:3", "/sub volume")]
        instance = [
            ("/", "0:90", "/"), ("/", "8:1", "/"), ("/home", "8:2", "/"),  # bubblewrap's root, then the machine's
            ("/proc", "0:91", "/"), ("/tmp", "0:92", "/"),  # filesystems bubblewrap made
            ("/dev/null", "0:5", "/null"), ("/home/dev/.netrc", "0:5", "/null"),  # /dev/null, also over a hidden file
            ("/home/dev/code", "8:2", "/dev/code"), ("/home/dev/code/a/.git", "8:2", "/dev/code/a/.git"),
            ("/mnt/data/work", "8:3", "/sub volume/work"),
        ]
        arguments = ["--unshare-pid", "--ro-bind", "/", "/", "--proc", "/proc", "--tmpfs", "/tmp",
                     "--ro-bind", "/dev/null", "/home/dev/.netrc", "--bind", "/home/dev/code", "/home/dev/code",
                     "--ro-bind", "/home/dev/code/a/.git", "/home/dev/code/a/.git", "--bind", "/mnt/data/work", "/mnt/data/work"]
        self.assertEqual(sandbox.foreign(instance, arguments, machine), [])
        # A mount the machine had only before, or only after, the instance started is the machine's.
        usb = ("/media/usb", "8:9", "/")
        self.assertEqual(sandbox.foreign([*instance, usb], arguments, machine, [*machine, usb]), [])
        self.assertEqual(sandbox.foreign([*instance, usb], arguments, [*machine, usb], machine), [])
        # A filesystem the instance made may reuse the number of one the machine unmounted meanwhile.
        reused = [*arguments, "--tmpfs", "/home/dev/.ssh"]
        self.assertEqual(sandbox.foreign([*instance, ("/home/dev/.ssh", "0:77", "/")], reused,
                                         [*machine, ("/run/user/1000", "0:77", "/")], machine), [])
        # A detached host mount is still checked at any unexpected point or with another root.
        for stray in (("/unexpected", "0:77", "/"), ("/home/dev/.ssh", "0:77", "/other")):
            self.assertEqual(sandbox.foreign([*instance, stray], reused, [*machine, ("/media", "0:77", "/")], machine),
                             [stray[0]])
        # A link's text is data, even if it looks like a mount option.
        self.assertEqual(sandbox.foreign(instance, [*arguments, "--symlink", "--bind", "/home/dev/link"], machine), [])
        # A directory swapped for a link while bubblewrap mounted. The mount holds the link's target at the
        # folder's path, or the folder at the target's, or, through a relative link, the target at its own
        # path, over what hid it: also when the target is one of the machine's mounts, there once already.
        for swapped in (("/home/dev/code/a", "8:2", "/dev/.ssh"), ("/home/dev/.ssh", "8:2", "/dev/code/a"),
                        ("/home/dev/code", "8:1", "/etc"), ("/home/dev/.ssh", "8:2", "/dev/.ssh"), ("/home", "8:2", "/"),
                        ("/home/dev/code", "8:2", "/dev/code"), ("/dev/shm", "0:5", "/shm")):
            with self.subTest(swapped=swapped):
                self.assertEqual(sandbox.foreign([*instance, swapped], arguments, machine), [swapped[0]])
        # A link to an ancestor binds it over the mounts made before, which are then gone: over / it
        # leaves the machine's own mounts and what was bound afterwards.
        over = [("/", "8:1", "/"), ("/home", "8:2", "/"), ("/mnt/data/work", "8:3", "/sub volume/work")]
        self.assertEqual(sandbox.foreign(over, arguments, machine),
                         ["/home/dev/.netrc", "/home/dev/code", "/home/dev/code/a/.git"])
        self.assertEqual(sandbox.foreign(instance[:-1], arguments, machine), ["/mnt/data/work"])
        # A bind that may be missing may be, but holds nothing else either.
        tried, bound = [*arguments, "--ro-bind-try", "/home/dev/.bashrc", "/home/dev/.bashrc"], ("/home/dev/.bashrc", "8:2", "/dev/.bashrc")
        self.assertEqual(sandbox.foreign(instance, tried, machine), [])
        self.assertEqual(sandbox.foreign([*instance, bound], tried, machine), [])
        self.assertEqual(sandbox.foreign([*instance, ("/home/dev/.bashrc", "8:2", "/dev/.ssh")], tried, machine),
                         ["/home/dev/.bashrc"])

    @unittest.skipUnless(sys.platform == "linux", "reads /proc")
    def test_this_process_mounts_are_read_with_their_escapes(self):
        found = sandbox.mounts()
        self.assertEqual(sandbox.foreign(found, ["--ro-bind", "/", "/"], found), [])
        self.assertIn("/", [point for point, _, _ in found])
        with patch.object(Path, "read_bytes", return_value=b"36 35 98:0 /a\\040b\x0bc /mnt/x\\134y rw - ext3 /dev/root rw\n"):
            self.assertEqual(sandbox.mounts(), [("/mnt/x\\y", "98:0", "/a b\x0bc")])

    def test_no_bubblewrap_names_its_cause(self):
        installed = self.root / "bwrap"
        installed.write_text("")
        for restricted, uid, system, expected in (
                ("1\n", 1000, installed, "apparmor_parser"), ("1\n", 0, installed, "container"),
                ("0\n", 1000, installed, "older than 0.5"), (OSError(), 1000, installed, "container"),
                ("0\n", 1000, self.root / "missing", "None is installed")):
            with self.subTest(restricted=restricted, uid=uid), patch.object(sandbox.os, "getuid", return_value=uid), \
                    patch.object(sandbox, "SYSTEM_BWRAP", system), patch.object(sys, "base_prefix", str(self.root / "none/python")), \
                    patch.object(Path, "read_text", side_effect=[restricted]):
                fault = sandbox.unavailable()
            self.assertEqual((fault.code, fault.effect), ("scope_unsupported", "known_no_effect"))
            self.assertIn(expected, str(fault))


if __name__ == "__main__":
    unittest.main()
