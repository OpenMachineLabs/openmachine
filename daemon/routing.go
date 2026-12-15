package daemon

import (
	"context"
	"errors"
	"log"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"
)

// GitHubRouting is the folder of sessions' Git routing in the state.
const GitHubRouting = "github-routing"

// routing owns both loopback brokers. Sessions wait for the first probe;
// lease enforcement can read the current routes immediately.
type routing struct {
	ready       chan struct{}
	workers     sync.WaitGroup // the Core reader and, on Windows, the Hub probe
	mu          sync.Mutex
	current     sessionRoutes
	startingHub bool
}

// sessionRoutes is one snapshot of the session options Core accepts.
type sessionRoutes struct {
	github             *Broker
	client, restricted string // the daemon's om and Core's copy for restricted sessions
	hf                 *HuggingFace
	team               bool
}

func (r *routing) snapshot() sessionRoutes {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.current
}

// close runs after cancellation. Wait for starts before releasing the device
// lock so the next daemon can use the same port and files.
func (r *routing) close() {
	r.workers.Wait()
	r.mu.Lock()
	routes := r.current
	r.current = sessionRoutes{}
	r.mu.Unlock()
	if routes.github != nil {
		if err := routes.github.Close(); err != nil {
			log.Printf("native: closing GitHub broker: %v", err)
		}
	}
	if routes.hf != nil {
		if err := routes.hf.Close(); err != nil {
			log.Printf("native: closing Hugging Face broker: %v", err)
		}
	}
}

// CoreRead is how often a Core that answered is asked again; tests shorten it.
var CoreRead = 10 * time.Minute

// readCore asks Core's access launcher what it supports: at once, each minute
// until it answers and then every 10 minutes, so a machine whose sandbox its
// administrator fixed needs no restart. Renewals report its version and the
// modes it can enforce: none for a Core of another access protocol. An answer
// that takes Git routing starts the broker.
func (d *daemon) readCore(ctx context.Context) {
	wait := d.probeCore(ctx)
	close(d.routes.ready)
	for {
		deviceapi.Sleep(ctx, wait)
		if ctx.Err() != nil {
			return
		}
		wait = d.probeCore(ctx)
	}
}

func (d *daemon) probeCore(ctx context.Context) time.Duration {
	caps, err := launch.CapabilitiesOf(ctx, d.core)
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		log.Printf("native: Core's capabilities: %v", err)
		if errors.Is(err, launch.ErrProtocol) { // it runs no session of this protocol, whatever answered before
			d.authority.Core(caps.Version, map[string]string{"read_only": "core_protocol", "workspace": "core_protocol", "full_access": "core_protocol"})
		}
		return time.Minute
	}
	d.authority.Core(caps.Version, caps.Policies)
	d.route(ctx, caps)
	return CoreRead
}

// route starts the GitHub broker once, for a Core that takes Git routing, and
// then follows the om Core names for restricted sessions. It starts the
// Hugging Face broker once, for a Core that takes its environment, and follows
// whether Core takes a team's machine.
func (d *daemon) route(ctx context.Context, caps launch.Capabilities) {
	r := &d.routes
	r.mu.Lock()
	start := caps.HuggingFace == "include" && r.current.hf == nil && !r.startingHub
	if start {
		r.startingHub = true
	}
	r.mu.Unlock()
	if start {
		if runtime.GOOS == "windows" {
			// The Hub probe can take 30 seconds. Sessions need not wait for it.
			r.workers.Go(func() { d.startHuggingFace(ctx) })
		} else {
			d.startHuggingFace(ctx)
		}
	}

	r.mu.Lock()
	r.current.team = caps.Team == "include"
	r.current.restricted = caps.Client
	startGitHub := caps.GitHub == "include" && r.current.github == nil
	r.mu.Unlock()
	// Only the Core reader starts GitHub. Keep filesystem work off the lock.
	if !startGitHub {
		return
	}
	client, err := omClient()
	if err != nil {
		log.Printf("native: GitHub broker: %v", err)
		return
	}
	b, err := NewBroker(d.id.Origin, d.id.DeviceID, d.id.Key, CloudClient, d.state.Path("github-proofs"), d.state.Path(GitHubRouting))
	if err != nil {
		log.Printf("native: GitHub broker: %v", err)
		return
	}
	r.mu.Lock()
	r.current.github, r.current.client = b, client
	r.mu.Unlock()
}

// HubRetry is how often om on Windows tries again to start the Hugging Face broker, which asks the Hub
// first; tests shorten it.
var HubRetry = time.Minute

// startHuggingFace starts the Hugging Face broker outside the lock that
// sessions take; after a failure, Core's next answer starts it again, or,
// while the Hub does not answer it on Windows, the next HubRetry.
func (d *daemon) startHuggingFace(ctx context.Context) {
	for {
		hf, err := newHuggingFace(ctx, d.id.api(), d.device.Dir, d.state.Path("huggingface-routing"),
			d.state.Path("huggingface-proofs"), d.passBinding)
		if err != nil {
			log.Printf("native: Hugging Face broker: %v", err)
			if errors.Is(err, errNoHub) {
				if deviceapi.Sleep(ctx, HubRetry); ctx.Err() == nil {
					continue
				}
			}
		}
		d.routes.mu.Lock()
		d.routes.current.hf, d.routes.startingHub = hf, false
		d.routes.mu.Unlock()
		return
	}
}

// configure installs only the routes this session can use. A GitHub capability
// ends with the channel. A Hub pass belongs to its lifetime, including detached jobs.
func (r sessionRoutes) configure(s *session, adm *admission, req *launch.Request) {
	if req.Kind == "sftp" {
		return
	}
	client := r.client
	if req.Policy != "full_access" {
		client = r.restricted // a restricted sandbox may run only Core's copy
	}
	if r.github != nil && client != "" {
		b, c := adm.binding, s.c
		capability, end := r.github.Open(GitSession{Source: b.Source, SourceGrantRevision: b.SourceGrantRevision,
			TargetGrant: b.TargetGrant, TargetGrantRevision: b.TargetGrantRevision, PolicyRevision: b.PolicyRevision,
			Mode: req.Policy, Visit: c.visit.ID(), Client: client, Done: c.done, Live: c.live, GitHub: func() bool {
				c.d.mu.Lock()
				defer c.d.mu.Unlock()
				return access.Allows(c.d.applied, b.Source, "github")
			}})
		if s.endGitHub != nil {
			s.endGitHub() // an earlier request of this channel that did not start its command
		}
		s.endGitHub = end
		req.GitHub = &launch.GitHub{Environment: r.github.Environment(capability), Client: r.client}
	}
	if r.hf != nil && slices.Contains(adm.source.Allow, "huggingface") {
		if env := r.hf.Environment(req.Lifetime, req.Policy == "full_access"); env != nil {
			req.HuggingFace = &launch.HuggingFace{Environment: env}
		}
	}
}
