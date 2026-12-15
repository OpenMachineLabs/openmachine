"""Code session requests, capabilities and lifetime profile rules."""

import json
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

import openmachine_access
from openmachine_access import sessions
from openmachine_access.__main__ import capabilities
from openmachine_access.linux import sandbox
from openmachine_access.macos import seatbelt as macos
from openmachine_access.foundation.sanitize import Fault

if sys.platform != "win32":
    import pwd

    from openmachine_access import restricted, rules

VALID = {"protocol": 4, "user": "dev", "lifetime": "life-1", "policy": "read_only", "kind": "exec", "command": "make test",
         "connection": "100.64.0.2 52144 100.64.0.1 22"}
FOLDERS = ["/Users/dev/code", "/Users/dev/Documents/notes"]
BROKER = "https://127.0.0.1:41234"
FILE = str(sessions.GITHUB_ROUTING / ("0123456789abcdef" * 2))
ROUTING = {"OM_BROKER": BROKER, "OM_BROKER_CAPABILITY": "c" * 43, "GIT_CONFIG_COUNT": "1",
           "GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": FILE}
GITHUB = {"environment": ROUTING, "client": "/opt/om/om"}
BUNDLE = str(sessions.HUGGINGFACE_ROUTING / "ca.pem")
PROOF = str(sessions.HUGGINGFACE_PROOFS / ("0123456789abcdef" * 2))


