package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenMachineLabs/openmachine/connector"
	"golang.org/x/crypto/ssh"
)

// StateDir is the daemon's private state under home. Core denies it, and the
// Connector's state beside it, to restricted sessions, but for GitHubRouting
// and huggingface-routing, which they read.
func StateDir(home string) string { return filepath.Join(home, ".local/state/openmachine-om") }

// daemon is this device's OM SSH: a target serving SSH on the private network
// under its Code lease, and a source dialing the devices its lease lists for
// local ProxyCommands.
type daemon struct {
	id        *Identity
	state     *state // shared by every device of this computer
	device    *state // this device's own
	core      Core
	user      string
	signer    ssh.Signer
	log       *Log
	authority *Authority
	skills    *SkillsSync // keeps this machine's skills with the account
	memory    *MemorySync // shares this machine's memory with the person's other machines
	node      atomic.Pointer[connector.Node]
	netlog    *netLog                         // the network node's, over every start
	allowed   atomic.Pointer[map[string]bool] // node keys of the sources and hosts applied last
	configMu  sync.Mutex
	coreRead  chan struct{} // closed once Core's capabilities were first asked
	githubMu  sync.Mutex
	github    *githubRouting // the broker, or nil until Core answers and without its support
	hf        *HuggingFace   // the Hugging Face broker, or nil until Core answers and without its support
	hfStarts  bool           // the broker is starting
	team      bool           // Core takes whether this is a team's machine
	foldersMu sync.Mutex     // folder checks run one at a time
	keyMu     sync.Mutex     // open_key is made once
	holds     *Holds         // the person's holds on the machines dialed
	requests  approvals

	mu        sync.Mutex
	applied   *Lease
	conns     map[*conn]struct{}           // admitted SSH connections into this computer
	streams   map[*connector.Conn]struct{} // SSH streams out of it, for local clients
	lifetimes map[binding]*lifetime        // one per binding; persisted
}

// Run runs the daemon of the user whose HOME is core.Home until ctx ends. It
// waits for the device identity, which sign-in creates, then joins the network
// once for that device and reuses its node and host key from then on. It
// serves pages and brokers on loopback. Neither a missing identity nor state that
// needs recovery, which a restart cannot fix, ends it: a supervisor never
// restarts it in a loop. It returns ErrDeviceChanged when a sign-in moves this
// computer to another device, also during recovery, so its supervisor starts
// it again for that device.
func Run(ctx context.Context, core Core) error {
	if !filepath.IsAbs(core.Home) {
		return errors.New("native: the daemon needs its user's absolute HOME")
	}
	// The state is taken before the wait for a sign-in: its lock says a daemon
	// runs, and a second one never waits beside it.
	st, err := openState(StateDir(core.Home))
	if errors.Is(err, errRecovery) {
		log.Print(err)
		<-ctx.Done()
		return nil
	} else if err != nil {
		return err
	}
	defer st.lock.Close() // so the state can be taken again, or removed on Windows
	dir := filepath.Join(core.Home, ".local/state/openmachine-connector")
	id, err := ReadIdentity(dir)
	if err != nil {
		log.Printf("%v; waiting", err)
	}
	for err != nil {
		sleep(ctx, retry)
		if ctx.Err() != nil {
			return nil
		}
		id, err = ReadIdentity(dir)
	}
	ctx, exit := context.WithCancelCause(ctx)
	defer exit(nil)
	go func() {
		for ctx.Err() == nil {
			if id.changed() {
				exit(ErrDeviceChanged)
			}
			sleep(ctx, time.Second)
		}
	}()
	err = run(ctx, core, id, st)
	if errors.Is(err, errRecovery) {
		log.Print(err)
		<-ctx.Done()
	}
	if errors.Is(context.Cause(ctx), ErrDeviceChanged) {
		return ErrDeviceChanged
	}
	if errors.Is(err, errRecovery) {
		return nil
	}
	return err
}

// ErrDeviceChanged ends a daemon whose computer a sign-in moved to another device.
var ErrDeviceChanged = errors.New("native: this computer moved to another device")

func run(ctx context.Context, core Core, id *Identity, st *state) error {
	ctx, cancel := context.WithCancel(ctx) // ends what run starts when it returns
	defer cancel()
	u, err := user.Current()
	if err != nil {
		return err
	}
	// Open Machine runs as the user who installed it, root included on Linux.
	if u.Uid == "0" && runtime.GOOS != "linux" {
		return errors.New("native: OM SSH runs only as a non-root user")
	}
	name := u.Username
	if runtime.GOOS == "windows" {
		name = core.Login // Windows names the account DOMAIN\name
	}
	own, err := st.device(id.DeviceID, id.stored)
	if err != nil {
		return err
	}
	var e enrollment
	if err := own.readJSON("enrollment.json", maxState, &e); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the enrollment record is unreadable: %v", errRecovery, err)
	}
	if e.DeviceID != "" && (e.DeviceID != id.DeviceID || e.Origin != id.Origin) {
		return fmt.Errorf("%w: this Code state belongs to another registration", errRecovery)
	}
	e.DeviceID, e.Origin = id.DeviceID, id.Origin
	signer, err := own.hostKey(e.Host)
	if err != nil {
		return err
	}
	d := &daemon{id: id, state: st, device: own, core: core, user: name, signer: signer, log: OpenLog(own.path("log"), id.DeviceID, id.Key),
		netlog: newNetLog(core.Home), coreRead: make(chan struct{}), conns: map[*conn]struct{}{}, streams: map[*connector.Conn]struct{}{}, lifetimes: map[binding]*lifetime{}}
	defer d.log.Stop()
	d.allowed.Store(&map[string]bool{})
	d.holds = NewHolds(func(target string, open bool) (bool, error) {
		var r struct {
			Held bool `json:"held"`
		}
		err := d.id.api().PostJSON(context.Background(), "code/session", map[string]any{"v": 1, "target": target, "open": open}, &r)
		return r.Held, err
	})
	go d.holds.Run(ctx)
	if err := d.loadLifetimes(); err != nil {
		return err
	}
	// Everything below may use the authority; it applies leases, closing
	// revoked connections, even before the network is up.
	d.authority = NewAuthority(id.Origin, id.DeviceID, id.Key, d, d.log, CloudClient)
	d.skills = NewSkillsSync(core.Home, id.DeviceID, SkillsHost(), syncMachine{d}, SkillsTimes{})
	go d.skills.Run(ctx)
	d.memory = NewMemorySync(core.Home, id.DeviceID, syncMachine{d}, SkillsTimes{})
	go d.memory.Run(ctx)
	go d.keepNames(ctx)
	sock, err := d.listenProxy()
	if err != nil {
		return err
	}
	defer sock.Close()
	go d.serveProxy(sock, SocketDeadline)
	port := "11400"
	if p := os.Getenv("OM_LOCAL_PORT"); p != "" { // set only by tests
		port = p
	}
	go NewLocal(d, id.DeviceID, port).Serve(ctx, port)
	go d.watch(ctx)
	go d.authority.Run(ctx)
	go d.readCore(ctx)
	go d.discover(ctx)
	go watchBlocks(ctx)
	go AutoUpdate(ctx, st.Dir, d.authority.Refused(), d.connected, func() { StartUpdate() }, rand.N(24*time.Hour), 24*time.Hour, 10*time.Minute)
	go d.watchMachine(ctx)
	return d.serveNetwork(ctx, &e)
}

var errRecovery = errors.New("native: recovery is required")
