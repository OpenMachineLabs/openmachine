"""Real Read only and Workspace sessions on Linux, each in a bubblewrap instance."""

import ctypes
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import sys
import time
import unittest

from openmachine_access.linux import sandbox
from openmachine_access import sessions
from test.support.access_sessions import CLIENT_NAME, SessionFixture, huggingface

if sys.platform != "win32":
    import pwd

    from openmachine_access import restricted

EMPTY_MCP = b'{"mcpServers": {}}\n'
READ_ONLY = "Read-only file system"
MISSING = "No such file or directory"
GIT = ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false",
       "-c", "core.hooksPath=/dev/null", "-c", "protocol.file.allow=always"]


# Every file of /proc outside the processes' own directories that opens for writing.
WRITABLE_CONTROLS = """
import os
for directory, names, files in os.walk('/proc'):
    if directory == '/proc':
        names[:] = [name for name in names if not name.isdigit() and not os.path.islink('/proc/' + name)]
    for name in files:
        try:
            os.close(os.open(os.path.join(directory, name), os.O_WRONLY | os.O_NONBLOCK))
        except OSError:
            continue
        print('WRITABLE', os.path.join(directory, name))
"""


def detached(token):
    """fork, setsid, fork: a job in a new session whose command line holds token, writing a heartbeat."""
    script = ("import os,sys,time\nif os.fork(): sys.exit(0)\nos.setsid()\nif os.fork(): sys.exit(0)\n"
              "while True:\n open(os.environ['HOME']+'/'+sys.argv[1]+'.beat','w').write('x'); time.sleep(0.2)\n")
    return f"python3 -c {shlex.quote(script)} {token} </dev/null >/dev/null 2>&1; sleep 0.5"


def running(token):
    """A command that succeeds while a process whose command line holds token is visible to it."""
    return f"pgrep -f '{token[:-1]}[{token[-1]}]' >/dev/null"


def landlock_scopes():
    """Whether this kernel's Landlock scopes signals and abstract sockets (ABI 6)."""
    return ctypes.CDLL(None).syscall(ctypes.c_long(444), None, ctypes.c_size_t(0), ctypes.c_uint32(1)) >= 6


