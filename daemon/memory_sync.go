package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// What memory's sync may take and give.
const (
	memoryAnswer = 64 << 10 // a reply's bytes read
	memorySigned = 6        // signed memory requests in any minute
	memoryPeers  = 20       // the entries of pulled, and of failed, a report holds
)

var memoryDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// A MemorySync shares this machine's memory with the person's other machines that sync. It
// reads the switches and the store every 10 seconds and reports them by Skills' rule; it
// applies the change a reply asks for, then copies from each peer the reply names what this
// store lacks, over OM SSH.
type MemorySync struct {
	reporter
	home string
	self string // the om Linux installs, which setup names in each agent's line
	list *memory.Listing

	reply  *memoryReply // the last reply, under mu
	denied string       // device and account of a 403 memory_person_required, under mu

	// The pass's own.
	state      memoryState
	pulled     map[string]string         // the digest last pulled from each peer
	failed     map[string]*memoryFailure // each peer's last failure
	applied    *string                   // the id of the last change tried
	unanswered [32]byte                  // the SHA-256 of the last report that got no answer
}

// memoryState is what the last read found.
type memoryState struct {
	memory        string // on, off or none
	sync, removed bool
	digest        string
}

// A memoryPeer is a machine the reply names, with its store's digest.
type memoryPeer struct {
	Device string `json:"device"`
	Digest string `json:"digest"`
}

// A memoryReply is the account's answer to a report: Blocked names the machines that would be
// peers but Connections keep this one from copying.
type memoryReply struct {
	V       int          `json:"v"`
	Tag     string       `json:"tag"`
	Peers   []memoryPeer `json:"peers"`
	Blocked []string     `json:"blocked"`
	Want    *struct {
		ID     string `json:"id"`
		Memory *bool  `json:"memory"`
		Sync   *bool  `json:"sync"`
		Remove bool   `json:"remove"`
	} `json:"want"`
}

// A memoryReport is what a report tells the account.
type memoryReport struct {
	V       int               `json:"v"`
	Memory  string            `json:"memory"`
	Sync    bool              `json:"sync"`
	Removed bool              `json:"removed"`
	Digest  string            `json:"digest"`
	Pulled  map[string]string `json:"pulled"`
	Failed  map[string]string `json:"failed"`
	Applied *string           `json:"applied"`
}

// A memoryFailure is why a copy from a peer failed, and how long it waits.
type memoryFailure struct {
	code   string // blocked, old, unreachable or other
	until  time.Time
	digest string        // the peer's digest when it failed: other waits only while it stays
	wait   time.Duration // unreachable's, doubling
}

// NewMemorySync returns the memory sync of the machine m, whose device is deviceID, on the
// person's store in home.
func NewMemorySync(home, deviceID string, m SkillsMachine, t SkillsTimes) *MemorySync {
	self := filepath.Join(home, ".local", "bin", "om")
	if os.Getuid() == 0 {
		self = "/usr/local/bin/om"
	}
	return &MemorySync{reporter: reporter{m: m, device: deviceID, t: t.filled(10*time.Second, 10*time.Minute), wake: make(chan struct{}, 1)},
		home: home, self: self, list: memory.NewListing(home), pulled: map[string]string{}, failed: map[string]*memoryFailure{}}
}

// Frame is told what one of Cloud's frames says of the account's memory.
func (s *MemorySync) Frame(f SkillsFrame) {
	switch {
	case f.Presence != "":
		s.mu.Lock()
		peer := s.reply != nil && slices.ContainsFunc(s.reply.Peers, func(p memoryPeer) bool { return p.Device == f.Presence })
		s.mu.Unlock()
		if peer {
			s.want(false)
		}
	case f.Lease:
		s.mu.Lock()
		news := tagOf(f.Memory) != s.seen || f.First
		s.seen = tagOf(f.Memory)
		if f.First {
			s.refused = "" // a Cloud without memory is asked again at a connection's first lease
		}
		s.mu.Unlock()
		if news || s.reportable() {
			s.want(news)
		}
	}
}