class RequestTests(unittest.TestCase):
    def parse(self, value):
        return sessions.parse(json.dumps(value).encode())

    def assert_invalid(self, value):
        with self.assertRaises(Fault) as caught:
            self.parse(value)
        self.assertEqual((caught.exception.code, caught.exception.effect), ("request_invalid", "known_no_effect"))

    def test_protocol_4_session_vectors(self):
        vectors = json.loads((Path(__file__).parents[2] / "vectors/session.json").read_text(encoding="utf-8"))
        for name, omitted in (("exec", {"folders": None, "home": None, "team": False, "terminal": None}),
                              ("workspace_shell", {"command": None})):
            with self.subTest(case=name):
                wire = vectors[name]
                defaults = omitted | {"github": None, "huggingface": None}
                self.assertFalse(wire.keys() & defaults.keys())
                self.assertEqual(self.parse(wire).model_dump(), wire | defaults)
        for name in ("missing_command", "folders_on_full_access", "wrong_protocol"):
            with self.subTest(case=name):
                self.assert_invalid(vectors["invalid"][name])

    def test_a_valid_request_is_typed_and_bounded(self):
        request = self.parse(VALID | {"terminal": {"term": "xterm-256color"}, "environment": {"LANG": "en_US.UTF-8"}})
        self.assertEqual((request.kind, request.terminal.term, request.environment), ("exec", "xterm-256color",
                                                                                      {"LANG": "en_US.UTF-8"}))
        # Whether this is a team's machine: false unless the host says so, and only as a boolean.
        self.assertEqual((request.team, self.parse(VALID | {"team": True}).team), (False, True))
        with self.assertRaises(Fault):
            self.parse(VALID | {"team": "true"})
        self.assertEqual(self.parse(VALID | {"policy": "workspace", "folders": FOLDERS}).folders, FOLDERS)
        self.assertEqual(self.parse(VALID | {"home": "0123456789abcdef" * 2}).home, "0123456789abcdef" * 2)

    def test_inconsistent_or_unsafe_requests_are_rejected_before_any_effect(self):
        for change in ({"protocol": 3}, {"extra": 1},
                       *({"home": value} for value in ("a" * 31, "A" * 32, "g" * 32, "a" * 32 + "\n")), {"lifetime": "../x"}, {"lifetime": "x" * 65},
                       {"kind": "shell"}, {"kind": "exec", "command": None}, {"command": "a\0b"},
                       {"policy": "admin"}, {"policy": "workspace"}, {"folders": FOLDERS},
                       {"policy": "workspace", "folders": []}, {"policy": "workspace", "folders": FOLDERS * 17},
                       *({"policy": "workspace", "folders": [folder]} for folder in ("code", "/a\0b", "/a\nb", "/" + "x" * 1024)),
                       {"policy": "workspace", "folders": FOLDERS, "scope": {}}, {"machine": "local"},
                       {"environment": {"PATH": "/tmp"}}, {"environment": {"LANG": "x;rm"}},
                       {"terminal": {"term": "x y"}}, {"kind": "sftp"},
                       *({"connection": value} for value in (None, "", "100.64.0.2 52144 100.64.0.1", "100.64.0.2 52144 100.64.0.1 22 x",
                                                             "host 52144 100.64.0.1 22", "100.64.0.2 65536 100.64.0.1 22",
                                                             "100.64.0.2  52144 100.64.0.1 22", "100.64.0.2 -1 100.64.0.1 22",
                                                             "fe80::2%eth0 52144 fe80::1 22"))):
            with self.subTest(change=change):
                self.assert_invalid(VALID | change)
        with self.assertRaises(Fault):
            sessions.parse(b" " * (sessions.MAX_REQUEST + 1))

    @unittest.skipUnless(sys.platform == "win32", "Windows only")
    def test_github_routing_names_the_root_om_exe_on_windows(self):
        root = os.path.join(os.environ["ProgramFiles"], "OpenMachine", "om.exe").replace("\\", "/")
        self.assertEqual(self.parse(VALID | {"github": GITHUB | {"client": root}}).github.client, root)
        for client in (root.replace("/", "\\"), "C:/om/om.exe", "/opt/om/om"):
            with self.subTest(client=client), self.assertRaises(Fault) as caught:
                self.parse(VALID | {"github": GITHUB | {"client": client}})
            self.assertEqual((caught.exception.code, caught.exception.effect), ("request_invalid", "known_no_effect"))

    @unittest.skipIf(sys.platform == "win32", "Unix only")
    def test_github_routing_carries_exactly_its_variables_and_one_file_of_the_routing_folder(self):
        self.assertEqual(self.parse(VALID | {"github": GITHUB}).github.environment, ROUTING)
        self.assertIsNone(self.parse(VALID).github)
        folder = str(sessions.GITHUB_ROUTING)
        changes = [{"PATH": "/tmp"}, {"LD_PRELOAD": "x"}, {"OM_BROKER_OTHER": "x"}, {"OM_BROKER": "https://localhost:41234"},
                   {"OM_BROKER": "http://127.0.0.1:41234"}, {"OM_BROKER": "https://127.0.0.1:0"},
                   {"OM_BROKER": "https://127.0.0.1:65536"}, {"OM_BROKER_CAPABILITY": "short"},
                   {"GIT_CONFIG_COUNT": "2"}, {"GIT_CONFIG_COUNT": "0"}, {"GIT_CONFIG_COUNT": "01"},
                   {"GIT_CONFIG_KEY_0": "include.Path"}, {"GIT_CONFIG_KEY_0": "includeIf.onbranch:x.path"},
                   {"GIT_CONFIG_KEY_0": f"credential.{BROKER}.helper"}, {"GIT_CONFIG_KEY_1": "x", "GIT_CONFIG_VALUE_1": "x"},
                   *({"GIT_CONFIG_VALUE_0": value} for value in (
                       "0123456789abcdef" * 2, f"{folder}/../{'a' * 32}", f"{folder}/./{'a' * 32}", f"{folder}//{'a' * 32}",
                       f"{folder}/{'a' * 31}", f"{folder}/{'A' * 32}", f"{folder}/{'a' * 32}/", f"{folder}/x/{'a' * 32}",
                       f"{folder}x/{'a' * 32}", f"/tmp/{'a' * 32}", f"{folder}/{'a' * 32}\n"))]
        for change in changes:
            with self.subTest(change=change), self.assertRaises(Fault) as caught:
                self.parse(VALID | {"github": GITHUB | {"environment": ROUTING | change}})
            self.assertEqual((caught.exception.code, caught.exception.effect), ("request_invalid", "known_no_effect"))
        self.assertEqual(self.parse(VALID | {"github": GITHUB | {"environment": ROUTING | {"OM_BROKER": "https://127.0.0.1:65535"}}})
                         .github.environment["OM_BROKER"], "https://127.0.0.1:65535")
        # Routing values may hold any character but controls, as a profile such as /home/张三 needs.
        for name in ("张三", "a\x1bb"):
            routing = Path("/home", name, "github-routing")
            environment = ROUTING | {"GIT_CONFIG_VALUE_0": str(routing / ("0123456789abcdef" * 2))}
            with self.subTest(name=name), patch.object(sessions, "GITHUB_ROUTING", routing):
                if name == "张三":
                    self.assertEqual(self.parse(VALID | {"github": GITHUB | {"environment": environment}}).github.environment,
                                     environment)
                else:
                    with self.assertRaises(Fault):
                        self.parse(VALID | {"github": GITHUB | {"environment": environment}})
        missing = dict(ROUTING)
        del missing["GIT_CONFIG_VALUE_0"]
        for github in ({"environment": missing, "client": "/opt/om/om"}, GITHUB | {"client": "om"},
                       GITHUB | {"client": "/opt/om/../om"}, GITHUB | {"client": "/opt/o:m/om"},
                       GITHUB | {"client": "/opt/om/om\0"}, GITHUB | {"client": "/opt/om/om\x7f"},
                       GITHUB | {"extra": 1}):
            with self.subTest(github=github), self.assertRaises(Fault):
                self.parse(VALID | {"github": github})

    def test_huggingface_carries_exactly_the_variables_of_its_policy_and_platform(self):
        for platform in ("darwin", "linux", "win32"):
            xet = {"HF_HUB_DISABLE_XET": "1"} if platform != "linux" else {}
            full = {"HF_ENDPOINT": BROKER, "SSL_CERT_FILE": BUNDLE, "HF_TOKEN_PATH": PROOF} | xet
            restricted = {"HF_ENDPOINT": BROKER, "SSL_CERT_FILE": BUNDLE, "HF_TOKEN": "c" * 43} | xet
            valid = [(VALID | {"policy": "full_access"}, full), (VALID, restricted),
                     (VALID | {"policy": "workspace", "folders": FOLDERS}, restricted)]
            with patch.object(sys, "platform", platform):
                for request, environment in valid:
                    with self.subTest(platform=platform, policy=request["policy"]):
                        self.assertEqual(self.parse(request | {"huggingface": {"environment": environment}}).huggingface.environment,
                                         environment)
                full_access, read_only = VALID | {"policy": "full_access"}, VALID
                folder = str(sessions.HUGGINGFACE_PROOFS)
                for request, environment, change in [
                    *((full_access, full, change) for change in (
                        {"HF_TOKEN": "c" * 43}, {"PATH": "/tmp"}, {"HF_HOME": "/tmp"}, {"HF_HUB_DISABLE_XET": "0"},
                        {"HF_ENDPOINT": "https://localhost:41234"}, {"HF_ENDPOINT": "http://127.0.0.1:41234"},
                        {"HF_ENDPOINT": "https://127.0.0.1:65536"}, {"HF_ENDPOINT": "https://127.0.0.1:0"},
                        {"HF_ENDPOINT": "https://huggingface.co"}, {"SSL_CERT_FILE": "/etc/ssl/cert.pem"},
                        {"SSL_CERT_FILE": str(sessions.GITHUB_ROUTING / "ca.pem")},
                        *({"HF_TOKEN_PATH": value} for value in (
                            FILE, f"{folder}/../{'a' * 32}", f"{folder}/x/{'a' * 32}", f"{folder}/{'a' * 31}",
                            f"{folder}/{'A' * 32}", f"/tmp/{'a' * 32}", f"{folder}/{'a' * 32}/", f"{folder}x/{'a' * 32}")))),
                    *((read_only, restricted, change) for change in (
                        {"HF_TOKEN_PATH": PROOF}, {"HF_TOKEN": "c" * 42}, {"HF_TOKEN": "c" * 42 + "="},
                        {"HF_TOKEN": "c" * 42 + "!"}, {"HF_TOKEN": "c" * 44}))]:
                    with self.subTest(platform=platform, policy=request["policy"], change=change), self.assertRaises(Fault) as caught:
                        self.parse(request | {"huggingface": {"environment": environment | change}})
                    self.assertEqual((caught.exception.code, caught.exception.effect), ("request_invalid", "known_no_effect"))
                missing = dict(full)
                del missing["SSL_CERT_FILE"]
                for value in ({"environment": missing}, {"environment": full, "extra": 1}, {"environment": full | {"HF_ENDPOINT": 1}},
                              {"environment": full | {"HF_ENDPOINT": BROKER + "\n"}}):
                    with self.subTest(platform=platform, value=value), self.assertRaises(Fault):
                        self.parse(full_access | {"huggingface": value})
            other = "linux" if platform != "linux" else "darwin"  # a platform with the other Xet setting
            with patch.object(sys, "platform", other), self.assertRaises(Fault):
                self.parse(VALID | {"huggingface": {"environment": restricted}})
        self.assertEqual(capabilities()["huggingface"], "include")

    def test_capabilities_report_the_core_version_om_records(self):
        version = capabilities()["version"]
        self.assertEqual(version, openmachine_access.__version__)
        self.assertRegex(version, r"^[0-9A-Za-z.+-]{1,32}$")

    @unittest.skipIf(sys.platform == "win32", "Unix only")
    def test_restricted_policies_follow_the_lifetime_backend(self):
        self.enterContext(patch.object(sys, "platform", "darwin"))
        with patch.object(macos, "lifetime_unavailable_reason", return_value="platform_unsupported"):
            policies = capabilities()["policies"]
        self.assertEqual(policies, {"full_access": "available", "read_only": "platform_unsupported",
                                    "workspace": "platform_unsupported"})
        self.assertEqual(capabilities()["protocol"], 4)
        self.assertEqual(capabilities()["github"], "include")
        self.assertEqual(capabilities()["team"], "include")
        with patch.object(macos, "lifetime_unavailable_reason", return_value="platform_unsupported"):
            self.assertNotIn("github_client", capabilities())
        with patch.object(macos, "lifetime_unavailable_reason", return_value=None), \
                patch.object(macos, "user_temp", return_value=Path("/private/var/folders/x/T")):
            self.assertEqual(capabilities()["github_client"], "/private/var/folders/x/T/omc/client/om")

    @unittest.skipIf(sys.platform == "win32", "Unix only")
    def test_on_linux_restricted_policies_follow_the_bubblewrap_probe(self):
        self.enterContext(patch.object(sys, "platform", "linux"))
        self.enterContext(patch.object(rules, "account_home", return_value=Path("/home/dev")))
        with patch.object(sandbox, "bubblewrap", return_value=None):
            value = capabilities()
        self.assertEqual(value["policies"], {"full_access": "available", "read_only": "sandbox_unavailable",
                                             "workspace": "sandbox_unavailable"})
        self.assertNotIn("github_client", value)
        with patch.object(sandbox, "bubblewrap", return_value=Path("/usr/bin/bwrap")):
            value = capabilities()
        self.assertEqual(value["policies"], {"full_access": "available", "read_only": "available", "workspace": "available"})
        self.assertEqual(value["github_client"], "/home/dev/.local/state/openmachine-sandbox/client/om")


