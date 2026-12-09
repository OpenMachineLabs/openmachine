"""Core management: install, update, original-operation readback and status."""

import json
import os
import subprocess
import sys
import unittest
from unittest.mock import patch
import uuid

from openmachine_access.config import TEXT
from openmachine_access.foundation.sanitize import Fault
from openmachine_access.foundation.state import lease, private_directory, save_json
from openmachine_access.service import maintenance, transition
from openmachine_access.service import state as service_state
from test.support.service_cases import FIRST, SECOND, Handoff, ServiceCaseFixture

ENVELOPE = {"management_contract": 1, "capabilities": ["status", "configure", "configure:verify_existing", "install",
                                                       "update", "update:selection_consent", "operation", "continue",
                                                       "continue:settle"]}


@unittest.skipIf(sys.platform == "win32", "Unix only")
class MaintenanceTests(ServiceCaseFixture, unittest.TestCase):
    def test_status_before_and_after_install_names_the_bound_entry(self):
        status = self.manage("status")
        self.assertEqual({key: status[key] for key in status if key != "observed_at_ms"}, ENVELOPE | {
            "status": "not_installed", "current": None, "selection_sha256": None, "product_version": None,
            "product_commit": None, "entry": None, "pending_operation_id": None})
        operation = self.install()
        self.assertEqual((operation["phase"], operation["outcome"]), ("completed", {"current": self.digest}))
        self.assertEqual(self.spawned, [(FIRST, sys.executable)])
        status = self.manage("status")
        payload_python = self.state / "service/payloads" / self.digest / "python/bin/python3"
        self.assertEqual({key: status[key] for key in status if key not in {"observed_at_ms", "selection_sha256"}}, ENVELOPE | {
            "status": "installed", "current": self.digest, "product_version": "0.2.8", "product_commit": "a" * 40,
            "entry": {"python": str(payload_python.resolve()), "access_python": str(payload_python),
                      "path": str(self.state / "service/manage.py"), "config": str(self.config), "state": str(self.state),
                      "identity": self.digest}, "pending_operation_id": None})
        self.assertRegex(status["selection_sha256"], r"^[0-9a-f]{64}$")

    def test_update_moves_access_python_and_the_pinned_entry_follows_the_selection(self):
        self.install()
        before = self.manage("status")
        entry = (self.state / "service/manage.py").read_bytes()
        second = self.next_payload()
        accepted = self.manage("update", identity=SECOND, source=self.source, sha256=second,
                               expected_selection_sha256=before["selection_sha256"])
        self.assertEqual(accepted["operation"]["request"]["selection_sha256"], before["selection_sha256"])
        self.assertEqual(self.complete(SECOND)["outcome"], {"current": second})
        after = self.manage("status")
        self.assertEqual((after["current"], after["entry"]["access_python"]),
                         (second, str(self.state / "service/payloads" / second / "python/bin/python3")))
        self.assertEqual({key: after["entry"][key] for key in ("python", "identity", "path")},
                         {key: before["entry"][key] for key in ("python", "identity", "path")})
        self.assertNotEqual(after["selection_sha256"], before["selection_sha256"])
        self.assertEqual((self.state / "service/manage.py").read_bytes(), entry)
        # The entry written at install executes the selected installation's management.
        result = subprocess.run([sys.executable, "-I", after["entry"]["path"], "--contract", "1", "status"],
                                capture_output=True, text=True, timeout=10)
        self.assertEqual(result.stdout.splitlines(), ["-I", "-m", "openmachine_access.cli", "--config", str(self.config),
                                                      "--state-dir", str(self.state), "manage", "--contract", "1", "status"])

    def test_update_against_a_stale_selection_is_rejected_without_a_record(self):
        self.install()
        rejected = self.manage("update", identity=SECOND, source=self.source, sha256=self.digest,
                               expected_selection_sha256="0" * 64)
        self.assertEqual({key: rejected[key] for key in ("status", "reason", "admitted", "operation_id")},
                         {"status": "rejected", "reason": "selection_changed", "admitted": False, "operation_id": SECOND})
        self.assertFalse(maintenance._operation_path(self.state, SECOND).exists())

    def test_install_and_update_refuse_an_invalid_configuration(self):
        self.config.write_text("schema_version = 1\n" + TEXT)
        self.assertEqual(self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)["reason"], "invalid_config")
        self.assertFalse(maintenance._operation_path(self.state, FIRST).exists())

    def test_install_needs_clean_state_and_happens_once(self):
        (self.state / "unrelated").mkdir()
        self.assertEqual(self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)["reason"],
                         "service_adoption_required")
        (self.state / "unrelated").rmdir()
        self.install()
        again = self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)
        self.assertEqual((again["status"], again["reason"]), ("unknown", "service_already_installed"))
        self.assertEqual(self.manage("configure")["reason"], "service_already_installed")

    def test_an_operation_id_reads_back_its_original_record(self):
        accepted = self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        replay = self.manage("install", identity=FIRST, source=self.source, sha256="0" * 64)
        self.assertEqual((replay["status"], replay["operation"]), ("continuation_required", accepted["operation"]))
        self.assertEqual(self.manage("status")["pending_operation_id"], FIRST)
        with lease(self.state / "service/operation.lock"):
            self.assertEqual(self.manage("operation", identity=FIRST)["status"], "busy")
            self.assertEqual({key: self.manage("status")[key] for key in ("status", "pending_operation_id")},
                             {"status": "busy", "pending_operation_id": FIRST})
            self.assertEqual(self.manage("continue", identity=FIRST)["status"], "busy")
        # Another reader's probe is no owner: concurrent status and readback do not report each other as busy.
        with lease(self.state / "service/operation.lock", shared=True):
            self.assertEqual(self.manage("operation", identity=FIRST)["status"], "continuation_required")
            self.assertEqual(self.manage("status")["status"], "not_installed")
        continued = self.manage("continue", identity=FIRST)
        self.assertEqual((continued["status"], continued["operation"]["reason"]), ("accepted", "maintenance_continued"))
        self.assertEqual(self.spawned[-1], (FIRST, sys.executable))
        # Its process ended without moving it on: a second continue ends it rather than run it again.
        ended = self.manage("continue", identity=FIRST)
        self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "maintenance_interrupted"))
        self.assertEqual(self.spawned, [(FIRST, sys.executable)] * 2)
        self.assertEqual(self.manage("status")["pending_operation_id"], None)

    def test_an_id_core_never_admitted_is_not_admitted(self):
        for action in ("operation", "continue"):
            with self.subTest(action=action):
                reply = self.manage(action, identity=SECOND)
                self.assertEqual({key: reply[key] for key in ("status", "operation_id", "reason")},
                                 {"status": "not_admitted", "operation_id": SECOND, "reason": ""})
        self.install()
        self.assertEqual(self.manage("operation", identity=SECOND)["status"], "not_admitted")
        self.assertFalse(maintenance._operation_path(self.state, SECOND).exists())

    def test_a_retained_operation_continues_in_the_incoming_core(self):
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        with lease(self.state / "service/operation.lock") as lock, \
                patch.object(maintenance.os, "execve", side_effect=Exception("handoff")) as execve, self.assertRaises(Exception):
            maintenance.run_operation(self.state, FIRST, lock.fileno())
        python = self.state / "service/payloads" / self.digest / "python/bin/python3"
        self.assertEqual(execve.call_args.args[:2], (str(python), [str(python), "-I", "-B", "-m", "openmachine_access.service.maintenance",
                                                                    str(self.state), FIRST, str(execve.call_args.args[1][-1])]))
        self.assertEqual(self.manage("operation", identity=FIRST)["status"], "continuation_required")
        self.manage("continue", identity=FIRST)
        self.assertEqual(self.spawned[-1], (FIRST, str(python)))

    def test_failures_are_rejected_and_a_failed_activation_is_read_back_from_the_selection(self):
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        failed = self.complete(FIRST, prepare=Fault("installation_failed", "fixture"))
        self.assertEqual((failed["phase"], failed["reason"]), ("rejected", "installation_failed"))
        self.assertEqual(self.manage("status")["status"], "not_installed")
        self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)
        with patch.object(transition, "register", side_effect=OSError("fixture")):
            lost = self.complete(SECOND)
        # Nothing was selected, so the operation ends where it failed; its process never leaves it to a caller.
        self.assertEqual((lost["phase"], lost["reason"]), ("rejected", "maintenance_effect_unverified"))
        self.assertEqual(self.manage("status")["status"], "not_installed")
        self.manage("install", identity="3" * 32, source=self.source, sha256=self.digest)
        self.assertEqual(self.complete("3" * 32)["phase"], "completed")

    def test_continue_settles_an_interrupted_activation_from_the_selection(self):
        self.install()
        second = self.next_payload()
        selection = self.manage("status")["selection_sha256"]
        self.manage("update", identity=SECOND, source=self.source, sha256=second, expected_selection_sha256=selection)
        # The process died after recording activation, before the selection moved: it ends with nothing selected.
        with patch.object(transition, "select", side_effect=SystemExit), self.assertRaises(SystemExit):
            self.complete(SECOND)
        self.assertEqual(self.manage("operation", identity=SECOND)["status"], "continuation_required")
        with patch.object(transition, "select") as select:
            ended = self.manage("continue", identity=SECOND)
        select.assert_not_called()
        self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "maintenance_interrupted"))
        self.assertEqual(self.manage("status")["current"], self.digest)
        # It died after the selection moved: continuing completes the record and never selects again.
        third = self.update_to("3" * 32, "third\n")
        real = transition.select
        def select_then_die(state, target):
            real(state, target)
            raise SystemExit
        with patch.object(transition, "select", side_effect=select_then_die), self.assertRaises(SystemExit):
            self.complete("3" * 32)
        self.assertEqual(self.record("3" * 32)["phase"], "activating")
        with patch.object(transition, "select") as select:
            ended = self.manage("continue", identity="3" * 32)
        select.assert_not_called()
        self.assertEqual((ended["status"], ended["operation"]["outcome"]), ("completed", {"current": third}))
        self.assertEqual(self.manage("status")["current"], third)

    def update_to(self, identity, notices):
        (self.source / "THIRD_PARTY_NOTICES.md").write_text(notices)
        digest = self.seal()
        accepted = self.manage("update", identity=identity, source=self.source, sha256=digest,
                               expected_selection_sha256=self.manage("status")["selection_sha256"])
        self.assertEqual(accepted["status"], "accepted", accepted)
        return digest

    def test_a_selection_changed_after_admission_is_not_rebased(self):
        self.install()
        status = self.manage("status")
        second = self.next_payload()
        self.manage("update", identity=SECOND, source=self.source, sha256=second,
                    expected_selection_sha256=status["selection_sha256"])
        def prepare(state, retained, sha256):
            prepared = self.prepare(state, retained, sha256)
            transition.select(state, sha256)  # Another writer moved the selection meanwhile.
            return prepared
        changed = self.complete(SECOND, prepare=prepare)
        self.assertEqual((changed["phase"], changed["reason"]), ("rejected", "maintenance_input_changed"))

    def test_the_pinned_entry_refuses_a_changed_binding(self):
        self.install()
        record = service_state._json(self.state / "service/service.json")
        for change in ({"config": str(self.root / "other.toml")}, {"management": record["management"] | {"identity": "f" * 64}}):
            with self.subTest(change=change):
                save_json(self.state / "service/service.json", record | change)
                result = subprocess.run([sys.executable, "-I", str(self.state / "service/manage.py"), "status"],
                                        capture_output=True, text=True, timeout=10)
                self.assertEqual((result.returncode, json.loads(result.stdout)["reason"]),
                                 (1, "management_identity_unavailable"))

    def test_operation_ids_and_the_store_are_bounded(self):
        for identity in ("../other", "A" * 32, "1" * 31):
            with self.subTest(identity=identity):
                self.assertEqual(self.manage("operation", identity=identity)["reason"], "invalid_operation_id")
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        maintenance._save(self.state, self.record(FIRST), "rejected", reason="fixture")
        with patch.object(maintenance, "MAX_OPERATIONS", 1):
            self.assertEqual(self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)["reason"],
                             "maintenance_store_full")
        self.assertFalse(maintenance._operation_path(self.state, SECOND).exists())

    def test_invalid_selection_and_installation_records_are_never_replaced(self):
        self.install()
        selection, installation = self.state / "service/service.json", self.state / "service/versions" / self.digest / "installation.json"
        good = {path: service_state._json(path) for path in (selection, installation)}
        cases = ((selection, {"current": "../x"}, "service_state_invalid"), (selection, {"extra": 1}, "service_state_invalid"),
                 (installation, {"commit": "x"}, "incompatible_runtime"), (installation, {"extra": 1}, "incompatible_runtime"),
                 (installation, {"management_contract": 2}, "incompatible_runtime"))
        for path, change, code in cases:
            with self.subTest(path=path.name, change=change):
                save_json(path, good[path] | change)
                before = path.read_bytes()
                self.assertEqual(self.manage("status")["reason"], code)
                self.assertEqual(path.read_bytes(), before)
                save_json(path, good[path])
        self.assertEqual(self.manage("status")["status"], "installed")

    def test_configure_status_and_request_boundaries(self):
        os.unlink(self.config)
        self.assertEqual(self.manage("configure", verify_existing=False)["status"], "configured")
        self.assertEqual(self.config.read_text(), TEXT)
        self.assertEqual(self.manage("configure", verify_existing=True)["verified"], str(self.config))
        self.assertEqual(self.manage("configure", verify_existing=False)["status"], "unknown")
        self.assertEqual(maintenance.dispatch(self.config, self.state, "status", contract=2)["status"], "incompatible")
        relative = maintenance.dispatch(self.config.relative_to(self.root), self.state, "status")
        self.assertEqual((relative["status"], relative["reason"]), ("unknown", "invalid_service_path"))
        for platform, uid in (("darwin", 0), ("win32", 501)):
            with self.subTest(platform=platform), patch.object(maintenance.sys, "platform", platform), \
                    patch.object(maintenance.os, "getuid", return_value=uid):
                self.assertEqual(self.manage("status")["reason"], "unsupported_service_host")
        with patch.object(maintenance.sys, "platform", "linux"), patch.object(maintenance.os, "getuid", return_value=0):
            self.assertEqual(maintenance.dispatch(self.config, self.state, "status")["status"], "not_installed")
        self.install()
        other = self.root / "other.toml"
        other.write_text(TEXT)
        self.assertEqual(maintenance.dispatch(other, self.state, "status")["reason"], "service_configuration_mismatch")



