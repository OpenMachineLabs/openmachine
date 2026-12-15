"""Assemble the runtime for this host's target from pinned inputs and one explicit Core wheel. A Windows runtime is
only Python with Core installed and its bytecode compiled, which om runs as it is: Core's management, which reads the
wheelhouse and the manifest, does not run there."""

import argparse
import contextlib
from email.parser import BytesParser
import hashlib
from importlib.util import source_from_cache
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import zipfile

from openmachine_access.service import payload

WINDOWS = "windows-x86_64"
HOST = WINDOWS if sys.platform == "win32" else payload.host_target()


def fetch(item: dict, destination: Path) -> None:
    if not destination.exists():
        with urllib.request.urlopen(item["url"], timeout=120) as source, destination.open("xb") as output:
            shutil.copyfileobj(source, output)
    with destination.open("rb") as source:
        if hashlib.file_digest(source, "sha256").hexdigest() != item["sha256"]:
            raise ValueError("An input archive differs from its pinned digest; preserve it for diagnosis.")


def extract(source: Path, destination: Path) -> None:
    with tarfile.open(source) as archive:
        members = archive.getmembers()
        # No hard links: retain ordinary internal symlinks while avoiding archive
        # hard-link alias behavior on build interpreters with older tar filters.
        if (len(members) > payload.FILE_LIMIT
                or sum(member.size for member in members) > payload.BYTE_LIMIT
                or any(not (member.isfile() or member.isdir() or member.issym()) for member in members)):
            raise ValueError("Unsupported input archive members")
        archive.extractall(destination, members=members, filter="data")


def run(argv: list[str], env: dict[str, str]) -> None:
    subprocess.run(argv, cwd="/", env=env, stdin=subprocess.DEVNULL, check=True, timeout=300)


def bubblewrap(item: dict, cache: Path, output: Path) -> None:
    """Build the pinned bubblewrap release, statically linked, as the payload's bwrap: the sandbox of
    restricted sessions on a machine whose own bubblewrap is missing. Needs meson, ninja, pkg-config, a C
    compiler and the static libcap."""
    archive = cache / (item["sha256"] + ".tar.xz")
    fetch(item, archive)
    with tempfile.TemporaryDirectory() as work:
        extract(archive, Path(work))
        source, build = Path(work) / ("bubblewrap-" + item["version"]), Path(work) / "build"
        env = payload.environment()
        run(["meson", "setup", str(build), str(source), "--buildtype=release", "--prefer-static", "-Dc_link_args=-static",
             "-Dselinux=disabled", "-Dman=disabled", "-Dtests=false", "-Dbash_completion=disabled",
             "-Dzsh_completion=disabled"], env)
        run(["ninja", "-C", str(build), "bwrap"], env)
        built = (build / "bwrap").read_bytes()
        headers, (size, count) = struct.unpack_from("<Q", built, 32)[0], struct.unpack_from("<HH", built, 54)
        if any(struct.unpack_from("<I", built, headers + index * size)[0] == 3 for index in range(count)):
            raise ValueError("the built bwrap asks for a dynamic loader")  # A PT_INTERP program header.
        (output / "bwrap").write_bytes(built)
        (output / "bwrap").chmod(0o755)
        shutil.copyfile(source / "COPYING", output / "bwrap.COPYING")
    run([str(output / "bwrap"), "--version"], env)


