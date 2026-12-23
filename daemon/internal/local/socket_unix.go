//go:build !windows

package local

import (
	"errors"
	"net"
	"os"
	"path/filepath"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

const socketName = "daemon.sock"

// Listen opens the daemon's owner-only socket for local ProxyCommands.
func Listen(st *state.Store) (net.Listener, error) {
	path := st.Path(socketName)
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		os.Remove(path) // a previous daemon's; this one holds the state lock
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	return ln, err
}

// SameUser reports whether c's peer runs as this user.
func SameUser(c net.Conn) bool {
	uid, err := peerUID(c.(*net.UnixConn))
	return err == nil && uid == uint32(os.Getuid())
}

// PersonalClient has the same owner check as every other Unix socket call.
func PersonalClient(c net.Conn) bool { return SameUser(c) }

// Dial connects to the daemon whose state is in dir.
func Dial(dir string) (daemonConn, error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(dir, socketName), Net: "unix"})
	if err != nil {
		return nil, errors.New("the Open Machine Code service is not running on this computer")
	}
	return c, nil
}
