package daemon

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Process reads a process's parent and image name from a Toolhelp snapshot and
// its arguments from its command line; an unreadable one has no parent.
// Windows compares file names without case, so the name and arguments are in
// lower case and without .exe, as App and Tool match them.
func Process(pid int) (parent int, name string, args []string) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "", nil
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == uint32(pid) {
			for _, arg := range commandLine(pid) {
				args = append(args, plain(arg))
			}
			return int(e.ParentProcessID), plain(windows.UTF16ToString(e.ExeFile[:])), args
		}
	}
	return 0, "", nil
}

// plain is a file name as App and Tool match it on Windows.
func plain(name string) string { return strings.TrimSuffix(strings.ToLower(name), ".exe") }

// commandLine splits a process's command line as Windows' own programs do, or
// is nil when it is unreadable.
func commandLine(pid int) []string {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(p)
	var n uint32
	windows.NtQueryInformationProcess(p, windows.ProcessCommandLineInformation, nil, 0, &n) // only its size
	if n < uint32(unsafe.Sizeof(windows.NTUnicodeString{})) {
		return nil
	}
	b := make([]byte, n) // a UNICODE_STRING, then the text it points to
	if windows.NtQueryInformationProcess(p, windows.ProcessCommandLineInformation, unsafe.Pointer(&b[0]), n, &n) != nil {
		return nil
	}
	args, _ := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&b[0])).String())
	return args
}
