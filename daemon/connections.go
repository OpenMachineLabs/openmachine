package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/connector"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/communication"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
)

const codePort = 22

// ErrUnreachable is in dial's error for a machine that is offline.
var ErrUnreachable = access.ErrUnreachable

// Admission reports whether this computer is online.
func (d *daemon) Admission() error { return d.id.Admission() }

// RequestRenewal sends a local consent change on the existing Code presence.
func (d *daemon) RequestRenewal() { d.authority.RequestRenewal() }

// DialMessage uses the same peer identity check as SSH. The caller owns
// these streams and closes them under its own grants.
func (d *daemon) DialMessage(ctx context.Context, nodeKey string) (net.Conn, error) {
	return d.dialPeer(ctx, "message peer", nodeKey, communication.Port)
}

// watch takes this computer offline within a second of Desktop's Disconnect,
// a sign-out or any other Connector stop: it closes every SSH connection into
// and out of it, with their channels and forwards, and keeps lifetimes, so
// detached jobs run on and later sessions find them. New admissions check
// Admission themselves, so they are refused at once.
func (d *daemon) watch(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		d.log.Expire(time.Now())
		if d.authority.Recheck() != nil {
			if d.messages != nil {
				d.messages.Offline()
			}
			d.mu.Lock()
			d.log.Close("offline", nil)
			var closing []io.Closer
			for c := range d.conns {
				closing = append(closing, c.ssh)
			}
			for s := range d.streams {
				closing = append(closing, s)
			}
			clear(d.conns)
			clear(d.streams)
			d.mu.Unlock()
			for _, c := range closing {
				c.Close()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// connected reports whether an SSH connection into or out of this computer is open.
func (d *daemon) connected() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.conns)+len(d.streams) > 0
}

// ConnectionProblem describes a local network failure for SSH and om status.
func ConnectionProblem(reason string) string {
	switch reason {
	case "tcp_ports_busy":
		return "No local TCP port was available."
	case "dns_failed":
		return "DNS lookup failed."
	case "proxy_failed":
		return "Could not connect through the proxy."
	}
	return ""
}

// lease returns the current lease for new Code work while this computer is
// online; a refusal names the side that refuses.
func (d *daemon) lease(where string) (*Lease, error) {
	err := d.id.Admission()
	var l *Lease
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), admitWait)
		defer cancel()
		if l, err = d.authority.Wait(ctx); err == nil {
			err = d.id.Admission() // this computer may have gone offline meanwhile
		}
	}
	switch {
	case err == nil:
		return l, nil
	case errors.Is(err, ErrOffline):
		return nil, disconnected(where)
	case errors.Is(err, ErrUnavailable):
		if problem := ConnectionProblem(d.authority.Status()); problem != "" {
			return nil, fmt.Errorf("%s cannot reach Cloud. %s Existing sessions continue.", where, problem)
		}
		return nil, fmt.Errorf("%s cannot reach Cloud, so it refuses new SSH; existing sessions continue", where)
	case errors.Is(err, ErrNoAuthority):
		return nil, fmt.Errorf("%s has no Code authority", where)
	}
	return nil, fmt.Errorf("the Code authority of %s is not current yet; try again", where)
}

func disconnected(where string) error {
	return fmt.Errorf("%s is disconnected from Open Machine", where)
}

// alias is the name other machines' ssh gives this one: its alias in the
// account view, or else its name, or else a placeholder.
func (d *daemon) alias() string {
	for _, v := range d.Devices() {
		if v.DeviceID == d.id.DeviceID && v.Alias != nil {
			return *v.Alias
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.applied != nil && d.applied.Machine != nil {
		return host.PlainText(d.applied.Machine.Name)
	}
	return "<name>"
}

// host is the device this one may reach by an alias its lease's hosts give it:
// an unknown or revoked one fails, with no DNS or local fallback, and fails at
// once while Cloud is known to be unavailable.
func (d *daemon) host(host string) (Host, error) {
	name, ok := strings.CutSuffix(strings.ToLower(host), ".om")
	if !ok {
		return Host{}, fmt.Errorf("%s is not an Open Machine host", host)
	}
	l, err := d.lease("this computer")
	if err != nil {
		return Host{}, err
	}
	if name == "" { // the configuration's catch-all
		return Host{}, errors.New("that .om name is not a machine this computer can use")
	}
	i := slices.IndexFunc(l.Hosts, func(h Host) bool { return slices.Contains(h.Aliases, name) })
	if i < 0 {
		if reason := access.ReasonFor(d.authority.Approval(), name); reason != "" {
			return Host{}, fmt.Errorf("%s is not a machine this computer can use: %s", host, reason)
		}
		return Host{}, fmt.Errorf("%s is not a machine this computer can use", host)
	}
	return l.Hosts[i], nil
}

// dial connects to target, named host, at its verified node key: an offline
// one fails.
func (d *daemon) dial(host string, target Host) (*heldStream, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := d.dialPeer(ctx, host, target.NodeKey, codePort)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	if !d.hasHost(target.NodeKey) {
		d.mu.Unlock()
		c.Close()
		return nil, ErrUnreachable
	}
	d.streams[c] = struct{}{}
	d.mu.Unlock()
	held := &heldStream{c, d}
	// Register first so a disconnect during the dial is seen here or by watch.
	if d.id.Admission() != nil {
		held.Close()
		return nil, disconnected("this computer")
	}
	return held, nil
}

func (d *daemon) hasHost(nodeKey string) bool {
	return d.applied != nil && slices.ContainsFunc(d.applied.Hosts, func(h Host) bool { return h.NodeKey == nodeKey })
}

func (d *daemon) dialPeer(ctx context.Context, host, nodeKey string, port uint16) (*connector.Conn, error) {
	node := d.node.Load()
	if node == nil {
		return nil, errors.New("the Code service is still joining the private network")
	}
	st, err := node.Status(ctx)
	if err != nil {
		return nil, err
	}
	var addr netip.Addr
	for _, p := range st.Peers {
		if p.NodeKey == nodeKey {
			for _, a := range p.Addrs {
				if !addr.IsValid() || a.Is4() {
					addr = a
				}
			}
		}
	}
	if !addr.IsValid() {
		return nil, fmt.Errorf("%s is %w", host, ErrUnreachable)
	}
	c, err := node.Dial(ctx, netip.AddrPortFrom(addr, port))
	if err != nil {
		return nil, fmt.Errorf("%s is %w: %v", host, ErrUnreachable, err)
	}
	if c.Peer().NodeKey != nodeKey {
		c.Close()
		return nil, fmt.Errorf("%s answered with another network identity", host)
	}
	return c, nil
}

// dialAs is Dial for the app name the machine's Activity records the connection from.
func (d *daemon) dialAs(alias, app string) (net.Conn, error) {
	host, err := d.host(alias + ".om")
	if err != nil {
		return nil, err
	}
	held, err := d.dial(alias+".om", host)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(held, "OM-APP "+app+"\r\n"); err != nil {
		held.Close()
		return nil, err
	}
	return held, nil
}

// heldStream is a stream in d.streams until it closes.
type heldStream struct {
	*connector.Conn
	d *daemon
}

func (h *heldStream) release() {
	h.d.mu.Lock()
	delete(h.d.streams, h.Conn)
	h.d.mu.Unlock()
}

func (h *heldStream) Close() error {
	h.release()
	return h.Conn.Close()
}
