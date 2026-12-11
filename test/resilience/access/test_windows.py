"""Windows sessions, started as om starts them: Core in a hidden console with three pipes, and a control pipe."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import uuid

from openmachine_access.foundation.state import private_directory

if sys.platform == "win32":
    import _winapi
    import msvcrt

BASH = r"C:\Program Files\Git"  # The runner's Git for Windows.
EXEC = {"protocol": 4, "user": "dev", "lifetime": "life-1", "policy": "full_access", "kind": "exec",
        "connection": "100.64.0.2 52144 100.64.0.1 22"}


@unittest.skipUnless(sys.platform == "win32", "Windows sessions")
class WindowsSessionTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))

    def session(self, request: dict) -> tuple[dict, bool, int, str, str]:
        """One channel: Core inherits only the client end of a duplex byte-mode pipe. Returns Core's reply, whether
        Core was still running after it, Core's exit code once the pipe closed, and the command's stdout and stderr."""
        name = rf"\\.\pipe\openmachine-test-{uuid.uuid4().hex}"
        # A byte-mode pipe: PIPE_TYPE_BYTE and PIPE_READMODE_BYTE are 0, as PIPE_WAIT is.
        server = _winapi.CreateNamedPipe(name, _winapi.PIPE_ACCESS_DUPLEX, _winapi.PIPE_WAIT, 1, 65536, 65536, 0,
                                         _winapi.NULL)
        client = _winapi.CreateFile(name, _winapi.GENERIC_READ | _winapi.GENERIC_WRITE, 0, _winapi.NULL,
                                    _winapi.OPEN_EXISTING, 0, _winapi.NULL)
        os.set_handle_inheritable(client, True)
        core = subprocess.Popen(
            [sys.executable, "-I", "-X", "utf8", "-m", "openmachine_access", "--state-dir", str(self.root / "state"),
             "session", "--control-handle", str(client), "--bash", BASH],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, creationflags=subprocess.CREATE_NO_WINDOW,
            startupinfo=subprocess.STARTUPINFO(lpAttributeList={"handle_list": [client]}))
        _winapi.CloseHandle(client)
        with open(msvcrt.open_osfhandle(server, 0), "r+b", buffering=0) as control:
            control.write(json.dumps(request).encode() + b"\n")
            reply = json.loads(control.readline() or b"{}")
            running = core.poll() is None
        out, err = core.communicate(timeout=60)
        return reply, running, core.returncode, out.decode(), err.decode(errors="replace")

    def test_state_folders_keep_the_profiles_permissions(self):
        """A mode would give OWNER RIGHTS access, which om refuses."""
        state, plain = self.root / "state", self.root / "plain"  # names of one length: icacls indents by the path
        private_directory(state)
        plain.mkdir()
        listed = [subprocess.run(["icacls", str(path)], capture_output=True, text=True, check=True).stdout.replace(str(path), "", 1)
                  for path in (state, plain)]
        self.assertEqual(listed[0], listed[1])

    def test_capabilities_and_sessions_offer_full_access_only(self):
        value = json.loads(subprocess.run([sys.executable, "-I", "-m", "openmachine_access", "capabilities"],
                                          capture_output=True, check=True).stdout)
        self.assertEqual(value["policies"], {"full_access": "available", "read_only": "platform_unsupported",
                                             "workspace": "platform_unsupported"})
        self.assertNotIn("github_client", value)
        folders = subprocess.run([sys.executable, "-I", "-m", "openmachine_access", "--state-dir", str(self.root / "state"),
                                  "folders"], input=b'{"folders": []}', capture_output=True, check=True)
        self.assertEqual(json.loads(folders.stdout), {"error": {"code": "platform_unsupported"}}, folders.stderr)
        for policy in ({"policy": "read_only"}, {"policy": "workspace", "folders": ["/x"]}):
            with self.subTest(policy=policy):
                reply, _, code, _, err = self.session(EXEC | policy | {"command": "true"})
                self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], code),
                                 ("denied", "scope_unsupported", "known_no_effect", 1), err)

    def test_an_admitted_session_names_the_command_and_ends_once_om_closes_the_pipe(self):
        # bash's own Windows PID, read by builtins only, so no other process prints it.
        reply, running, code, out, err = self.session(EXEC | {"command": 'read -r pid < /proc/$$/winpid; printf %s "$pid"'})
        self.assertEqual((reply, running, code), ({"status": "admitted", "policy": "full_access", "pid": int(out or 0)},
                                                  True, 0), err)

    def test_commands_reach_bash_unchanged(self):
        echo = 'printf %s "$BASH_EXECUTION_STRING"'  # The -c argument as bash received it.
        for command in (echo + " # it's", echo + ' # "a b"', echo + ' # \\"', echo + " # *", "@x 2>/dev/null; " + echo,
                        echo + " # 张三"):
            with self.subTest(command=command):
                reply, _, code, out, err = self.session(EXEC | {"command": command})
                self.assertEqual((reply["status"], code, out), ("admitted", 0, command), err)

    def test_a_lone_word_reaches_bash_unchanged(self):
        """Unquoted, the MSYS runtime would read @file as a file of arguments: bash would run echo."""
        words = self.root.resolve() / "words"
        words.write_text("echo changed")
        command = "@" + words.as_posix()
        reply, _, _, out, err = self.session(EXEC | {"command": command})
        self.assertEqual((reply["status"], out), ("admitted", ""), err)
        self.assertIn(command + ": No such file or directory", err)

    def test_a_command_windows_cannot_take_is_refused_before_anything_runs(self):
        marker = self.root / "ran"
        reply, _, code, _, err = self.session(EXEC | {"command": f"printf x > {marker.as_posix()} # " + "x" * 32767})
        self.assertEqual((reply["status"], reply["error"]["code"], reply["error"]["effect"], code),
                         ("denied", "command_too_long", "known_no_effect", 1), err)
        self.assertFalse(marker.exists())

    def test_files_the_command_creates_belong_to_the_account(self):
        owned = self.root / "owned"
        reply, _, code, _, err = self.session(EXEC | {"command": f"printf x > {owned.as_posix()}"})
        self.assertEqual((reply["status"], code), ("admitted", 0), err)
        # An elevated process's files belong to Administrators unless Core makes the account their owner.
        owner, account = subprocess.run(
            ["powershell", "-NoProfile", "-Command",
             "(Get-Acl -LiteralPath $env:OWNED).Owner; [Security.Principal.WindowsIdentity]::GetCurrent().Name"],
            env=os.environ | {"OWNED": str(owned)}, capture_output=True, text=True, check=True).stdout.splitlines()
        self.assertEqual(owner.casefold(), account.casefold())


if __name__ == "__main__":
    unittest.main()
