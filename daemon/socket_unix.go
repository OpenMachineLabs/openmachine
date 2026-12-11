//go:build !windows

package daemon

import (
	"errors"
	"net"
	"os"
	"path/filepath"
)

const socketName = "daemon.sock"

// listenProxy opens the daemon's owner-only socket for local ProxyCommands.
func (d *daemon) listenProxy() (net.Listener, error) {
	path := d.state.path(socketName)
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		os.Remove(path) // a previous daemon's; this one holds the state lock
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	return ln, err
}

// sameUser reports whether c's peer runs as this user.
func sameUser(c net.Conn) bool {
	uid, err := peerUID(c.(*net.UnixConn))
	return err == nil && uid == uint32(os.Getuid())
}

// dialDaemon connects to the daemon whose state is in dir.
func dialDaemon(dir string) (daemonConn, error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(dir, socketName), Net: "unix"})
	if err != nil {
		return nil, errors.New("the Open Machine Code service is not running on this computer")
	}
	return c, nil
}
