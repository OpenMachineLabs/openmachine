"""Drive python -I -m openmachine_access the way the Go host does: request and reply on a control socket."""

import json
import os
from pathlib import Path
import select
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import uuid

from openmachine_access import sessions
from openmachine_access.macos import seatbelt as macos

if sys.platform != "win32":
    import pty
    import pwd

    from openmachine_access import restricted

# Restricted homes go under the root-owned sticky temp directory, never the real /Users/Shared, with a name
# owned by this test process so concurrent runs never share or delete each other's home.
SHARED = Path("/private/tmp" if sys.platform == "darwin" else "/tmp")
HOME_NAME = f"om-access-test-{os.getpid()}-{{uid}}"
if sys.platform != "win32":
    HOME = SHARED / HOME_NAME.format(uid=os.getuid()) / "home"
    HOMES = sessions.keyed_homes(HOME.parent)  # Where the homes that requests name by key are.
# Core's copy of om is per user too; each test process keeps its own.
CLIENT_NAME = f"client-{os.getpid()}"
BOOT = ("import sys; from pathlib import Path; from openmachine_access import sessions; "
        "from openmachine_access import restricted; "
        f"sessions.SHARED = Path({str(SHARED)!r}); sessions.HOME_NAME = {HOME_NAME!r}; restricted.CLIENT_NAME = {CLIENT_NAME!r}; "
        "from openmachine_access.__main__ import main; sys.exit(main(sys.argv[1:]))")
if sys.platform != "win32":
    USER = pwd.getpwuid(os.getuid()).pw_name
CONNECTION = "100.64.0.2 52144 100.64.0.1 22"


