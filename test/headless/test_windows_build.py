"""om's three folders on Windows, as scripts/build_bundle.py, build_runtime_payload.py and build_bash.py build them
into OM_WINDOWS_BUILD's connector, core and bash folders."""

import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest
import zipfile

BUILD = Path(os.environ.get("OM_WINDOWS_BUILD", "."))


@unittest.skipUnless(sys.platform == "win32" and "OM_WINDOWS_BUILD" in os.environ, "Windows, after the builders ran")
class WindowsBuild(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.bash = BUILD / "bash"
        system = os.environ["SYSTEMROOT"]
        # The session environment om gives, with no other bash or Git on PATH.
        cls.env = {**os.environ, "HOME": os.environ["USERPROFILE"], "MSYSTEM": "UCRT64", "MSYS2_PATH_TYPE": "inherit",
                   "BASH_ENV": str(cls.bash / "etc/profile.d/om.sh"), "PYTHONUTF8": "1",
                   "PATH": os.pathsep.join([str(cls.bash / "ucrt64/bin"), str(cls.bash / "usr/bin"), system + r"\System32",
                                            system, system + r"\System32\WindowsPowerShell\v1.0"])}

    def sh(self, command: str, *options: str, cwd: Path | None = None) -> subprocess.CompletedProcess:
        return subprocess.run([str(self.bash / "usr/bin/bash.exe"), *options, "-c", command], cwd=cwd, env=self.env,
                              capture_output=True, encoding="utf-8", timeout=300)

    def test_connector_runs_device_identity_and_has_a_console_and_a_windowless_om(self):
        (connector,) = BUILD.glob("connector/*/bundle")
        subprocess.run([str(connector / "python/python.exe"), "-I", "-B", str(connector / "entry.py"), "--help"],
                       check=True, capture_output=True, timeout=60)
        subsystems = {}
        for name in ("om.exe", "omw.exe"):
            data = (connector / name).read_bytes()
            subsystems[name] = struct.unpack_from("<H", data, struct.unpack_from("<I", data, 0x3C)[0] + 24 + 68)[0]
        self.assertEqual(subsystems, {"om.exe": 3, "omw.exe": 2})  # console, GUI
        self.assertFalse((connector / "manifest.json").exists())

    def test_core_answers_as_om_runs_it_and_writes_no_bytecode(self):
        core = BUILD / "core"
        before = set(core.rglob("*"))
        result = subprocess.run([str(core / "python/python.exe"), "-I", "-X", "utf8", "-m", "openmachine_access",
                                 "capabilities"], check=True, capture_output=True, timeout=60)
        self.assertIn("protocol", json.loads(result.stdout))
        self.assertEqual(set(core.rglob("*")) - before, set())
        self.assertEqual({path.name for path in core.iterdir()}, {"python"})
        bytecode = list(core.rglob("*.pyc"))
        self.assertTrue(bytecode)
        # The flags of unchecked hash-based bytecode; Python writes timestamp-based (0) bytecode itself.
        self.assertEqual({path for path in bytecode if path.read_bytes()[4:8] != b"\1\0\0\0"}, set())

    def test_core_loads_dependencies_from_the_archive_and_native_code_from_disk(self):
        root = BUILD / "core/python"
        with zipfile.ZipFile(root / "python313.zip") as archive:
            for entry in archive.infolist():
                self.assertEqual(entry.compress_type, zipfile.ZIP_STORED, entry.filename)
                if entry.filename.endswith(".pyc"):
                    self.assertEqual(archive.read(entry)[4:8], b"\1\0\0\0", entry.filename)
        probe = """\
import argparse, openmachine_access, pydantic, typing_extensions, zipimport
from importlib.resources import files
from pydantic_core import _pydantic_core
files(pydantic).joinpath("py.typed").read_bytes()
for module in (argparse, pydantic, typing_extensions, openmachine_access, _pydantic_core):
    if isinstance(module.__spec__.loader, zipimport.zipimporter):
        print(module.__name__)
"""
        result = subprocess.run([str(root / "python.exe"), "-I", "-X", "utf8", "-c", probe],
                                check=True, capture_output=True, text=True, timeout=60)
        self.assertEqual(result.stdout.splitlines(), ["argparse", "pydantic", "typing_extensions"])

    def test_bash_keeps_licenses_and_drops_what_agents_do_not_use(self):
        self.assertTrue((self.bash / "LICENSE.txt").is_file())
        self.assertTrue((self.bash / "etc/inputrc").is_file())  # Home, End and Delete in interactive shells
        for package in ("rsync", "popt", "libxxhash"):
            self.assertTrue(any((self.bash / "usr/share/licenses" / package).iterdir()), package)
        for dropped in ("ucrt64/bin/git-credential-manager.exe", "usr/bin/ssh.exe", "usr/bin/vim.exe", "usr/bin/perl.exe",
                        "etc/profile.d/perlbin.sh", "ucrt64/bin/tclsh.exe", "ucrt64/share/doc", "git-bash.exe"):
            self.assertFalse((self.bash / dropped).exists(), dropped)
        git = [str(self.bash / "ucrt64/bin/git.exe"), "config", "--system", "--get"]
        self.assertEqual([subprocess.run([*git, key], env=self.env, capture_output=True, text=True, check=True).stdout
                          for key in ("credential.helper", "core.longpaths", "core.autocrlf")], ["\n", "true\n", "false\n"])

    def test_login_shell_starts_quietly_and_common_commands_run(self):
        self.assertEqual(self.sh("true", "-l").stderr, "")
        with tempfile.TemporaryDirectory() as directory:
            result = self.sh("set -e; mkdir -p a/b && touch a/b/f.txt && find . -name '*.txt' | xargs ls"
                             " && printf 'x\\ny\\nx\\n' | sort | uniq -c | sort -rn | head -1 | tr -s ' '"
                             " && echo needle > g && grep -n needle g | sed s/needle/N/ | awk -F: '{print $2}'"
                             " && diff <(echo a) <(echo a) && timeout 1 sleep 0.1 && chmod +x g && wc -l < g"
                             " && tar -czf t.tgz a && tar -tzf t.tgz | head -1 && rm -rf a && env | grep -c ^MSYSTEM="
                             " && git init -q r && git -C r -c user.name=t -c user.email=t@t commit -q --allow-empty -m i"
                             " && git -C r log --oneline | wc -l && git lfs version | cut -c1-8"
                             " && git ls-remote https://github.com/git/git HEAD | wc -l"
                             " && curl -s -o /dev/null -w '%{http_code}\\n' https://github.com/",
                             cwd=Path(directory))
        self.assertEqual(result.stdout.splitlines(),
                         ["./a/b/f.txt", " 2 x", "N", "1", "a/", "1", "1", "git-lfs/", "1", "200"], result.stderr)

    def test_unknown_powershell_and_cmd_commands_print_how_to_run_them(self):
        for command, hint in (("Get-Process", "Get-Process is a PowerShell command. Run: powershell -NoProfile -Command 'Get-Process'"),
                              ("del x", "del is a cmd command. Run: cmd //c del x")):
            result = self.sh(command)
            self.assertEqual(result.returncode, 127)
            self.assertEqual(result.stderr.splitlines(), [f"bash: {command.split()[0]}: command not found", hint])

    def test_paths_temp_and_new_files_are_windows_ones(self):
        self.assertEqual(self.sh("cd /c/Users && pwd").stdout, "/c/Users\n")
        self.assertTrue(os.path.samefile(self.sh("cygpath -w /tmp").stdout.strip(), os.environ["TEMP"]))
        with tempfile.TemporaryDirectory() as directory:
            self.sh("echo x > new", cwd=Path(directory))
            sids = subprocess.run(["powershell", "-NoProfile", "-Command", "(Get-Acl -LiteralPath $env:FILE).Access | ForEach-Object "
                                   "{ $_.IdentityReference.Translate([Security.Principal.SecurityIdentifier]).Value }"],
                                  env={**os.environ, "FILE": str(Path(directory) / "new")}, capture_output=True, text=True,
                                  check=True).stdout.split()
        self.assertTrue(sids)
        self.assertNotIn("S-1-1-0", sids)  # Everyone

    def test_rsync_copies_both_ways_with_non_ascii_names(self):
        with tempfile.TemporaryDirectory() as directory:
            result = self.sh("set -e; mkdir -p src/子目录 && echo 一 > src/子目录/文件.txt && echo é > src/café.txt"
                             " && rsync -a -e \"sh -c 'shift; exec \\\"\\$@\\\"' x\" src/ host:push/"
                             " && rsync -a -e \"sh -c 'shift; exec \\\"\\$@\\\"' x\" host:push/ pull/"
                             " && diff -r src push && diff -r src pull && ls pull/子目录", cwd=Path(directory))
        self.assertEqual(result.stdout, "文件.txt\n", result.stderr)


if __name__ == "__main__":
    unittest.main()
