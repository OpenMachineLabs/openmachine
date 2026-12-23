// Package access holds the device lease and its signed activity log.
package access

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
)

// Device is the device side of an Authority.
type Device interface {
	// Apply closes the connections l no longer permits, with their channels
	// and forwards, before it returns; Lease.Target nil closes them all. It
	// ends no process: Code is a connection layer.
	Apply(l Lease)
	// Admission reports whether this computer is online: nil, or why not.
	Admission() error
	// Folders is this machine's own check of l's Workspace folders, once l is
	// applied: nil, or its refusal. It may take as long as Core's check.
	Folders(l Lease) *Refusal
	// Update starts this machine's own update now, as its owner asked in the
	// Console, and reports whether it started.
	Update() bool
	// Move starts this machine's move to another account of the person who
	// asked for it in the Console, with the one-time secret Cloud issued, and
	// reports whether it started.
	Move(secret string) bool
	// Changed is told each change Cloud announces, before the lease that follows.
	Changed()
	// Skills is told what a frame says of the account's skills and memory, and returns the
	// ID of the import it took from it, "" for none. It never waits.
	Skills(f SkillsFrame) string
}

// Refusal is a machine's refusal of the Workspace folder at Index of its
// lease, with Core's code.
type Refusal struct {
	Code  string `json:"code"`
	Index int    `json:"index"`
}

var (
	// ErrNoAuthority reports that Cloud grants this device no Code authority.
	ErrNoAuthority = errors.New("native: this device has no Code authority")
	// ErrUnreachable is a machine that cannot currently be dialed.
	ErrUnreachable = errors.New("offline or unreachable")
	// ErrUnavailable reports that Cloud cannot be reached: existing Code
	// sessions continue, but nothing new is admitted until it can.
	ErrUnavailable = errors.New("native: Cloud is unavailable; existing Code sessions only")
	// errUpdateRequired reports that Cloud refused this om as too old.
	errUpdateRequired = errors.New("native: Cloud requires a newer Open Machine")
)

var (
	coreVersion = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)
)

type leaseVersion struct {
	epoch    int64
	revision string
}

// Authority holds this device's Code lease. A new Code
// admission needs a current lease from a live Cloud session. Losing Cloud, or
// a lease running out, only stops new admissions: what was admitted keeps
// running until an applied lease closes it. Each lease runs from when its
// renewal was sent, so a late reply never extends it, and replies apply in the
// order sent. A changed lease admits nothing new until it is applied, and is
// then acknowledged.
//
// Each renewal reports whether this computer can serve Code, Core's version,
// the modes Core can enforce and the machine's listening programs. Leases also
// carry the account view, which is held in memory only.
type Authority struct {
	Messages MessageControl // optional, assigned before Run
	api      deviceapi.Client
	device   Device
	log      *Log
	renew    chan struct{} // asks the session to renew now
	waiting  chan struct{} // an admission waits: renew unless a renewal is unanswered
	refused  chan struct{} // Cloud refused a connection attempt as too old
	checking sync.Mutex    // one applied lease's folders are checked at a time

	mu        sync.Mutex
	live      bool              // a Cloud session is open
	failure   string            // specific cause of the last failed Cloud connection
	lease     *Lease            // admits new work; nil outside a session and while a change applies
	start     time.Time         // when the renewal behind lease was sent
	ttl       time.Duration     // of lease
	applied   leaseVersion      // last applied
	changed   chan struct{}     // closed when the lease or the session changes
	listening bool              // the SSH host listens on the private network
	joining   string            // until then, why the last step toward it failed; "" while none has
	online    bool              // listening, and Admission passed when last read
	version   *string           // Core's version, nil until Core answers
	policies  map[string]string // each mode as Core reports it: available or why not; nil until Core answers
	services  []host.Service    // this machine's listening programs; nil until the first pass

	leased   bool            // the open session holds a lease
	account  json.RawMessage // the last lease's account, kept after its session
	policy   json.RawMessage // the last lease's target policy
	devices  []ViewDevice    // the last lease's devices, with presence frames applied
	approval *Approval       // the last lease's, display data only
	requests json.RawMessage // the person's plugins' requests and notices, as last read; nil before
	viewed   chan struct{}   // closed when the view may have changed
}

