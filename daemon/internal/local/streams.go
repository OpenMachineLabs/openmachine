package local

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"golang.org/x/crypto/ssh"
)

// pageConn is the OM SSH connection of one page.
type pageConn struct {
	host    access.Host   // as the lease had it when this opened
	ready   chan struct{} // closed once client or err is set
	client  *ssh.Client
	err     error
	ended   chan struct{} // closed once client has ended
	slots   chan struct{} // one for each open stream
	streams int           // open or being opened; under Local.mu
	idle    *time.Timer   // closes it 5 minutes after its last stream; under Local.mu
}

// holds reports whether h, the page's host in the lease now, is the one p
// opened to: it has the same device, node key, key and user.
func (p *pageConn) holds(h *access.Host) bool {
	return h != nil && p.host.DeviceID == h.DeviceID && p.host.NodeKey == h.NodeKey && p.host.Key == h.Key && p.host.User == h.User
}

// stream opens one stream of the page addr names, <device in hex>.alias:port,
// to localhost at that port on the machine, over the page's connection, once
// fewer than 30 are open. It is asked for once more, on a new connection, when
// the machine refuses it because its authority changed or when the connection
// ended meanwhile. It opens none to a machine other than the device's, as when
// the alias names another one meanwhile.
func (l *Local) stream(_ context.Context, _, addr string) (net.Conn, error) {
	at, port, _ := net.SplitHostPort(addr)
	hexDevice, alias, _ := strings.Cut(at, ".")
	addr = alias + ":" + port
	for first := true; ; first = false {
		lease, err := l.o.Lease()
		if err != nil {
			return nil, err
		}
		h := hostOf(lease, alias)
		if h == nil {
			return nil, fmt.Errorf("%s is not a machine this computer can use", alias)
		}
		if hex.EncodeToString([]byte(h.DeviceID)) != hexDevice {
			return nil, fmt.Errorf("%s names another machine now", alias)
		}
		l.mu.Lock()
		// A connection to another host than h's, which its watch closes within
		// a second, takes no new stream: a guard against a request for another
		// device opening it meanwhile.
		p := l.pages[addr]
		if p == nil || !p.holds(h) {
			p = &pageConn{host: *h, ready: make(chan struct{}), ended: make(chan struct{}), slots: make(chan struct{}, pageStreams)}
			l.pages[addr] = p
			go l.open(addr, alias, p)
		}
		if p.streams++; p.idle != nil {
			p.idle.Stop()
		}
		l.mu.Unlock()
		<-p.ready
		release := func() {
			l.mu.Lock()
			if p.streams--; p.streams == 0 && p.client != nil {
				p.idle = time.AfterFunc(pageIdle, func() {
					l.mu.Lock()
					quiet := p.streams == 0
					if quiet && l.pages[addr] == p {
						delete(l.pages, addr)
					}
					l.mu.Unlock()
					if quiet {
						p.client.Close()
					}
				})
			}
			l.mu.Unlock()
		}
		if err = p.err; err == nil && l.take(p) {
			var c net.Conn
			if c, err = p.client.Dial("tcp", "localhost:"+port); err == nil {
				return &pageStream{Conn: c, closed: func() { <-p.slots; release() }}, nil
			}
			<-p.slots
		} else if err == nil {
			err = errors.New("the page's connection ended")
		}
		release()
		if refused := (*ssh.OpenChannelError)(nil); !first || p.err != nil || errors.As(err, &refused) && refused.Message != "om: "+access.Reconnect {
			return nil, err
		}
		l.drop(addr, p)
	}
}

// take waits for one of p's 30 streams, and reports whether it got one
// before p ended. While none is free, the streams the transport keeps open
// for a next request close to make room: it keeps those of WebSockets and of
// other requests apart, so neither would use the other's.
func (l *Local) take(p *pageConn) bool {
	for {
		select {
		case p.slots <- struct{}{}:
			return true
		default:
			l.transport.CloseIdleConnections()
		}
		select {
		case p.slots <- struct{}{}:
			return true
		case <-p.ended:
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// open connects p, the connection of the page addr names, and holds it until
// it ends, as when the machine's access changes, or until its host changes in
// the lease, read each second: the next request opens a new one.
func (l *Local) open(addr, alias string, p *pageConn) {
	p.client, p.err = l.connect(p.host)
	close(p.ready)
	if p.err == nil {
		go func() { p.client.Wait(); close(p.ended) }()
		for held := true; held; {
			select {
			case <-p.ended:
				held = false
			case <-time.After(time.Second):
				// With no lease, as offline, the daemon closes what must end.
				if lease, err := l.o.Lease(); err == nil {
					held = p.holds(hostOf(lease, alias))
				}
			}
		}
	}
	l.drop(addr, p)
}

// connect runs an SSH client on a new OM SSH stream to h, as its user and
// accepting only its key; OM SSH asks for no other authentication.
func (l *Local) connect(h access.Host) (*ssh.Client, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(h.Key))
	if err != nil {
		return nil, err
	}
	// Dial looks up the name again. Only the canonical alias stays with this device.
	alias := h.Aliases[0]
	nc, err := l.o.Dial(alias)
	if err != nil {
		return nil, err
	}
	nc.SetDeadline(time.Now().Add(access.HandshakeTimeout))
	c, chans, reqs, err := ssh.NewClientConn(nc, alias, &ssh.ClientConfig{User: h.User, HostKeyCallback: ssh.FixedHostKey(key)})
	if err != nil {
		nc.Close()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

// drop forgets p, unless another connection took its place, and closes it.
func (l *Local) drop(addr string, p *pageConn) {
	l.mu.Lock()
	if l.pages[addr] == p {
		delete(l.pages, addr)
	}
	l.mu.Unlock()
	if <-p.ready; p.client != nil {
		p.client.Close()
	}
}

// pageStream is one stream of a page's connection.
type pageStream struct {
	net.Conn
	once   sync.Once
	closed func()
}

// Close ends the stream before it is counted out, so the machine hears of
// its end before the next one opens.
func (s *pageStream) Close() error {
	err := s.Conn.Close()
	s.once.Do(s.closed)
	return err
}

// again reloads the page.