// Run syncs until ctx ends. Each look at memory also asks the rule and whether a peer is due,
// so a retry, the day's minute, a failure's wait and a lease that came back need no timer of
// their own.
func (s *MemorySync) Run(ctx context.Context) {
	poll := time.NewTicker(s.t.Poll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-poll.C:
			changed := s.read()
			if !changed && !s.reportable() && len(s.duePeers()) == 0 {
				continue
			}
			s.want(changed)
		}
		s.passes(ctx, s.pass)
	}
}

// reportable reports whether a report is due and may go now, under a person's lease that
// Cloud did not refuse.
func (s *MemorySync) reportable() bool {
	who := s.device + " " + s.m.Account()
	s.mu.Lock()
	denied := s.denied == who
	s.mu.Unlock()
	return s.m.Person() && !denied && s.ready(false)
}

// Idle reports whether no pass runs and none is asked for.
func (s *MemorySync) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.wants.any && !s.busy.Load()
}

// read reads the switch, bound to the lease's account, what setup --status says and the
// store's listing, and reports whether they changed.
func (s *MemorySync) read() bool {
	account, person := s.lease()
	sw, started, err := memory.Bind(s.home, account, person)
	if err != nil {
		log.Printf("native: memory: %v", err)
		sw.On = false
	}
	if started {
		// Sync turned on: everything this store lacks is asked for again.
		clear(s.pulled)
		clear(s.failed)
	}
	if s.list.Read() {
		clear(s.pulled) // a file gone, removed or deleted by hand, is copied again
	}
	state := memoryState{memory: s.setup(), sync: sw.On, removed: sw.Removed, digest: s.list.Digest}
	changed := state != s.state || started
	s.state = state
	return changed
}

// lease is the account of the lease held, "" without one, and whether it is a person's.
func (s *MemorySync) lease() (string, bool) {
	if lease := s.m.Lease(); lease == nil || lease.Target == nil {
		return "", false
	}
	return s.m.Account(), s.m.Person()
}

// setup is memory's switch as setup --status says it: on while any agent's line is there,
// none when no agent was found, else off.
func (s *MemorySync) setup() string {
	var out bytes.Buffer
	memory.Main(s.self, s.home, "", "", "", []string{"setup", "--status"}, strings.NewReader(""), &out, io.Discard, nil, nil)
	state := "none"
	for _, line := range strings.Split(out.String(), "\n") {
		switch fields := strings.Split(line, "\t"); {
		case len(fields) < 2 || fields[1] == "not found":
		case fields[1] == "on":
			return "on"
		default:
			state = "off"
		}
	}
	return state
}

// pass is one pass: the report, where the rule says one goes, and the change its reply asks
// for; then a copy from each peer due; then again while that changed what to report, at most
// three times.
func (s *MemorySync) pass(ctx context.Context, w skillsWant) {
	defer func() {
		// What the last round changed is reported, by the rule, at the next look.
		_, sum := s.body()
		s.mu.Lock()
		s.ahead = sum != s.lastSum
		s.mu.Unlock()
	}()
	for round := 0; round < 3 && ctx.Err() == nil; round++ {
		s.read()
		if !s.report(ctx, w.news) {
			return
		} else if s.apply() {
			continue // what it changed is read and reported before any copy
		} else if !s.pull(ctx) {
			return
		}
	}
}

// body is the report, and its SHA-256: pulled and failed hold the last reply's peers, at most
// 20 of each.
func (s *MemorySync) body() ([]byte, [32]byte) {
	s.mu.Lock()
	reply := s.reply
	s.mu.Unlock()
	pulled, failed := map[string]string{}, map[string]string{}
	if reply != nil {
		for _, p := range reply.Peers {
			if digest, ok := s.pulled[p.Device]; ok && len(pulled) < memoryPeers {
				pulled[p.Device] = digest
			}
			if s.waiting(p) && len(failed) < memoryPeers {
				failed[p.Device] = s.failed[p.Device].code
			}
		}
	}
	body, _ := json.Marshal(memoryReport{V: 1, Memory: s.state.memory, Sync: s.state.sync, Removed: s.state.removed, Digest: s.state.digest,
		Pulled: pulled, Failed: failed, Applied: s.applied})
	return body, sha256.Sum256(body)
}