// NewAuthority returns the Code authority of the device registered under
// deviceID with key, at the Cloud origin, served by d. It starts log at the
// first lease of a Cloud that takes it, and sends it over every presence.
func NewAuthority(origin, deviceID string, key ed25519.PrivateKey, d Device, log *Log, client *http.Client) *Authority {
	return &Authority{api: deviceapi.New(origin, deviceID, key, client), device: d, log: log,
		renew: make(chan struct{}, 1), waiting: make(chan struct{}, 1), refused: make(chan struct{}, 1), changed: make(chan struct{}),
		devices: []ViewDevice{}, viewed: make(chan struct{})}
}

// Listening records that the SSH host listens on the private network.
func (a *Authority) Listening() {
	a.mu.Lock()
	a.listening, a.joining = true, ""
	a.mu.Unlock()
	a.Recheck()
}

// Joining records why the last step toward listening failed, as a status
// reason; "" while the next step runs without one.
func (a *Authority) Joining(reason string) {
	a.mu.Lock()
	a.joining = reason
	a.mu.Unlock()
}

// Recheck reads the device's Admission, renews at once when that changes
// whether this computer can serve Code, and returns it.
func (a *Authority) Recheck() error {
	err := a.device.Admission()
	a.mu.Lock()
	defer a.mu.Unlock()
	if online := a.listening && err == nil; online != a.online {
		a.online = online
		a.RequestRenewal()
	}
	return err
}

