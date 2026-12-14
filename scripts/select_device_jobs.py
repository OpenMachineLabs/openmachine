#!/usr/bin/env python3
"""Select the device workflow's jobs. Unknown inputs require the complete workflow."""

import os
from pathlib import Path
import re
import subprocess


JOBS = {"go", "python", "licenses", "verifier", "pin", "windows"}


def jobs_for(path: str) -> set[str]:
    if path in {"go.mod", "go.sum"}:
        return {"go", "licenses", "pin", "windows"}
    if path.startswith(("cmd/", "daemon/", "headless/")):
        return {"go", "licenses", "windows"}  # licenses follows the build graph of ./cmd/om
    if path == "device/requirements.lock":
        return {"python", "licenses", "windows"}
    if path.startswith(("device/", "test/device/")) or path in {"test/headless/test_install_script.py", "scripts/build_bundle.py"}:
        return {"python", "windows"}
    if path == "scripts/install.sh":
        return {"python"}
    if path.startswith(("test/daemon/", "test/headless/")):
        return {"go", "windows"}
    if path.startswith("test/vectors/"):
        return {"go", "python", "verifier", "windows"}
    if path == "scripts/verify-logs.mjs" or path.startswith("test/verifier/"):
        return {"verifier"}
    if path == "access/openmachine_access/__init__.py":
        return {"python", "pin", "windows"}  # the release version
    if path == "THIRD_PARTY_LICENSES.md":
        return {"licenses"}
    if path in {"requirements.lock", "scripts/check_licenses.py", "scripts/bash-inputs.json", "scripts/runtime-inputs.json"}:
        return {"licenses", "windows"}
    if path in {"scripts/install.ps1", "scripts/build_runtime_payload.py", "scripts/build_bash.py", "pyproject.toml",
                "scripts/run_tests.py", "scripts/premerge.py", "scripts/check_repository.py", "scripts/check_dco.py"}:
        return {"windows"}
    if path in {".github/workflows/device.yml", "scripts/select_device_jobs.py"}:
        return JOBS
    if path.startswith(".github/actions/tailnet/"):
        return {"windows"}
    if (path.startswith(("connector/", ".github/", "assets/", "docs/")) or path.endswith(".md")
            or path in {"LICENSE", "NOTICE", ".gitignore"}):
        return set()
    if path.startswith(("access/", "test/")):
        return {"windows"}  # quality tests Core elsewhere
    return JOBS


def select(event: str, before: str) -> set[str]:
    if event == "pull_request":
        base = "HEAD^1"  # the base of the merge candidate
    elif event == "push" and re.fullmatch("[0-9a-f]{40}", before) and before != "0" * 40:
        base = before
    else:
        return JOBS
    diff = subprocess.run(["git", "diff", "--name-only", "--no-renames", "-z", base, "HEAD", "--"],
                          stdout=subprocess.PIPE, timeout=30)
    if diff.returncode:
        return JOBS
    selected = set()
    for path in filter(None, diff.stdout.split(b"\0")):
        selected.update(jobs_for(os.fsdecode(path)))
    return selected


if __name__ == "__main__":
    jobs = select(os.environ["GITHUB_EVENT_NAME"], os.environ.get("BEFORE", ""))
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        for job in sorted(JOBS):
            print(f"{job}={str(job in jobs).lower()}", file=output)
    print("Selected jobs:", ", ".join(sorted(jobs)) or "none")