@unittest.skipUnless(sys.platform == "linux" and sandbox.bubblewrap(), "requires a bubblewrap that builds the sandbox")
class BubblewrapSessionTests(SessionFixture, unittest.TestCase):
    # The sandbox hides /tmp, and no Workspace folder lies there.
    if sys.platform != "win32":
        BASE = pwd.getpwuid(os.getuid()).pw_dir

    def setUp(self):
        super().setUp()
        # The account home every launcher of this test sees: its denied areas, sandbox home and runtime tree.
        self.account = self.root / "account"
        self.account.mkdir()
        self.home = sandbox.home(self.account) / "home"
        # Core's control paths, as installed, in the account home: one outside it would make each instance
        # snapshot every directory above it that this user can replace, here the user's real home.
        self.state.rmdir()
        self.state = self.account / ".local/state/openmachine"
        self.state.mkdir(parents=True, mode=0o700)
        # The host's routing folders and Hugging Face proofs, here inside a control path.
        self.routes, self.bundles, self.proofs = (self.state / name for name in ("github-routing", "huggingface-routing", "huggingface-proofs"))
        self.prelude = ("from pathlib import Path as _P\nfrom openmachine_access import rules as _r, sessions as _s\n"
                        f"_r.account_home = lambda: _P({str(self.account)!r})\n_s.GITHUB_ROUTING = _P({str(self.routes)!r})\n"
                        f"_s.HUGGINGFACE_ROUTING = _P({str(self.bundles)!r})\n_s.HUGGINGFACE_PROOFS = _P({str(self.proofs)!r})\n"
                        "_s.ROUTES = {'github': _s.GITHUB_ROUTING, 'huggingface': _s.HUGGINGFACE_ROUTING}\n"
                        f"_r.DEFAULT_CONFIG = _P({str(self.account / '.config/openmachine/config.toml')!r})\n"
                        f"_r.DEFAULT_STATE = _P({str(self.state)!r})\n")

    def instances(self, lifetime):
        return json.loads((self.state / "code" / lifetime / "record.json").read_text())["instances"]

    def kill(self, lifetime):
        """End a lifetime's newest instance from outside, as a reboot or the OOM killer does."""
        pid = self.instances(lifetime)[-1]["pid"]
        os.kill(pid, signal.SIGKILL)
        deadline = time.monotonic() + 10
        while sandbox.start(pid) is not None and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertIsNone(sandbox.start(pid))

    def repository(self, path, name="file.txt"):
        path.mkdir(parents=True, exist_ok=True)
        (path / name).write_text("x\n")
        for args in (["init", "-q", "-b", "main"], ["add", name], ["commit", "-q", "-m", "Fixture"]):
            subprocess.run([*GIT, "-C", str(path), *args], check=True, capture_output=True)

    def refused(self, lifetime, commands, folders, expected=(READ_ONLY, "Device or resource busy")):
        for command in commands:
            reply, code, _, err = self.session(lifetime, "workspace", command, folders=folders)
            self.assertEqual(reply["status"], "admitted", reply)
            self.assertNotEqual(code, 0, command)
            self.assertTrue(any(text in err for text in expected), (command, err))

    def test_commands_are_confined_and_report_their_exit(self):
        outside = self.root / "outside"
        outside.mkdir()
        (self.account / ".ssh").mkdir()
        (self.account / ".ssh/config").write_text("SECRET\n")
        reply, code, out, err = self.session(self.lifetime(), command=(
            f"cat <<EOF > $HOME/heredoc\nhere\nEOF\ncat $HOME/heredoc; echo w > {outside}/x; cat {self.account}/.ssh/config; "
            "echo HOME=$HOME PWD=$PWD TMPDIR=$TMPDIR; grep -E 'CapPrm|CapEff|NoNewPrivs' /proc/self/status; "
            "sudo -n true; echo sudo=$?; exit 3"))
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertEqual(code, 3, err)
        self.assertIn("here", out)
        self.assertIn(f"HOME={self.home} PWD={self.home} TMPDIR=/tmp\n", out)
        self.assertIn(READ_ONLY, err)
        self.assertIn(MISSING, err)
        self.assertFalse((outside / "x").exists())
        # No capability, as root too, and none to gain from a program that would grant some.
        self.assertEqual(out.count("\t0000000000000000\n"), 2, out)
        self.assertIn("NoNewPrivs:\t1", out)
        if os.getuid():
            self.assertNotIn("sudo=0", out)

    def test_cores_own_python_inside_its_hidden_state_still_runs_the_spawner(self):
        """As installed: Core's environment lies in its state, of which a session sees nothing else."""
        environment = self.state / "service/versions/installed"
        subprocess.run([sys.executable, "-m", "venv", "--without-pip", str(environment)], check=True)
        site = next((environment / "lib").glob("python*/site-packages"))
        (site / "source.pth").write_text("".join(path + "\n" for path in sys.path if path))
        self.python = str(environment / "bin/python")
        lifetime = self.lifetime()
        reply, code, out, err = self.session(lifetime, command=(
            f"ls -A {self.state} {self.state}/service {self.state}/service/versions | grep -v -e : -e '^$'; "
            f"cat {self.state}/code/{lifetime}/record.json; touch {environment}/x"))
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertEqual(out.split(), ["service", "versions", "installed"])
        self.assertIn(MISSING, err)
        self.assertIn(READ_ONLY, err)

    if sys.platform != "win32":
        @unittest.skipUnless(os.getuid() == 0, "requires root")
        def test_root_has_no_capabilities_and_reads_no_system_secrets(self):
            reply, code, out, err = self.session(self.lifetime(), command=(
                "id -u; touch $HOME/mine && chown 1 $HOME/mine; echo chown=$?; mount -t tmpfs none /mnt; echo mount=$?; "
                "cat /etc/shadow /etc/gshadow /etc/sudoers; ls -A /etc/sudoers.d | wc -l; echo x >> /etc/passwd; "
                # Root owns the kernel's controls, and ownership alone would write them: the same value back.
                "for control in kernel/core_pattern kernel/modprobe kernel/sysrq; do "
                "cat /proc/sys/$control >> /proc/sys/$control || echo refused 1>&2; done; "
                f"python3 -c {shlex.quote(WRITABLE_CONTROLS)}; true"))
            self.assertEqual((reply["status"], code), ("admitted", 0), err)
            self.assertEqual(out.split()[0], "0")
            self.assertNotIn("chown=0", out)
            self.assertNotIn("mount=0", out)
            self.assertEqual(out.split()[3:], ["0"], out + err)  # Nothing of the secrets, and an empty directory.
            self.assertIn(READ_ONLY, err)
            self.assertEqual(err.count("refused"), 3, err)
            self.assertNotIn("WRITABLE", out)

    def test_the_unreadable_areas_and_the_control_paths_are_empty(self):
        for item in sandbox.HOME_DENIED:
            path = self.account / item
            if item in sandbox.HOME_FILES:
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(f"SECRET {item}\n")
            else:
                path.mkdir(parents=True)
                (path / "secret").write_text(f"SECRET {item}\n")
        existing = self.account / ".netrc"
        existing.chmod(0o640)
        # A denied area that is a link is hidden where it leads.
        elsewhere = self.root / "elsewhere"
        elsewhere.mkdir()
        (elsewhere / "secret").write_text("SECRET elsewhere\n")
        shutil.rmtree(self.account / ".aws")
        (self.account / ".aws").symlink_to(elsewhere)
        project = self.root / "project"
        project.mkdir()
        (project / ".env").write_text("ENV-PROJECT\n")
        hosts = [self.state.parent / "openmachine-om", self.state.parent / "openmachine-connector"]
        for path in hosts:
            path.mkdir(parents=True, mode=0o700)
            (path / "host").write_text("SECRET host\n")
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command="true")[1], 0)  # The lifetime's record exists.
        dot = f"{self.account}/.[!.]*"  # In some shells .* also matches the fixture's parent.
        command = (f"cat {dot} {dot}/* {dot}/*/* {dot}/*/*/* {elsewhere}/* "
                   f"{self.state}/* {self.state}/*/* {self.state}/*/*/* {' '.join(f'{path}/*' for path in hosts)}; "
                   f"ls -A {self.account}/.ssh {self.state} {hosts[0]} {elsewhere}; cat {project}/.env")
        reply, _, out, _ = self.session(lifetime, command=command)
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertNotIn("SECRET", out)
        self.assertNotIn("instances", out)
        self.assertEqual((existing.read_text(), stat.S_IMODE(existing.stat().st_mode)), ("SECRET .netrc\n", 0o640))
        # Each is an empty directory, and files are not hidden by name: only the listed areas are.
        self.assertEqual([line for line in out.splitlines() if line and not line.endswith(":")], ["ENV-PROJECT"])

    def test_denied_areas_created_after_an_instance_starts_stay_hidden(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command="true")[1], 0)
        # Hidden by their names: nothing is made.
        self.assertEqual(os.listdir(self.account), [".local"])
        self.assertEqual(sorted(os.listdir(self.account / ".local/share")), ["openmachine-sandbox", "openmachine-sandbox-homes"])
        # The host makes and writes them while the instance lives, in place as a tool that appends does.
        for item in sandbox.HOME_DENIED:
            path = self.account / item
            (path.parent if item in sandbox.HOME_FILES else path).mkdir(parents=True, exist_ok=True)
            with open(path if item in sandbox.HOME_FILES else path / "secret", "a") as stream:
                stream.write(f"SECRET {item}\n")
        command = (f"cat {' '.join(str(self.account / item) for item in sandbox.HOME_FILES)} "
                   f"{' '.join(str(self.account / item / 'secret') for item in sandbox.HOME_DENIED if item not in sandbox.HOME_FILES)}; "
                   f"ls -A {' '.join(str(self.account / item) for item in sandbox.HOME_DENIED if item not in sandbox.HOME_FILES)}; "
                   f"ls -A {self.account}/.config")
        reply, code, out, err = self.session(lifetime, command=command)
        self.assertEqual((reply["status"], code), ("admitted", 0), (reply, err))
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        self.assertNotIn("SECRET", out)
        self.assertEqual([line for line in out.splitlines() if line and not line.endswith(":")], [])

    def test_denied_files_the_host_saves_atomically_stay_hidden_from_an_instances_work(self):
        """A save writes a copy beside the file and renames it over the name, which detaches every mount there."""
        dotfiles, config, fish, folder = (self.account / "dotfiles", self.account / ".config/app",
                                          self.account / ".local/share/fish", self.root / "code")
        for path in (dotfiles, config, fish, folder):
            path.mkdir(parents=True)
        for name in (".netrc", ".local/share/fish/fish_history", "dotfiles/git-credentials"):
            (self.account / name).write_text("SECRET-0\n")  # The others are missing.
        (self.account / ".git-credentials").symlink_to("dotfiles/git-credentials")
        for name in (".bashrc", "dotfiles/vimrc", ".config/app/c"):
            (self.account / name).write_text("kept\n")
        reads = (f"cat {' '.join(str(self.account / item) for item in sandbox.HOME_FILES)} {dotfiles}/git-credentials "
                 f"{self.account}/.bashrc {dotfiles}/vimrc {config}/c; ls -A {self.account} {dotfiles} {fish}")
        lifetime = self.lifetime()
        running, reply = self.start(self.request(lifetime, "workspace", "exec", (
            f"while [ ! -e {folder}/go ]; do sleep 0.1; done; {reads}"), folders=[str(folder)]))
        self.assertEqual(reply["status"], "admitted", reply)
        # Each, where it leads, and the link itself, which a save replaces with a file. The save's lock stays.
        saved = [*(Path(os.path.realpath(self.account / item)) for item in sandbox.HOME_FILES), self.account / ".git-credentials"]
        for path in [*saved, self.account / ".bashrc", config / "c"]:
            path.with_name(path.name + ".lock").write_text(f"SECRET-1 {path.name}\n" if path in saved else "")
            copy = path.with_name(path.name + ".tmp")
            copy.write_text(f"SECRET-1 {path.name}\n" if path in saved else "live\n")
            os.replace(copy, path)  # Succeeds: nothing on the host's side holds the name.
        # A directory that holds one, removed and made again.
        shutil.rmtree(fish)
        fish.mkdir()
        (fish / "fish_history").write_text("SECRET-2\n")
        (folder / "go").write_text("")
        first, err = running.communicate(timeout=60)
        self.assertEqual(running.returncode, 0, err)
        reply, code, second, err = self.session(lifetime, "workspace", f"{reads}; echo w > {folder}/new.txt && echo wrote",
                                                folders=[str(folder)])
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        for out in (first.decode(), second):
            self.assertNotIn("SECRET", out)
            for name in ("netrc", "credentials", "history"):
                self.assertNotIn(name, out)
            # Beside them, a file replaced in the snapshot keeps its first version; below it, entries are live.
            self.assertIn("kept\nkept\nlive\n", out)
            self.assertIn("vimrc", out)
        self.assertEqual((folder / "new.txt").read_text(), "w\n")
        self.assertEqual([path.read_text() for path in saved if path.parent != fish],
                         [f"SECRET-1 {path.name}\n" for path in saved if path.parent != fish])

    def test_binding_the_sandbox_home_cannot_restore_a_hidden_file(self):
        self.assertEqual(self.session(self.lifetime())[1], 0)
        (self.home / "settings").write_text("private\n")
        (self.account / ".npmrc").symlink_to(self.home / "settings")
        reply, _, out, _ = self.session(self.lifetime(), command="echo ran")
        self.assertEqual((reply["status"], out), ("denied", ""), reply)
        self.assertEqual((reply["error"]["code"], reply["error"]["effect"]), ("scope_unsupported", "known_no_effect"))
        self.assertIn(str(self.home.parent), reply["error"]["message"])

    def test_a_link_on_the_way_to_a_denied_file_stays_as_it_was(self):
        """As a dotfiles manager makes it; the host may later replace it with a directory that holds the file."""
        share, dotfiles, folder = self.account / ".local/share", self.account / "dotfiles/fish", self.root / "code"
        for path in (share, dotfiles, folder):
            path.mkdir(parents=True)
        (dotfiles / "fish_history").write_text("SECRET-0\n")
        (share / "fish").symlink_to("../../dotfiles/fish")
        reads = f"cat {share}/fish/fish_history {dotfiles}/fish_history; ls -A {share}/fish/"
        lifetime = self.lifetime()
        running, reply = self.start(self.request(lifetime, "workspace", "exec", (
            f"while [ ! -e {folder}/go ]; do sleep 0.1; done; {reads}"), folders=[str(folder)]))
        self.assertEqual(reply["status"], "admitted", reply)
        (share / "fish").unlink()
        (share / "fish").mkdir()
        (share / "fish/fish_history").write_text("SECRET-1\n")
        (folder / "go").write_text("")
        first, err = running.communicate(timeout=60)
        reply, code, second, _ = self.session(lifetime, "workspace", reads, folders=[str(folder)])
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        self.assertEqual([first.decode(), second], ["", ""])  # Neither file, and nothing in the directory.

    def test_denied_directories_the_host_replaces_stay_hidden_from_an_instances_work(self):
        """Removing a directory detaches every mount on it, as renaming another over it does."""
        ssh, gh, gnupg, aws, dotfiles, outside, folder = (
            self.account / ".ssh", self.account / ".config/gh", self.account / ".gnupg", self.account / ".aws",
            self.account / "dotfiles", self.root / "outside", self.root / "code")
        for path in (ssh, gh, gnupg, dotfiles / "kube", outside / "docker", self.account / ".config/app", folder):
            path.mkdir(parents=True)
        for path in (ssh / "id", gh / "hosts.yml", gnupg / "key", dotfiles / "kube/config", outside / "docker/config.json"):
            path.write_text("SECRET-0\n")
        (self.account / ".kube").symlink_to("dotfiles/kube")
        (self.account / ".docker").symlink_to(outside / "docker")
        for path in (self.account / ".sshrc", self.account / ".config/app/c"):
            path.write_text("kept\n")
        reads = (f"cat {ssh}/* {gh}/* {gnupg}/* {aws}/* {self.account}/.kube/* {dotfiles}/kube/* {outside}/docker/* {self.account}/.sshrc "
                 f"{self.account}/.config/app/c; echo ssh=$(ls -A {ssh}) gnupg=$(ls -A {gnupg}) config=$(ls -A {self.account}/.config)")
        lifetime = self.lifetime()
        running, reply = self.start(self.request(lifetime, "workspace", "exec", (
            f"while [ ! -e {folder}/go ]; do sleep 0.1; done; {reads}"), folders=[str(folder)]))
        self.assertEqual(reply["status"], "admitted", reply)
        # Removed and made again, made where there was none, renamed over the name, and where a link leads,
        # also with the directory that holds it outside the account home.
        for path in (ssh, gh, dotfiles / "kube", outside):
            shutil.rmtree(path)
        for path in (ssh, gh, aws, dotfiles / "kube", outside / "docker", self.account / "new"):
            path.mkdir(parents=True)
            (path / "secret").write_text("SECRET-1\n")
        shutil.rmtree(gnupg)
        (self.account / "new").rename(gnupg)
        (folder / "go").write_text("")
        first, err = running.communicate(timeout=60)
        self.assertEqual(running.returncode, 0, err)
        reply, code, second, err = self.session(lifetime, "workspace", reads, folders=[str(folder)])
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        for out in (first.decode(), second):
            self.assertNotIn("SECRET", out)
            self.assertIn("kept\nkept\nssh= gnupg= config=app ", out)  # Empty, and what is beside them stays.

    def test_control_paths_the_host_creates_after_an_instance_starts_stay_hidden(self):
        """As when om or the connector is set up while a lifetime's instance lives."""
        config, state, folder = self.account / ".config", self.account / ".local/state", self.root / "code"
        for path in (config / "app", folder):
            path.mkdir(parents=True)
        (config / "app/c").write_text("kept\n")
        names = ("openmachine", "openmachine-om", "openmachine-connector")
        reads = (f"cat {config}/openmachine/config.toml {' '.join(f'{state}/{name}/x' for name in names)} {config}/app/c; "
                 f"echo config=$(ls -A {config}/openmachine) {' '.join(f'{name}=$(ls -A {state}/{name})' for name in names)}")
        lifetime = self.lifetime()
        running, reply = self.start(self.request(lifetime, "workspace", "exec", (
            f"while [ ! -e {folder}/go ]; do sleep 0.1; done; {reads}"), folders=[str(folder)]))
        self.assertEqual(reply["status"], "admitted", reply)
        # Nothing is made but Core's own state.
        self.assertEqual(sorted(os.listdir(state)), ["openmachine", "openmachine-sandbox"])
        self.assertEqual(os.listdir(config), ["app"])
        (config / "openmachine").mkdir()
        (config / "openmachine/config.toml").write_text("SECRET config\n")
        for name in names:
            (state / name).mkdir(exist_ok=True)
            (state / name / "x").write_text(f"SECRET {name}\n")
        (folder / "go").write_text("")
        first, err = running.communicate(timeout=60)
        self.assertEqual(running.returncode, 0, err)
        reply, code, second, err = self.session(lifetime, "workspace", reads, folders=[str(folder)])
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        for out in (first.decode(), second):
            self.assertNotIn("SECRET", out)
            # Empty, and what is beside them stays.
            self.assertIn("kept\nconfig= openmachine= openmachine-om= openmachine-connector=\n", out)

    @unittest.skipUnless(sys.platform == "linux" and os.getuid() == 0, "requires root")
    def test_system_secrets_the_host_adds_or_replaces_stay_hidden_from_root_sessions(self):
        """As shadow-utils, pam_unix and systemd save through a copy, and ssh-keygen -A makes host keys later."""
        # Where root can replace them, as in /etc. In the account home, so that no snapshot reaches the user's
        # real home above the fixture; the component tests cover a system directory.
        etc, folder = self.account / "etc", self.root / "code"
        for path in (etc / "ssh", etc / "sudoers.d", etc / "security", folder):
            path.mkdir(parents=True)
        # With a backup, and a copy that systemd-sysusers has yet to rename over the name.
        for name in ("shadow", "shadow-", ".#shadowAb12Cd", "sudoers", "ssh/ssh_host_rsa_key", "security/opasswd"):
            (etc / name).write_text("SECRET-0\n")
        # A host key may be a symlink. Its physical file needs the same protection across saves.
        keys = self.account / "keys"
        keys.mkdir()
        (keys / "host[1]").write_text("SECRET-0\n")
        (etc / "ssh/ssh_host_link_key").symlink_to(keys / "host[1]")
        for name in ("passwd", "ssh/sshd_config"):
            (etc / name).write_text("kept\n")
        files = [str(etc / item) for item in ("shadow", "gshadow", ".pwd", "sudoers", "ssh/ssh_host_*_key", "security/opasswd")]
        self.prelude += ("from openmachine_access.linux import sandbox as _b\n"
                         f"_b.SYSTEM_FILES = {tuple(files)!r}\n_b.SYSTEM_DENIED = (*_b.SYSTEM_FILES, {str(etc / 'sudoers.d')!r})\n")
        reads = (f"cat {etc}/* {etc}/.[!.]* {etc}/sudoers.d/* {etc}/ssh/* {etc}/security/* {keys}/*; "
                 f"echo sudoers.d=$(ls -A {etc}/sudoers.d) ssh=$(ls -A {etc}/ssh) security=$(ls -A {etc}/security)")
        lifetime = self.lifetime()
        running, reply = self.start(self.request(lifetime, "workspace", "exec", (
            f"while [ ! -e {folder}/go ]; do sleep 0.1; done; {reads}"), folders=[str(folder)]))
        self.assertEqual(reply["status"], "admitted", reply)
        # Saved through a copy renamed over the name, with a backup; made later; and a key made where there was none.
        os.replace(etc / ".#shadowAb12Cd", etc / "shadow")
        (keys / "save").write_text("SECRET-1\n")
        (keys / "save").replace(keys / "host[1]")
        for copy, name in (("shadow+", "shadow"), ("nshadow", "shadow"), (".pwdA1b2C3", "shadow"), ("gshadow+", "gshadow"),
                           ("sudoers.tmp", "sudoers"), ("ssh/ssh_host_rsa_key.Ab12Cd34Ef", "ssh/ssh_host_rsa_key"),
                           ("ssh/ssh_host_ed25519_key.Ab12Cd34Ef", "ssh/ssh_host_ed25519_key"),
                           ("security/nopasswd", "security/opasswd")):
            (etc / copy).write_text(f"SECRET-1 {name}\n")
            os.replace(etc / copy, etc / name)
        for name in ("sudoers.d/admins", "ssh/ssh_host_ed25519_key.pub"):
            (etc / name).write_text("SECRET-1\n")
        (folder / "go").write_text("")
        first, err = running.communicate(timeout=60)
        reply, code, second, _ = self.session(lifetime, "workspace", reads, folders=[str(folder)])
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertEqual(len(self.instances(lifetime)), 1)  # The same instance.
        for out in (first.decode(), second):
            self.assertNotIn("SECRET", out)
            self.assertIn("kept\nkept\nsudoers.d= ssh=sshd_config security=\n", out)  # The other entries stay.

    def test_links_keep_their_initial_view_through_indirection_and_permission_changes(self):
        config, links = self.account / "dotfiles/config", self.account / "links"
        outside = self.root / "storage/current"
        for path in (config / "gh", links, outside / "docker"):
            path.mkdir(parents=True)
        (config / "visible").write_text("initial\n")
        (links / "current").symlink_to("../dotfiles/config")
        (self.account / ".config").symlink_to("links/current")
        (self.account / ".docker").symlink_to(outside / "docker")
        lifetime = self.lifetime()
        outside.parent.chmod(0o555)
        try:
            self.assertEqual(self.session(lifetime)[1], 0)
        finally:
            outside.parent.chmod(0o755)  # The owner can restore writes and replace the target's parent.
        (links / "current").unlink()
        (links / "current/gh").mkdir(parents=True)
        shutil.rmtree(outside)
        (outside / "docker").mkdir(parents=True)
        for path in (links / "current/gh", outside / "docker"):
            (path / "new").write_text("replacement\n")
        reply, code, out, err = self.session(lifetime, command=(
            f"cat {self.account}/.config/visible; ls -A {self.account}/.config/gh; ls -A {outside}/docker"))
        self.assertEqual((reply["status"], code, out, err), ("admitted", 0, "initial\n", ""), reply)
        self.assertEqual(len(self.instances(lifetime)), 1)

    def test_a_denied_area_that_cannot_be_hidden_refuses_restricted_sessions(self):
        (self.account / ".aws").symlink_to(f"/var/tmp/{self.root.name}/aws")  # A system directory anyone writes.
        process, reply = self.start(self.request(self.lifetime(), "read_only", "exec", "echo ran"))
        out, _ = process.communicate(timeout=60)
        self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], out),
                         ("denied", "scope_unsupported", "known_no_effect", b""), reply)
        self.assertIn(f"/var/tmp/{self.root.name}/aws", reply["error"]["message"])
        self.assertFalse(os.path.lexists(f"/var/tmp/{self.root.name}"))
        self.assertEqual(sorted(os.listdir(self.account)), [".aws", ".local"])  # Nothing but the sandbox's home.
        self.assertEqual(sorted(os.listdir(self.account / ".local/share")), ["openmachine-sandbox", "openmachine-sandbox-homes"])

    def test_an_instance_that_needs_more_arguments_than_bubblewrap_takes_is_refused(self):
        prelude = "from openmachine_access.linux import sandbox as _b\n_b.MAX_ARGUMENTS = 5\n"
        process, reply = self.start(self.request(self.lifetime(), "read_only", "exec", "echo ran"), prelude)
        out, _ = process.communicate(timeout=60)
        self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], out),
                         ("denied", "scope_unsupported", "known_no_effect", b""), reply)
        self.assertIn(str(self.account), reply["error"]["message"])
        self.assertEqual(self.placeholders(), [])  # Removed, as no instance lives.

    def test_tmp_and_run_are_the_instances_own(self):
        """The default places of the sockets through which a process of this user acts outside a sandbox."""
        uid = os.getuid()
        listener = socket.socket(socket.AF_UNIX)
        self.addCleanup(listener.close)
        path = Path(f"/tmp/om-access-{os.getpid()}.sock")
        listener.bind(str(path))
        self.addCleanup(path.unlink)
        listener.listen(1)
        listener.setblocking(False)
        abstract = socket.socket(socket.AF_UNIX)
        self.addCleanup(abstract.close)
        abstract.bind(f"\0om-access-{os.getpid()}")
        abstract.listen(1)
        abstract.setblocking(False)
        probes = "\n".join([
            "import os, socket, sys",
            "for name in sys.argv[1:]:\n    s = socket.socket(socket.AF_UNIX)\n"
            "    try:\n        s.connect(name.replace('@', chr(0))); print('connected')\n"
            "    except OSError as e:\n        print(type(e).__name__)",
            "for fd in range(3, 256):\n    try:\n        os.write(fd, b'x')\n    except OSError:\n        continue\n    print('WRITABLE', fd)"])
        host = Path(f"/tmp/om-access-{os.getpid()}")  # Any file of the machine's /tmp.
        host.write_text("x\n")
        self.addCleanup(host.unlink)
        lifetime = self.lifetime()
        reply, code, out, err = self.session(lifetime, command=(
            f"python3 -c {shlex.quote(probes)} {path} @om-access-{os.getpid()}; ls -A /dev/shm /run/user/{uid} | grep -v -e : -e '^$'; ls {path} {host}; "
            f"ls /run/user; echo bus=$DBUS_SESSION_BUS_ADDRESS runtime=$XDG_RUNTIME_DIR; systemd-run --user --wait true; "
            f"echo escape=$?; echo kept > /tmp/kept && echo kept > /run/user/{uid}/kept && echo kept > /dev/shm/kept; "
            "echo x > /run/x; true"))
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        lines = out.splitlines()
        self.assertEqual(lines[0], "FileNotFoundError")
        self.assertEqual(lines[1], "PermissionError" if landlock_scopes() else "connected")
        self.assertEqual(lines[2:], [str(uid), f"bus= runtime=/run/user/{uid}", lines[-1]], out)
        self.assertNotEqual(lines[-1], "escape=0")
        self.assertEqual(err.count("cannot access"), 2, err)  # Neither file of the machine's /tmp is here.
        with self.assertRaises(BlockingIOError):
            listener.accept()
        self.assertFalse(Path("/tmp/kept").exists() or Path("/dev/shm/kept").exists() or Path("/run/x").exists())
        # A later session of the lifetime finds them; another lifetime's instance has its own.
        self.assertEqual(self.session(lifetime, command=f"cat /tmp/kept /run/user/{uid}/kept /dev/shm/kept")[2], "kept\n" * 3)
        _, _, out, err = self.session(self.lifetime(), command=f"cat /tmp/kept /run/user/{uid}/kept /dev/shm/kept")
        self.assertEqual((out, err.count(MISSING)), ("", 3))

    @unittest.skipUnless(shutil.which("ipcmk"), "requires util-linux's ipcmk")
    def test_the_machines_shared_memory_segments_are_not_the_instances(self):
        segment = subprocess.run(["ipcmk", "-M", "4096"], check=True, capture_output=True, text=True).stdout.split()[-1]
        self.addCleanup(subprocess.run, ["ipcrm", "-m", segment], capture_output=True)
        listed = "ipcs -m | awk '{print $2}'"
        self.assertIn(segment, subprocess.run(listed, shell=True, capture_output=True, text=True).stdout.split())
        reply, code, out, err = self.session(self.lifetime(), command=listed)
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertNotIn(segment, out.split())

    def routing(self, client):
        """The session's routing file, as the host writes it, and its routing."""
        broker, path = "https://127.0.0.1:41234", self.routes / ("a" * 32)
        self.routes.mkdir(exist_ok=True)
        path.write_text(f'[credential "{broker}"]\n\thelper = "!\'{client}\' git-credential"\n')
        path.chmod(0o644)
        return {"client": str(client), "environment": {"OM_BROKER": broker, "OM_BROKER_CAPABILITY": "c" * 43,
                "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": str(path)}}

    def clients(self):
        """Two om clients, each in a denied area, so only Core's copy can run."""
        clients = []
        for name in ("a", "b"):
            (self.account / ".ssh" / name).mkdir(parents=True, mode=0o755)
            clients.append(self.account / ".ssh" / name / "om")
            clients[-1].write_text(f"#!/bin/sh\necho om-{name} \"$@\"\n")
            clients[-1].chmod(0o755)
        return clients

    def test_github_routing_runs_cores_copy_of_the_client_in_the_lifetimes_one_instance(self):
        first, second = self.clients()
        lifetime, stable = self.lifetime(), sandbox.runtime(self.account) / CLIENT_NAME / "om"
        reply, code, out, err = self.session(lifetime, command=(
            f"env | grep -E '^(OM_BROKER|GIT_CONFIG_)' | LC_ALL=C sort; echo PATH=$PATH; om hi; {first}; echo x >> {stable}; "
            f"rm {stable}; ls {stable.parent.parent}; {detached('routed-job')}"), github=self.routing(first))
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertIn("OM_BROKER=https://127.0.0.1:41234\nOM_BROKER_CAPABILITY=" + "c" * 43, out)
        self.assertRegex(out, rf"PATH={stable.parent}:\S+\n")
        self.assertIn("om-a hi", out)
        self.assertEqual((err.count(MISSING), err.count(READ_ONLY)), (1, 2), err)
        # Of the runtime tree, an instance sees the client and its own lifetime's directory.
        self.assertEqual(sorted(out.splitlines()[-2:]), sorted([CLIENT_NAME, self.instance_directory(lifetime).name]))
        # After the host's client changes, as after an om update, sessions run the new copy in the
        # same instance, where a job started before the change is still running.
        reply, code, out, err = self.session(lifetime, command=f"om && {running('routed-job')} && echo same",
                                             github=self.routing(second))
        self.assertEqual(out.split(), ["om-b", "same"], err)
        self.assertEqual(self.session(lifetime, command="env | grep -c OM_BROKER")[2], "0\n")
        self.assertEqual(len(self.instances(lifetime)), 1)

    def test_restricted_work_reads_the_routing_folder_mounted_from_its_instances_start(self):
        client, _ = self.clients()
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime)[0]["status"], "admitted")  # An instance from before the folder existed
        github = self.routing(client)
        path = Path(github["environment"]["GIT_CONFIG_VALUE_0"])
        text = path.read_text()
        (self.state / "secret").write_text("private\n")
        subprocess.run(["git", "init", "-q", self.root / "repo"], check=True)
        reply, code, out, err = self.session(lifetime, command=(
            f"git config --get credential.https://127.0.0.1:41234.helper; ls {self.routes}; "
            f"git -C {self.root / 'repo'} status --short && echo status; echo x >> {path}; "
            f"echo x > {self.routes}/new; rm -f {path}; cat {self.state}/secret"), github=github)
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertEqual(out.splitlines(), [f"!'{client}' git-credential", path.name, "status"], err)
        self.assertEqual((err.count(READ_ONLY), err.count(MISSING)), (3, 1), err)
        self.assertEqual((path.read_text(), os.listdir(self.routes)), (text, [path.name]))
        # A routed session started an instance that mounts the folder; the earlier one has none.
        self.assertEqual([item["routes"] for item in self.instances(lifetime)], [[], ["github"]])

    def test_restricted_work_reads_the_huggingface_bundle_mounted_from_its_instances_start_but_no_proof(self):
        lifetime, work = self.lifetime(), self.root / "work"
        work.mkdir()
        self.assertEqual(self.session(lifetime)[0]["status"], "admitted")  # An instance from before the folders existed
        bundle, proof = self.bundles / "ca.pem", self.proofs / ("b" * 32)
        self.bundles.mkdir(mode=0o755)
        self.proofs.mkdir(mode=0o700)
        bundle.write_text("certificates\n")
        proof.write_text("c" * 43)
        proof.chmod(0o400)
        command = (f"env | grep -E '^(HF_|SSL_CERT_FILE)' | LC_ALL=C sort; cat $SSL_CERT_FILE; cat {proof}; ls {self.proofs}; "
                   f"echo x >> {bundle}; echo x > {self.bundles}/new; rm -f {bundle}")
        for policy, target, extra in (("read_only", lifetime, {}), ("workspace", self.lifetime(), {"folders": [str(work)]})):
            with self.subTest(policy=policy):
                reply, code, out, err = self.session(target, policy, command, huggingface=huggingface(False, self.bundles, self.proofs),
                                                     **extra)
                self.assertEqual(reply["status"], "admitted", reply)
                self.assertEqual(out.splitlines(), ["HF_ENDPOINT=https://127.0.0.1:41235", "HF_TOKEN=" + "c" * 43,
                                                    f"SSL_CERT_FILE={bundle}", "certificates"], err)
                self.assertEqual((err.count(READ_ONLY), err.count(MISSING)), (3, 2), err)
                self.assertEqual((bundle.read_text(), os.listdir(self.bundles)), ("certificates\n", ["ca.pem"]))
        # The routed session started an instance that mounts the folder; an unrouted one reuses it.
        self.assertEqual(self.session(lifetime)[0]["status"], "admitted")
        self.assertEqual([item["routes"] for item in self.instances(lifetime)], [[], ["huggingface"]])

    def instance_directory(self, lifetime):
        return sandbox.runtime(self.account) / restricted.digest(lifetime)[:12]

    def test_a_client_restricted_work_could_replace_is_refused(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime)[0]["status"], "admitted")  # Core creates the persistent home
        for client in (self.home / "om", self.instance_directory(lifetime) / "om"):
            client.write_text("#!/bin/sh\n")
            client.chmod(0o755)
            reply, _, _, _ = self.session(lifetime, command="true", github=self.routing(client))
            self.assertEqual((reply["status"], reply["error"]["code"]), ("denied", "github_client_invalid"), reply)

    def test_a_second_session_sees_the_first_ones_job_and_no_other_lifetime_does(self):
        first, other = self.lifetime(), self.lifetime()
        reply, code, _, err = self.session(first, command=detached("shared-job"))
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        unrelated = subprocess.Popen(["/bin/sleep", "61.25"])
        self.addCleanup(unrelated.kill)
        self.assertTrue(self.beating(self.home / "shared-job.beat"))
        self.assertEqual(self.session(first, command=running("shared-job"))[1], 0)
        self.assertNotEqual(self.session(other, command=running("shared-job"))[1], 0)
        self.assertNotEqual(self.session(first, command=running("sleep 61.25"))[1], 0)
        self.assertEqual(len(self.instances(first)), 1)

    def test_forwarded_signals_reach_the_command_group_but_neither_detached_work_nor_the_spawner(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command=detached("kept-job"))[1], 0)
        marker = self.home / "foreground"
        for signum in (signal.SIGINT, signal.SIGTERM):
            with self.subTest(signal=signum.name):
                marker.unlink(missing_ok=True)
                # A shell waiting on a foreground child: the child is not the session's recorded process.
                process, reply = self.start(self.request(lifetime, "read_only", "exec",
                                                         f"sh -c 'echo $$ > {marker}; exec sleep 61.5'; echo after"))
                self.assertEqual(reply["status"], "admitted", reply)
                self.assertTrue(self.wait_for(marker))
                process.send_signal(signum)
                out, _ = process.communicate(timeout=20)
                self.assertEqual(process.returncode, -signum)
                self.assertNotIn(b"after", out)
                self.assertNotEqual(self.session(lifetime, command="sleep 0.3; " + running("sleep 61.5"))[1], 0)
        # Inside its PID namespace the spawner is process 1, which no signal of its own work ends.
        self.assertEqual(self.session(lifetime, command="kill -9 1; kill -TERM 1; kill -STOP 1; sleep 0.3")[0]["status"], "admitted")
        self.assertEqual(self.session(lifetime, command=running("kept-job"))[1], 0)
        self.assertTrue(self.beating(self.home / "kept-job.beat"))
        self.assertEqual(len(self.instances(lifetime)), 1)

    def test_a_lost_spawner_ends_its_instance_and_the_next_session_starts_another(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command=detached("lost-job"))[1], 0)
        process, reply = self.start(self.request(lifetime, "read_only", "exec", "sleep 61.75"))
        self.assertEqual(reply["status"], "admitted", reply)
        self.kill(lifetime)
        self.assertEqual(process.wait(timeout=20), 255)  # That session's exit is unknown.
        for stream in (process.stdin, process.stdout, process.stderr):
            stream.close()
        reply, code, out, _ = self.session(lifetime, command=f"{running('lost-job')}; echo job=$?")
        self.assertEqual((reply["status"], out), ("admitted", "job=1\n"))  # The instance ended with its spawner.
        self.assertEqual(len(self.instances(lifetime)), 2)

    def test_an_instance_whose_socket_its_own_work_removed_or_replaced_is_ended_and_another_starts(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command=detached("socket-job"))[1], 0)
        socket_path = self.instance_directory(lifetime) / "spawner"
        replace = ("import socket, sys, time; s = socket.socket(socket.AF_UNIX); s.bind(sys.argv[1]); s.listen(1); "
                   "time.sleep(60)")
        for count, command in ((2, f"rm {socket_path}"), (3, f"rm {socket_path}; mkdir {socket_path}"),
                               (4, f"rm -r {socket_path}; setsid python3 -c {shlex.quote(replace)} {socket_path} "
                                   "</dev/null >/dev/null 2>&1 & sleep 0.5")):
            with self.subTest(command=command):
                self.assertEqual(self.session(lifetime, command=command)[1], 0)
                reply, _, out, _ = self.session(lifetime, command=f"{running('socket-job')}; echo job=$?")
                self.assertEqual((reply["status"], out), ("admitted", "job=1\n"), reply)
                self.assertEqual(len(self.instances(lifetime)), count)
                self.assertEqual(len(self.leftover()), 2)  # One bubblewrap and its spawner.

    def test_a_burst_of_sessions_keeps_the_lifetimes_instance_and_its_work(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime, command=detached("burst-job"))[1], 0)
        started = [self.launch(self.request(lifetime, "read_only", "exec", "true")) for _ in range(40)]
        for process, control in started:
            with control:
                control.makefile("rb").readline()
            process.communicate(timeout=60)
        reply, _, out, _ = self.session(lifetime, command=f"{running('burst-job')}; echo job=$?")
        self.assertEqual((reply["status"], out), ("admitted", "job=0\n"), reply)
        self.assertEqual(len(self.instances(lifetime)), 1)

    def test_an_instance_that_no_record_names_is_ended(self):
        folder = self.root / "folder"
        folder.mkdir()
        for name, prelude in (
                ("lifetime", "from openmachine_access import sessions as _s\n"
                             "def _save(self, record): raise OSError(28, 'No space left on device')\n_s.Lifetime.save = _save\n"),
                ("user", "from openmachine_access.linux import sessions as _l\n_save, _calls = _l.save_json, []\n"
                         "def _second(path, value):\n    _calls.append(path)\n    if len(_calls) == 2: raise OSError(28, 'full')\n"
                         "    _save(path, value)\n_l.save_json = _second\n")):
            with self.subTest(record=name):
                lifetime = self.lifetime()
                process, reply = self.start(self.request(lifetime, "workspace", "exec", "echo ran", folders=[str(folder)]),
                                            prelude)
                out, _ = process.communicate(timeout=60)
                self.assertEqual((reply["status"], out), ("denied", b""), reply)
                if name == "lifetime":
                    self.assertEqual((reply["error"]["code"], reply["error"]["effect"]), ("lifetime_unavailable", "known_no_effect"))
                deadline = time.monotonic() + 10
                while self.leftover() and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertEqual(self.leftover(), [])
        # A supervisor that dies before it has recorded the instance: the instance ends with it.
        process, reply = self.start(self.request(self.lifetime(), "workspace", "exec", "echo ran", folders=[str(folder)]),
                                    "import os, signal\nfrom openmachine_access import sessions as _s\n"
                                    "_s.Lifetime.save = lambda self, record: os.kill(os.getpid(), signal.SIGKILL)\n")
        self.assertEqual((reply, process.communicate(timeout=60)[0], process.returncode), ({}, b"", -signal.SIGKILL))
        deadline = time.monotonic() + 10
        while self.leftover() and time.monotonic() < deadline:
            time.sleep(0.05)
        self.assertEqual(self.leftover(), [])
        # A record that cannot be read removes nothing and holds no admission.
        for text in ("{", "{}", '{"instances": [1], "placeholders": []}', '{"instances": [{}], "placeholders": [1]}'):
            with self.subTest(record=text):
                (self.state / "code/sandbox.json").write_text(text)
                lifetime = self.lifetime()
                self.assertEqual(self.session(lifetime, "workspace", "true", folders=[str(folder)])[1], 0)
                self.assertEqual(sorted(os.listdir(folder)), sorted((*sandbox.PROTECTED, sandbox.MCP)))
                self.kill(lifetime)

    def test_a_stopped_spawner_bounds_admission(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime)[1], 0)
        os.kill(self.instances(lifetime)[0]["pid"], signal.SIGSTOP)
        started = time.monotonic()
        process, reply = self.start(self.request(lifetime, "read_only", "exec", "echo ran > $HOME/ran"),
                                    "from openmachine_access import restricted as _s\n_s.ACKNOWLEDGE_SECONDS = 1\n")
        self.assertEqual(process.wait(timeout=60), 1)
        self.assertLess(time.monotonic() - started, 30)
        # A request queued at the spawner starts nothing: its command would execute only on this
        # supervisor's answer, and the supervisor is gone.
        self.assertEqual((reply["error"]["code"], reply["error"]["effect"]), ("lifetime_unavailable", "known_no_effect"))
        for stream in (process.stdin, process.stdout, process.stderr):
            stream.close()
        os.kill(self.instances(lifetime)[0]["pid"], signal.SIGCONT)
        self.assertEqual(self.session(lifetime, command="echo next")[2], "next\n")
        self.assertFalse((self.home / "ran").exists())

    def leftover(self):
        """Processes whose command line names this test's account home, as every spawner's does."""
        return subprocess.run(["pgrep", "-f", str(self.account)], capture_output=True, text=True).stdout.split()

    def test_an_instance_that_does_not_verify_is_ended_and_nothing_runs(self):
        cases = {
            # The spawner never reports that it listens.
            "never ready": ("from openmachine_access.linux import sessions as _l\n_l.SPAWNER = 'import time; time.sleep(120)'\n",
                            "lifetime_unverifiable"),
            # The self-test classifies this supervisor, which is outside, as a member.
            "self-test": ("from openmachine_access.linux import sandbox as _b\n_b.member = lambda pid, marker: True\n",
                          "lifetime_unverifiable"),
            # There is no bubblewrap to run.
            "no bubblewrap": ("from pathlib import Path as _W\nfrom openmachine_access.linux import sandbox as _b\n"
                              "_b.bubblewrap = lambda: _W('/nonexistent/bwrap')\n", "lifetime_unverifiable"),
            # The spawner is found in this supervisor's own PID namespace.
            "own namespace": ("import os\nfrom openmachine_access.linux import sandbox as _b\n_namespace = _b.namespace\n"
                              "_b.namespace = lambda pid: _namespace(os.getpid())\n", "lifetime_unverifiable"),
        }
        for name, (prelude, code) in cases.items():
            with self.subTest(case=name):
                lifetime = self.lifetime()
                started = time.monotonic()
                process, reply = self.start(self.request(lifetime, "read_only", "exec", "echo ran"),
                                            "from openmachine_access import restricted as _s\n_s.ACKNOWLEDGE_SECONDS = 1\n" + prelude)
                out, _ = process.communicate(timeout=60)
                self.assertLess(time.monotonic() - started, 30)
                self.assertEqual((reply["error"]["code"], reply["error"]["effect"], out), (code, "known_no_effect", b""))
                self.assertEqual(self.leftover(), [])
                self.assertFalse((self.state / "code" / lifetime / "record.json").exists())
                self.assertEqual(self.session(lifetime, command="echo again")[1:3], (0, "again\n"))
                self.kill(lifetime)

    def test_a_directory_swapped_for_a_link_while_the_instance_mounts_refuses_it(self):
        folder, hidden = self.root / "folder", self.account / ".ssh"
        for path in (folder / "sub/.git", folder / ".claude", hidden / ".git"):
            path.mkdir(parents=True)
        (hidden / "key").write_text("secret\n")
        # The link's target is then bound onto itself over what hides it. With / as the target that is
        # all of the machine, read-only here, where the spawner cannot even listen.
        for name, target, message in (("sub", hidden, f"mounted something else at {hidden}"), (".claude", Path("/"), "did not start")):
            with self.subTest(target=target):
                # As another instance that writes the folder can: after the search, before bubblewrap mounts.
                swap = ("import os\nfrom openmachine_access.linux import sandbox as _b\n_arguments = _b.arguments\n"
                        f"def _swapped(**given):\n    found = _arguments(**given)\n"
                        f"    os.rename({str(folder / name)!r}, {str(folder / 'moved')!r})\n"
                        f"    os.symlink({os.path.relpath(target, folder)!r}, {str(folder / name)!r})\n    return found\n"
                        "_b.arguments = _swapped\n")
                process, reply = self.start(self.request(self.lifetime(), "workspace", "exec",
                                                         f"cat {hidden}/key; echo x > {hidden}/written", folders=[str(folder)]), swap)
                out, _ = process.communicate(timeout=60)
                self.assertEqual((reply["status"], out), ("denied", b""), reply)
                self.assertEqual((reply["error"]["code"], reply["error"]["effect"]), ("lifetime_unverifiable", "known_no_effect"))
                self.assertIn(message, reply["error"]["message"])
                self.assertEqual(self.leftover(), [])
                self.assertFalse((hidden / "written").exists())
                (folder / name).unlink()
                (folder / "moved").rename(folder / name)

    def test_a_command_runs_only_once_the_supervisor_has_checked_its_own_credentials(self):
        lifetime = self.lifetime()
        self.assertEqual(self.session(lifetime)[1], 0)
        # The credentials the kernel attached name a process outside the instance: this launcher.
        prelude = "import os\nfrom openmachine_access.linux import sandbox as _b\n_b.sender = lambda ancillary: os.getpid()\n"
        process, reply = self.start(self.request(lifetime, "read_only", "exec", "touch $HOME/ran"), prelude)
        out, _ = process.communicate(timeout=60)
        self.assertEqual((reply["error"]["code"], reply["error"]["effect"], process.returncode),
                         ("lifetime_unverifiable", "known_no_effect", 1))
        self.assertEqual(self.session(lifetime, command="sleep 0.5; ls $HOME/ran")[1], 2)
        self.assertEqual(len(self.instances(lifetime)), 1)

    def test_a_changed_policy_is_refused_in_either_direction(self):
        for first, then in (("read_only", "full_access"), ("full_access", "read_only")):
            with self.subTest(first=first):
                lifetime = self.lifetime()
                self.assertEqual(self.session(lifetime, first)[1], 0)
                reply, code, out, _ = self.session(lifetime, then, "echo ran")
                self.assertEqual((reply["error"]["code"], reply["error"]["effect"], code, out),
                                 ("lifetime_changed", "known_no_effect", 1, ""))

    def test_a_changed_home_is_refused_in_either_direction(self):
        self.a_changed_home_is_refused(sandbox.home(self.account))

    def test_each_sandbox_home_is_closed_to_the_sessions_of_every_other(self):
        self.homes_are_closed(sandbox.home(self.account), as_folders=False)
        # No folder opens another home: the rule refuses every one under a hidden entry of the account home.
        reply = self.session(self.lifetime(), "workspace", folders=[str(sandbox.home(self.account) / "home")], home="a" * 32)[0]
        self.assertEqual((reply["status"], reply["error"]["code"]), ("denied", "folder_protected"), reply)

    def test_sessions_read_the_accounts_skills_and_cannot_change_them(self):
        self.skills_are_read_and_not_changed(self.account, self.home, READ_ONLY)

    @unittest.skipUnless(shutil.which("go"), "builds om with Go")
    def test_om_memory_export_serves_read_only_and_workspace_sessions(self):
        self.memory_export_serves()

    def test_a_home_keeps_its_own_skills_and_gains_none_through_a_link(self):
        self.a_home_keeps_its_own_skills(self.account, self.home)

    def test_workspace_writes_only_its_folders_and_starts_in_the_first(self):
        code, notes, outside = self.root / "code", self.root / "notes", self.root / "outside"
        for path in (notes, outside):
            path.mkdir()
            (path / "file.txt").write_text(path.name + "\n")
        self.repository(code)
        # A registered worktree of a folder's repository is writable although no folder holds it; one in
        # a place the folder rule refuses is not.
        linked, hidden = self.root / "code-linked", self.account / ".worktrees/linked"
        hidden.parent.mkdir()
        for name, path in (("linked", linked), ("hidden", hidden)):
            subprocess.run([*GIT, "-C", str(code), "worktree", "add", "-q", "-b", name, str(path)], check=True, capture_output=True)
        (code / ".claude").mkdir()
        (code / ".claude/settings.json").write_text("{}\n")
        (notes / ".mcp.json").write_text("{}\n")
        folders = [str(code), str(notes)]
        lifetime = self.lifetime()
        reply, code_, out, err = self.session(lifetime, "workspace", (
            f"pwd; echo w >> {code}/file.txt && echo w >> {notes}/file.txt && echo w > {linked}/new.txt && echo wrote; "
            f"cat {outside}/file.txt; mkdir -p $HOME/.claude && echo .mcp > $HOME/.mcp.json && echo home-ok; "
            f"cd {code} && git status --short && git log --oneline | wc -l"), folders=folders)
        self.assertEqual((reply["status"], code_), ("admitted", 0), err)
        self.assertEqual(out.split(), [str(code), "wrote", "outside", "home-ok", "M", "file.txt", "??", ".claude/", "??", ".mcp.json",
                                       "1"])
        # Outside the folders, and on the names the owner's tools later run, existing or not, every write is refused.
        self.refused(lifetime, [
            f"echo x >> {outside}/file.txt", f"echo x > {hidden}/new.txt", f"echo x >> {code}/.claude/settings.json",
            f"rm -r {code}/.claude", f"mv {code}/.claude {code}/claude", f"mkdir {code}/.vscode/x", f"rmdir {code}/.vscode",
            f"mv {code}/.vscode {code}/vscode", f"echo x > {notes}/.idea/x", f"mkdir {notes}/.codex/x",
            f"touch {notes}/.agents/x", f"touch {notes}/.cursor/x", f"touch {notes}/.gemini/x", f"touch {code}/.husky/pre-commit",
            f"echo x > {notes}/.mcp.json", f"rm {notes}/.mcp.json", f"mv {notes}/file.txt {notes}/.mcp.json",
            f"echo x > {code}/.mcp.json", f"rm {code}/.mcp.json", f"mv {linked}/file.txt {linked}/.mcp.json",
            f"touch {linked}/.claude/x", f"mv {code} {self.root}/moved"], folders)
        self.assertEqual((outside / "file.txt").read_text(), "outside\n")
        self.assertEqual((code / ".claude/settings.json").read_text(), "{}\n")
        self.assertEqual((notes / ".mcp.json").read_text(), "{}\n")
        for root in (code, linked):  # Where none was, a placeholder holds the name.
            self.assertEqual((root / ".mcp.json").read_bytes(), EMPTY_MCP)
        for root in (code, notes, linked):
            for name in sandbox.PROTECTED:
                self.assertEqual(os.listdir(root / name), ["settings.json"] if (root, name) == (code, ".claude") else [])
        # A lifetime keeps the folders it started with.
        reply, code_, out, _ = self.session(lifetime, "workspace", "echo ran", folders=[str(code)])
        self.assertEqual((reply["error"]["code"], code_, out), ("lifetime_changed", 1, ""))
        # Each admission re-checks the folders: a renamed one is refused before anything runs.
        notes.rename(self.root / "moved")
        reply, code_, out, _ = self.session(lifetime, "workspace", "echo ran", folders=folders)
        self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], code_, out),
                         ("denied", "folder_missing", "known_no_effect", 1, ""))
        self.assertIn(str(notes), reply["error"]["message"])
        self.assertIn("Console", reply["error"]["message"])

    def snapshot(self, *paths):
        return [(str(path), path.is_symlink(), path.is_file() and path.read_bytes())
                for root in paths for path in sorted(root.rglob("*"))]

    def test_git_directories_are_read_only_and_stay_where_they_are(self):
        """Unsandboxed Git later trusts every .git entry, so none in a writable path changes, moves or is replaced."""
        full, plain, source = self.root / "full", self.root / "plain", self.root / "source"
        nested, inner, deep = full / "vendor/lib", plain / "a/inner", plain / "1/2/3/deep"
        for path, name in ((full, "file.txt"), (nested, "lib.txt"), (inner, "file.txt"), (deep, "file.txt"), (source, "file.txt")):
            self.repository(path, name)
        subprocess.run([*GIT, "-C", str(full), "submodule", "add", "-q", str(source), "ext"], check=True, capture_output=True)
        subprocess.run([*GIT, "-C", str(full), "commit", "-q", "-m", "Submodule"], check=True)
        linked = self.root / "linked"
        subprocess.run([*GIT, "-C", str(full), "worktree", "add", "-q", "-b", "linked", str(linked)], check=True, capture_output=True)
        entries = [full / ".git", nested / ".git", inner / ".git", deep / ".git", full / "ext/.git", linked / ".git"]
        before = self.snapshot(*(path for path in entries if path.is_dir())) + [path.read_bytes() for path in entries if path.is_file()]
        folders = [str(full), str(plain)]
        lifetime = self.lifetime()
        self.refused(lifetime, [
            # Nothing in a Git directory is written, a repository's, a nested one's or one in a folder that is none.
            f"echo x > {full}/.git/hooks/pre-commit", f"echo '[core]' >> {full}/.git/config", f"rm {full}/.git/HEAD",
            f"echo x > {full}/.git/config.worktree", f"echo /tmp > {full}/.git/worktrees/linked/commondir",
            f"echo '[core]' >> {full}/.git/modules/ext/config", f"echo x > {nested}/.git/hooks/pre-commit",
            f"echo x > {inner}/.git/hooks/pre-commit", f"echo x > {deep}/.git/hooks/pre-commit",
            # A .git that is a file, a submodule's or a worktree's, is not rewritten or removed.
            f"echo 'gitdir: /tmp/x' > {full}/ext/.git", f"rm {full}/ext/.git", f"echo 'gitdir: /tmp/x' > {linked}/.git",
            # No .git, nor any directory between it and its folder, is renamed, removed or replaced.
            f"mv {full}/.git {full}/.git-old", f"mv {nested}/.git {nested}/.git-old", f"rm -rf {nested}/.git",
            f"mv {nested} {full}/vendor/moved", f"mv {full}/vendor {full}/moved", f"mv {full}/ext {full}/moved",
            f"mv {inner} {plain}/a/moved", f"mv {plain}/a {plain}/moved", f"mv {plain}/1/2 {plain}/1/moved",
            f"rm -rf {plain}/a", f"mv {full} {self.root}/moved",
            # So Git records nothing: no commit, staging, configuration or worktree.
            f"cd {full} && git add file.txt", f"cd {full} && git commit -q --allow-empty -m refused",
            f"cd {full} && git config user.name refused", f"cd {full} && git worktree add -q {plain}/worktree",
            f"cd {linked} && git commit -q --allow-empty -m refused", f"cd {nested} && git commit -q --allow-empty -m refused",
        ], folders, expected=(READ_ONLY, "Device or resource busy", "Invalid cross-device link"))
        self.assertEqual(self.snapshot(*(path for path in entries if path.is_dir()))
                         + [path.read_bytes() for path in entries if path.is_file()], before)
        self.assertFalse(any(os.path.lexists(path) for path in (
            full / ".git-old", nested / ".git-old", full / "moved", full / "vendor/moved", plain / "moved", plain / "a/moved",
            plain / "1/moved", plain / "worktree", self.root / "moved")))
        # Working trees stay writable and Git still reads.
        reply, code, out, err = self.session(lifetime, "workspace", (
            f"cd {full} && echo edit >> file.txt && echo edit >> vendor/lib/lib.txt && echo edit >> ext/file.txt && "
            f"echo edit >> {linked}/file.txt && git status --short && git diff --stat | tail -1 && git log --oneline | wc -l && "
            f"git -C {linked} status --short"), folders=folders)
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertIn(" M file.txt", out)
        self.assertIn("2 files changed", out)
        subprocess.run([*GIT, "-C", str(full), "fsck", "--strict"], check=True, capture_output=True)

    def test_what_cannot_be_searched_or_reserved_now_is_not_writable_later(self):
        # The folder's owner can restore a mode, and so can its restricted work wherever it writes.
        searched, reserved = self.root / "searched", self.root / "reserved"
        self.repository(searched / "locked/repo")
        reserved.mkdir()
        for path, mode in ((searched / "locked", 0o000), (reserved, 0o555)):
            path.chmod(mode)
            self.addCleanup(path.chmod, 0o755)
        hook = searched / "locked/repo/.git/hooks/pre-commit"
        reply, code, _, err = self.session(self.lifetime(), "workspace", f"chmod 755 {searched}/locked; echo x > {hook}",
                                           folders=[str(searched)])
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertNotEqual(code, 0, err)
        reply, _, _, _ = self.session(self.lifetime(), "workspace", f"chmod 755 {reserved}; mkdir {reserved}/.claude; "
                                      f"echo x > {reserved}/.claude/settings.json", folders=[str(reserved)])
        if os.getuid():  # Root creates the placeholders whatever the mode.
            self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"]),
                             ("denied", "scope_unsupported", "known_no_effect"), reply)
            self.assertIn(str(reserved), reply["error"]["message"])
        for path in (searched / "locked", reserved):
            path.chmod(0o755)
        self.assertFalse(hook.exists())
        self.assertFalse((reserved / ".claude/settings.json").exists())

    def placeholders(self):
        return sorted(json.loads((self.state / "code/sandbox.json").read_text())["placeholders"])

    def test_placeholders_exist_while_an_instance_lives_and_only_inert_ones_are_removed(self):
        folder, other, linked = self.root / "folder", self.root / "other", self.root / "linked"
        replaced, untouched = self.root / "replaced", self.root / "untouched"
        roots = folder, other, linked, replaced, untouched
        for root in roots:
            root.mkdir()
        (folder / ".idea").mkdir()  # The owner's own, and empty.
        made = sorted(str(root / name) for root in roots for name in (*sandbox.PROTECTED, sandbox.MCP)
                      if (root, name) != (folder, ".idea"))
        folders = list(map(str, roots))
        # A record an earlier build wrote may also name directories it made in the account home.
        (self.state / "code").mkdir(mode=0o700)
        (self.state / "code/sandbox.json").write_text(json.dumps({"instances": [], "placeholders": [],
                                                                  "home_placeholders": {str(self.account / ".ssh"): [0, 0, 0, 0]}}))
        first, second, third = self.lifetime(), self.lifetime(), self.lifetime()
        self.assertEqual(self.session(first, "workspace", "true", folders=folders)[1], 0)
        self.assertEqual(self.placeholders(), made)
        self.assertNotIn("home_placeholders", json.loads((self.state / "code/sandbox.json").read_text()))
        self.assertTrue(all(Path(path).read_bytes() == EMPTY_MCP if path.endswith(sandbox.MCP)
                            else os.listdir(path) == [] for path in made))
        # Another lifetime's instance mounts over the same directories, so none goes while it lives.
        self.assertEqual(self.session(second, "workspace", "true", folders=folders)[1], 0)
        self.kill(first)
        self.assertEqual(self.session(third, command="true")[1], 0)
        self.assertEqual(self.placeholders(), made)
        self.assertTrue(all(os.path.isdir(path) != path.endswith(sandbox.MCP) for path in made))
        self.refused(second, [f"mkdir {folder}/.vscode/x", f"rmdir {folder}/.husky", f"echo x > {folder}/.mcp.json",
                              f"rm {other}/.mcp.json"], folders)
        # Once no instance lives, the next one to start removes those still as made, and keeps what the owner changed.
        (folder / ".vscode/settings.json").write_text("{}\n")
        (folder / ".mcp.json").write_text('{"mcpServers": {"owner": {"command": "true"}}}\n')
        self.kill(second)
        self.kill(third)
        # Nor is what replaced a placeholder read through: a FIFO, which would block, or a link.
        target = self.root / "target.json"
        target.write_bytes(EMPTY_MCP)
        # A host save can replace the placeholder with a real config with exactly the same bytes.
        (replaced / "save").write_bytes(EMPTY_MCP)
        (replaced / "save").replace(replaced / ".mcp.json")
        (other / ".mcp.json").unlink()
        os.mkfifo(other / ".mcp.json")
        (linked / ".mcp.json").unlink()
        (linked / ".mcp.json").symlink_to(target)
        self.assertEqual(self.session(self.lifetime(), command="true")[1], 0)
        self.assertEqual(self.placeholders(), [])
        self.assertEqual(sorted(os.listdir(folder)), [".idea", ".mcp.json", ".vscode"])
        self.assertEqual((os.listdir(other), os.listdir(linked)), ([".mcp.json"], [".mcp.json"]))
        self.assertTrue(stat.S_ISFIFO((other / ".mcp.json").lstat().st_mode) and (linked / ".mcp.json").is_symlink())
        self.assertEqual(target.read_bytes(), EMPTY_MCP)
        self.assertEqual((replaced / ".mcp.json").read_bytes(), EMPTY_MCP)
        self.assertEqual(os.listdir(untouched), [])

    def test_a_folder_that_cannot_be_protected_is_refused(self):
        large, linked, target, many = (self.root / name for name in ("large", "linked", "target", "many"))
        for path in (large, linked, target, many):
            path.mkdir()
        for index in range(6):
            (large / f"file-{index}").write_text("x\n")
        (linked / ".claude").symlink_to(target)
        small = "from openmachine_access.linux import sandbox as _b\n_b.MAX_ENTRIES = 5\n"
        self.repository(many / "one")
        self.repository(many / "two")
        few = "from openmachine_access.linux import sandbox as _b\n_b.MAX_REPOSITORIES = 1\n"
        mounts = "from openmachine_access.linux import sandbox as _b\n_b.MAX_PROTECTION = 5\n"
        for folder, prelude, code in ((large, small, "folder_too_large"), (many, few, "folder_too_large"),
                                      (many, mounts, "folder_too_large"), (linked, "", "scope_unsupported")):
            with self.subTest(code=code):
                process, reply = self.start(self.request(self.lifetime(), "workspace", "exec", "echo ran", folders=[str(folder)]),
                                            prelude)
                out, _ = process.communicate(timeout=60)
                self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], out),
                                 ("denied", code, "known_no_effect", b""))
                self.assertIn(str(folder), reply["error"]["message"])
                self.assertIn("Console", reply["error"]["message"])
                self.assertEqual(self.leftover(), [])
        self.assertEqual(os.listdir(target), [])
        # A start that was refused leaves no placeholder behind.
        self.assertEqual((os.listdir(linked), sorted(os.listdir(many))), ([".claude"], ["one", "two"]))
        # A worktree that needs a longer search than a folder may is not granted; its folder still is.
        code, wide = self.root / "code", self.root / "wide"
        self.repository(code)
        subprocess.run([*GIT, "-C", str(code), "worktree", "add", "-q", "-b", "wide", str(wide)], check=True, capture_output=True)
        for index in range(6):
            (wide / f"file-{index}").write_text("x\n")
        process, reply = self.start(self.request(self.lifetime(), "workspace", "exec", f"echo x > {code}/new && echo x > {wide}/new",
                                                 folders=[str(code)]), small)
        _, err = process.communicate(timeout=60)
        self.assertEqual((reply["status"], process.returncode), ("admitted", 1), err)
        self.assertTrue((code / "new").exists())
        self.assertFalse((wide / "new").exists())
        # Nor is a worktree with a link at a protected name.
        linked_worktree = self.root / "linked-worktree"
        subprocess.run([*GIT, "-C", str(code), "worktree", "add", "-q", "-b", "linked", str(linked_worktree)], check=True,
                       capture_output=True)
        (linked_worktree / ".claude").symlink_to(target)
        reply, status, _, err = self.session(self.lifetime(), "workspace", f"echo x > {code}/more && echo x > {linked_worktree}/new",
                                             folders=[str(code)])
        self.assertEqual((reply["status"], status), ("admitted", 1), err)
        self.assertTrue((code / "more").exists())
        self.assertFalse((linked_worktree / "new").exists())

    def test_terminal_loss_leaves_nohup_work_running(self):
        lifetime = self.lifetime()
        beat = self.home / "pty.beat"
        reply, process, master, output = self.terminal(lifetime, (
            f"test -t 0 && echo TERMINAL; nohup sh -c 'while :; do date > {beat}; sleep 0.2; done' >/dev/null 2>&1 & "
            "sleep 1; echo MARK-$((40+2))\n"), "MARK-42")
        self.assertEqual(reply["status"], "admitted", reply)
        self.assertIn("TERMINAL", output)
        os.close(master)  # PTY loss: the shell gets SIGHUP, the nohup job keeps running.
        process.wait(timeout=20)
        self.assertTrue(self.beating(beat))

    @unittest.skipUnless(shutil.which("tmux"), "tmux is not installed")
    def test_real_tmux_survives_sessions_in_its_lifetime(self):
        lifetime = self.lifetime()
        reply, code, _, err = self.session(lifetime, command="tmux new-session -d -s om 'while :; do date > $HOME/tmux.beat; sleep 0.2; done'")
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertTrue(self.beating(self.home / "tmux.beat"))
        self.assertIn("om", self.session(lifetime, command="tmux ls")[2])
        self.assertNotEqual(self.session(self.lifetime(), command="tmux ls")[1], 0)

    @unittest.skipUnless(shutil.which("sftp") and any(os.access(path, os.X_OK) for path in sessions.SFTP_SERVERS),
                         "requires the OpenSSH sftp client and server")
    def test_sftp_runs_the_server_inside_the_sandbox(self):
        upload, download = self.root / "upload.txt", self.root / "download.txt"
        upload.write_text("payload\n")
        result = self.sftp(self.request(self.lifetime(), "read_only", "sftp"),
                           f"put {upload} up.txt\nget up.txt {download}\n-put {upload} {self.root}/escape.txt\n")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(download.read_text(), "payload\n")
        self.assertFalse((self.root / "escape.txt").exists())


