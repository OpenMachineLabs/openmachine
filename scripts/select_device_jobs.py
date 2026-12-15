#!/usr/bin/env python3
"""Select the device workflow's jobs. Unknown inputs require the complete workflow."""

import json
import os
from pathlib import Path
import re
import subprocess


JOBS = {"go", "python", "licenses", "verifier", "pin"}
WINDOWS = ("om", "memory", "skills", "package", "core", "identity")
ALL = JOBS.union(WINDOWS)


def jobs_for(path: str) -> set[str]:
    if path in {"go.mod", "go.sum"}:
        return {"go", "licenses", "pin", *WINDOWS}
    if path.startswith(("cmd/", "daemon/", "headless/")):
        jobs = {"go", "licenses", "om", "memory", "skills", "package"}  # ./cmd/om ships in the bundle
        if path == "headless/install_windows.go":
            jobs.add("identity")  # test_cli_imports.py checks om's default connection origin
        return jobs
    # go test ./... discovers new packages even under Python or Node paths.
    # The connector has its own Go module and workflow.
    if path.endswith(".go") and not path.startswith(("test/daemon/", "test/headless/", "connector/")):
        return ALL
    # The Windows package check imports test.headless.test_windows_build via unittest.
    if path == "test/__init__.py":
        return {"core", "package"}
    if path == "test/headless/__init__.py":
        return {"go", "om", "memory", "skills", "package"}
    if path == "device/requirements.lock":
        return {"python", "licenses", "identity", "package"}
    if path.startswith("device/") or path == "scripts/build_bundle.py":
        return {"python", "identity", "package"}
    if path.startswith("test/device/"):
        return {"python", "identity"}
    if path in {"scripts/install.sh", "test/headless/test_install_script.py"}:
        return {"python"}
    if path.startswith(".github/actions/tailnet/"):
        return {"go", "om"}
    if path == "scripts/install.ps1":
        return {"om"}
    if path in {"test/headless/test_windows_build.py", "scripts/build_runtime_payload.py", "scripts/build_bash.py"}:
        return {"package"}
    if path == "scripts/test_om.sh":
        return {"go", "om", "memory", "skills", "core"}  # Core checks failure propagation in Git Bash.
    if path.startswith(("test/daemon/", "test/headless/")):
        return {"go", "om", "memory", "skills"}
    if path.startswith("test/vectors/"):
        jobs = {"go", "python", "verifier", "om", "memory", "skills", "identity"}
        if path == "test/vectors/session.json":
            jobs.add("core")
        return jobs
    if path == "scripts/verify-logs.mjs" or path.startswith("test/verifier/"):
        return {"verifier"}
    if path == "access/openmachine_access/__init__.py":
        return {"python", "pin", *WINDOWS}  # the release version
    if path == "THIRD_PARTY_LICENSES.md":
        return {"licenses"}
    if path in {"scripts/bash-inputs.json", "scripts/runtime-inputs.json"}:
        return {"licenses", "package", "core"}
    if path == "scripts/check_licenses.py":
        return {"licenses", "core"}
    if path == "requirements.lock":
        return {"licenses", "om", "package", "core"}
    if path in {"scripts/run_tests.py", "scripts/premerge.py", "scripts/check_repository.py", "scripts/check_dco.py"}:
        return {"core"}
    if path in {".github/workflows/device.yml", "scripts/select_device_jobs.py"}:
        return ALL
    if (path.startswith(("connector/", ".github/", "assets/", "docs/")) or path.endswith(".md")
            or path in {"LICENSE", "NOTICE", ".gitignore"}):
        return set()
    if path == "pyproject.toml" or path.startswith("access/"):
        return {"om", "package", "core"}  # Windows sessions and packaging both install Core
    if path == "test/ownership.json" or (path.startswith("test/") and path.endswith(".py")):
        return {"core"}  # quality tests Core elsewhere
    return ALL


def select(event: str, before: str) -> set[str]:
    if event == "pull_request":
        base = "HEAD^1"  # the base of the merge candidate
    elif event == "push" and re.fullmatch("[0-9a-f]{40}", before) and before != "0" * 40:
        base = before
    else:
        return ALL
    try:
        diff = subprocess.run(["git", "diff", "--name-only", "--no-renames", "-z", base, "HEAD", "--"],
                              stdout=subprocess.PIPE, timeout=30)
    except subprocess.TimeoutExpired:
        print("Timed out reading the change range. Running all jobs.")
        return ALL
    if diff.returncode:
        return ALL
    selected = set()
    for path in filter(None, diff.stdout.split(b"\0")):
        selected.update(jobs_for(os.fsdecode(path)))
    return selected


if __name__ == "__main__":
    jobs = select(os.environ["GITHUB_EVENT_NAME"], os.environ.get("BEFORE", ""))
    suites = [suite for suite in WINDOWS if suite in jobs]
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        for job in sorted(JOBS):
            print(f"{job}={str(job in jobs).lower()}", file=output)
        print(f"windows={str(bool(suites)).lower()}", file=output)
        print(f"suites={json.dumps(suites)}", file=output)
    print("Selected jobs:", ", ".join(sorted(jobs)) or "none")
