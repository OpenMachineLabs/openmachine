package daemon

import (
	"errors"
	"net"
	"net/netip"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"tailscale.com/net/netstat"
)

// readHardwareID reads this PC's MachineGuid, in lower case without dashes.
func readHardwareID(string) (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	guid, _, err := k.GetStringValue("MachineGuid")
	id := strings.ReplaceAll(strings.ToLower(guid), "-", "")
	if err == nil && !machineID.MatchString(id) {
		err = errors.New("malformed MachineGuid")
	}
	return id, err
}

// ownPeer reports whether the process at the other end of c, a connection
// from this computer, runs as om's account: the PID the TCP table names for
// its socket, then its token's user.
func ownPeer(c net.Conn) bool {
	peer, err := netip.ParseAddrPort(c.RemoteAddr().String())
	local, lerr := netip.ParseAddrPort(c.LocalAddr().String())
	table, terr := netstat.Get()
	if err != nil || lerr != nil || terr != nil {
		return false
	}
	for _, e := range table.Entries {
		if e.Local == peer && e.Remote == local {
			return sameAccount(e.Pid)
		}
	}
	return false
}

// sameAccount reports whether the process pid runs as this process's account.
func sameAccount(pid int) bool {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	them, err := token.GetTokenUser()
	me, merr := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && merr == nil && them.User.Sid.Equals(me.User.Sid)
}
