package daemon

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"runtime"
	"slices"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/rules"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// lifetime is one Core lifetime: all the Code work of one source under one
// binding, so later SSH sessions see earlier detached jobs. Only its ID and
// binding are kept, never commands or output.
type lifetime struct {
	ID      string         `json:"id"`
	Binding access.Binding `json:"binding"`
}

type lifetimesFile struct {
	Format    int         `json:"format"`
	Lifetimes []*lifetime `json:"lifetimes"`
}

// Apply enforces l: before it returns, it closes the
// connections l no longer permits, with their channels and forwards, and drops
// their lifetimes, so no later session joins them. One network filter gates
// connections in and out, so it follows the sources and the hosts of the lease
// applied last. Revoke SSH itself even if the peer remains a message peer.
func (d *daemon) Apply(l Lease) {
	allowed := map[string]bool{}
	for _, s := range l.Sources {
		allowed[s.NodeKey] = true
	}
	for _, h := range l.Hosts {
		allowed[h.NodeKey] = true
	}
	d.allowed.Store(&allowed)
	d.mu.Lock()
	d.applied = &l
	d.log.Close("access", &l)
	for s := range d.streams {
		if !d.hasHost(s.Peer().NodeKey) {
			s.Close()
			delete(d.streams, s)
		}
	}
	var closing []*conn
	for c := range d.conns {
		// A connection from before the log started has no place in it: it closes, and the next is recorded.
		if !access.Permits(&l, c.binding) || c.visit == nil && l.Target.Record != nil {
			closing = append(closing, c)
			delete(d.conns, c)
		}
	}
	var dropped []string
	for b, lt := range d.lifetimes {
		if !access.Permits(&l, b) {
			delete(d.lifetimes, b)
			dropped = append(dropped, lt.ID)
		}
	}
	if dropped != nil {
		d.saveLifetimes()
	}
	d.mu.Unlock()
	for _, c := range closing {
		c.ssh.Close()
	}
	routes := d.routes.snapshot()
	if routes.github != nil {
		routes.github.Reroute()
	}
	if routes.hf != nil && dropped != nil {
		routes.hf.Drop(dropped...)
	}
	d.Revalidate()
	go d.writeConfig()
}

// Revalidate refreshes the transport after either service changes its peers.
func (d *daemon) Revalidate() {
	if node := d.node.Load(); node != nil {
		go node.Revalidate()
	}
}

// lifetimeFor returns the lifetime new work on c runs in, starting one if
// needed. It re-checks c, so no launch begins once a change or going offline
// has closed c; a launch already past this check keeps running.
func (d *daemon) lifetimeFor(c *conn) (*lifetime, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.admissible(c); err != nil {
		return nil, err
	}
	b := c.binding
	if lt := d.lifetimes[b]; lt != nil {
		return lt, nil
	}
	lt := &lifetime{ID: "c" + state.RandomHex(12), Binding: b}
	d.lifetimes[b] = lt
	if err := d.saveLifetimes(); err != nil {
		delete(d.lifetimes, b)
		return nil, err
	}
	return lt, nil
}

// retire drops a lifetime Core refused, so later work uses a new one.
func (d *daemon) retire(lt *lifetime) {
	d.mu.Lock()
	mine := d.lifetimes[lt.Binding] == lt
	if mine {
		delete(d.lifetimes, lt.Binding)
		d.saveLifetimes()
	}
	d.mu.Unlock()
	if hf := d.routes.snapshot().hf; hf != nil && mine {
		hf.Drop(lt.ID)
	}
}

// live checks that an existing channel can still use its broker.
func (c *conn) live() error {
	d := c.d
	d.mu.Lock()
	err := d.admissible(c)
	d.mu.Unlock()
	if err == nil && d.id.Admission() != nil {
		return disconnected("the target")
	}
	return err
}

// passBinding returns the binding of the lifetime id while it exists and, under the lease applied
// last, its source's allow has huggingface; before a lease is applied, Cloud alone decides.
func (d *daemon) passBinding(id string) (PassBinding, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for b, lt := range d.lifetimes {
		if lt.ID != id {
			continue
		}
		allowed := d.applied == nil || access.Allows(d.applied, b.Source, "huggingface")
		return PassBinding{Source: b.Source, SourceGrantRevision: b.SourceGrantRevision, TargetGrant: b.TargetGrant,
			TargetGrantRevision: b.TargetGrantRevision, PolicyRevision: b.PolicyRevision}, allowed
	}
	return PassBinding{}, false
}

