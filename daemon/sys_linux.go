package daemon

import (
	"net"
	"net/netip"
	"os"
	"syscall"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"

	"golang.org/x/sys/unix"
)

// peerUID returns the user of a Unix socket's peer.
func peerUID(c syscall.Conn) (uint32, error) {
	var uid uint32
	err := fsys.Control(c, func(fd uintptr) error {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil {
			uid = cred.Uid
		}
		return err
	})
	return uid, err
}

// ownPeer reports whether the process at the other end of c, a connection
// from this computer, runs as om's user: the one /proc/net names for its socket.
func ownPeer(c net.Conn) bool {
	peer, err := netip.ParseAddrPort(c.RemoteAddr().String())
	local, lerr := netip.ParseAddrPort(c.LocalAddr().String())
	if err != nil || lerr != nil {
		return false
	}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, _ := os.ReadFile(name)
		if uid, ok := PeerUID(b, peer, local); ok {
			return uid == uint32(os.Getuid())
		}
	}
	return false
}
