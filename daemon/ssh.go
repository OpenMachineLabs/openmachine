package daemon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"

	"github.com/OpenMachineLabs/openmachine/connector"
	"golang.org/x/crypto/ssh"
)

const (
	admitWait        = 5 * time.Second // how long a new admission waits for current authority
	handshakeTimeout = 20 * time.Second
	maxConns         = 64 // SSH connections per daemon
	maxSourceConns   = 16 // of them from one source
	maxChannels      = 32 // open sessions and forwards per connection
	// A peer that answers no keepalive for three intervals is gone, as after
	// power or path loss; Cloud plays no part, so an outage never trips it.
	keepalive = 15 * time.Second
)

// admission is the authority one new SSH transport, channel or stream is admitted under.
type admission struct {
	lease   *Lease
	source  Source
	binding access.Binding
	policy  *access.Policy // of its sessions
}

// refused is an error with the reason the log gives its refusal: user,
// unavailable, changed or busy. Any other error's is error.
type refused struct {
	error
	reason string
}

func reasonOf(err error) string {
	if r := (refused{}); errors.As(err, &r) {
		return r.reason
	}
	return "error"
}

// admit checks a new admission from the peer holding nodeKey, locally:
// Desktop's intent and the Connector's state, then a current lease from a live
// Cloud session that lists the peer.
func (d *daemon) admit(nodeKey string) (*admission, error) {
	l, err := d.lease("the target")
	if err != nil {
		return nil, refused{err, "unavailable"}
	}
	for _, s := range l.Sources {
		if s.NodeKey == nodeKey {
			b, p, err := access.BindingOf(l, s)
			if err != nil {
				return nil, refused{err, "unavailable"}
			}
			return &admission{l, s, b, p}, nil
		}
	}
	return nil, refused{errors.New("the connecting computer may not reach the target"), "changed"}
}

// conn is one admitted SSH transport from a verified network peer.
type conn struct {
	d       *daemon
	net     *connector.Conn
	ssh     *ssh.ServerConn
	address string // SSH_CONNECTION for its sessions
	binding access.Binding
	visit   *Visit // its connection in the log; nil when it is not recorded
	slots   chan struct{}
	done    chan struct{} // closed when the connection ends
}

// buffered is a connection whose first bytes were read ahead.
type buffered struct {
	net.Conn
	r *bufio.Reader
}

func (b buffered) Read(p []byte) (int, error) { return b.r.Read(p) }

// serve runs OM SSH on the private network's Code port; there is no OS port.
func (d *daemon) serve(ln net.Listener) {
	var mu sync.Mutex
	open, total := map[string]int{}, 0 // connections per source node key, and in all
	for {
		accepted, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		} else if err != nil {
			time.Sleep(100 * time.Millisecond) // such as too many open files: keep serving
			continue
		}
		nc := accepted.(*connector.Conn)
		key := nc.Peer().NodeKey
		mu.Lock()
		admit := total < maxConns && open[key] < maxSourceConns
		if admit {
			open[key]++
			total++
		}
		mu.Unlock()
		if !admit {
			nc.Close()
			continue
		}
		go func() {
			defer func() {
				mu.Lock()
				if total--; open[key] == 1 {
					delete(open, key)
				} else {
					open[key]--
				}
				mu.Unlock()
			}()
			d.handle(nc)
		}()
	}
}

// sshConnection is what sshd puts in SSH_CONNECTION:
// the client's address and port and the server's, here on the private network,
// whose addresses are literal and have no zone.
func sshConnection(c net.Conn) (string, error) {
	var ends [2]netip.AddrPort
	for i, a := range []net.Addr{c.RemoteAddr(), c.LocalAddr()} {
		end, err := netip.ParseAddrPort(a.String())
		if err != nil {
			return "", err
		}
		ends[i] = end
	}
	return fmt.Sprintf("%s %d %s %d", ends[0].Addr().Unmap().WithZone(""), ends[0].Port(),
		ends[1].Addr().Unmap().WithZone(""), ends[1].Port()), nil
}