@unittest.skipIf(sys.platform == "win32", "Unix only")
class SessionAccountTests(unittest.TestCase):
    if sys.platform != "win32":
        ACCOUNT = pwd.struct_passwd(("dev", "x", 1000, 1000, "", "/home/dev", "/bin/bash"))
        ROOT = pwd.struct_passwd(("root", "x", 0, 0, "", "/root", "/bin/bash"))

    def account(self, platform, account, user):
        with patch.object(sessions.sys, "platform", platform), patch.object(sessions.os, "getuid", return_value=account.pw_uid), \
                patch.object(sessions.pwd, "getpwuid", return_value=account):
            return sessions._account(user)

    def test_root_runs_sessions_on_linux_only(self):
        self.assertEqual(self.account("linux", self.ROOT, "root"), self.ROOT)
        self.assertEqual(self.account("darwin", self.ACCOUNT, "dev"), self.ACCOUNT)
        for platform, account, user in (("darwin", self.ROOT, "root"), ("freebsd14", self.ROOT, "root"),
                                        ("linux", self.ACCOUNT, "root"), ("linux", self.ROOT, "dev")):
            with self.subTest(platform=platform, user=user), self.assertRaises(Fault) as caught:
                self.account(platform, account, user)
            self.assertEqual((caught.exception.code, caught.exception.effect), ("user_rejected", "known_no_effect"))

    def test_the_session_names_its_connection_like_sshd(self):
        request = sessions.parse(json.dumps(VALID | {"connection": "fd7a:115c:a1e0::2 52144 fd7a:115c:a1e0::1 22",
                                                     "environment": {"LANG": "C.UTF-8"}}).encode())
        for platform in ("darwin", "linux"):
            with self.subTest(platform=platform), patch.object(sessions.sys, "platform", platform), \
                    patch.object(sessions.linux, "system", return_value={"PATH": "/usr/bin", "LANG": "en_US.UTF-8", "USER": "x"}):
                environment = sessions._environment(request, self.ACCOUNT, Path("/opt/om/om"))
                restricted_path = sessions._environment(request, self.ACCOUNT, Path("/opt/om/om"), first=True)["PATH"]
            self.assertEqual({key: environment[key] for key in ("SSH_CONNECTION", "SSH_CLIENT", "USER", "HOME", "LANG")},
                             {"SSH_CONNECTION": "fd7a:115c:a1e0::2 52144 fd7a:115c:a1e0::1 22",
                              "SSH_CLIENT": "fd7a:115c:a1e0::2 52144 22", "USER": "dev", "HOME": "/home/dev", "LANG": "C.UTF-8"})
            self.assertTrue(environment["PATH"].endswith(":/opt/om"))  # Full sessions append the host's client.
            # Restricted sessions find Core's copy before any other om on the system PATH.
            self.assertTrue(restricted_path.startswith("/opt/om:"))
        self.assertTrue(environment["PATH"].startswith("/usr/bin:"))  # Linux takes PATH from the system files.


