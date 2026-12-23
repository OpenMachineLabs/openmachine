package daemon

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/connector"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/communication"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"golang.org/x/crypto/ssh"
)

// serveNetwork resumes or joins the private network and registers this host
// before listening. Presence and local clients run throughout retries.
func (d *daemon) serveNetwork(ctx context.Context, e *enrollment) error {
	var err error
	var node *connector.Node
	var last string // the failure logged last, so one that repeats is logged once
	failed := func(step string, err error) {
		if line := fmt.Sprintf("native: %s: %v", step, err); line != last {
			log.Print(line)
			last = line
		}
		d.authority.Joining(joinReason(err)) // after the log, so a status reason's detail is already there
	}
	for wait := JoinRetry; ; wait = min(2*wait, 30*time.Second) {
		if node, err = d.join(ctx, e); err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, state.ErrRecovery) {
			return err
		}
		failed("joining the private network", err)
		deviceapi.Sleep(ctx, wait)
	}
	defer node.Close()
	d.node.Store(node)
	if d.messages != nil {
		if ln, err := node.Listen(communication.Port); err == nil {
			defer ln.Close()
			go d.messages.Serve(ln)
		} else {
			log.Print("native: AI messages unavailable on the private network")
			d.messages.Disable()
		}
	}
	d.authority.Joining("")
	for wait := deviceapi.Retry; !e.Host; wait = min(2*wait, 5*time.Minute) {
		err := d.registerHost(ctx, e)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, state.ErrRecovery) {
			return err
		}
		if err != nil {
			failed("registering the SSH host", err)
			deviceapi.Sleep(ctx, wait)
		}
	}
	ln, err := node.Listen(codePort)
	if err != nil {
		return err
	}
	go d.serve(ln)
	d.authority.Listening()
	<-ctx.Done()
	ln.Close()
	return nil
}

// JoinTimeout bounds each start of the network node; tests shorten it.
var JoinTimeout = time.Minute

// JoinRetry is the first wait before a failed join is tried again; tests shorten it.
var JoinRetry = deviceapi.Retry

// errUnreachable is a node that did not reach the private network's control in time.
var errUnreachable = errors.New("native: the private network's control cannot be reached")

// joinReason is the status reason of a failed step toward listening on the
// private network, in the form Desktop and om status take: Cloud's own
// refusal code, as network_unavailable or network_capacity; cloud_unavailable
// when Cloud cannot be reached or answers with no code, as a proxy does;
// network_unreachable when the node cannot reach the control; joining for a
// wait Cloud asked for; else join_failed. The log has the detail.
func joinReason(err error) string {
	if reason := deviceapi.NetworkReason(err); reason != "" {
		return reason
	}
	var ce *cloudError
	switch {
	case errors.As(err, &ce) && (ce.Code == "network_enrollment_wait" || ce.Code == "network_enrollment_changed"):
		return "joining" // the next attempt proceeds
	case errors.As(err, &ce) && deviceapi.ValidCode(ce.Code) && ConnectionProblem(ce.Code) == "":
		return ce.Code
	case errors.As(err, &ce):
		return "cloud_unavailable"
	case errors.Is(err, ErrOffline):
		return "offline"
	case errors.Is(err, errUnreachable):
		return "network_unreachable"
	case errors.As(err, new(net.Error)), errors.As(err, new(*tls.CertificateVerificationError)), errors.Is(err, context.DeadlineExceeded):
		return "cloud_unavailable" // only Cloud's requests remain here
	}
	return "join_failed"
}