// admissible requires d.mu: new work on c needs c still registered (going
// offline or a change unregisters it) and c's binding to hold under the lease
// applied last, whose policy is readable.
func (d *daemon) admissible(c *conn) error {
	if _, open := d.conns[c]; !open {
		return refused{errors.New("this connection has ended"), "changed"}
	}
	if d.applied == nil || !access.Permits(d.applied, c.binding) {
		return refused{errors.New(access.Reconnect), "changed"}
	}
	if _, err := access.ParsePolicy(d.applied.Target.Policy); err != nil {
		return refused{err, "unavailable"}
	}
	return nil
}

// saveLifetimes records the lifetimes that admit sessions; it requires d.mu.
// A restarted daemon drops those its first lease no longer permits.
func (d *daemon) saveLifetimes() error {
	f := lifetimesFile{Format: 1}
	for _, lt := range d.lifetimes {
		f.Lifetimes = append(f.Lifetimes, lt)
	}
	err := d.device.WriteJSON("lifetimes.json", f)
	if err != nil {
		log.Printf("native: recording lifetimes: %v", err)
	}
	return err
}

func (d *daemon) loadLifetimes() error {
	var f lifetimesFile
	if err := d.device.ReadJSON("lifetimes.json", state.MaxLifetimes, &f); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%w: lifetime metadata is unreadable: %v", state.ErrRecovery, err)
	} else if f.Format != 1 || slices.Contains(f.Lifetimes, nil) {
		return fmt.Errorf("%w: lifetime metadata has an unknown format", state.ErrRecovery)
	}
	for _, lt := range f.Lifetimes {
		d.lifetimes[lt.Binding] = lt
	}
	return nil
}

// Folders is a Linux machine's own check of l's Workspace folders: nil, or the
// first refusal. That is Core's, or folder_changed for a folder whose path is
// not the kernel's, which admission refuses, or folders_unavailable when Core
// gave no answer. A Mac runs no check here: its
// folders are checked in the app before they are saved.
func (d *daemon) Folders(l Lease) *Refusal {
	if runtime.GOOS != "linux" || l.Target == nil {
		return nil
	}
	p, err := access.ParsePolicy(l.Target.Policy)
	if err != nil || p.Mode != "workspace" {
		return nil
	}
	request, _ := json.Marshal(map[string]any{"folders": p.Folders})
	d.foldersMu.Lock()
	out, err := d.core.Folders(request)
	d.foldersMu.Unlock()
	var reply struct {
		Folders []string
		Error   *struct {
			Code  string
			Index *int
		}
	}
	if err == nil {
		err = json.Unmarshal(out, &reply)
	}
	switch e := reply.Error; {
	case err == nil && e != nil && deviceapi.ValidCode(e.Code) && e.Index != nil && *e.Index >= 0 && *e.Index < len(p.Folders):
		return &Refusal{Code: e.Code, Index: *e.Index}
	case err == nil && e == nil && len(reply.Folders) == len(p.Folders):
		for i, folder := range p.Folders {
			if reply.Folders[i] != folder {
				return &Refusal{Code: "folder_changed", Index: i}
			}
		}
		return nil
	}
	return &Refusal{Code: "folders_unavailable"}
}

type (
	Authority   = access.Authority
	Device      = access.Device
	Refusal     = access.Refusal
	Lease       = access.Lease
	Target      = access.Target
	Source      = access.Source
	Host        = access.Host
	Machine     = access.Machine
	ViewDevice  = access.ViewDevice
	Approval    = access.Approval
	SkillsRead  = access.SkillsRead
	SkillsFrame = access.SkillsFrame
)

var (
	ErrNoAuthority = access.ErrNoAuthority
	ErrUnavailable = access.ErrUnavailable
)

// NewAuthority connects a registered device and its activity log to Cloud.
func NewAuthority(origin, deviceID string, key ed25519.PrivateKey, d Device, log *Log, client *http.Client) *Authority {
	return access.NewAuthority(origin, deviceID, key, d, log, client)
}

// A lease and the rule engine use the same types, including the error a
// session reports when a rule stops it.
type (
	Rules       = rules.Set
	CommandRule = rules.CommandRule
	FileRule    = rules.FileRule
	Pattern     = rules.Pattern
	Lock        = rules.Lock
	Stop        = rules.Stop
)

// SendsScript reports whether the command runs a script from standard input.
func SendsScript(line, home string) bool { return rules.SendsScript(line, home) }