@unittest.skipIf(sys.platform == "win32", "Unix only")
class RetentionTests(ServiceCaseFixture, unittest.TestCase):
    """An unattended machine updates for years: finished work is pruned, interrupted work can end."""

    def update(self, identity, notices, complete=True):
        (self.source / "THIRD_PARTY_NOTICES.md").write_text(notices)
        digest = self.seal()
        accepted = self.manage("update", identity=identity, source=self.source, sha256=digest,
                               expected_selection_sha256=self.manage("status")["selection_sha256"])
        self.assertEqual(accepted["status"], "accepted", accepted)
        if complete:
            self.assertEqual(self.complete(identity)["outcome"], {"current": digest})
        return digest

    def kept(self, name):
        return {path.name for path in (self.state / "service" / name).iterdir()}

    def test_updates_keep_the_current_and_previous_installations_and_the_entrys_payload(self):
        first = self.install()["outcome"]["current"]
        second = self.update(SECOND, "second\n")
        third = self.update("3" * 32, "third\n")
        self.assertEqual((self.kept("versions"), self.kept("payloads")), ({second, third}, {first, second, third}))
        self.assertEqual(self.manage("status")["current"], third)
        fourth = self.update("4" * 32, "fourth\n")
        self.assertEqual((self.kept("versions"), self.kept("payloads")), ({third, fourth}, {first, third, fourth}))
        # The entry written at install still runs from the first payload and executes the selection.
        result = subprocess.run([sys.executable, "-I", str(self.state / "service/manage.py"), "status"],
                                capture_output=True, text=True, timeout=10)
        self.assertEqual(result.stdout.splitlines()[0], "-I")

    def test_only_the_newest_finished_records_and_the_previous_selections_are_kept(self):
        self.install()
        self.update(SECOND, "second\n")
        rejected = self.update("3" * 32, "third\n", complete=False)
        self.complete("3" * 32, prepare=Fault("installation_failed", "fixture"))
        with patch.object(maintenance, "KEPT_OPERATIONS", 1):
            self.update("4" * 32, "fourth\n")
        # The newest record, and SECOND's, which made the previous selection; the rejected one is gone too.
        self.assertEqual(self.kept("operations"), {"4" * 32 + ".json", SECOND + ".json"})
        self.assertNotIn(rejected, self.kept("versions") | self.kept("payloads"))

    def test_rejected_updates_are_pruned_and_never_fill_the_store(self):
        first = self.install()["outcome"]["current"]
        for number in range(2, maintenance.MAX_OPERATIONS + 1):
            self.update(f"{number:032x}", "failing\n", complete=False)
            failed = self.complete(f"{number:032x}", prepare=Fault("installation_failed", "fixture"))
            self.assertEqual(failed["phase"], "rejected")
        self.assertEqual(self.manage("status")["current"], first)
        latest = self.update("f" * 32, "after\n")
        # The install's record made the previous selection; what the rejected updates retained went with them.
        self.assertEqual(len(self.kept("operations")), maintenance.KEPT_OPERATIONS + 1)
        self.assertEqual((self.kept("versions"), self.kept("payloads")), ({first, latest}, {first, latest}))

    def test_the_previous_selection_outlives_more_ended_updates_than_kept_records(self):
        first = self.install()["outcome"]["current"]
        second = self.update(SECOND, "second\n")
        for number in range(3, maintenance.KEPT_OPERATIONS + 3):
            self.update(f"{number:032x}", "interrupted\n", complete=False)
            maintenance._save(self.state, self.record(f"{number:032x}"), "retaining")
            self.assertEqual(self.manage("continue", identity=f"{number:032x}")["status"], "rejected")
        third = self.update("f" * 32, "third\n")
        self.assertEqual((self.kept("versions"), self.kept("payloads")), ({second, third}, {first, second, third}))

    def test_continue_ends_an_update_interrupted_before_activation(self):
        first = self.install()["outcome"]["current"]
        for number, interrupt in enumerate(("killed while retaining", "killed while preparing", "I/O failure while preparing"), 2):
            identity = str(number) * 32
            with self.subTest(interrupt=interrupt):
                digest = self.update(identity, f"{interrupt}\n", complete=False)
                if interrupt == "killed while retaining":
                    maintenance._save(self.state, self.record(identity), "retaining")
                    (self.state / "service/payloads" / digest).mkdir()  # A partial copy.
                elif interrupt == "killed while preparing":
                    with lease(self.state / "service/operation.lock") as lock, \
                            patch.object(maintenance.os, "execve", side_effect=SystemExit), self.assertRaises(SystemExit):
                        maintenance.run_operation(self.state, identity, lock.fileno())
                    maintenance._save(self.state, self.record(identity), "preparing")
                    (self.state / "service/versions" / digest).mkdir()  # A partial installation.
                else:
                    failed = self.complete(identity, prepare=OSError("fixture"))
                    self.assertEqual((failed["phase"], failed["reason"]), ("rejected", "maintenance_effect_unverified"))
                if interrupt != "I/O failure while preparing":
                    with lease(self.state / "service/operation.lock"):
                        self.assertEqual(self.manage("continue", identity=identity)["status"], "busy")
                    self.assertEqual(self.manage("operation", identity=identity)["status"], "continuation_required")
                    ended = self.manage("continue", identity=identity)
                    self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "maintenance_interrupted"))
                self.assertEqual((self.kept("versions"), self.kept("payloads")), ({first}, {first}))
                self.assertEqual(self.manage("status")["current"], first)
        self.assertNotEqual(self.update("9" * 32, "after\n"), first)


