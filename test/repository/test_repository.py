"""Focused positive and rejection tests for repository checks."""

import importlib.util
from contextlib import redirect_stderr, redirect_stdout
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from test.support.repository import RepositoryFixture

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("check_repository", ROOT / "scripts/check_repository.py")
rules = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(rules)
RUNNER_SPEC = importlib.util.spec_from_file_location("run_tests", ROOT / "scripts/run_tests.py")
runner = importlib.util.module_from_spec(RUNNER_SPEC)
RUNNER_SPEC.loader.exec_module(runner)
DEVICE_JOBS = ("go", "python", "licenses", "verifier", "pin")
WINDOWS = {"om", "memory", "skills", "package", "core", "identity"}
# Use the workflow's shell, including Git Bash on Windows.
BASH = r"C:\Program Files\Git\bin\bash.exe" if sys.platform == "win32" else "bash"
SELECT_SPEC = importlib.util.spec_from_file_location("select_device_jobs", ROOT / "scripts/select_device_jobs.py")
selector = importlib.util.module_from_spec(SELECT_SPEC)
SELECT_SPEC.loader.exec_module(selector)


class DeviceRange(RepositoryFixture, unittest.TestCase):
    def selected(self, event, before=""):
        output = self.root / ".git/output"
        output.unlink(missing_ok=True)
        env = {**os.environ, "GITHUB_EVENT_NAME": event, "BEFORE": before, "GITHUB_OUTPUT": str(output)}
        subprocess.run([sys.executable, str(ROOT / "scripts/select_device_jobs.py")], env=env, cwd=self.root,
                       check=True, capture_output=True)
        values = dict(line.split("=", 1) for line in output.read_text().splitlines())
        suites = json.loads(values.pop("suites"))
        self.assertEqual(len(set(suites)), len(suites))
        self.assertLessEqual(set(suites), WINDOWS)
        self.assertEqual(values.pop("windows"), "true" if suites else "false")
        self.assertEqual(set(values), set(DEVICE_JOBS))
        self.assertTrue(set(values.values()) <= {"true", "false"})
        return {key for key, value in values.items() if value == "true"}.union(suites)

    def test_change_range_includes_both_ends_of_renames_and_every_pushed_commit(self):
        self.write("test/daemon/old name.go", "source")
        self.commit()
        base = self.git("rev-parse", "HEAD")
        self.write("scripts/install.sh", "installer")
        self.commit()
        self.git("mv", "test/daemon/old name.go", "notes.md")
        self.commit()
        self.assertEqual(self.selected("pull_request"), {"go", "om", "memory", "skills"})
        self.assertEqual(self.selected("push", base), {"go", "python", "om", "memory", "skills"})
        self.assertEqual(self.selected("push", "f" * 40), {*DEVICE_JOBS, *WINDOWS})
        self.assertEqual(self.selected("workflow_dispatch"), {*DEVICE_JOBS, *WINDOWS})
        self.write("notes.md", "documentation")
        self.commit()
        self.assertEqual(self.selected("pull_request"), set())


