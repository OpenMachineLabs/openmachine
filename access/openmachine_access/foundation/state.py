"""Shared private-directory, durable JSON and cooperative file-lock mechanics."""

from contextlib import contextmanager
import json
import os
from pathlib import Path
import stat
import sys
import tempfile
import time

from openmachine_access.foundation.sanitize import Fault

if sys.platform == "win32":
    import msvcrt
else:
    import fcntl

ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION = 5, 32


def private_directory(path: Path) -> Path:
    if not path.is_absolute():
        raise Fault("invalid_state", "The state directory must be an absolute path.")
    # On Windows a mode would replace the profile's permissions with ones om refuses: SYSTEM, Administrators, OWNER RIGHTS.
    path.mkdir(**({} if sys.platform == "win32" else {"mode": 0o700}), parents=True, exist_ok=True)
    info = path.lstat()
    if sys.platform == "win32":
        # The profile's permissions protect state on Windows; a link or junction would lead elsewhere.
        if not stat.S_ISDIR(info.st_mode) or info.st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            raise Fault("unsafe_state", "State directories must be directories, not links or junctions.")
    elif not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise Fault("unsafe_state", "State directories must be owned by this user with mode 0700.")
    return path.resolve()


def save_json(path: Path, value: dict) -> None:
    fd, name = tempfile.mkstemp(prefix=".record-", dir=path.parent)
    try:
        with os.fdopen(fd, "w") as stream:
            json.dump(value, stream, sort_keys=True)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        if sys.platform == "win32":
            _replace(name, path)  # Windows cannot open a directory to sync it.
        else:
            os.replace(name, path)
            directory = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
    finally:
        Path(name).unlink(missing_ok=True)


def _replace(source: str, target: Path) -> None:
    """Windows refuses to replace a file that another process has open, as a scanner briefly does."""
    deadline = time.monotonic() + 2
    while True:
        try:
            return os.replace(source, target)
        except PermissionError as error:
            if error.winerror not in (ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION) or time.monotonic() >= deadline:
                raise
        time.sleep(0.02)


@contextmanager
def lease(path: Path, *, shared: bool = False, wait: bool = False, create: bool = True):
    flags = os.O_RDWR | os.O_CREAT if create else os.O_RDONLY
    fd = os.open(path, flags if sys.platform == "win32" else flags | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "rb") as lease:
        try:
            if sys.platform == "win32":
                _lock_first_byte(fd, wait)
            else:
                fcntl.flock(lease, (fcntl.LOCK_SH if shared else fcntl.LOCK_EX) | (0 if wait else fcntl.LOCK_NB))
        except BlockingIOError as error:
            raise Fault("resource_busy", "Another owned operation already holds this lock.") from error
        # Close only: an inherited descriptor must keep its lock after launch.
        yield lease


def _lock_first_byte(fd: int, wait: bool) -> None:
    """Windows locks are mandatory, so lock files hold nothing and their first byte is locked; a wait gives up
    after 10 s."""
    deadline = time.monotonic() + (10 if wait else 0)
    while True:
        try:
            return msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
        except PermissionError as error:  # Another handle holds it.
            if time.monotonic() >= deadline:
                raise BlockingIOError(error.errno, error.strerror) from error
        time.sleep(0.02)
