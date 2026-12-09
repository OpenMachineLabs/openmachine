"""python -I -m openmachine_access: the one Code launch boundary for the Go host."""

import argparse
import json
import os
from pathlib import Path
import signal
import sys

from pydantic import BaseModel, ConfigDict, ValidationError

from openmachine_access import __version__
from openmachine_access import sessions
from openmachine_access.linux import sandbox
from openmachine_access.macos import seatbelt
from openmachine_access.config import DEFAULT_STATE
from openmachine_access.foundation.sanitize import Fault
from openmachine_access.foundation.state import private_directory

if sys.platform == "win32":
    import msvcrt
    import threading
else:
    from openmachine_access import restricted, rules
    from openmachine_access.linux import sessions as linux
    from openmachine_access.macos import sessions as macos
    FORWARDED = (signal.SIGHUP, signal.SIGINT, signal.SIGQUIT, signal.SIGTERM, signal.SIGUSR1, signal.SIGUSR2,
                 signal.SIGALRM, signal.SIGABRT)


class FolderRequest(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)
    folders: sessions.Folders


def folders_reply(state: Path, raw: bytes) -> dict:
    """One folders request in; the canonical folders in order, or {"error": {"code": C, "index": i}}, out. Windows
    has no Workspace."""
    if sys.platform == "win32":
        return {"error": {"code": "platform_unsupported"}}
    try:
        request = FolderRequest.model_validate_json(raw)
    except ValidationError:
        return {"error": {"code": "invalid_request"}}
    try:
        found = rules.folders(request.folders, rules.control_paths(state), admission=False)
    except rules.FolderFault as error:
        return {"error": {"code": error.code, "index": error.index}}
    return {"folders": [str(path) for path in found]}


def capabilities() -> dict:
    if sys.platform == "linux":
        reason = None if sandbox.bubblewrap() else "sandbox_unavailable"
    else:  # On Windows too, where Seatbelt's reason is platform_unsupported.
        reason = seatbelt.lifetime_unavailable_reason()
    confined = "available" if reason is None else reason
    # github and huggingface name the routing forms Core takes, so a host and Core that disagree on one route nothing;
    # team, that it takes whether this is a team's machine.
    value = {"version": __version__, "protocol": sessions.PROTOCOL, "kinds": ["shell", "exec", "sftp"], "github": "include",
             "huggingface": "include", "team": "include",
             "policies": {"full_access": "available", "read_only": confined, "workspace": confined}}
    if reason is None:
        value["github_client"] = str(restricted._stable_client())  # what restricted sessions' Git routing runs
    return value


def _reply(control: int, value: dict) -> None:
    data = json.dumps(value, sort_keys=True).encode() + b"\n"
    while data:
        data = data[os.write(control, data):]


def _read_line(fd: int) -> bytes:
    data = bytearray()
    while not data.endswith(b"\n") and len(data) <= sessions.MAX_REQUEST:
        chunk = os.read(fd, 4096)
        if not chunk:
            break
        data.extend(chunk)
    return bytes(data)


def session(control: int, state: Path, bash: Path | None = None) -> None:
    """Admit one channel. fds 0-2 are its IO (a PTY slave when terminal is set); control carries JSON lines.

    Exactly one reply follows the request: denied, or admitted once the command is running. On Windows the
    command runs in the bash folder, and this process holds it until om closes control, so that its PID stays
    the command's while om opens it.
    """
    try:
        request = sessions.parse(_read_line(control))
        account = None if sys.platform == "win32" else sessions._account(request.user)  # om names the login there.
        state = private_directory(state)
        if request.policy == "full_access":
            launch = sessions._admit_full(request, account, state, bash)
        elif sys.platform == "win32":
            raise Fault("scope_unsupported", "Windows machines run Full access sessions only.", effect="known_no_effect")
        else:
            launch = (linux if sys.platform == "linux" else macos)._admit_restricted(request, account, state)
    except (Fault, OSError, ValueError) as error:
        failure = (error if isinstance(error, Fault) else
                   Fault("launch_unverified", "The session did not start cleanly; its command may be running.",
                         effect="effect_unknown"))
        _reply(control, {"status": "denied", "error": {"code": failure.code, "message": str(failure),
                                                       "effect": failure.effect}})
        os._exit(1)
    if sys.platform == "win32":
        pid, command = launch
        try:
            _reply(control, {"status": "admitted", "policy": "full_access", "pid": pid})
        except OSError:
            command.kill()  # om never learned of it.
            raise
        threading.Timer(30, os._exit, (0,)).start()  # As long as om waits for a launch.
        while os.read(control, 4096):
            pass
        os._exit(0)
    if request.policy != "full_access":
        _, child, marker, _ = launch
        # Like sshd: the command's whole process group (its own PID after setsid), never detached sessions.
        # Installed before the reply, so no forwarded signal can arrive first and end this relay instead.
        for signum in FORWARDED:
            signal.signal(signum, lambda number, _: restricted.signal_group(child, marker, number))
    _reply(control, {"status": "admitted", "policy": request.policy, "pid": launch[0]})
    os.close(control)
    if request.policy == "full_access":
        _, program, argv, environment = launch
        try:
            sessions.default_signals()
            os.execve(program, argv, environment)
        finally:
            os._exit(127)
    restricted._relay(launch[3])


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(prog="python -I -m openmachine_access")
    parser.add_argument("--config", type=Path)  # om passes it; access reads no configuration.
    parser.add_argument("--state-dir", type=Path, default=DEFAULT_STATE)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("capabilities", help="Print the version, supported protocol, kinds and policies")
    commands.add_parser("folders", help="Check Workspace folders: a JSON object on stdin and on stdout")
    channel = commands.add_parser("session", help="Admit one channel: request and reply on --control-fd "
                                  "(--control-handle on Windows), IO on 0-2")
    if sys.platform == "win32":
        channel.add_argument("--control-handle", type=int, required=True)
        channel.add_argument("--bash", type=Path, required=True)
    else:
        channel.add_argument("--control-fd", type=int, required=True)
    args = parser.parse_args(argv)
    if args.command == "capabilities":
        print(json.dumps(capabilities(), sort_keys=True))
        return 0
    if args.command == "folders":
        print(json.dumps(folders_reply(args.state_dir, sys.stdin.buffer.read())))
        return 0
    if sys.platform == "win32":
        session(msvcrt.open_osfhandle(args.control_handle, 0), args.state_dir, args.bash)
    else:
        os.set_inheritable(args.control_fd, False)
        session(args.control_fd, args.state_dir)
    return 1  # session() replaces or exits this process.


if __name__ == "__main__":
    sys.exit(main())