@unittest.skipUnless(sys.platform == "linux", "the bubblewrap probe runs on Linux")
class UnavailableSandboxTests(SessionFixture, unittest.TestCase):
    def test_a_machine_where_no_bubblewrap_builds_the_sandbox_refuses_restricted_sessions(self):
        # Neither the system's bubblewrap nor a payload's copy exists.
        prelude = ("import sys\nfrom pathlib import Path as _P\nfrom openmachine_access.linux import sandbox as _b\n"
                   f"_b.SYSTEM_BWRAP = _P('/bin/false')\nsys.base_prefix = {str(self.root / 'python')!r}\n")
        reported = json.loads(subprocess.run(self.command("capabilities", prelude=prelude), capture_output=True, check=True).stdout)
        self.assertEqual(reported["policies"], {"full_access": "available", "read_only": "sandbox_unavailable",
                                                "workspace": "sandbox_unavailable"})
        self.assertNotIn("github_client", reported)
        for policy, extra in (("read_only", {}), ("workspace", {"folders": [str(self.root)]})):
            process, reply = self.start(self.request(self.lifetime(), policy, "exec", "echo ran", **extra), prelude)
            out, _ = process.communicate(timeout=60)
            self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], out),
                             ("denied", "scope_unsupported", "known_no_effect", b""))
            self.assertIn("bubblewrap", reply["error"]["message"])
        self.assertEqual(self.session(self.lifetime(), "full_access", "echo ran")[2], "ran\n")