class RepositoryChecks(unittest.TestCase):
    def test_metadata_accepts_content_without_presentation_gates(self):
        for title in ['Repair login.', 'fixup! temporary work', '[Custom] A useful report',
                      '\u4fee\u590d\u767b\u5f55', 'A' * 120]:
            obj = {'title': title, 'body': 'A concise explanation without fixed headings.',
                   'labels': [{'name': 'bug'}]}
            self.assertEqual(rules.metadata_errors(obj), [])
        obj = {'title': 'Update', 'body': '\u4e2d\u6587 path example'}
        self.assertEqual(rules.metadata_errors(obj), [])
        for bad in [None, '', '  ', 5, 'line\nbreak']:
            self.assertTrue(rules.metadata_errors({**obj, 'title': bad}))
        for bad in [None, '', ' \n', 5, 'bad\0control']:
            self.assertTrue(rules.metadata_errors({**obj, 'body': bad}))

    def test_unicode_data_and_style_do_not_hide_broken_links(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            page = root / 'README.md'
            (root / 'target.md').write_text('# Target\n')
            for text in ['[Target](target.md)\n', 'Unicode: \u4e2d\u6587',
                         'trailing whitespace \n', 'Windows\r\n', '\ufeffBOM\n']:
                page.write_bytes(text.encode())
                self.assertEqual(rules.file_errors(page, root), [])
            for text in ['[Missing](missing.md)\n', '[Outside](../outside.md)\n']:
                page.write_text(text)
                self.assertTrue(rules.file_errors(page, root))

    def test_label_manifest_keeps_api_shape_and_unique_names(self):
        labels = json.loads((ROOT / '.github/labels.json').read_text())
        self.assertEqual(rules.label_errors(labels), [])
        for bad in [{}, [], labels + [labels[0]], [{'name': 'bug'}],
                    [{'name': 'bug', 'color': 'red', 'description': 'Bug'}]]:
            self.assertTrue(rules.label_errors(bad))


    def test_feature_request_template_has_no_type_or_label(self):
        template = (ROOT / ".github/ISSUE_TEMPLATE/feature-request.md").read_text()
        frontmatter = template.split("---", 2)[1]
        self.assertIn('title: "[REQUEST] ', frontmatter)
        self.assertNotIn("\nlabels:", frontmatter)
        self.assertNotIn("\ntype:", frontmatter)
        self.assertNotIn("- Type:", template)
        self.assertNotIn("- Status:", template)

    def test_security_contact_intake_excludes_public_vulnerability_details(self):
        template = (ROOT / ".github/ISSUE_TEMPLATE/security-contact.md").read_text()
        policy = (ROOT / "SECURITY.md").read_text()
        frontmatter = template.split("---", 2)[1]
        self.assertIn('labels: "security"', frontmatter)
        self.assertIn('title: "security(contact):', frontmatter)
        self.assertIn("No security evidence belongs in this public Issue", template)
        self.assertIn("template=security-contact.md", policy)

    def test_bug_template_sets_the_bug_type_and_no_label(self):
        template = (ROOT / ".github/ISSUE_TEMPLATE/bug.md").read_text()
        frontmatter = template.split("---", 2)[1]
        self.assertIn('title: "[BUG] ', frontmatter)
        self.assertNotIn("\nlabels:", frontmatter)
        self.assertIn('\ntype: "Bug"\n', frontmatter)


    def checker(self, argv):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = rules.main(argv)
        return result, out.getvalue(), err.getvalue()

    def test_source_and_metadata_failures_are_independent_across_body_edits(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / ".github").mkdir()
            (root / ".github/labels.json").write_text(json.dumps([
                {"name": "maintenance", "color": "ffffff", "description": "Repository maintenance."}]))
            source = root / "README.md"
            source.write_text("# Valid source\n")
            event = root / "event.json"
            obj = {"title": "docs(repo): explain the bounded change", "body": ""}
            event.write_text(json.dumps({"pull_request": obj}))
            environment = {"GITHUB_EVENT_NAME": "pull_request", "GITHUB_EVENT_PATH": str(event)}
            with patch.object(rules, "ROOT", root), patch.object(rules, "git", return_value="README.md\0"), \
                    patch.dict(os.environ, environment):
                self.assertEqual(self.checker(["--mode", "source"])[0], 0)
                self.assertEqual(self.checker(["--mode", "metadata"])[0], 1)
                obj["body"] = "Actual change and measured validation; known limitation remains."
                event.write_text(json.dumps({"pull_request": obj}))
                self.assertEqual(self.checker(["--mode", "metadata"])[0], 0)
                self.assertEqual(self.checker(["--mode", "source"])[0], 0)
                source.write_text("[Missing](missing.md)\n")
                self.assertEqual(self.checker(["--mode", "source"])[0], 1)
                obj["body"] += "\nMore review context."
                event.write_text(json.dumps({"pull_request": obj}))
                self.assertEqual(self.checker(["--mode", "metadata"])[0], 0)
                self.assertEqual(self.checker(["--mode", "source"])[0], 1)

    def test_local_metadata_json_preflight_uses_the_ci_validator_without_source_reads(self):
        with tempfile.TemporaryDirectory() as directory:
            event = Path(directory) / "pr.json"
            obj = {"title": "docs(repo): explain $(false) literally", "body": "Actual validation and limitations."}
            event.write_text(json.dumps({"pull_request": obj}))
            arguments = ["--mode", "metadata", "--event-name", "pull_request", "--event-path", str(event)]
            with patch.object(rules, "git", side_effect=AssertionError("Metadata must not read source")), \
                    patch.dict(os.environ, {"GITHUB_EVENT_NAME": "push", "GITHUB_EVENT_PATH": "/absent/event.json"}):
                self.assertEqual(self.checker(arguments)[0], bool(rules.metadata_errors(obj)))
                obj["body"] = " "
                event.write_text(json.dumps({"pull_request": obj}))
                self.assertEqual(self.checker(arguments)[0], bool(rules.metadata_errors(obj)))
                for incomplete in (["--mode", "metadata"], arguments[:-2], ["--event-path", str(event)]):
                    with self.subTest(arguments=incomplete), redirect_stderr(io.StringIO()), \
                            self.assertRaises(SystemExit) as failure:
                        rules.main(incomplete)
                    self.assertEqual(failure.exception.code, 2)

    def test_source_mode_never_audits_development_history(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / ".github").mkdir()
            (root / ".github/labels.json").write_text(json.dumps([
                {"name": "maintenance", "color": "ffffff", "description": "Maintenance."}]))
            for event in ("push", "pull_request"):
                with patch.object(rules, "ROOT", root), patch.object(rules, "git", return_value="") as git:
                    self.assertEqual(self.checker(["--mode", "source", "--event-name", event,
                                                   "--event-path", "/absent/event.json"])[0], 0)
                    self.assertEqual(git.call_args.args[1], "ls-files")


    def test_metadata_edits_cannot_rerun_or_replace_required_code_checks(self):
        quality = (ROOT / ".github/workflows/quality.yml").read_text()
        metadata = (ROOT / ".github/workflows/metadata.yml").read_text()
        self.assertIn("check_repository.py --mode source", quality)
        self.assertIn("check_repository.py --mode metadata", metadata)
        self.assertIn("if: github.event.action != 'edited' || github.event.changes.base", quality)
        for name in ("repository", "runtime"):
            self.assertIn(f"'{name}-metadata-edit' || '{name}'", quality)
        self.assertIn("'metadata' || 'code'", quality)
        for workflow in (quality, metadata):
            self.assertIn("persist-credentials: false", workflow)
            self.assertNotIn("pull_request_target:", workflow)
            self.assertNotIn(": write", workflow)


    def test_go_connector_runs_only_for_its_module_and_never_for_text_edits(self):
        quality = (ROOT / ".github/workflows/quality.yml").read_text()
        connector = (ROOT / ".github/workflows/connector.yml").read_text()
        self.assertNotIn("go test", quality)
        # Not a required check: a path filter cannot strand a required status.
        self.assertIn("  pull_request:\n    types: [opened, synchronize, reopened]\n"
                      "    paths:\n      - \"connector/**\"\n      - \".github/workflows/connector.yml\"\n", connector)
        self.assertIn("  push:\n    branches: [main]\n    paths:", connector)
        self.assertNotIn("edited", connector)
        self.assertIn("  connector:\n    name: connector\n", connector)
        self.assertIn("go test -count=1 -v ./...", connector)
        self.assertEqual(connector.count('      - ".github/actions/tailnet/**"'), 2)
        self.assertEqual(connector.count("uses: ./.github/actions/tailnet"), 2)
        action = (ROOT / ".github/actions/tailnet/action.yml").read_text()
        self.assertIn('CGO_ENABLED: "0"', action)
        self.assertIn("if: steps.binaries.outputs.cache-hit != 'true'", action)
        self.assertIn("persist-credentials: false", connector)
        self.assertNotIn("pull_request_target:", connector)
        self.assertNotIn(": write", connector)

    def test_codeowners_routes_all_paths_to_core_maintainers(self):
        lines = (ROOT / '.github/CODEOWNERS').read_text().splitlines()
        rules = [line.strip() for line in lines
                 if line.strip() and not line.lstrip().startswith('#')]
        self.assertEqual(rules, ["* @" + "OpenMachineLabs/" + "core-maintainers"])

    def test_all_workflows_use_explicit_github_hosted_runners(self):
        expected_jobs = {"quality.yml": 2, "connector.yml": 1, "metadata.yml": 1, "labels.yml": 1, "dco.yml": 1,
                         "device.yml": 7}
        workflows = {path.name: path.read_text()
                     for path in (ROOT / ".github/workflows").glob("*.yml")}
        self.assertEqual(set(workflows), set(expected_jobs))
        for name, expected_count in expected_jobs.items():
            with self.subTest(workflow=name):
                workflow = workflows[name]
                self.assertNotIn("CORE_CI_RUNNER", workflow)
                self.assertIn("persist-credentials: false", workflow)
                self.assertNotIn("pull_request_target:", workflow)
                if name == "device.yml":
                    # Go and Python name hosted runners literally in their matrices. Also check the selection, the
                    # verifier, the license check, the connector pin and `device`, which can be required
                    # because it always runs.
                    self.assertEqual(workflow.count("    runs-on: " + chr(36) + "{{ matrix.os }}"), 2)
                    self.assertEqual(workflow.count("        os: [ubuntu-24.04, macos-15]"), 2)
                    self.assertEqual(workflow.count("    runs-on: ubuntu-24.04"), 5)
                    self.assertNotIn(": write", workflow)
                    self.assertNotIn("paths:", workflow)
                else:
                    self.assertEqual(workflow.count("    runs-on: ubuntu-24.04"), expected_count)
                    self.assertNotIn("runs-on: " + chr(36) + "{{", workflow)

    def test_session_vector_alone_selects_the_core_parser(self):
        with patch.object(runner, "changed_paths", return_value={"test/vectors/session.json"}):
            plan = runner.make_plan(ROOT, "HEAD")
        self.assertEqual(plan["tests"], ["test/unit/access/test_sessions.py"])
        self.assertTrue(plan["runtime_required"])

    def test_device_runs_only_the_jobs_a_change_needs_and_fails_toward_running(self):
        everything = {*DEVICE_JOBS, *WINDOWS}
        for paths, jobs in [
            (("README.md", "docs/om.md", "docs/\u4e2d\u6587 notes.md", ".github/AGENTS.md", "assets/x.png"), set()),
            (("test/README.md",), set()),
            (("access/openmachine_access/cli.py", "test/unit/access/test_x.py", "connector/go.mod"), {"om", "package", "core"}),
            (("test/repository/test_repository.py",), {"core"}),
            (("test/ownership.json",), {"core"}),
            (("test/new_package/new_test.go",), everything),
            (("test/device/coverage_test.go",), everything),
            (("test/verifier/coverage_test.go",), everything),
            (("device/coverage_test.go",), everything),
            (("access/coverage_test.go",), everything),
            (("test/__init__.py",), {"core", "package"}),
            (("test/headless/__init__.py",), {"go", "om", "memory", "skills", "package"}),
            (("test/new_package/fixture.dat",), everything),
            (("connector/node.go",), set()),  # its release checks the pin
            (("daemon/local.go",), {"go", "licenses", "om", "memory", "skills", "package"}),
            (("headless/install_windows.go",), {"go", "licenses", "om", "memory", "skills", "package", "identity"}),
            (("go.mod",), {"go", "licenses", "pin", *WINDOWS}),
            (("go.sum",), {"go", "licenses", "pin", *WINDOWS}),
            (("test/daemon/x_test.go",), {"go", "om", "memory", "skills"}),
            (("scripts/test_om.sh",), {"go", "om", "memory", "skills", "core"}),
            (("device/openmachine_device/store.py",), {"python", "identity", "package"}),
            (("test/device/test_connector.py",), {"python", "identity"}),
            (("scripts/install.sh",), {"python"}),
            (("test/headless/test_install_script.py",), {"python"}),
            (("scripts/install.ps1",), {"om"}),
            (("test/headless/test_windows_build.py",), {"package"}),
            (("scripts/build_bundle.py",), {"python", "identity", "package"}),
            (("scripts/build_runtime_payload.py", "scripts/build_bash.py"), {"package"}),
            (("scripts/bash-inputs.json",), {"licenses", "package", "core"}),
            (("scripts/runtime-inputs.json",), {"licenses", "package", "core"}),
            (("access/openmachine_access/__init__.py",), {"python", "pin", *WINDOWS}),
            (("device/requirements.lock",), {"python", "licenses", "identity", "package"}),
            (("requirements.lock", "THIRD_PARTY_LICENSES.md"), {"licenses", "om", "package", "core"}),
            (("THIRD_PARTY_LICENSES.md",), {"licenses"}),
            (("pyproject.toml", "scripts/run_tests.py"), {"om", "package", "core"}),
            (("scripts/check_dco.py",), {"core"}),
            (("scripts/check_licenses.py",), {"licenses", "core"}),
            (("scripts/verify-logs.mjs",), {"verifier"}),
            (("test/vectors/logs.json",), {"go", "python", "verifier", "om", "memory", "skills", "identity"}),
            (("test/vectors/session.json",), {"go", "python", "verifier", "om", "memory", "skills", "identity", "core"}),
            ((".github/workflows/device.yml",), everything),
            (("scripts/select_device_jobs.py",), everything),
            ((".github/actions/tailnet/action.yml",), {"go", "om"}),
            (("README.md", "new/unknown.txt"), everything),
        ]:
            with self.subTest(paths=paths):
                self.assertEqual(set().union(*(selector.jobs_for(path) for path in paths)), jobs)
        # Core's runner leaves these paths to the device workflow, so each must select a job.
        for prefix in runner.DEVICE_PATHS:
            with self.subTest(path=prefix):
                path = prefix + "x" if prefix.endswith("/") else prefix
                self.assertTrue(selector.jobs_for(path))
        self.assertEqual(selector.select("workflow_dispatch", ""), everything)
        for before in ("", "0" * 40, "--stat"):
            self.assertEqual(selector.select("push", before), everything)
        timeout = subprocess.TimeoutExpired("git", 30)
        with redirect_stdout(io.StringIO()), patch.object(subprocess, "run", side_effect=timeout):
            self.assertEqual(selector.select("pull_request", ""), everything)
        workflow = (ROOT / ".github/workflows/device.yml").read_text()
        self.assertIn("run: python3 scripts/select_device_jobs.py", workflow)
        self.assertIn("github.event.pull_request.number || github.run_id", workflow)
        self.assertIn("cancel-in-progress: ${{ github.event_name == 'pull_request' }}", workflow)
        self.assertNotIn("ready_for_review", workflow)
        windows = workflow.split("\n  windows:\n")[1].split("\n  verifier:\n")[0]
        self.assertIn("    runs-on: windows-2025", windows)
        self.assertIn("      fail-fast: false\n", windows)
        self.assertIn("      matrix:\n        suite: ${{ fromJSON(needs.changes.outputs.suites) }}", windows)
        self.assertIn("run: bash scripts/test_om.sh all", workflow)
        self.assertIn("SUITE: ${{ matrix.suite }}", windows)
        self.assertIn('run: bash scripts/test_om.sh "$SUITE"', windows)
        self.assertIn("    if: always()\n    needs: [changes, go, python, windows, verifier, licenses, pin]\n", workflow)
        self.assertIn('test "$CHANGES" = success', workflow)
        for job in (*DEVICE_JOBS, "windows"):
            self.assertIn("${{ needs.changes.outputs.%s }}:${{ needs.%s.result }}" % (job, job), workflow)
        gate = workflow.split("\n  device:\n")[1].split("        run: |\n")[1]
        selected = ["true:success"] + ["false:skipped"] * len(DEVICE_JOBS)
        for changes, jobs, success in [
            ("success", selected, True), ("failure", selected, False), ("success", selected[:-1], False),
            ("success", ["true:failure", *selected[1:]], False),
            ("success", ["true:skipped", *selected[1:]], False),
            ("success", [*selected[:-1], "false:success"], False),
        ]:
            result = subprocess.run([BASH, "-e", "-c", gate], capture_output=True, timeout=15,
                                    env={**os.environ, "CHANGES": changes, "JOBS": " ".join(jobs)})
            self.assertEqual(result.returncode == 0, success, (changes, jobs, result.stderr))

    def test_windows_build_steps_report_each_failure_and_finish_independent_work(self):
        workflow = (ROOT / ".github/workflows/device.yml").read_text()
        windows = workflow.split("\n  windows:\n")[1].split("\n  verifier:\n")[0]
        # Run the actual Git Bash steps with stand-ins for the tools, including Core's Python.
        tools = """
            RUNNER_TEMP=stage PY314=python PYTHON312_SHA256=archive GITHUB_SHA=candidate
            record() { echo "$*"; [[ -z $FAIL || $* != *"$FAIL"* ]]; }
            go() { record "$@"; }
            python() { record "$@"; }
            function stage/core/Scripts/python.exe { record "$@"; }
            curl() { :; }
        """
        core = ["-m venv", "install -r", "wheel --no-deps", "install --no-deps"]
        for name, suite, commands in [
            ("Install Core", "om", core + ["vet ./...", "build ./cmd/om"]),
            ("Install Core", "package", core),
            ("Build om's Windows folders", "package", ["build_bundle.py", "build_runtime_payload.py", "build_bash.py"]),
        ]:
            step = windows.split("      - name: " + name)[1].split("\n      - ")[0].split("        run: |\n")[1]
            for fail in ["", *commands]:
                with self.subTest(suite=suite, fail=fail), tempfile.TemporaryDirectory() as directory:
                    result = subprocess.run([BASH, "-e", "-o", "pipefail", "-c", tools + step], cwd=directory,
                                            capture_output=True, text=True, timeout=15,
                                            env={**os.environ, "SUITE": suite, "FAIL": fail})
                    self.assertEqual(result.returncode == 0, not fail, result.stderr)
                    # Only later steps of the same Core installation depend on a failed command.
                    expected = core[:core.index(fail) + 1] + commands[len(core):] if fail in core else commands
                    self.assertEqual(len(result.stdout.splitlines()), len(expected), result.stdout)
                    for command in expected:
                        self.assertEqual(result.stdout.count(command), 1, result.stdout)

    def test_om_runs_each_test_once_and_reports_failure_from_any_group(self):
        def commands(suite, fail=""):
            script = 'go() { echo "$*"; [[ $* != "$FAIL" ]]; }\nsource scripts/test_om.sh "$1"'
            result = subprocess.run([BASH, "-c", script, "ci", suite], cwd=ROOT, timeout=15, text=True,
                                    capture_output=True, env={**os.environ, "FAIL": fail})
            self.assertEqual(result.returncode == 0, not fail, (suite, fail, result.stderr))
            return result.stdout.splitlines()

        names = {"TestFuture", "TestSkillsFuture", "TestSkillsDailyPassFuture", "TestMemoryFuture",
                 "TestLogFuture", "TestSessionProxyFuture", "TestWindowsSessionsFuture", "FuzzFuture", "ExampleFuture"}
        for path in (ROOT / "test").rglob("*_test.go"):
            names.update(re.findall(r"^func (Test\w+)\(", path.read_text(encoding="utf-8"), re.MULTILINE))
        for suites in (("all",), ("om", "memory", "skills")):
            ran = []
            for suite in suites:
                groups = commands(suite)
                for command in groups:
                    self.assertIn("test -count=1 ", command)
                    args = command.split()
                    self.assertEqual(args[-1], "./...")
                    self.assertTrue("-run" in args or "-skip" in args)
                    self.assertNotIn("-short", args)
                    if suite != "all":
                        self.assertIn("-v", args)
                        self.assertEqual(args[args.index("-timeout") + 1], "20m")
                    matched = names.copy()
                    if "-run" in args:
                        pattern = args[args.index("-run") + 1]
                        matched = {name for name in matched if re.search(pattern, name)}
                    if "-skip" in args:
                        pattern = args[args.index("-skip") + 1]
                        matched = {name for name in matched if not re.search(pattern, name)}
                    if suite == "memory":
                        self.assertEqual(matched, {name for name in names if name.startswith(("TestMemory", "TestLog"))})
                    if suite == "skills":
                        self.assertEqual(matched, {name for name in names if name.startswith("TestSkills")})
                    if suite == "om" and command == groups[-1]:
                        # Account-wide changes run after the session and loopback tests.
                        self.assertEqual(matched, {name for name in names if name == "TestSessionProxy"
                                                   or name.startswith(("TestOwnProxy", "TestKeepOnline"))})
                    if suite == "all" and command == groups[-1]:
                        self.assertEqual(matched, {"TestSkillsDailyPass", "TestSkillsSendRule", "TestSkillsSignedRequestsAreLimited"})
                    ran.extend(matched)
                    self.assertCountEqual(commands(suite, fail=command), groups)
            self.assertCountEqual(ran, names)

    def test_every_pull_request_commit_is_checked_for_sign_off(self):
        dco = (ROOT / ".github/workflows/dco.yml").read_text()
        self.assertIn("  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n", dco)
        self.assertNotIn("paths:", dco)  # A required check is never skipped by a path filter.
        self.assertIn("  dco:\n    name: dco\n", dco)
        self.assertIn("fetch-depth: 0", dco)
        self.assertIn('python3 scripts/check_dco.py "$BASE" "$HEAD"', dco)
        self.assertNotIn(": write", dco)

    def test_metadata_is_data_not_executable_code(self):
        body = (ROOT / ".github/PULL_REQUEST_TEMPLATE.md").read_text()
        obj = {"title": "docs(repo): describe $(false) literally", "body": body + "\n`exit 1`\n"}
        self.assertEqual(rules.metadata_errors(obj), [])


if __name__ == "__main__":
    unittest.main()