// handle runs one connection. SSH "none" authentication is accepted only for
// the daemon's own OS user, after the transport's admission. The log names
// the transport's source as the lease applied last does, current or not, and
// its app as the line before SSH does; a transport from no source of that
// lease is not recorded.
func (d *daemon) handle(nc *connector.Conn) {
	defer nc.Close()
	address, err := sshConnection(nc)
	if err != nil {
		return
	}
	nc.SetDeadline(time.Now().Add(handshakeTimeout))
	stream := buffered{nc, bufio.NewReaderSize(nc, 64)}
	app, source := ReadApp(stream.r), ""
	d.mu.Lock()
	if d.applied != nil {
		if i := slices.IndexFunc(d.applied.Sources, func(s Source) bool { return s.NodeKey == nc.Peer().NodeKey }); i >= 0 {
			source = d.applied.Sources[i].DeviceID
		}
	}
	d.mu.Unlock()
	var adm *admission
	c := &conn{d: d, net: nc, address: address, slots: make(chan struct{}, maxChannels), done: make(chan struct{})}
	cfg := &ssh.ServerConfig{
		NoClientAuth:  true,
		ServerVersion: "SSH-2.0-OpenMachine",
		// Each attempt is checked on its own, since a client may change user between attempts.
		NoClientAuthCallback: func(m ssh.ConnMetadata) (*ssh.Permissions, error) {
			var err error = refused{fmt.Errorf("log in as %s; other users are refused", d.user), "user"}
			if m.User() == d.user {
				if adm, err = d.admit(nc.Peer().NodeKey); err == nil {
					c.binding = adm.binding
					return nil, nil
				}
			}
			d.log.Refuse(source, app, reasonOf(err), err.Error())
			return nil, &ssh.BannerError{Err: err, Message: "om: " + err.Error() + "\r\n"}
		},
	}
	cfg.AddHostKey(d.signer)
	sc, chans, reqs, err := ssh.NewServerConn(stream, cfg)
	if err != nil {
		return
	}
	nc.SetDeadline(time.Time{})
	c.ssh = sc
	err = d.register(c, adm, app)
	defer c.visit.Leave()
	if err != nil {
		if c.visit == nil {
			d.log.Refuse(adm.source.DeviceID, app, reasonOf(err), err.Error())
		}
		c.visit.Refuse("transport", reasonOf(err), err.Error())
		sc.Close()
		return
	}
	defer d.unregister(c)
	defer close(c.done)
	go c.keepalive()
	// Remote forwarding, streamlocal and every other global request are refused.
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		switch nch.ChannelType() {
		case "session":
			go c.session(nch)
		case "direct-tcpip":
			go c.forward(nch)
		default:
			c.reject(nch, ssh.UnknownChannelType, errors.New(nch.ChannelType()+" channels are not supported"))
		}
	}
	sc.Close()
}

// keepalive asks the peer every interval and closes c once a request goes
// unanswered for three.
func (c *conn) keepalive() {
	for {
		select {
		case <-c.done:
			return
		case <-time.After(keepalive):
		}
		answered := make(chan error, 1)
		go func() { _, _, err := c.ssh.SendRequest("keepalive@openssh.com", true, nil); answered <- err }()
		select {
		case <-c.done:
			return
		case err := <-answered:
			if err != nil {
				return
			}
		case <-time.After(3 * keepalive):
			c.ssh.Close()
			return
		}
	}
}

// register admits c's transport, which adm admitted from app, and enters it
// in the log under the same lock that a lease ending its connection takes.
func (d *daemon) register(c *conn, adm *admission, app string) error {
	d.mu.Lock()
	d.conns[c] = struct{}{} // admissible also requires c registered
	err := d.admissible(c)
	if err == nil {
		c.visit = d.log.Enter(adm.lease, adm.source, app)
	}
	d.mu.Unlock()
	if err == nil {
		if err = d.id.Admission(); err != nil { // registered first, so going offline is seen here or by watch
			err = refused{err, "unavailable"}
		}
	}
	if err != nil {
		d.unregister(c)
	}
	return err
}

func (d *daemon) unregister(c *conn) {
	d.mu.Lock()
	delete(d.conns, c)
	d.mu.Unlock()
}

