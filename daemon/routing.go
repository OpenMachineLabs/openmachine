package daemon

import (
	"context"
	"errors"
	"log"
	"runtime"
	"time"
)

// GitHubRouting is the folder of sessions' Git routing in the state.
const GitHubRouting = "github-routing"

// githubRouting is this daemon's GitHub broker and the om its sessions run: its own file
// under Full Access, and Core's copy of it in restricted sessions.
type githubRouting struct {
	broker             *Broker
	client, restricted string
}

// CoreRead is how often a Core that answered is asked again; tests shorten it.
var CoreRead = 10 * time.Minute

// readCore asks Core's access launcher what it supports: at once, each minute
// until it answers and then every 10 minutes, so a machine whose sandbox its
// administrator fixed needs no restart. Renewals report its version and the
// modes it can enforce: none for a Core of another access protocol. An answer
// that takes Git routing starts the broker.
func (d *daemon) readCore(ctx context.Context) {
	for first := true; ; first = false {
		caps, err := d.core.capabilities()
		wait := CoreRead
		if err != nil {
			log.Printf("native: Core's capabilities: %v", err)
			wait = time.Minute
			if errors.Is(err, errCoreProtocol) { // it runs no session of this protocol, whatever answered before
				d.authority.Core(caps.Version, map[string]string{"read_only": "core_protocol", "workspace": "core_protocol", "full_access": "core_protocol"})
			}
		} else {
			d.authority.Core(caps.Version, caps.Policies)
			d.route(ctx, caps)
		}
		if first {
			// Sessions waited for the routing the first answer starts, not for a Core that gives none.
			close(d.coreRead)
		}
		if sleep(ctx, wait); ctx.Err() != nil {
			return
		}
	}
}

// route starts the GitHub broker once, for a Core that takes Git routing, and
// then follows the om Core names for restricted sessions. It starts the
// Hugging Face broker once, for a Core that takes its environment, and follows
// whether Core takes a team's machine.
func (d *daemon) route(ctx context.Context, caps coreCapabilities) {
	d.githubMu.Lock()
	start := caps.HuggingFace == "include" && d.hf == nil && !d.hfStarts
	d.hfStarts = d.hfStarts || start
	d.githubMu.Unlock()
	if start && runtime.GOOS == "windows" {
		go d.startHuggingFace(ctx) // it asks the Hub first, for up to 30 s, which sessions do not wait for
	} else if start {
		d.startHuggingFace(ctx)
	}
	d.githubMu.Lock()
	defer d.githubMu.Unlock()
	d.team = caps.Team == "include"
	if gh := d.github; gh != nil {
		d.github = &githubRouting{gh.broker, gh.client, caps.Client}
		return
	}
	client, err := omClient()
	if caps.GitHub != "include" || err != nil {
		if err != nil {
			log.Printf("native: GitHub broker: %v", err)
		}
		return
	}
	b, err := NewBroker(d.id.Origin, d.id.DeviceID, d.id.Key, CloudClient, d.state.path("github-proofs"), d.state.path(GitHubRouting))
	if err != nil {
		log.Printf("native: GitHub broker: %v", err)
		return
	}
	d.github = &githubRouting{b, client, caps.Client}
}

// HubRetry is how often om on Windows tries again to start the Hugging Face broker, which asks the Hub
// first; tests shorten it.
var HubRetry = time.Minute

// startHuggingFace starts the Hugging Face broker outside the lock that
// sessions take; after a failure, Core's next answer starts it again, or,
// while the Hub does not answer it on Windows, the next HubRetry.
func (d *daemon) startHuggingFace(ctx context.Context) {
	for {
		hf, err := NewHuggingFace(d.id.Origin, d.id.DeviceID, d.id.Key, CloudClient, d.device.Dir, d.state.path("huggingface-routing"),
			d.state.path("huggingface-proofs"), d.passBinding)
		if err != nil {
			log.Printf("native: Hugging Face broker: %v", err)
			if errors.Is(err, errNoHub) {
				if sleep(ctx, HubRetry); ctx.Err() == nil {
					continue
				}
			}
		}
		d.githubMu.Lock()
		d.hf, d.hfStarts = hf, false
		d.githubMu.Unlock()
		return
	}
}

// githubRouting returns the broker for shell and exec sessions once Core said it takes their Git
// routing; it is nil while Core gives no answer or has no such support. A session started while
// Core is first asked waits for its answer.
func (d *daemon) githubRouting() *githubRouting {
	<-d.coreRead
	d.githubMu.Lock()
	defer d.githubMu.Unlock()
	return d.github
}

// huggingFace returns the Hugging Face broker once Core said it takes its environment; nil while
// Core gives no answer, has no such support or, on Windows, the broker is starting. A session started
// while Core is first asked waits for its answer.
func (d *daemon) huggingFace() *HuggingFace {
	<-d.coreRead
	d.githubMu.Lock()
	defer d.githubMu.Unlock()
	return d.hf
}

// teamHomes reports whether a session's request tells Core this is a team's machine: on one,
// once Core said it takes that. A session started while Core is first asked waits for its answer.
func (d *daemon) teamHomes() bool {
	<-d.coreRead
	d.githubMu.Lock()
	team := d.team
	d.githubMu.Unlock()
	return team && !d.authority.Person()
}
