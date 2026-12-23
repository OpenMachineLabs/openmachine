package local

import (
	"errors"
	"net"
	"regexp"
	"slices"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
)

// pipeName is om's pipe, a new one at each daemon start, which the file
// pipe in its state names.
var pipeName = regexp.MustCompile(`^\\\\\.\\pipe\\openmachine-om-[0-9a-f]{32}$`)

// Listen opens om's pipe, which only SYSTEM and this account can open
// and no remote client, and names it in the state. Administrators own it, as
// clients check, also where UAC is off and the account would own it.
func Listen(st *state.Store) (net.Listener, error) {
	sddl, err := fsys.AccountSDDL()
	if err != nil {
		return nil, err
	}
	name := `\\.\pipe\openmachine-om-` + state.RandomHex(16)
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "O:BA" + sddl, MessageMode: true})
	if err == nil {
		if err = st.Write("pipe", []byte(name)); err != nil {
			ln.Close()
		}
	}
	return ln, err
}

// SameUser is true: the pipe's DACL admits only SYSTEM and this account.
func SameUser(net.Conn) bool { return true }

// PersonalClient excludes SYSTEM too. A service cannot opt in or run a chat
// on the owner's behalf, even when it can open the pipe.
func PersonalClient(c net.Conn) bool {
	var pid uint32
	p, ok := c.(interface{ Fd() uintptr })
	return ok && windows.GetNamedPipeClientProcessId(windows.Handle(p.Fd()), &pid) == nil && sameAccount(int(pid))
}

// Dial connects to the daemon whose state is in dir, through the
// pipe its state names, when Administrators or SYSTEM own that pipe, as
// the elevated daemon's are.
func Dial(dir string) (daemonConn, error) {
	name, err := state.ReadPrivate(dir, "pipe", 64)
	if err != nil || !pipeName.Match(name) {
		return nil, errors.New("the Open Machine Code service is not running on this computer")
	}
	timeout := 5 * time.Second
	c, err := winio.DialPipe(string(name), &timeout)
	if err != nil {
		return nil, errors.New("the Open Machine Code service is not running on this computer")
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(c.(interface{ Fd() uintptr }).Fd()), windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err == nil {
		var owner *windows.SID
		if owner, _, err = sd.Owner(); err == nil && !slices.Contains([]string{"S-1-5-32-544", "S-1-5-18"}, owner.String()) {
			err = errors.New("om's pipe is not owned by Administrators or SYSTEM")
		}
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c.(daemonConn), nil
}
