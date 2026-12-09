"""Code SSH session requests, the session environment, lifetime records and Full Access admission.

Lifetime records hold only supervision metadata, never commands, output or context, and nothing
here restarts a command.
"""

import ipaddress
import json
import os
from pathlib import Path
import re
import signal
import stat
import sys
from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, ValidationError, model_validator

from openmachine_access.linux import environment as linux, sandbox
from openmachine_access.macos import seatbelt
from openmachine_access.config import DEFAULT_STATE
from openmachine_access.foundation.sanitize import Fault
from openmachine_access.foundation.state import lease, private_directory, save_json

if sys.platform == "win32":
    from openmachine_access.windows import process
else:
    import fcntl
    import pwd
    import termios
    from openmachine_access import rules

PROTOCOL = 4
MAX_REQUEST = 256 * 1024
SHARED = Path("/Users/Shared")
HOME_NAME = "openmachine-sandbox-{uid}"
DEFAULT_PATH = "/usr/bin:/bin:/usr/sbin:/sbin"
SFTP_SERVERS = ("/usr/libexec/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/libexec/openssh/sftp-server",
                "/usr/lib/ssh/sftp-server")
LifetimeId = Annotated[str, Field(pattern=r"^[A-Za-z0-9_-]{1,64}$")]
# An absolute path without NUL or control characters; the folder rule (rules.folders) decides everything else.
Folder = Annotated[str, Field(max_length=1024, pattern=r"^/[^\x00-\x1f\x7f]*$")]
Folders = Annotated[list[Folder], Field(min_length=1, max_length=32)]

# The host's routing folders, by the request block that needs each: Git routing files, one per routed session,
# and the Hugging Face broker's certificate bundle. Restricted work reads them, inside the denied control paths,
# and writes nothing there; it never reads the Hugging Face proofs of Full Access sessions.
GITHUB_ROUTING = DEFAULT_STATE.parent / "openmachine-om" / "github-routing"
HUGGINGFACE_ROUTING = DEFAULT_STATE.parent / "openmachine-om" / "huggingface-routing"
HUGGINGFACE_PROOFS = DEFAULT_STATE.parent / "openmachine-om" / "huggingface-proofs"
ROUTES = {"github": GITHUB_ROUTING, "huggingface": HUGGINGFACE_ROUTING}


class Terminal(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)
    term: Annotated[str, Field(pattern=r"^[A-Za-z0-9._+-]{1,64}$")]