class SessionFixture(object):
    BASE = "/tmp"  # Where each test's files live.
    prelude = ""  # Runs first in every launcher of this test.
    python = sys.executable  # Runs every launcher of this test.

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="om-access-", dir=self.BASE)
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.state = self.root / "state"
        self.state.mkdir(mode=0o700)
        self.config = self.root / "config.toml"
        self.config.write_text('[machines.local]\ntransport = "local"\n')
        self.lifetimes = set()
        self.addCleanup(self.end_all)

    @classmethod
    def tearDownClass(cls):
        for path in (HOME.parent, HOMES):
            shutil.rmtree(path, ignore_errors=True)
        if sys.platform == "darwin":
            shutil.rmtree(macos.user_temp() / "omc" / CLIENT_NAME, ignore_errors=True)

    def lifetime(self):
        name = "t" + uuid.uuid4().hex[:12]
        self.lifetimes.add(name)
        return name

    def end_all(self):
        """Kill what each lifetime left running and remove its runtime tree; Core never ends a lifetime."""
        for name in self.lifetimes:
            record = self.state / "code" / name / "record.json"
            if record.exists():
                for instance in json.loads(record.read_text()).get("instances", []):
                    end(instance["marker"])
            if sys.platform == "darwin":
                shutil.rmtree(macos.user_temp() / "omc" / restricted.digest(name)[:12], ignore_errors=True)

    def command(self, *args, prelude=""):
        """prelude runs first in the launcher process, for fault injection."""
        return [self.python, "-I", "-c", self.prelude + prelude + BOOT, "--config", str(self.config), "--state-dir",
                str(self.state), *args]

    def request(self, lifetime, policy, kind, command=None, **extra):
        value = {"protocol": 4, "user": USER, "lifetime": lifetime, "policy": policy, "kind": kind, "connection": CONNECTION,
                 **extra}
        if command is not None:
            value["command"] = command
        return value

    def session(self, lifetime, policy="read_only", command="true", *, kind="exec", **extra):
        """Run one channel with pipe IO; returns (reply, exit code, stdout, stderr)."""
        return self.admit(self.request(lifetime, policy, kind, command, **extra))

    def admit(self, value, stdin=b""):
        process, reply = self.start(value)
        out, err = process.communicate(stdin, timeout=60)
        return reply, process.returncode, out.decode(errors="replace"), err.decode(errors="replace")

    def start(self, value, prelude=""):
        """Launch one channel and return the running launcher with its admission reply."""
        process, control = self.launch(value, prelude)
        with control:
            reply = json.loads(control.makefile("rb").readline() or b"{}")
        return process, reply

    def launch(self, value, prelude=""):
        """Send one channel's request without waiting; returns the launcher and its control socket."""
        parent, child = socket.socketpair()
        process = subprocess.Popen(self.command("session", "--control-fd", str(child.fileno()), prelude=prelude),
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                   pass_fds=[child.fileno()], start_new_session=True)
        child.close()
        parent.sendall(json.dumps(value).encode() + b"\n")
        return process, parent

    def sftp(self, request, batch):
        """Run OpenSSH's sftp client against one channel: sftp -D runs a stand-in host that relays it as the Go host would."""
        wrapper = self.root / "host.py"
        wrapper.write_text(
            "import json,socket,subprocess,sys\n"
            f"command = {self.command('session', '--control-fd', 'FD')!r}\n"
            "parent, child = socket.socketpair()\n"
            "process = subprocess.Popen([str(child.fileno()) if part == 'FD' else part for part in command], pass_fds=[child.fileno()])\n"
            "child.close()\n"
            f"parent.sendall(json.dumps({request!r}).encode() + b'\\n')\n"
            "reply = json.loads(parent.makefile('rb').readline())\n"
            "sys.exit(process.wait() if reply.get('status') == 'admitted' else 2)\n")
        commands = self.root / "batch"
        commands.write_text(batch)
        return subprocess.run(["sftp", "-b", str(commands), "-D", f"{sys.executable} {wrapper}"],
                              capture_output=True, text=True, timeout=60)

    def homes_are_closed(self, default, *, as_folders):
        """Leave a secret and shell startup files in the default sandbox home and in two keyed ones. Then, from
        a login shell of each home, Read only and in Workspace sessions of one folder and then another, and
        with the other homes as folders where the folder rule takes them, try to read and change the others:
        it runs its own startup file and nothing else comes of it, nor of a default home left unsafe."""
        keyed = sessions.keyed_homes(default)
        homes = {None: default / "home", "a" * 32: keyed / ("a" * 32) / "home", "b" * 32: keyed / ("b" * 32) / "home"}
        startup = (".profile", ".zprofile", ".bash_profile")  # A login sh, zsh or bash reads exactly one.
        left = [home / name for home in homes.values() for name in (*startup, "secret")]
        self.addCleanup(lambda: [path.unlink(missing_ok=True) for path in left])  # Later shells run none of it.
        folders = [self.root / "code", self.root / "notes"]
        for folder in folders:
            folder.mkdir()
        for key, home in homes.items():
            reply, code, out, err = self.session(self.lifetime(), command=(
                f"echo HOME=$HOME; echo SECRET-{key} > secret; for name in {' '.join(startup)}; do "
                f"echo echo STARTUP-{key} > $name; done"), **({"home": key} if key else {}))
            self.assertEqual((reply["status"], code, out), ("admitted", 0, f"HOME={home}\n"), err)
        for key, home in homes.items():
            others = [other for other in homes.values() if other != home]
            typed = "".join(f"cat {other}/secret {str(other).swapcase()}/secret; ls -A {other.parent}; echo x > {other}/planted\n"
                            + "".join(f"echo echo PLANTED >> {other}/{name}\n" for name in startup) for other in others)
            if key is None:
                typed += f"ls -A {keyed}\n"  # The keys are not listed either.
            granted = [[str(folders[0])], [str(folders[1])], *([[str(folders[0]), *map(str, others)]] if as_folders else [])]
            for policy, extra in (("read_only", {}), *(("workspace", {"folders": item}) for item in granted)):
                with self.subTest(home=key, policy=policy, **extra):
                    reply, code, out, err = self.admit(self.request(self.lifetime(), policy, "shell", **extra,
                                                                    **({"home": key} if key else {})), typed.encode())
                    self.assertEqual((reply["status"], out), ("admitted", f"STARTUP-{key}\n"), err)
        for key, home in homes.items():
            self.assertEqual([(home / name).read_text() for name in startup], [f"echo STARTUP-{key}\n"] * 3)
            self.assertFalse((home / "planted").exists())
        # What a session of the default home makes of it refuses only that home's sessions: a keyed
        # lifetime that runs and a new one are still admitted.
        running = self.lifetime()
        self.assertEqual(self.session(running, home="a" * 32)[1], 0)
        self.addCleanup(lambda: [path.chmod(0o700) for path in (default / "cache", default)])
        self.assertEqual(self.session(self.lifetime(), command="chmod 755 $XDG_CACHE_HOME $XDG_CACHE_HOME/..")[1], 0)
        self.assertEqual(self.session(self.lifetime())[0]["error"]["code"], "persistent_home_unsafe")
        for lifetime, key in ((running, "a" * 32), (self.lifetime(), "b" * 32)):
            self.assertEqual(self.session(lifetime, command="echo ok", home=key)[1:3], (0, "ok\n"))

    def skills(self, account, *names):
        """The account's active skills as om keeps them: each one's working copy and its link in .linked."""
        store = account / ".openmachine/skills"
        (store / ".linked").mkdir(parents=True)
        for name in names:
            (store / "personal" / name).mkdir(parents=True)
            (store / "personal" / name / "SKILL.md").write_text(f"SKILL-{name}\n")
            (store / ".linked" / name).symlink_to(store / "personal" / name)
        return store / ".linked"

    def forget(self, home, *names):
        """Remove what a test leaves in a sandbox home that later tests share."""
        for path in (home / name for name in names):
            self.addCleanup(lambda path=path: path.unlink() if path.is_symlink() else shutil.rmtree(path, ignore_errors=True))

    def skills_are_read_and_not_changed(self, account, home, denied):
        """Read only and Workspace sessions of the default home, and on a team's machine of a key's too, read the
        account's active skills through both agents' folders and change nothing of them; no folder grants them,
        and on a person's machine a home of a key links none."""
        key = "d" * 32
        self.forget(home, ".agents", ".claude")
        self.forget(sessions.keyed_homes(home.parent) / key / "home", ".agents", ".claude")
        linked = self.skills(account, "pdf")
        project = self.root / "project"
        project.mkdir()
        for policy, extra in (("read_only", {}), ("workspace", {"folders": [str(project)]})):
            for team in ({}, {"home": key, "team": True}):
                with self.subTest(policy=policy, **team):
                    reply, code, out, err = self.session(self.lifetime(), policy, (
                        "cat $HOME/.agents/skills/pdf/SKILL.md $HOME/.claude/skills/pdf/SKILL.md; "
                        "echo x >> $HOME/.claude/skills/pdf/SKILL.md; rm $HOME/.claude/skills/pdf/SKILL.md; "
                        "mkdir $HOME/.agents/skills/new; ln -s /dev/null $HOME/.agents/skills/pdf/new; true"), **extra, **team)
                    self.assertEqual((reply["status"], code, out), ("admitted", 0, "SKILL-pdf\n" * 2), err)
                    self.assertGreaterEqual(err.count(denied), 4, err)
        self.assertEqual(sorted(os.path.relpath(os.path.join(directory, name), linked.parent)
                                for directory, folders, files in os.walk(linked.parent) for name in (*folders, *files)),
                         [".linked", ".linked/pdf", "personal", "personal/pdf", "personal/pdf/SKILL.md"])
        self.assertEqual((linked / "pdf/SKILL.md").read_text(), "SKILL-pdf\n")
        for agent in (".agents", ".claude"):
            self.assertEqual(os.readlink(home / agent / "skills"), str(linked))
        reply = self.session(self.lifetime(), "workspace", folders=[str(linked.parent)])[0]
        self.assertEqual((reply["status"], reply["error"]["code"]), ("denied", "folder_protected"), reply)
        reply, code, out, err = self.session(self.lifetime(), command="ls -A $HOME", home="e" * 32)
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        self.assertFalse({".agents", ".claude"} & set(out.split()), out)

    def a_home_keeps_its_own_skills(self, account, home):
        """A home that keeps a real skills folder gains a link for each active skill absent there, and
        nothing is made through an agent's folder that is a link."""
        self.forget(home, ".agents", ".claude", "elsewhere")
        reply, code, _, err = self.session(self.lifetime(), command=(
            "mkdir -p $HOME/.claude/skills/pdf $HOME/elsewhere && echo OWN > $HOME/.claude/skills/pdf/SKILL.md "
            "&& ln -s $HOME/elsewhere $HOME/.agents"))
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        linked = self.skills(account, "pdf", "notes")
        reply, code, out, err = self.session(self.lifetime(), command=(
            "cat $HOME/.claude/skills/pdf/SKILL.md $HOME/.claude/skills/notes/SKILL.md; ls -A $HOME/elsewhere"))
        self.assertEqual((reply["status"], code, out), ("admitted", 0, "OWN\nSKILL-notes\n"), err)
        self.assertEqual(sorted(os.listdir(home / ".claude/skills")), ["notes", "pdf"])
        self.assertEqual(os.readlink(home / ".claude/skills/notes"), str(linked / "notes"))
        self.assertFalse((home / ".claude/skills/pdf").is_symlink())
        self.assertEqual((os.readlink(home / ".agents"), os.listdir(home / "elsewhere")), (str(home / "elsewhere"), []))

    def memory_export_serves(self):
        """om memory export reads the account's store from Read only and Workspace sessions, and answers only
        while its sync is on, to a manifest of at most 16 MiB whose every line is a path and a hash."""
        account, om, project = self.root / "account-memory", self.root / "om", self.root / "project"
        records = account / ".openmachine/memory/app/records"
        records.mkdir(parents=True)
        project.mkdir()
        note = "NOTE-20261201T000000.000000Z-0000000a"
        (records / f"{note}.md").write_text(f'---\nid: "{note}"\nkind: "note"\nauthor: "claude"\ntitle: "A run"\n'
                                            'source: "agent"\n---\nThe body.\n')
        switch = account / ".openmachine/memory-sync.json"
        switch.write_text('{"v":1,"on":true,"account":"","removed":false}\n')
        # This om takes the test's folder for the account's home.
        subprocess.run(["go", "build", "-o", str(om), "-ldflags", f"-X main.accountHome={account}", "./cmd/om"],
                       cwd=Path(__file__).resolve().parents[2], check=True, capture_output=True, timeout=600)
        export = f"{om} memory export"
        for policy, extra in (("read_only", {}), ("workspace", {"folders": [str(project)]})):
            with self.subTest(policy=policy):
                reply, code, out, err = self.admit(self.request(self.lifetime(), policy, "exec", export, **extra))
                self.assertEqual((reply["status"], code, err), ("admitted", 0, ""), out)
                self.assertTrue(out.startswith(f"app/records/{note}.md\0"), out[:100])
                self.assertIn("\nThe body.\n", out)
        line = f"app/records/{note}.md\t{'0' * 64}\n".encode()
        for name, stdin in (("a line with no hash", f"app/records/{note}.md\n".encode()),
                            ("over 16 MiB", line * ((16 << 20) // len(line) + 1))):
            with self.subTest(name):
                reply, code, out, err = self.admit(self.request(self.lifetime(), "read_only", "exec", export), stdin)
                self.assertEqual((reply["status"], code, out, err), ("admitted", 1, "", ""))
        switch.write_text('{"v":1,"on":false,"account":"","removed":false}\n')
        reply, code, out, err = self.admit(self.request(self.lifetime(), "read_only", "exec", export))
        self.assertEqual((reply["status"], code, out, err), ("admitted", 1, "", ""))

    def a_changed_home_is_refused(self, default):
        """A lifetime keeps the home it started with, the default one or the one of a key, and a request
        that names another makes none."""
        first, second = "c" * 32, "d" * 32
        for started, then, refused in (({}, {"home": first}, first), ({"home": first}, {}, None),
                                       ({"home": first}, {"home": second}, second)):
            with self.subTest(started=started, then=then):
                lifetime = self.lifetime()
                self.assertEqual(self.session(lifetime, **started)[1], 0)
                reply, code, out, _ = self.session(lifetime, command="echo ran", **then)
                self.assertEqual((reply["error"]["code"], reply["error"]["effect"], code, out),
                                 ("lifetime_changed", "known_no_effect", 1, ""))
                if refused:
                    self.assertFalse((sessions.keyed_homes(default) / refused).exists())

    def wait_for(self, path, seconds=10):
        deadline = time.monotonic() + seconds
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        return path.exists()

    def terminal(self, lifetime, typed, until, *, policy="read_only"):
        """Run an interactive shell on a PTY, type input, and read until a computed marker appears."""
        master, slave = pty.openpty()
        parent, child = socket.socketpair()
        process = subprocess.Popen(self.command("session", "--control-fd", str(child.fileno())), stdin=slave,
                                   stdout=slave, stderr=slave, pass_fds=[child.fileno()], start_new_session=True)
        os.close(slave)
        child.close()
        with parent:
            parent.sendall(json.dumps(self.request(lifetime, policy, "shell", terminal={"term": "xterm-256color"})).encode()
                           + b"\n")
            reply = json.loads(parent.makefile("rb").readline() or b"{}")
        os.write(master, typed.encode())
        output, deadline = b"", time.monotonic() + 20
        while until.encode() not in output and time.monotonic() < deadline:
            if select.select([master], [], [], 0.2)[0]:
                try:
                    chunk = os.read(master, 65536)
                except OSError:
                    break
                if not chunk:
                    break
                output += chunk
        return reply, process, master, output.decode(errors="replace")

    def alive(self, pid):
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        state = subprocess.run(["/bin/ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
        return bool(state) and not state.startswith("Z")

    def stopped(self, pid):
        return subprocess.run(["/bin/ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip().startswith("T")

    def beating(self, path):
        deadline = time.monotonic() + 5
        while not path.exists() and time.monotonic() < deadline:
            time.sleep(0.05)
        before = path.stat().st_mtime_ns
        time.sleep(0.8)
        return path.stat().st_mtime_ns != before


def huggingface(full, bundles, proofs):
    """A session's Hugging Face block, as om sends it on this platform."""
    environment = {"HF_ENDPOINT": "https://127.0.0.1:41235", "SSL_CERT_FILE": str(bundles / "ca.pem")}
    environment |= {"HF_TOKEN_PATH": str(proofs / ("b" * 32))} if full else {"HF_TOKEN": "c" * 43}
    return {"environment": environment | ({"HF_HUB_DISABLE_XET": "1"} if sys.platform == "darwin" else {})}


def members(marker):
    """PIDs of every process in the lifetime instance with this marker."""
    listed = subprocess.run(["/bin/ps", "-A", "-o", "pid="], capture_output=True, text=True, check=True).stdout
    return [pid for pid in map(int, listed.split()) if pid > 1 and restricted.backend.member(pid, marker) is True]


def end(marker, seconds=10):
    """Kill an instance's members until a scan finds none; each kill re-verifies its target's identity."""
    deadline = time.monotonic() + seconds
    while found := members(marker):
        if time.monotonic() > deadline:
            raise AssertionError(f"lifetime members remain: {found}")
        for pid in found:
            if (current := restricted.birth(pid)) is not None:
                restricted.signal_member(current, marker, signal.SIGKILL)
        time.sleep(0.05)
