package daemon

import (
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/tailscale/go-winio"
)

// socketFile names the daemon's pipe in its state directory.
const socketFile = "pipe"

// dialSocket connects to the daemon whose state is in dir, through the pipe that file names.
func dialSocket(dir string) (interface {
	net.Conn
	CloseWrite() error
}, error) {
	name, err := os.ReadFile(filepath.Join(dir, socketFile))
	if err != nil {
		return nil, err
	}
	timeout := 5 * time.Second
	c, err := winio.DialPipe(string(name), &timeout)
	if err != nil {
		return nil, err
	}
	return c.(interface {
		net.Conn
		CloseWrite() error
	}), nil
}