# A session's routing to its host's GitHub broker: these exact variables, the broker on loopback over TLS
# (the routing pins its key, so whatever else holds the port after the broker fails Git closed), and one Git
# include of the session's own routing file, directly in the host's routing folder.
BROKER = r"https://127\.0\.0\.1:[1-9][0-9]{0,4}"
ROUTING = ("OM_BROKER", "OM_BROKER_CAPABILITY", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0")


class GitHub(BaseModel):
    """The host's Git routing for one session, and its om client, which restricted sessions run as
    Core's copy (github_client in capabilities)."""
    model_config = ConfigDict(extra="forbid", strict=True)
    environment: Annotated[dict[str, Annotated[str, Field(pattern=r"^[^\x00-\x1f\x7f]{0,1024}$")]],
                           Field(min_length=len(ROUTING), max_length=len(ROUTING))]
    client: Annotated[str, Field(min_length=2, max_length=1024)]

    @model_validator(mode="after")
    def _routing(self):
        environment = self.environment
        if set(environment) != set(ROUTING):
            raise ValueError("github routing carries exactly its own variables")
        broker, routing = environment["OM_BROKER"], environment["GIT_CONFIG_VALUE_0"]
        if (not re.fullmatch(BROKER, broker) or int(broker.rsplit(":", 1)[1]) > 65535
                or not re.fullmatch(r"[A-Za-z0-9_-]{43}", environment["OM_BROKER_CAPABILITY"])):
            raise ValueError("github routing needs a loopback broker and a capability")
        if (environment["GIT_CONFIG_COUNT"] != "1" or environment["GIT_CONFIG_KEY_0"] != "include.path"
                or routing != os.path.join(GITHUB_ROUTING, os.path.basename(routing))
                or not re.fullmatch(r"[0-9a-f]{32}", os.path.basename(routing))):
            raise ValueError("github routing includes one file of the host's routing folder")
        if sys.platform == "win32":
            # The root om.exe, with /, which only administrators can change; nothing else about it is checked here.
            if self.client != os.path.join(os.environ.get("ProgramFiles", ""), "OpenMachine", "om.exe").replace("\\", "/"):
                raise ValueError("github routing names the root om.exe as its client")
        elif (not os.path.isabs(self.client) or os.path.normpath(self.client) != self.client
                or any(char in self.client for char in ':\0"\\') or any(ord(char) < 32 or ord(char) == 127 for char in self.client)):
            raise ValueError("github routing names its client by an exact absolute path")
        return self


class HuggingFace(BaseModel):
    """The host's Hugging Face broker for one session; SessionRequest checks its variables against the policy."""
    model_config = ConfigDict(extra="forbid", strict=True)
    environment: dict[str, Annotated[str, Field(pattern=r"^[^\x00-\x1f\x7f]{1,1024}$")]]


def _huggingface(environment: dict, full: bool) -> None:
    """Exactly the broker's variables: a loopback broker, the host's bundle, and the capability, in a proof file
    for Full Access and in the environment otherwise; Xet off on macOS and Windows."""
    names = {"HF_ENDPOINT", "SSL_CERT_FILE", "HF_TOKEN_PATH" if full else "HF_TOKEN"}
    if sys.platform in ("darwin", "win32"):
        names.add("HF_HUB_DISABLE_XET")
    if set(environment) != names:
        raise ValueError("huggingface carries exactly its own variables")
    endpoint, proof = environment["HF_ENDPOINT"], environment.get("HF_TOKEN_PATH", "")
    if (not re.fullmatch(BROKER, endpoint) or int(endpoint.rsplit(":", 1)[1]) > 65535
            or environment["SSL_CERT_FILE"] != str(HUGGINGFACE_ROUTING / "ca.pem")
            or environment.get("HF_HUB_DISABLE_XET", "1") != "1"
            or full and (proof != os.path.join(HUGGINGFACE_PROOFS, os.path.basename(proof))
                         or not re.fullmatch(r"[0-9a-f]{32}", os.path.basename(proof)))
            or not full and not re.fullmatch(r"[A-Za-z0-9_-]{43}", environment["HF_TOKEN"])):
        raise ValueError("huggingface needs a loopback broker, the host's bundle and a capability")


class SessionRequest(BaseModel):
    """One SSH channel after Go verified Cloud authority; Core verifies paths and applies confinement."""
    model_config = ConfigDict(extra="forbid", strict=True)
    protocol: Literal[4]
    user: Annotated[str, Field(min_length=1, max_length=255)]
    lifetime: LifetimeId
    policy: Literal["read_only", "workspace", "full_access"]
    folders: Folders | None = None
    # The sandbox home a restricted session uses instead of the default one; a Full Access session uses none.
    home: Annotated[str, Field(pattern=r"^[0-9a-f]{32}$")] | None = None
    team: bool = False  # A team's machine, where every sandbox home links the account's skills.
    kind: Literal["shell", "exec", "sftp"]
    # SSH_CONNECTION: "<client> <port> <server> <port>", literal addresses.
    connection: Annotated[str, Field(max_length=128)]
    command: Annotated[str, Field(min_length=1, max_length=65536)] | None = None
    terminal: Terminal | None = None
    environment: Annotated[dict[Annotated[str, Field(pattern=r"^(LANG|LC_[A-Z]{1,32})$")],
                                Annotated[str, Field(pattern=r"^[A-Za-z0-9._@-]{0,128}$")]],
                           Field(max_length=32)] = {}
    github: GitHub | None = None
    huggingface: HuggingFace | None = None

    @model_validator(mode="after")
    def _consistent(self):
        if (self.policy == "workspace") != (self.folders is not None):
            raise ValueError("workspace requires exactly its folders")
        if self.huggingface is not None:
            _huggingface(self.huggingface.environment, self.policy == "full_access")
        if (self.kind == "exec") != (self.command is not None) or "\0" in (self.command or ""):
            raise ValueError("exec requires exactly one command")
        parts = self.connection.split(" ")
        # A zone ID may hold any character; the private network's addresses have none.
        if (len(parts) != 4 or "%" in self.connection
                or not all(re.fullmatch(r"[0-9]{1,5}", port) and int(port) <= 65535 for port in parts[1::2])):
            raise ValueError("connection names two addresses and their ports")
        for address in parts[0::2]:
            ipaddress.ip_address(address)
        return self


def parse(raw: bytes) -> SessionRequest:
    if len(raw) > MAX_REQUEST:
        raise Fault("request_invalid", "The access request exceeds its bound.", effect="known_no_effect")
    try:
        return SessionRequest.model_validate_json(raw)
    except ValidationError as error:
        raise Fault("request_invalid", "Use access protocol 4 with a valid session request.",
                    effect="known_no_effect") from error


class Lifetime:
    """Protected supervision metadata under Core state, which every sandbox denies.

    Admission holds the lifetime lock while it checks the record and selects or starts an instance, then
    hands its launch to that instance's spawner.
    """

    def __init__(self, state: Path, lifetime: str):
        self.directory = private_directory(private_directory(state / "code") / lifetime)
        self.path = self.directory / "record.json"

    def read(self) -> dict | None:
        try:
            return json.loads(self.path.read_text())
        except FileNotFoundError:
            return None

    def save(self, record: dict) -> None:
        save_json(self.path, record)

    def lock(self):
        return lease(self.directory / "lock", wait=True)


def keyed_homes(default: Path) -> Path:
    """The directory, beside the default persistent sandbox home, of the homes that requests name by key."""
    return default.with_name(default.name + "-homes")


def _account(user: str) -> "pwd.struct_passwd":
    account = pwd.getpwuid(os.getuid())
    if user != account.pw_name or os.getuid() == 0 and sys.platform != "linux":
        raise Fault("user_rejected", "Sessions run only as the OS user running Open Machine, and as root only on Linux.",
                    effect="known_no_effect")
    return account


def _argv(request: SessionRequest, account: "pwd.struct_passwd") -> tuple[str, list[str]]:
    shell = account.pw_shell or "/bin/sh"
    if request.kind == "shell":
        return shell, ["-" + Path(shell).name]
    if request.kind == "exec":
        return shell, [shell, "-c", request.command]
    server = next((path for path in SFTP_SERVERS if os.access(path, os.X_OK)), None)
    if server is None:
        raise Fault("sftp_unavailable", "No sftp-server is installed on this machine.", effect="known_no_effect")
    return server, [server]


def _system_path() -> str:
    """The PATH macOS login shells get from path_helper: /etc/paths, then /etc/paths.d in name order."""
    sources = [Path("/etc/paths")]
    try:
        sources += sorted(Path("/etc/paths.d").iterdir())
    except OSError:
        pass
    entries = []
    for source in sources:
        try:
            entries += [line.strip() for line in source.read_text().splitlines() if line.strip()]
        except OSError:
            continue
    return ":".join(dict.fromkeys(entries)) or DEFAULT_PATH


def _environment(request: SessionRequest, account: "pwd.struct_passwd | None", client: Path | None = None,
                 first: bool = False) -> dict:
    """The session's environment, with the client's directory on PATH so the session finds om by name: first
    for Core's copy in restricted sessions, so no other om on the system PATH runs instead; last for the
    host's client in Full sessions. On Windows, what Core adds to its own environment, which om built as the
    session's, keeping its HOME; om names the login there."""
    if sys.platform == "win32":
        environment, user, shell = {"PATH": os.environ["PATH"]}, request.user, "/usr/bin/bash"
    else:
        environment = linux.system(account.pw_uid) if sys.platform == "linux" else {"PATH": _system_path()}
        environment["HOME"], user, shell = account.pw_dir, account.pw_name, account.pw_shell or "/bin/sh"
    if client is not None:
        environment["PATH"] = (f"{client.parent}{os.pathsep}{environment['PATH']}" if first
                               else f"{environment['PATH']}{os.pathsep}{client.parent}")
    client_address, client_port, _, server_port = request.connection.split(" ")
    environment |= {"USER": user, "LOGNAME": user, "SHELL": shell, "SSH_CONNECTION": request.connection,
                    "SSH_CLIENT": f"{client_address} {client_port} {server_port}"}
    if request.terminal is not None:
        environment["TERM"] = request.terminal.term
    return environment | request.environment


def _client(request: SessionRequest) -> Path | None:
    """The host's om client: an executable regular file at its own physical path. The file and its
    directory belong to root or this user, with no group or other write and no ACL, and lie outside the
    persistent homes and every restricted runtime tree, where restricted work could replace what Full
    sessions run. On Windows, the root om.exe, which GitHub's validator alone checks."""
    if request.github is None:
        return None
    client = Path(request.github.client)
    if sys.platform == "win32":
        return client
    home, runtime = ((sandbox.home(rules.account_home()), sandbox.runtime(rules.account_home())) if sys.platform == "linux" else
                     (SHARED / HOME_NAME.format(uid=os.getuid()), seatbelt.user_temp() / "omc"))
    restricted = [home, keyed_homes(home), runtime]
    try:
        info, parent = client.lstat(), client.parent.lstat()
        valid = (stat.S_ISREG(info.st_mode) and os.path.realpath(client) == str(client) and os.access(client, os.X_OK)
                 and all(item.st_uid in (0, os.getuid()) and not item.st_mode & 0o022 for item in (info, parent))
                 and not seatbelt.has_acl(client) and not seatbelt.has_acl(client.parent) and not _within(client, restricted))
    except OSError as error:
        raise Fault("github_client_invalid", "The om client is unavailable.", effect="known_no_effect") from error
    if not valid:
        raise Fault("github_client_invalid", "The om client must be an executable file only its owner can change, "
                    "outside the persistent homes and Core's runtime trees.", effect="known_no_effect")
    return client


def _within(client: Path, roots: list[Path]) -> bool:
    """Whether the client lies in one of roots, by physical identity, so no case or link spelling escapes.
    A root that is a link holds nothing: another user may plant one in /Users/Shared, and Core writes
    through none. A client that vanished meanwhile is refused with no effect."""
    identities = set()
    for root in roots:
        try:
            info = root.lstat()
        except OSError:
            continue  # An absent root holds nothing.
        if stat.S_ISDIR(info.st_mode):
            identities.add((info.st_dev, info.st_ino))
    try:
        ancestry = [os.stat(item) for item in [client, *client.parents]]
    except OSError as error:
        raise Fault("github_client_invalid", "The om client is unavailable.", effect="known_no_effect") from error
    return any((item.st_dev, item.st_ino) in identities for item in ancestry)


def default_signals() -> None:
    """Like sshd, a command starts with every signal's default action and none blocked, whatever this launcher
    inherited, as under nohup, or Python set: it ignores SIGPIPE."""
    for signum in signal.valid_signals() - {signal.SIGKILL, signal.SIGSTOP}:
        signal.signal(signum, signal.SIG_DFL)
    signal.pthread_sigmask(signal.SIG_SETMASK, set())


def _admit_full(request: SessionRequest, account, state: Path, bash: Path | None = None) -> tuple:
    """Make this process a session leader; the caller execs the command in place. On Windows, start the
    command in the bundled bash folder here and return its process, which the caller holds."""
    program, argv = (process.command_line(request.kind, request.command, bash) if sys.platform == "win32"
                     else _argv(request, account))
    environment = _environment(request, account, _client(request)) | (request.github.environment if request.github else {}) | (
        request.huggingface.environment if request.huggingface else {})
    lifetime = Lifetime(state, request.lifetime)
    with lifetime.lock():
        record = lifetime.read()
        if record is not None and record["policy"] != "full_access":
            raise Fault("lifetime_changed", "This lifetime's policy changed; start sessions in a new lifetime.",
                        effect="known_no_effect")
        if sys.platform != "win32" and os.getsid(0) != os.getpid():
            os.setsid()
        if record is None:
            lifetime.save({"format": 1, "policy": "full_access"})
    if sys.platform == "win32":
        command = process.start(program, argv, environment)
        return command.pid, command
    if request.terminal is not None:
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)
    os.chdir(account.pw_dir)
    return os.getpid(), program, argv, environment