// report sends the report where the rule says one goes, and keeps the reply. A report other
// than the last that got no answer is news. It reports false when nothing may follow it: ctx
// ended, or Cloud refused this account or has no memory.
func (s *MemorySync) report(ctx context.Context, news bool) bool {
	now := time.Now()
	body, sum := s.body()
	lease, who, person := s.m.Lease(), s.device+" "+s.m.Account(), s.m.Person()
	s.mu.Lock()
	s.ahead = sum != s.lastSum
	daily := s.dailyAt.Before(s.due(now))
	allowed := person && s.denied != who
	send := allowed && s.behind(now) && s.open(now, news || sum != s.unanswered, lease, who)
	seen := s.seen
	s.mu.Unlock()
	if !send {
		return allowed
	}
	if !s.spend(ctx, memorySigned, s.reported.Add(s.t.Between)) {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	status, _, answer, err := s.m.Post(rctx, "memory", "application/json", body, memoryAnswer)
	cancel()
	s.reported = time.Now() // from its end, so Cloud never sees two closer
	var refusal struct {
		Code string `json:"error"`
	}
	json.Unmarshal(answer, &refusal)
	var reply memoryReply
	switch {
	case err != nil || status == http.StatusConflict || status == http.StatusTooManyRequests || status >= 500:
		s.later() // no answer
		s.unanswered = sum
		s.mu.Lock()
		s.wants.news = false // news that came before the answer goes with the retry, not sooner
		s.mu.Unlock()
		return true
	case status == http.StatusForbidden && refusal.Code == "memory_person_required":
		s.mu.Lock()
		s.denied, s.reply = who, nil // until the lease's account changes
		s.mu.Unlock()
		return false
	case status == http.StatusNotFound:
		s.mu.Lock()
		s.refused, s.refusedTill, s.reply = who, time.Now().Add(s.t.Day), nil
		s.mu.Unlock()
		return false
	case status != http.StatusOK:
		s.answered(sum, seen, seen, false, false, daily) // any other status counts as answered
		return true
	case json.Unmarshal(answer, &reply) != nil || !reply.valid():
		s.later()
		s.unanswered = sum
		return true
	}
	s.answered(sum, seen, tagOf(&reply.Tag), false, false, daily)
	for device := range s.failed {
		if !slices.ContainsFunc(reply.Peers, func(p memoryPeer) bool { return p.Device == device }) {
			delete(s.failed, device) // a peer that left the reply is asked again when it comes back
		}
	}
	s.mu.Lock()
	s.reply = &reply
	s.mu.Unlock()
	if err := memory.Block(s.home, s.m.Account(), reply.Blocked); err != nil {
		log.Printf("native: memory: %v", err)
	}
	return true
}

// valid reports whether a reply is as the device route answers.
func (r *memoryReply) valid() bool {
	for _, p := range r.Peers {
		if p.Device == "" || !memoryDigest.MatchString(p.Digest) {
			return false
		}
	}
	return r.V == 1 && (r.Want == nil || r.Want.ID != "")
}

// apply makes the change the last reply asks for, once per id, memory before sync, as om
// memory does, with the om Linux installs; it reports whether it tried one. Only a Linux
// machine applies one: a Mac's switches are its app's.
func (s *MemorySync) apply() bool {
	s.mu.Lock()
	reply := s.reply
	s.mu.Unlock()
	if runtime.GOOS != "linux" || reply == nil || reply.Want == nil || s.applied != nil && *s.applied == reply.Want.ID {
		return false
	}
	want := reply.Want
	run := func(args ...string) {
		var stderr bytes.Buffer
		if memory.Main(s.self, s.home, "", "", "", args, strings.NewReader(""), io.Discard, &stderr, nil, nil) != 0 {
			log.Printf("native: memory: om memory %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
		}
	}
	switch {
	case want.Memory == nil:
	case *want.Memory:
		run("setup")
	default:
		run("setup", "--remove")
	}
	switch {
	case want.Sync == nil:
	case *want.Sync:
		run("sync", "on")
	case want.Remove:
		run("sync", "off", "--remove")
	default:
		run("sync", "off")
	}
	id := want.ID
	s.applied = &id
	return true
}

// duePeers are the last reply's peers to copy from now: Online, among the lease's hosts, with a
// digest neither this store's nor the one last pulled from it, and no failure waiting. There
// are none unless this machine's memory and sync are on, under a person's lease.
func (s *MemorySync) duePeers() []memoryPeer {
	s.mu.Lock()
	reply := s.reply
	s.mu.Unlock()
	if reply == nil || !s.state.sync || s.state.memory != "on" || !s.m.Person() {
		return nil
	}
	var due []memoryPeer
	for _, p := range reply.Peers {
		if p.Digest != s.state.digest && p.Digest != s.pulled[p.Device] && !s.waiting(p) && s.m.Online(p.Device) && s.host(p.Device) != nil {
			due = append(due, p)
		}
	}
	return due
}

// waiting reports whether a failure of the peer p waits: unreachable's for its time, blocked's
// and old's a day, and other's a day while the peer's digest stays the one it failed at.
func (s *MemorySync) waiting(p memoryPeer) bool {
	f := s.failed[p.Device]
	return f != nil && time.Now().Before(f.until) && (f.code != "other" || f.digest == p.Digest)
}

// pull copies from each peer due, in the reply's order, and reports whether it tried one.
func (s *MemorySync) pull(ctx context.Context) bool {
	due := s.duePeers()
	passed := map[string]bool{} // the digests pulled in this pass
	for _, p := range due {
		code, stopped := s.copy(ctx, p, passed)
		if stopped || ctx.Err() != nil {
			return true
		}
		if code == "" {
			s.pulled[p.Device], passed[p.Digest] = p.Digest, true
			delete(s.failed, p.Device)
			continue
		}
		wait := s.t.Day
		if f := s.failed[p.Device]; code == "unreachable" {
			wait = s.t.Retry
			if f != nil && f.code == "unreachable" {
				wait = min(f.wait*2, s.t.RetryMax)
			}
		}
		s.failed[p.Device] = &memoryFailure{code: code, until: time.Now().Add(wait), digest: p.Digest, wait: wait}
	}
	return len(due) > 0
}

// copy copies from the peer p what this store lacks, export by export, and returns "" once
// an export ends with no .more, else the failure's code; stopped, when it found sync off.
func (s *MemorySync) copy(ctx context.Context, p memoryPeer, passed map[string]bool) (code string, stopped bool) {
	h := s.host(p.Device)
	dir, err := os.MkdirTemp("", "om-memory-")
	if h == nil || err != nil {
		return "other", false
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "export.tar")
	pull := memory.NewPull(s.home, s.lease)
	for {
		if s.list.Read() {
			clear(s.pulled)
		}
		if p.Digest == s.list.Digest || passed[p.Digest] {
			return "", false
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return "other", false
		}
		out, start := &limited{w: f, left: memory.MaxExport}, time.Now()
		status, err := s.remote(ctx, h, "Memory", "om memory export", bytes.NewReader(pull.Manifest(s.list.Manifest)), out)
		f.Close()
		switch {
		case ctx.Err() != nil:
			return "", true
		case out.over || out.lost || err != nil && time.Since(start) >= s.t.Export:
			return "other", false
		case err != nil:
			return "unreachable", false
		case status == 126:
			return "blocked", false // a rule there stopped it
		case status == 127 || status == 2:
			return "old", false // its om has no export, or Core gives it none
		case status != 0:
			return "other", false
		}
		more, brought, stopped, err := pull.Take(path)
		switch {
		case err != nil:
			log.Printf("native: memory: a copy from %s: %v", p.Device, err)
			return "other", false
		case stopped:
			return "", true
		case !more:
			return "", false
		case !brought:
			return "other", false // a .more that brings nothing new
		}
	}
}