@unittest.skipIf(sys.platform == "win32", "Unix only")
class LaunchAcknowledgmentTests(unittest.TestCase):
    def test_only_an_explicit_pre_exec_errno_proves_nothing_ran(self):
        self.assertEqual(restricted.started({"pid": 41, "start": 7}), restricted.Birth(41, 7))
        with self.assertRaises(Fault) as caught:
            restricted.started({"errno": 2})
        self.assertEqual((caught.exception.code, caught.exception.effect), ("launch_failed", "known_no_effect"))
        for frame in ({}, {"pid": "41"}, {"pid": 41}, {"errno": "2"}):
            with self.subTest(frame=frame), self.assertRaises(Fault) as caught:
                restricted.started(frame)
            self.assertEqual((caught.exception.code, caught.exception.effect), ("launch_unverified", "effect_unknown"))


@unittest.skipIf(sys.platform == "win32", "Unix only")
class SpawnerSelfTestTests(unittest.TestCase):
    """A new instance's spawner is trusted, or killed, only by the birth it reported itself."""

    def confirm(self, reported, births, verdicts):
        sent = []
        with (patch.object(restricted, "birth", lambda pid: births.pop(0) if births else None),
              patch.object(restricted.backend, "member", lambda pid, marker: verdicts[pid]),
              patch.object(restricted.os, "getpid", return_value=7),
              patch.object(restricted.os, "kill", lambda pid, signum: sent.append(pid))):
            try:
                return restricted._confirm_spawner(reported, "0" * 32), sent
            except Fault as error:
                self.assertEqual((error.code, error.effect), ("lifetime_unverifiable", "known_no_effect"))
                return None, sent

    def test_a_spawner_that_passes_keeps_its_reported_birth(self):
        self.assertEqual(self.confirm(b"41 900", [restricted.Birth(41, 900)] * 2, {41: True, 7: False}),
                         (restricted.Birth(41, 900), []))

    def test_a_failed_self_test_kills_only_the_same_birth(self):
        same = restricted.Birth(41, 900)
        for name, births, verdicts, killed in (
                ("not a member", [same, same], {41: False, 7: False}, [41]),
                ("supervisor confined too", [same, same, same, same], {41: True, 7: True}, [41]),
                ("pid reused before the check", [restricted.Birth(41, 901)] * 2, {41: False, 7: False}, []),
                ("pid reused during the check", [same, restricted.Birth(41, 901), restricted.Birth(41, 901)], {41: True, 7: False}, []),
                ("pid reused before the kill", [same, restricted.Birth(41, 901)], {41: True, 7: True}, []),
                ("gone", [], {41: None, 7: False}, [])):
            with self.subTest(case=name):
                self.assertEqual(self.confirm(b"41 900", list(births), verdicts), (None, killed))

    def test_no_reported_birth_signals_nothing(self):
        for reported in (b"", b"41", b"41 x", b"41 900 1"):
            with self.subTest(reported=reported):
                self.assertEqual(self.confirm(reported, [restricted.Birth(41, 900)] * 4, {41: False, 7: False}), (None, []))