// admitChannel admits new work on c, which needs current authority unchanged
// since c was admitted that still holds under the lease applied last: a
// cached transport is never a grant.
func (c *conn) admitChannel() (*admission, error) {
	adm, err := c.d.admit(c.net.Peer().NodeKey)
	if err != nil {
		return nil, err
	}
	if adm.binding != c.binding {
		return nil, refused{errors.New("Code authority changed; reconnect"), "changed"}
	}
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if err := c.d.admissible(c); err != nil {
		return nil, err
	}
	return adm, nil
}

// reject refuses a channel for err, and records it.
func (c *conn) reject(nch ssh.NewChannel, code ssh.RejectionReason, err error) {
	c.visit.Refuse("channel", reasonOf(err), err.Error())
	nch.Reject(code, "om: "+err.Error())
}

// open admits a new channel on c, or rejects it with the reason: a free slot
// and admitChannel. It returns the admission and what frees the slot, or nil
// when it rejected.
func (c *conn) open(nch ssh.NewChannel) (*admission, func()) {
	select {
	case c.slots <- struct{}{}:
	default:
		c.reject(nch, ssh.ResourceShortage, refused{errors.New("too many channels on this connection"), "busy"})
		return nil, nil
	}
	adm, err := c.admitChannel()
	if err != nil {
		<-c.slots
		c.reject(nch, ssh.Prohibited, err)
		return nil, nil
	}
	return adm, func() { <-c.slots }
}

// forward is one -L stream to a TCP destination the target's OS network
// reaches, never the private network. Each stream is a new admission.
func (c *conn) forward(nch ssh.NewChannel) {
	var p struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	if ssh.Unmarshal(nch.ExtraData(), &p) != nil || p.Port == 0 || p.Port > 65535 {
		c.reject(nch, ssh.ConnectionFailed, errors.New("invalid forward"))
		return
	}
	adm, release := c.open(nch)
	if release == nil {
		return
	}
	defer release()
	to := Record{Type: "forward", Host: p.Host, Port: int(p.Port)}
	if adm.policy.Mode != "full_access" { // the effective policy: the machine's mode and the source's limit
		to.Type, to.Kind, to.Rule = "block", "forward", "access"
		c.visit.Write(to)
		nch.Reject(ssh.Prohibited, needsFull)
		return
	}
	if stop := adm.lease.Target.Rules.Check("direct-tcpip", "", c.d.core.Home); stop != nil {
		to.Type, to.Kind, to.Rule = "block", "forward", "lock" // a machine with a lock
		c.visit.Write(to)
		nch.Reject(ssh.Prohibited, stop.Rule)
		return
	}
	tcp, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial("tcp", net.JoinHostPort(p.Host, strconv.Itoa(int(p.Port))))
	if err != nil {
		c.reject(nch, ssh.ConnectionFailed, err)
		return
	}
	ch, reqs, err := nch.Accept()
	if err != nil {
		tcp.Close()
		return
	}
	c.visit.Write(to)
	go ssh.DiscardRequests(reqs)
	finished := make(chan struct{})
	defer close(finished)
	go func() { // a closed connection, as on revocation, ends the stream both ways
		select {
		case <-c.done:
			tcp.Close()
		case <-finished:
		}
	}()
	splice(ch, tcp, 0)
}

// splice copies both ways until each side ends, passing on half-closes; with
// grace, it closes both that long after a's side ends.
func splice(a, b io.ReadWriteCloser, grace time.Duration) {
	var wg sync.WaitGroup
	wg.Add(2)
	copyTo := func(dst, src io.ReadWriteCloser) {
		defer wg.Done()
		io.Copy(dst, src)
		if !closeWrite(dst) {
			dst.Close()
		}
	}
	go copyTo(a, b)
	go func() {
		copyTo(b, a)
		if grace > 0 {
			time.AfterFunc(grace, func() { a.Close(); b.Close() })
		}
	}()
	wg.Wait()
	a.Close()
	b.Close()
}

func closeWrite(c any) bool {
	if nc, ok := c.(*connector.Conn); ok {
		c = nc.Conn
	}
	h, ok := c.(interface{ CloseWrite() error })
	return ok && h.CloseWrite() == nil
}
