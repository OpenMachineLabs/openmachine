package daemon

import (
	"net"
	"syscall"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"

	"golang.org/x/sys/unix"
)

// peerUID returns the user of a Unix socket's peer.
func peerUID(c syscall.Conn) (uint32, error) {
	var uid uint32
	err := fsys.Control(c, func(fd uintptr) error {
		cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err == nil {
			uid = cred.Uid
		}
		return err
	})
	return uid, err
}

// ownPeer accepts every peer: om checks its pages' peers on Linux and Windows only.
func ownPeer(net.Conn) bool { return true }