@unittest.skipIf(sys.platform == "win32", "Unix only")
class LifetimeRuleTests(unittest.TestCase):
    def test_rules_scope_sockets_and_ptys_to_the_runtime_tree_then_mark_the_instance(self):
        text = macos.lifetime_rules("0" * 32, Path("/var/run/omc/abc"))
        self.assertIn('(allow network-bind network-inbound (local unix-socket (subpath "/var/run/omc/abc")))', text)
        self.assertIn('(allow network-outbound (remote unix-socket (subpath "/var/run/omc/abc")))', text)
        self.assertIn('(allow file-ioctl (literal "/dev/ptmx"))', text)
        self.assertIn('(allow file-read-metadata (literal "/var/run/omc"))', text)
        self.assertTrue(text.endswith(f'(allow mach-lookup (global-name "{macos.MARKER}{"0" * 32}.a"))\n'
                                      f'(deny mach-lookup (global-name "{macos.MARKER}{"0" * 32}.b"))\n'))
        for marker in ("", "g" * 32, '0" (allow default)'):
            with self.subTest(marker=marker), self.assertRaises(ValueError):
                macos.lifetime_rules(marker, Path("/tmp"))
        with self.assertRaises(Fault):
            macos.lifetime_rules("0" * 32, Path('/tmp/"x'))
