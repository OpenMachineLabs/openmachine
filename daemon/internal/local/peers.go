package local

import (
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
)

// daemonConn is a connection to the local daemon, which can half-close.
type daemonConn interface {
	net.Conn
	CloseWrite() error
}

// ownPeers accepts, on Linux and Windows, only the connections of om's own
// account, as only that account reaches the daemon; any other is closed
// unanswered.
type ownPeers struct{ net.Listener }

func (l ownPeers) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || ownPeer(c) {
			return c, err
		}
		c.Close()
	}
}

// PeerUID finds, in Linux's /proc/net/tcp or tcp6, the socket connected from
// peer to local, and returns the user that owns it.
func PeerUID(proc []byte, peer, local netip.AddrPort) (uint32, bool) {
	for _, line := range strings.Split(string(proc), "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		from, ok := host.ProcAddr(f[1])
		to, tok := host.ProcAddr(f[2])
		uid, err := strconv.ParseUint(f[7], 10, 32)
		// A socket of both families holds an IPv4 address as an IPv6 one.
		same := func(a, b netip.AddrPort) bool { return a.Port() == b.Port() && a.Addr().Unmap() == b.Addr().Unmap() }
		if ok && tok && err == nil && same(from, peer) && same(to, local) {
			return uint32(uid), true
		}
	}
	return 0, false
}
