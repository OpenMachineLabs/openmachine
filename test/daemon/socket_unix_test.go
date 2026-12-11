//go:build !windows

package daemon

import (
	"net"
	"path/filepath"
)

// socketFile is the daemon's socket in its state directory.
const socketFile = "daemon.sock"

// dialSocket connects to the daemon whose state is in dir.
func dialSocket(dir string) (*net.UnixConn, error) {
	c, err := net.Dial("unix", filepath.Join(dir, socketFile))
	if err != nil {
		return nil, err
	}
	return c.(*net.UnixConn), nil
}