// start starts the node of cfg within JoinTimeout, logging to nl. A node
// that times out fails with errUnreachable and the last error it logged, such
// as a control it cannot dial: tsnet itself reports only the timeout.
func start(ctx context.Context, cfg connector.Config, nl *netLog) (*connector.Node, error) {
	var mu sync.Mutex
	var last string
	started := false // the node logs on after Start; nothing more is kept
	nl.mu.Lock()
	nl.key = cfg.AuthKey
	nl.mu.Unlock()
	cfg.Logf = func(format string, args ...any) {
		nl.logf(format, args...)
		mu.Lock()
		defer mu.Unlock()
		if started {
			return
		}
		if line, ok := strings.CutPrefix(fmt.Sprintf(format, args...), "Received error: "); ok {
			last = nl.redact(line)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, JoinTimeout)
	defer cancel()
	node, err := connector.Start(ctx, cfg)
	mu.Lock()
	defer mu.Unlock()
	started = true
	if err != nil && ctx.Err() != nil {
		if last != "" {
			return nil, fmt.Errorf("%w within %v: %s", errUnreachable, JoinTimeout, last)
		}
		return nil, fmt.Errorf("%w within %v: %v", errUnreachable, JoinTimeout, err)
	}
	return node, err
}

// join starts this device's network node. A node it enrolled is resumed; an
// unbound device enrolls through its one original intent, starts and binds,
// and is recorded as bound. A bound device is never enrolled again.
func (d *daemon) join(ctx context.Context, e *enrollment) (*connector.Node, error) {
	dir := d.device.Path("network")
	cfg := connector.Config{Dir: dir, ControlURL: e.ControlURL, Hostname: "om", // the control server's node name; nothing reads it
		Allow: func(p connector.Peer) bool {
			return (*d.allowed.Load())[p.NodeKey] || d.messages.Allows(p.NodeKey)
		}, Proxy: nodeProxy}
	if err := state.NodeDir(dir); err != nil {
		return nil, err
	}
	var resumed error // why the node held here did not start
	if e.ControlURL != "" {
		node, err := start(ctx, cfg, d.netlog)
		if err == nil {
			return d.bind(ctx, e, node)
		}
		if e.NodeKey != "" {
			return nil, err // bound: retry the same node, never replace it
		}
		resumed = err
	}
	if e.NodeKey != "" {
		return nil, fmt.Errorf("%w: the bound network identity is missing", state.ErrRecovery)
	}
	if err := d.id.Admission(); err != nil {
		return nil, err // enroll only while online
	}
	var r struct {
		State        string `json:"state"`
		BootstrapKey string `json:"bootstrap_key"`
		ControlURL   string `json:"control_url"`
	}
	if err := d.id.api().PostJSON(ctx, "network/enroll", struct{}{}, &r); err != nil {
		if ce := (*cloudError)(nil); errors.As(err, &ce) && ce.Code == "network_enrollment_wait" {
			deviceapi.Sleep(ctx, time.Minute)
		}
		return nil, err
	}
	if r.State == "bound" {
		if e.ControlURL != "" { // the bind reply was lost: the node held here is the bound one
			return nil, fmt.Errorf("native: Cloud bound this computer's node, which did not start: %w", resumed)
		}
		return nil, fmt.Errorf("%w: Cloud holds a binding this state lost", state.ErrRecovery)
	}
	if err := os.RemoveAll(dir); err != nil { // never bound: nothing to keep
		return nil, err
	}
	e.ControlURL = r.ControlURL
	if err := d.device.WriteJSON("enrollment.json", e); err != nil {
		return nil, err
	}
	cfg.ControlURL, cfg.AuthKey = r.ControlURL, r.BootstrapKey
	node, err := start(ctx, cfg, d.netlog)
	if err != nil {
		return nil, err
	}
	return d.bind(ctx, e, node)
}

func (d *daemon) bind(ctx context.Context, e *enrollment, node *connector.Node) (*connector.Node, error) {
	st, err := node.Status(ctx)
	if err == nil && e.NodeKey != "" && st.Self.NodeKey != e.NodeKey {
		err = fmt.Errorf("%w: the network identity changed", state.ErrRecovery)
	}
	if err == nil && e.NodeKey == "" {
		var r struct{ State string }
		if err = d.id.api().PostJSON(ctx, "network/bind", map[string]string{"node_key": st.Self.NodeKey}, &r); err == nil {
			e.NodeKey = st.Self.NodeKey
			err = d.device.WriteJSON("enrollment.json", e)
		} else if ce := (*cloudError)(nil); errors.As(err, &ce) && ce.Code == "network_rebind_required" {
			err = fmt.Errorf("%w: %v", state.ErrRecovery, err)
		}
	}
	if err != nil {
		node.Close()
		return nil, err
	}
	return node, nil
}

// registerHost registers the SSH host key and OS user once.
func (d *daemon) registerHost(ctx context.Context, e *enrollment) error {
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.signer.PublicKey())))
	var r struct{ State string }
	err := d.id.api().PostJSON(ctx, "code/host", map[string]string{"host_key": key, "os_user": d.user}, &r)
	if ce := (*cloudError)(nil); errors.As(err, &ce) && slices.Contains([]string{"code_host_changed", "invalid_host_key", "invalid_os_user", "invalid_fields"}, ce.Code) {
		return fmt.Errorf("%w: %s", state.ErrRecovery, ce.Code) // retrying never helps
	}
	if err != nil {
		return err
	}
	e.Host = true
	return d.device.WriteJSON("enrollment.json", e)
}

// enrollment records a device's network registration and host binding. It
// belongs to one device of one Cloud: other ones need recovery.
type enrollment struct {
	DeviceID   string `json:"device_id"`
	Origin     string `json:"origin"`
	ControlURL string `json:"control_url,omitempty"`
	NodeKey    string `json:"node_key,omitempty"` // set once Cloud bound the node
	Host       bool   `json:"host_registered,omitempty"`
}