// Core records Core's version and the modes it can enforce, renewing at once
// when either changes. A version that is not 1 to 32 letters, digits, '.', '+'
// or '-', or policies that are not the three modes' states, are reported as
// unknown.
func (a *Authority) Core(v string, policies map[string]string) {
	var version *string
	if coreVersion.MatchString(v) {
		version = &v
	}
	for _, mode := range []string{"read_only", "workspace", "full_access"} {
		if len(policies) != 3 || !deviceapi.ValidCode(policies[mode]) {
			policies = nil
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if (version == nil) != (a.version == nil) || version != nil && *version != *a.version || !maps.Equal(policies, a.policies) {
		a.version, a.policies = version, policies
		a.RequestRenewal()
	}
}

// Services records this machine's listening programs, renewing at once when
// they change.
func (a *Authority) Services(list []host.Service) {
	if list == nil {
		list = []host.Service{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !reflect.DeepEqual(list, a.services) { // never nil, as a.services is before the first pass
		a.services = list
		a.RequestRenewal()
	}
}

// Status reports whether this computer is connected to Open Machine Code:
// "" when it is, else the first reason it is not:
// offline; joining, or while the network is not joined why the last step
// failed (see joinReason); update_required (Cloud refused this om as too old);
// a local network failure, cloud_unavailable or no_authority.
func (a *Authority) Status() string {
	err := a.device.Admission()
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err != nil:
		return "offline"
	case !a.listening && a.joining != "":
		return a.joining
	case !a.listening:
		return "joining"
	case !a.live:
		return cmp.Or(a.failure, "cloud_unavailable")
	case a.current(time.Now()) == nil:
		return "no_authority"
	}
	return ""
}

// Refused receives after each connection attempt Cloud refused as too old.
func (a *Authority) Refused() <-chan struct{} { return a.refused }

// Current returns the lease that admits new Code sessions now, else nil.
func (a *Authority) Current() *Lease {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current(time.Now())
}

// current requires a.mu and a target for new Code work.
func (a *Authority) current(now time.Time) *Lease {
	l := a.held(now)
	if l == nil || l.Target == nil {
		return nil
	}
	return l
}

// Wait admits a new Code session from the lease held here, without contacting
// Cloud, while it lasts. Without one it fails at once if Cloud is unavailable;
// otherwise it asks Cloud for a renewal, as after a wake, and waits up to ctx.
func (a *Authority) Wait(ctx context.Context) (*Lease, error) {
	a.mu.Lock()
	changed := a.changed
	l, err := a.admit()
	a.mu.Unlock()
	if err != ErrNoAuthority {
		return l, err
	}
	select {
	case a.waiting <- struct{}{}:
	default:
	}
	select {
	case <-changed:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.admit()
}

// admit requires a.mu.
func (a *Authority) admit() (*Lease, error) {
	if l := a.current(time.Now()); l != nil {
		return l, nil
	}
	if !a.live {
		return nil, ErrUnavailable
	}
	return nil, ErrNoAuthority
}

// set changes the session or the lease, waking Wait and View's readers; it
// requires a.mu.
func (a *Authority) set(live bool, l *Lease, start time.Time, ttl time.Duration) {
	a.live, a.lease, a.start, a.ttl = live, l, start, ttl
	close(a.changed)
	a.changed = make(chan struct{})
	a.touch()
}

// touch wakes View's readers; it requires a.mu.
func (a *Authority) touch() {
	close(a.viewed)
	a.viewed = make(chan struct{})
}

// View returns the account view as one JSON line and a
// channel closed when it may have changed. Without a session that holds a
// lease the last values stay, and every device's state is unknown.
func (a *Authority) View() ([]byte, <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	devices := a.devices
	if !a.leased {
		devices = slices.Clone(devices)
		for i := range devices {
			devices[i].State = "unknown"
		}
	}
	b, _ := json.Marshal(map[string]any{"live": a.leased, "device_id": a.api.DeviceID, "account": a.account, "policy": a.policy, "devices": devices,
		"requests": a.requests})
	return append(b, '\n'), a.viewed
}

// Requests sets the view's requests: the person's plugins' waiting requests and new notices.
func (a *Authority) Requests(view json.RawMessage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests = view
	a.touch()
}

// Person reports whether the last lease's account is a person's, not a team's.
func (a *Authority) Person() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	var account struct {
		Provider string `json:"provider"`
	}
	return json.Unmarshal(a.account, &account) == nil && account.Provider != "" && account.Provider != "team"
}

// Held returns the lease held now while it runs, its Target nil for a device with no Code
// authority; nil without one. Skills sync reads it: a pass reports only under a lease with
// a target, and says signed out under one without.
func (a *Authority) Held() *Lease {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.held(time.Now())
}

// held requires a.mu. Monotonic time stops while a Mac sleeps, so the
// wall clock bounds the lease too. Either clock can end it.
func (a *Authority) held(now time.Time) *Lease {
	if a.lease == nil || now.Sub(a.start) >= a.ttl || now.Round(0).Sub(a.start.Round(0)) >= a.ttl {
		return nil
	}
	l := *a.lease
	return &l
}

// Principal identifies the account of the last lease, "" before any.
func (a *Authority) Principal() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var account struct {
		ID string `json:"principal_id"`
	}
	if json.Unmarshal(a.account, &account) != nil || account.ID == "" {
		return string(a.account)
	}
	return account.ID
}

// Devices returns the machines of the last lease's view.
func (a *Authority) Devices() []ViewDevice {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.devices)
}

// Approval returns the last lease's approval, if any.
func (a *Authority) Approval() *Approval {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.approval
}

func (a *Authority) RequestRenewal() {
	select {
	case a.renew <- struct{}{}:
	default:
	}
}

// apply has the device close what l, m's lease, no longer permits, unless this
// epoch and revision were already applied, and then admits under it from
// start and holds m's account view and approval. It reports whether the lease
// was applied now, and so is to be acknowledged.
func (a *Authority) apply(l Lease, m message, start time.Time, ttl time.Duration) bool {
	key := leaseVersion{l.Epoch, l.Revision}
	a.mu.Lock()
	changed := a.applied != key
	if changed {
		a.lease = nil              // nothing new is admitted while a change applies: Wait keeps waiting
		a.applied = leaseVersion{} // and the lease it replaces is neither checked nor acknowledged
	}
	a.mu.Unlock()
	if changed {
		if l.Target != nil && l.Target.Record != nil {
			a.log.Start() // before its connections are closed, so their ends are recorded
		}
		a.device.Apply(l)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied = key
	a.leased, a.account, a.policy, a.devices, a.approval = true, m.Account, nil, m.Devices, m.Approval
	if l.Target != nil {
		a.policy = l.Target.Policy
	}
	a.set(true, &l, start, ttl)
	return changed
}