def pack_windows_bytecode(root: Path) -> None:
    """Windows Python searches python313.zip before Lib. Keep the session's pure Python dependencies
    together so each new Core process opens fewer files. Core and packages with native code stay on disk."""
    library = root / "Lib"
    # A package imported from the ZIP can't see its siblings on disk. Select whole packages
    # without file dependencies and include their typing resources. __pycache__ holds loose modules.
    stdlib = ("collections", "encodings", "importlib", "json", "pathlib", "re", "sysconfig", "zipfile", "zoneinfo")
    dependencies = ("annotated_types", "pydantic", "typing_inspection")
    with zipfile.ZipFile(root / "python313.zip", "x") as archive:
        for base, packages in ((library, stdlib), (library / "site-packages", dependencies)):
            for package in ("__pycache__", *packages):
                for path in sorted((base / package).rglob("*")):
                    if path.is_dir() or path.suffix == ".py":
                        continue
                    if path.suffix == ".pyc":
                        # zipimport expects module.pyc instead of __pycache__/module.cpython-313.pyc.
                        entry = Path(source_from_cache(path)).with_suffix(".pyc")
                    elif path.name == "py.typed" or path.suffix == ".pyi":
                        entry = path
                    else:
                        raise ValueError(f"Unexpected file in a pure Python package: {path}")
                    archive.writestr(zipfile.ZipInfo(entry.relative_to(base).as_posix()), path.read_bytes())
                    if path.suffix == ".pyc":
                        path.unlink()


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--wheel", type=Path, required=True)
    parser.add_argument("--requirements", type=Path, required=True)
    parser.add_argument("--commit", required=True, help="Exact source commit used to build the selected wheel")
    parser.add_argument("--output", type=Path, required=True, help="A new payload directory; never overwrite an existing build")
    parser.add_argument("--cache", type=Path, required=True, help="Directory for checksum-verified input archives")
    parser.add_argument("--target", choices=[*payload.TARGETS, WINDOWS], default=HOST,
                        help="The payload's target; the build host must be one (default: this host's)")
    args = parser.parse_args()
    if args.target is None or args.target != HOST or not re.fullmatch(r"[0-9a-f]{40}", args.commit):
        parser.error("Build on a host of the target and select an exact source commit.")
    wheel, requirements = args.wheel.resolve(strict=True), args.requirements.resolve(strict=True)
    lines = [line.strip() for line in requirements.read_text().splitlines() if line.strip() and not line.lstrip().startswith("#")]
    if not lines or any(not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]*==[A-Za-z0-9][A-Za-z0-9_.+!-]*", line) for line in lines):
        parser.error("Requirements must pin every dependency without index overrides or source inputs.")
    with zipfile.ZipFile(wheel) as archive:
        metadata = [name for name in archive.namelist() if re.fullmatch(r"[^/]+\.dist-info/METADATA", name)]
        if len(metadata) != 1:
            parser.error("Select one Core wheel.")
        package = BytesParser().parsebytes(archive.read(metadata[0]))
        if package["Name"] != "openmachine-access" or not package["Version"]:
            parser.error("The selected wheel is not Open Machine.")
        if archive.read("openmachine_access/service/payload.py") != Path(payload.__file__).read_bytes():
            parser.error("Install the selected Core wheel in the build environment before running this script.")
        version = package["Version"]
    inputs = json.loads(Path(__file__).with_name("runtime-inputs.json").read_text())[args.target]
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    cache = args.cache.resolve()
    cache.mkdir(parents=True, exist_ok=True)
    archive = cache / (inputs["python"]["sha256"] + ".tar.gz")
    fetch(inputs["python"], archive)
    extract(archive, output)
    windows = args.target == WINDOWS
    scripts = output / ("python/Scripts" if windows else "python/bin")
    python = str(output / "python/python.exe" if windows else scripts / "python3")
    env = payload.environment()
    if windows:
        # Windows' sockets, pip's temporary files and Core's Path.home() need these.
        env.update({key: os.environ[key] for key in ("SYSTEMROOT", "TEMP", "USERPROFILE")})
    # The wheelhouse and lock, which Windows does not keep.
    with tempfile.TemporaryDirectory() if windows else contextlib.nullcontext(output) as home:
        wheels, lock = Path(home) / "wheels", Path(home) / "requirements.lock"
        wheels.mkdir()
        shutil.copyfile(requirements, lock)
        shutil.copyfile(wheel, wheels / wheel.name)
        # Only the producer downloads. Both bootstrap population and user-side
        # preparation use the complete local wheelhouse without source builds.
        download_env = {key: value for key, value in env.items() if key != "PIP_NO_INDEX"}
        run([python, "-I", "-B", "-m", "pip", "download", "--index-url", "https://pypi.org/simple",
             "--only-binary=:all:", "--no-deps", "--platform", inputs["platform"],
             "--implementation", "cp", "--python-version", "3.13", "--abi", "cp313",
             "--dest", str(wheels), "-r", str(lock)], download_env)
        original_entries = set(scripts.iterdir())
        run([python, "-I", "-B", "-m", "pip", "install", "--no-index", "--find-links", str(wheels),
             "--no-deps", "--only-binary=:all:", "--no-compile", "-r", str(lock),
             "openmachine-access==" + version], env)
        if windows:
            # Precompile the entire runtime with its own Python. Keep the build path out of the bytecode.
            run([python, "-I", "-B", "-m", "compileall", "-q", "-f", "--invalidation-mode", "unchecked-hash",
                 "-s", str(output), str(output / "python/Lib")], env)
            pack_windows_bytecode(output / "python")
        run([python, "-I", "-B", "-m", "pip", "check"], env)
        run([python, "-I", "-B", "-m", "openmachine_access", "capabilities"], env)
        # Generated entry-point scripts contain the build path. The relocatable
        # bootstrap uses python -m; the final venv creates its own correct entries.
        for entry in set(scripts.iterdir()) - original_entries:
            if not entry.is_file() or entry.is_symlink():
                raise ValueError("Unexpected generated entry point")
            entry.unlink()
    if windows:
        print(json.dumps({"payload": str(output), "signed": False}))
        return
    notices = ""
    if "bubblewrap" in inputs:
        bubblewrap(inputs["bubblewrap"], cache, output)
        notices = ("bwrap: bubblewrap " + inputs["bubblewrap"]["version"] + ", LGPL-2.0-or-later (bwrap.COPYING), built unmodified "
                   "from " + inputs["bubblewrap"]["url"] + " (SHA-256 " + inputs["bubblewrap"]["sha256"] + ") by "
                   "scripts/build_runtime_payload.py and statically linked with the build host's libcap (BSD-3-Clause or "
                   "GPL-2.0-only) and GNU C Library (LGPL-2.1-or-later).\n\n")
    (output / "THIRD_PARTY_NOTICES.md").write_text(
        "# Runtime inputs\n\n"
        "Python: python-build-standalone " + inputs["python"]["build"] +
        "; retain python/lib/python3.13/LICENSE.txt and all bundled dependency licenses.\n\n"
        "Source and build recipe: https://github.com/astral-sh/python-build-standalone/tree/" + inputs["python"]["build"] + ".\n\n"
        + notices +
        "Python's original input URL and digest are in manifest.json. Dependency licenses remain in their wheels "
        "and installed distribution metadata. Product publication must fulfill the corresponding-source "
        "and notice obligations for all bundled components; this assembly is not signed product acceptance.\n")
    manifest = {"format": 1, "target": payload.TARGETS[args.target],
                "core": {"version": version, "commit": args.commit, "wheel": "wheels/" + wheel.name},
                "python": inputs["python"], "files": payload.inventory(output)}
    raw = (json.dumps(manifest, sort_keys=True, separators=(",", ":")) + "\n").encode()
    (output / "manifest.json").write_bytes(raw)
    digest = hashlib.sha256(raw).hexdigest()
    payload.verify(output, digest)
    print(json.dumps({"payload": str(output), "sha256": digest, "files": len(manifest["files"]),
                      "bytes": sum(item.get("bytes", 0) for item in manifest["files"].values()),
                      "signed": False}))


if __name__ == "__main__":
    main()