# Where an operation's processes can stop, in order: (name, patched owner, attribute, which call, after the real call).
# "_save" points stop at the first save of that phase.
STOPS = (
    ("checking its input", maintenance, "_unchanged", 1, False),
    ("saving retaining", maintenance, "_save", "retaining", False),
    ("retaining", maintenance.payload, "retain", 1, False),
    ("saving retained", maintenance, "_save", "retained", False),
    ("handing off", maintenance.os, "execve", 1, False),
    ("saving preparing", maintenance, "_save", "preparing", False),
    ("preparing", maintenance.install, "prepare", 1, False),
    ("saving prepared", maintenance, "_save", "prepared", False),
    ("checking its input again", maintenance, "_unchanged", 2, False),
    ("saving activating", maintenance, "_save", "activating", False),
    ("activating, before its write", transition, "ACTIVATION", 1, False),
    ("activating, between its writes", transition, "save_json", 1, False),
    ("activating, after its write", transition, "ACTIVATION", 1, True),
    ("saving completed", maintenance, "_save", "completed", False),
)
# Killed, which nothing in the process catches, or failed.
ERRORS = (SystemExit(), Fault("fixture_fault", "fixture"), OSError("fixture"))


@unittest.skipIf(sys.platform == "win32", "Unix only")
class SettleTests(ServiceCaseFixture, unittest.TestCase):
    """Whatever phase an operation stopped in, continue or the next admission ends it from the selection, with no
    effect replayed, and a new operation is then admitted and completes."""

    def setUp(self):
        super().setUp()
        self.first = self.digest

    def fresh(self):
        self.state = private_directory(self.root / uuid.uuid4().hex)
        return self.payload("Fixture notices.\n")

    def payload(self, notices):
        (self.source / "THIRD_PARTY_NOTICES.md").write_text(notices)
        return self.seal()

    def run_process(self, identity, stop=None):
        """Run an operation as its processes would: the original Core, then the incoming one after the handoff."""
        with lease(self.state / "service/operation.lock") as lock, \
                patch.object(maintenance.os, "execve", side_effect=Handoff), \
                patch.object(maintenance.install, "prepare", side_effect=self.prepare), stop or patch.object(sys, "flags"):
            try:
                maintenance.run_operation(self.state, identity, lock.fileno())
            except Handoff:
                maintenance.run_operation(self.state, identity, lock.fileno())

    def stop(self, point, error, action):
        """Patch one point to raise error once: before its real call, or after it."""
        _, owner, name, which, after = point
        name = {"install": "register", "update": "select"}[action] if name == "ACTIVATION" else name
        real, seen = getattr(owner, name), []

        def effect(*args, **kwargs):
            if isinstance(which, str) and args[2] != which:
                return real(*args, **kwargs)
            seen.append(None)
            if len(seen) != (1 if isinstance(which, str) else which):
                return real(*args, **kwargs)
            if after:
                real(*args, **kwargs)
            raise error
        return patch.object(owner, name, side_effect=effect)

    def begin(self, action, identity):
        """Admit an install into fresh state, or an update of a fresh installation; return the digests."""
        first = self.fresh()
        if action == "update":
            self.assertEqual(self.manage("install", identity=FIRST, source=self.source, sha256=first)["status"], "accepted")
            self.run_process(FIRST)
        target = self.payload("target\n")
        status = self.manage("status")
        inputs = {} if action == "install" else {"expected_selection_sha256": status["selection_sha256"]}
        self.assertEqual(self.manage(action, identity=identity, source=self.source, sha256=target, **inputs)["status"], "accepted")
        return first, target

    def finish(self, identity):
        """Continue until the operation ends, running each continuation it starts."""
        for _ in range(len(maintenance.RUNNABLE) + 1):
            reply = self.manage("continue", identity=identity)
            if reply["status"] in maintenance.TERMINAL:
                return reply["operation"]
            self.assertEqual(reply["status"], "accepted", reply)
            self.run_process(identity)
        self.fail(f"continue did not end {identity}")

    def admit_next(self, identity):
        """The next operation, as a caller sends it after reading status: an install where none is installed, else an
        update of the selection status reports. It must be admitted."""
        status = self.manage("status")
        inputs = {"identity": identity, "source": self.source, "sha256": self.payload(identity)}
        if status["status"] == "not_installed":
            reply = self.manage("install", **inputs)
        else:
            reply = self.manage("update", **inputs, expected_selection_sha256=status["selection_sha256"])
        self.assertEqual(reply["status"], "accepted", reply)
        return inputs["sha256"]

    def complete_next(self, identity):
        digest = self.admit_next(identity)
        self.run_process(identity)
        self.assertEqual((self.record(identity)["phase"], self.manage("status")["current"]), ("completed", digest))

    def test_every_stopped_phase_ends_and_the_next_operation_is_admitted(self):
        for ending in ("continue", "admission"):
            for action in ("install", "update"):
                for point in STOPS:
                    for error in ERRORS:
                        with self.subTest(ending=ending, action=action, stop=point[0], error=type(error).__name__):
                            self.check(ending, action, point, error)

    def check(self, ending, action, point, error):
        identity, writes = SECOND, []
        first, target = self.begin(action, identity)
        real = transition.save_json

        def counted(path, value):
            real(path, value)
            writes.append(path.name)
        # Every selection write this operation makes, wherever it stops and however it ends.
        with patch.object(transition, "save_json", side_effect=counted):
            try:
                self.run_process(identity, self.stop(point, error, action))
            except SystemExit:
                pass
            phase = self.record(identity)["phase"]
            if phase not in maintenance.TERMINAL:
                self.assertEqual(self.manage("status")["pending_operation_id"], identity)
                self.assertEqual(self.manage("operation", identity=identity)["status"], "continuation_required")
            if ending == "continue":
                record = self.finish(identity)
                self.assertIsNone(self.manage("status")["pending_operation_id"])
            else:
                self.admit_next("3" * 32)
                record = self.record(identity)
        self.assertIn(record["phase"], maintenance.TERMINAL)
        selected = self.manage("status")["current"]
        if record["phase"] == "completed":
            # The one selection write it made, never repeated.
            self.assertEqual((record["outcome"], writes.count("service.json"), selected), ({"current": target}, 1, target))
        else:
            self.assertEqual(writes.count("service.json"), 0)
            self.assertRegex(record["reason"], r"^[a-z0-9_]+$")
            self.assertEqual(selected, None if action == "install" else first)
            for name in ("versions", "payloads"):
                self.assertFalse((self.state / "service" / name / target).exists())
        # A failure the process catches ends the operation there: only a killed process leaves it to a caller.
        if not isinstance(error, SystemExit):
            self.assertIn(phase, maintenance.TERMINAL)
        if ending == "continue":
            self.complete_next("3" * 32)
        else:
            self.run_process("3" * 32)
            self.assertEqual(self.record("3" * 32)["phase"], "completed")
        # The settlement left a clean first-run or installed state for every later operation.
        self.complete_next("4" * 32)

    def test_a_record_a_killed_write_left_half_written_never_blocks_admission(self):
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        (self.state / "service/operations/.record-killed").write_text("{")
        self.assertEqual(self.manage("status")["pending_operation_id"], FIRST)
        self.assertEqual(self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)["status"], "accepted")
        self.assertEqual((self.record(FIRST)["phase"], self.record(FIRST)["reason"]), ("rejected", "maintenance_superseded"))
        self.assertFalse((self.state / "service/operations/.record-killed").exists())

    def test_continue_ends_what_it_cannot_run(self):
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        with patch.object(maintenance, "_spawn", side_effect=OSError("fixture")):
            ended = self.manage("continue", identity=FIRST)
        self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "maintenance_launch_unavailable"))
        # A retained payload that no longer verifies is never run.
        self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)
        with lease(self.state / "service/operation.lock") as lock, patch.object(maintenance.os, "execve", side_effect=SystemExit), \
                self.assertRaises(SystemExit):
            maintenance.run_operation(self.state, SECOND, lock.fileno())
        retained = self.state / "service/payloads" / self.digest
        retained.chmod(0o700)
        (retained / "requirements.lock").chmod(0o600)
        (retained / "requirements.lock").write_text("changed\n")
        ended = self.manage("continue", identity=SECOND)
        self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "invalid_runtime_payload"))
        self.assertFalse(retained.exists())
        # So is an update whose selection moved since its admission.
        self.manage("install", identity="3" * 32, source=self.source, sha256=self.digest)
        self.assertEqual(self.complete("3" * 32)["phase"], "completed")
        self.manage("update", identity="4" * 32, source=self.source, sha256=self.next_payload(),
                    expected_selection_sha256=self.manage("status")["selection_sha256"])
        record = service_state._json(self.state / "service/service.json")
        save_json(self.state / "service/service.json", record | {"management": record["management"] | {"launch_python": "/x"}})
        ended = self.manage("continue", identity="4" * 32)
        self.assertEqual((ended["status"], ended["operation"]["reason"]), ("rejected", "maintenance_input_changed"))

    def test_a_settlement_that_could_not_be_saved_is_ended_by_continue(self):
        self.manage("install", identity=FIRST, source=self.source, sha256=self.digest)
        real = maintenance._save

        def lose_rejection(state, record, phase, **changes):
            if phase == "rejected":
                raise OSError("fixture")
            return real(state, record, phase, **changes)
        with patch.object(maintenance, "_save", side_effect=lose_rejection), self.assertRaises(OSError):
            self.run_process(FIRST, patch.object(maintenance.payload, "retain", side_effect=Fault("fixture_fault", "fixture")))
        self.assertEqual(self.record(FIRST)["phase"], "retaining")
        self.assertEqual(self.manage("continue", identity=FIRST)["status"], "rejected")
        self.manage("install", identity=SECOND, source=self.source, sha256=self.digest)
        self.assertEqual(self.complete(SECOND)["phase"], "completed")


if __name__ == "__main__":
    unittest.main()
