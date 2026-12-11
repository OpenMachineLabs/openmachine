"""A Windows session's command: its command line in the bundled bash, and its start in Core's console."""

import ctypes
from ctypes import wintypes
import os
from pathlib import Path
import subprocess

from openmachine_access.foundation.sanitize import Fault

MAX_COMMAND_LINE = 32767  # Windows' limit, in UTF-16 units with the closing NUL.
# What the MSYS runtime would change unquoted: quote_arg_msys2's characters and the glob's [, (, ) and }.
QUOTED = frozenset(" \t\n\r\\\"{}'?*~[()")
UTF8 = 65001
TOKEN_QUERY, TOKEN_ADJUST_DEFAULT = 0x0008, 0x0080
TOKEN_USER, TOKEN_OWNER = 1, 4

kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
kernel32.GetCurrentProcess.restype = wintypes.HANDLE
kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
kernel32.SetConsoleCP.argtypes = kernel32.SetConsoleOutputCP.argtypes = (wintypes.UINT,)
advapi32.OpenProcessToken.argtypes = (wintypes.HANDLE, wintypes.DWORD, ctypes.POINTER(wintypes.HANDLE))
advapi32.GetTokenInformation.argtypes = (wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p, wintypes.DWORD,
                                         ctypes.POINTER(wintypes.DWORD))
advapi32.SetTokenInformation.argtypes = (wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p, wintypes.DWORD)


def quote(argument: str) -> str:
    """One argument that the MSYS runtime reads back unchanged, quoted as quote_arg_msys2 does; it reads an unquoted
    @word as a file of arguments."""
    if argument and argument[0] != "@" and QUOTED.isdisjoint(argument):
        return argument
    return '"' + argument.replace("\\", "\\\\").replace('"', '\\"') + '"'


def command_line(kind: str, command: str | None, bash: Path) -> tuple[Path, str]:
    """The program and command line of a session's command, refused before anything runs if Windows cannot take it."""
    if kind == "sftp":
        program, arguments = bash / "usr/lib/ssh/sftp-server.exe", []
    else:
        program = bash / "usr/bin/bash.exe"
        arguments = ["-c", command] if kind == "exec" else ["--login", "-i"]
    line = " ".join(quote(argument) for argument in [str(program), *arguments])
    if len(line.encode("utf-16-le")) // 2 >= MAX_COMMAND_LINE:
        raise Fault("command_too_long", "The command is longer than Windows allows (32,767 characters).",
                    effect="known_no_effect")
    return program, line


def start(program: Path, line: str, environment: dict) -> subprocess.Popen:
    """Start the command in this process's console and job, with its standard handles and no other handle, in the
    profile folder, with environment added to this process's own, and the account owning what it creates."""
    for code_page in (kernel32.SetConsoleCP, kernel32.SetConsoleOutputCP):
        if not code_page(UTF8):
            raise ctypes.WinError(ctypes.get_last_error())
    _own_files()
    os.environ.update(environment)  # Inherited: a copy of os.environ would upper-case every name.
    return subprocess.Popen(line, executable=program, stdin=0, stdout=1, stderr=2, cwd=Path.home())


def _own_files() -> None:
    """Make the account, not Administrators, the default owner in this process's token, which the command copies."""
    token = wintypes.HANDLE()
    if not advapi32.OpenProcessToken(kernel32.GetCurrentProcess(), TOKEN_QUERY | TOKEN_ADJUST_DEFAULT,
                                     ctypes.byref(token)):
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        size = wintypes.DWORD()
        advapi32.GetTokenInformation(token, TOKEN_USER, None, 0, ctypes.byref(size))  # Fails, giving the size.
        user = ctypes.create_string_buffer(size.value)
        # TOKEN_USER begins with the account's SID pointer, which is all of TOKEN_OWNER.
        if not (advapi32.GetTokenInformation(token, TOKEN_USER, user, size, ctypes.byref(size))
                and advapi32.SetTokenInformation(token, TOKEN_OWNER, user, ctypes.sizeof(ctypes.c_void_p))):
            raise ctypes.WinError(ctypes.get_last_error())
    finally:
        kernel32.CloseHandle(token)
