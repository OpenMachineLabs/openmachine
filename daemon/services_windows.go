package daemon

import (
	"context"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"tailscale.com/net/netstat"
)

// Listening lists the TCP sockets in LISTEN state from Windows' TCP tables,
// other than System's (PID 4) and those of programs under %SystemRoot%, each
// named by its program's image without .exe, and Windows' default ephemeral
// range, as no public API reads a changed one.
func Listening(context.Context) ([]Listener, int, int, error) {
	table, err := netstat.Get()
	if err != nil {
		return nil, 0, 0, err
	}
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, 0, 0, err
	}
	var ls []Listener
	for _, e := range table.Entries {
		if e.State != "LISTEN" || e.Pid == 4 {
			continue
		}
		l := Listener{Addr: e.Local, PID: e.Pid}
		if path := image(e.Pid); path != "" { // else unreadable, with no name
			if strings.HasPrefix(strings.ToLower(path), strings.ToLower(root)+`\`) {
				continue
			}
			l.Name = imageName(path)
		}
		ls = append(ls, l)
	}
	return ls, 49152, 65535, nil
}

// imageName is an executable's file name without .exe.
func imageName(path string) string {
	name := filepath.Base(path)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".exe") {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// image is the path of a process's executable, or "" when it is unreadable.
func image(pid int) string {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	b := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(b))
	if windows.QueryFullProcessImageName(p, 0, &b[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(b[:n])
}
