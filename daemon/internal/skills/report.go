package skills

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

// What a report may hold.
const (
	maxReport  = 480 << 10 // a report stops before this
	maxEntry   = 3 << 10   // an entry's bytes, as encoded, before its detail's path is left out
	maxHeld    = 16        // the kept versions an entry names
	maxStaged  = 300       // the staged versions a report names
	maxFlagged = 4         // the entries whose findings one report carries
	maxFound   = 100       // the skills one import may find
)

// A Machine is what a pass takes from the daemon that runs it: this device, the account its
// lease is of, the machines that lease lets it reach, and Cloud's upload route and team space.
type Machine struct {
	Device string // this machine's device ID
	// Team is the team account the lease is of, "" for a person's; ok is false without a
	// current lease.
	Team func() (team string, ok bool)
	// Reach reports whether the lease lists holder among the machines this one may connect to.
	Reach func(holder string) bool
	// Export runs om skills export SPEC on holder over OM SSH, and returns what it printed and
	// its exit status; an error for a holder that could not be reached or did not answer.
	Export func(holder, spec string) (out []byte, exit int, err error)
	// Version reads a version of the skill key from the team space for a reply of tag: ok is
	// false when the space gave none, for a version it does not hold yet or with no answer.
	Version func(key, digest, tag string) (tar []byte, ok bool)
	// Store sends the team space a version's tar, and returns its status: 0 for no answer, or
	// when the daemon sends none now.
	Store func(tar []byte) int
	// Name is a holder's name as list shows it.
	Name func(holder string) string
	// Upload reads an uploaded file's bytes and its name from Cloud, once. gone reports an
	// upload Cloud no longer holds.
	Upload func(id string) (data []byte, name string, gone bool, err error)
	// Public and Resolve replace, in tests, the rule for a public address and the resolver.
	Public  func(netip.Addr) bool
	Resolve func(host string) ([]netip.Addr, error)
}

// A Sync is the skills of one home as the daemon keeps them with its account. Its passes run
// one at a time. It holds in memory what waits between passes: import results not yet
// reported, the imports run, the holders that answered with a failure, and the team space's
// answers to the versions sent.
type Sync struct {
	store *store
	sys   System
	m     Machine

	seen    []byte                   // the lock's bytes as last read or written
	ran     map[string]bool          // the imports run, by ID
	queued  []job                    // imports taken from a notice, which the next pass runs first
	results []importResult           // import results waiting for a report to carry them
	sent    map[string]int64         // when an entry's findings were last sent, by key and versions
	clock   int64                    // counts answered reports
	asked   map[string]holderFailure // holders, the team space too, that answered with a failure, by holder and version
	stored  map[string]string        // versions the team space took or no longer wants, by key and version: the reply's tag then
	tag     string                   // the tag of the reply Apply acts on
	heads   map[string]string        // within one check: a repository and ref's head
	replied string                   // the team, "" for a person, of the lock the last reply acted on answered
}

// A holderFailure is a holder's answer that is not asked again for a day.
type holderFailure struct {
	at     time.Time
	failed *failure
}

// NewSync returns the skills of home for the daemon of machine m.
func NewSync(home string, sys System, m Machine) *Sync {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	sys.Device = m.Device
	return &Sync{store: newStore(home), sys: sys, m: m, ran: map[string]bool{}, sent: map[string]int64{}, asked: map[string]holderFailure{},
		stored: map[string]string{}}
}

// command is a writer on this home that prints nothing and asks nobody.
func (s *Sync) command() *command {
	return &command{store: s.store, self: "om", sys: s.sys, stdin: bufio.NewReader(strings.NewReader("")), stdout: io.Discard, stderr: io.Discard}
}

// mine reports whether the account confirmed e for this device.
func (s *Sync) mine(e *entry) bool {
	return e != nil && e.Cloud != nil && e.Cloud.Device != "" && e.Cloud.Device == s.m.Device
}

// Home is the home whose skills these are.
func (s *Sync) Home() string { return s.store.home }

// LastAnswer is when the account last answered a report of this machine's, as the lock's
// account holds it; the zero time when it holds none, or says why this machine does not sync.
func (s *Sync) LastAnswer() time.Time {
	l, state := readLock(s.store.lockFile())
	if state != lockFine || l.Account == nil || l.Account.Device != s.m.Device || l.Account.Code != nil {
		return time.Time{}
	}
	at, _ := time.Parse(time.RFC3339, l.Account.At)
	return at
}

// Changed reports whether skills.lock's bytes are other than those the daemon last read or
// wrote: a command changed it, and a pass is due.
func (s *Sync) Changed() bool {
	data, err := fsys.ReadFile(s.store.lockFile())
	if err != nil {
		data = nil
	}
	return string(data) != string(s.seen)
}

// read reads the lock as it is now, and remembers its bytes.
func (s *Sync) read() (*lock, []byte, error) {
	raw, err := fsys.ReadFile(s.store.lockFile())
	if errors.Is(err, fs.ErrNotExist) {
		raw = nil
	} else if err != nil {
		return nil, nil, err
	}
	// Remembered even when it cannot be read: a pass runs again only once its bytes change.
	s.seen = raw
	l, state := parseLock(raw)
	if state != lockFine {
		return nil, nil, lockUnreadable("om")
	}
	return l, raw, nil
}

// Waiting lists the machines a skill here waits for.
func (s *Sync) Waiting() []string {
	l, state := readLock(s.store.lockFile())
	if state != lockFine {
		return nil
	}
	var holders []string
	for _, e := range l.Skills {
		if s.mine(e) && e.Cloud.Waiting != "" && e.Cloud.Waiting != "connections" && e.Cloud.Waiting != "space" {
			holders = append(holders, e.Cloud.Waiting)
		}
	}
	return holders
}

// Note writes to the lock's account why this machine does not sync: signed_out for a lease
// with no target.
func (s *Sync) Note(code string) error {
	c := s.command()
	_, err := c.commit(func(l *lock) error {
		s.tidy(l)
		active := l.Account == nil || l.Account.Active
		if l.Account != nil && l.Account.Code != nil && *l.Account.Code == code {
			return nil
		}
		l.Account = &account{Device: s.m.Device, At: stamp(c.sys.Now()), Active: active, Code: &code}
		return nil
	})
	if err == nil {
		_, _, err = s.read()
	}
	return err
}

// tidy drops, under the lock, what another device's account left: an account that is not
// this device's, with what was asked of it, since its answers were not to this device; and
// an ask to review a version of an entry this device's account has not confirmed, which is
// offered instead.
func (s *Sync) tidy(l *lock) {
	if l.Account != nil && l.Account.Device != s.m.Device {
		l.Account, l.Proposals = nil, []pending{}
	}
	for k, e := range l.Skills {
		if e.Cloud != nil && e.Cloud.Device != "" && !s.mine(e) && e.Digest == nil && e.Review == nil {
			delete(l.Skills, k)
			continue
		}
		// A newer version is no longer newer once it is in use here, or is the account's; one
		// from before this machine joined its team was never the team's.
		if up := e.Upstream; up != nil && up.Newer != nil && (e.Digest != nil && up.Newer.Digest == *e.Digest ||
			s.mine(e) && e.Cloud.Version != nil && up.Newer.Digest == *e.Cloud.Version || e.before(up.Newer.Digest)) {
			up.Newer = nil
		}
	}
	l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return p.Kind == "version" && !s.mine(l.Skills[p.Key]) })
}

// An import's versions may be staged before the account first asks to keep them.
type importResult struct {
	body   map[string]any
	staged []string
}

// A Report is one report to the account, and the lock it was made from.
type Report struct {
	Body []byte   // the request's JSON
	Sum  [32]byte // its SHA-256
	Cut  bool     // something did not fit, and waits for a later report

	lock    *lock
	offered map[string]*string // the keys offered, each with its offer's changes.base
	flagged []string           // the entries whose findings it carries
	results []string           // the import results it carries, by ID
}

// Results reports whether r carries an import's result.
func (r *Report) Results() bool { return len(r.results) > 0 }

type wireEntry struct {
	Key    string      `json:"key"`
	Digest *string     `json:"digest"`
	Own    bool        `json:"own"`
	Off    bool        `json:"off"`
	State  string      `json:"state"`
	Detail any         `json:"detail"`
	Held   []string    `json:"held"`
	Review *wireReview `json:"review"`
	Found  *wireFound  `json:"found"`
	Newer  *newer      `json:"newer"`
	Offer  *wireOffer  `json:"offer,omitempty"`
}

type wireReview struct {
	Digest string     `json:"digest"`
	Flags  *[]finding `json:"flags"`
}

type wireFound struct {
	Digest  string     `json:"digest"`
	Flags   *[]finding `json:"flags"`
	Version *record    `json:"version"`
}

type wireOffer struct {
	Via     string  `json:"via"`
	By      *string `json:"by"`
	At      *string `json:"at"`
	Version record  `json:"version"`
}

type wireFailure struct {
	Code   string  `json:"code"`
	Path   *string `json:"path"`
	Holder *string `json:"holder"`
	Name   *string `json:"name"`
}

type wireReport struct {
	V         int              `json:"v"`
	Git       bool             `json:"git"`
	Skills    []wireEntry      `json:"skills"`
	Staged    []string         `json:"staged"`
	Proposals []map[string]any `json:"proposals"`
	Imports   []map[string]any `json:"imports"`
}

// Prepare begins a pass: it reconciles the store with the lock, under the lock, and makes
// the report of what this machine has. daily is the day's pass, which offers again what the
// account refused. A lock no command may write gives no report.
//
// On the first lease of a team other than the lock's team, every entry then in the lock
// stays on this machine only: the account refused it as joined_team, and it is never offered
// until a command changes it. An entry the account synced with this device is the team's,
// since a device never changes account. A rebuilt lock proves no such ownership.
//
// Without a lease with a target, only reconcile and return no report. On a team, those
// entries are left out. A name the team wants here is reported only as a conflict.
func (s *Sync) Prepare(daily bool) (*Report, error) {
	c := s.command()
	team, known := s.m.Team()
	moved := false // the lease's team is not the lock's
	links, err := c.commit(func(l *lock) error {
		s.tidy(l)
		if known && team != l.Team {
			if team != "" {
				l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return p.Kind == "scope" })
				for _, e := range l.Skills {
					if !s.mine(e) {
						e.Cloud = &cloud{Refused: "joined_team"}
					}
				}
			} else {
				// A person's machine gives the person's account all it holds.
				for _, e := range l.Skills {
					e.Before = nil
				}
			}
			l.Team, l.Keep, l.Staged, moved = team, []string{}, nil, true
		}
		return nil
	})
	if moved {
		// Imports the last team or person asked, and their results, are not the new one's.
		s.queued, s.results = nil, nil
	}
	if err != nil {
		s.read()
		return nil, err
	}
	l, _, err := s.read()
	if err != nil || !known || team != l.Team {
		return nil, err
	}
	// Imports taken from a notice run first, so that this report carries their results.
	for _, j := range s.queued {
		s.run(c, l, j, nil)
	}
	s.queued = nil
	r := &Report{lock: l, offered: map[string]*string{}}
	// A team's report names only the staged versions teamStaged allows, and its pending
	// imports'. Old personal imports follow normal local pruning.
	var allowed map[string]bool
	if team != "" {
		allowed = teamStaged(l)
		for _, result := range s.results {
			for _, digest := range result.staged {
				allowed[digest] = true
			}
		}
	}
	body := wireReport{V: 1, Git: gitFine(s.sys), Skills: []wireEntry{}, Staged: c.stagedVersions(allowed), Proposals: []map[string]any{}, Imports: []map[string]any{}}
	keys := l.order()
	keys = keys[:min(len(keys), reportLimit)]
	for _, k := range keys {
		name, _ := keyed(k)
		e := l.Skills[k]
		if team != "" && apart(e) {
			body.Skills = append(body.Skills, wireEntry{Key: k, State: "conflict", Held: []string{}})
			continue
		}
		// Of a skill a command made the team's, the versions from before it joined go unnamed.
		w := wireEntry{Key: k, Digest: e.Digest, Own: s.mine(e) && e.Pin != nil, Off: e.Off, Held: heldVersions(e)}
		if e.Digest != nil && e.before(*e.Digest) {
			w.Digest = nil
		}
		w.State, w.Detail = s.state(c, l, name, e, links[name])
		if e.Review != nil && !e.before(e.Review.Digest) {
			w.Review = &wireReview{Digest: e.Review.Digest}
		}
		if e.Found != nil && !e.before(e.Found.Digest) {
			w.Found = &wireFound{Digest: e.Found.Digest}
		}
		if e.Upstream != nil && (e.Upstream.Newer == nil || !e.before(e.Upstream.Newer.Digest)) {
			w.Newer = e.Upstream.Newer
		}
		if len(encoded(w)) > maxEntry {
			// Past an entry's size its detail's path waits: the state is told without it.
			if failed, ok := w.Detail.(*wireFailure); ok {
				failed.Path = nil
			} else if w.State == "conflict" {
				w.Detail = nil
			}
		}
		body.Skills = append(body.Skills, w)
	}
	// Then, while they fit: offers, what this machine asks, and import results, one at a time.
	size := len(encoded(body))
	fits := func(piece any) bool {
		if n := len(encoded(piece)) + 16; size+n < maxReport {
			size += n
			return true
		}
		r.Cut = true
		return false
	}
	for i := range body.Skills {
		w := &body.Skills[i]
		name, _ := keyed(w.Key)
		if offer, base := s.offer(c, l, name, l.Skills[w.Key], daily); offer != nil {
			// Carry a first choice with its offer, even at the report limit.
			var choice map[string]any
			if team == "" && l.Skills[w.Key].Scope != "" {
				for _, p := range l.Proposals {
					if p.Key == w.Key && p.Kind == "scope" {
						choice = s.proposal(c, l, p)
						break
					}
				}
			}
			if !fits([]any{offer, choice}) {
				continue
			}
			if choice != nil {
				body.Proposals = append(body.Proposals, choice)
			}
			w.Offer, r.offered[w.Key] = offer, base
		}
	}
	for _, p := range l.Proposals {
		if p.Kind == "scope" && (team != "" || !s.mine(l.Skills[p.Key])) {
			continue
		}
		if !slices.Contains(keys, p.Key) && l.Skills[p.Key] != nil || team != "" && apart(l.Skills[p.Key]) {
			continue
		}
		if w := s.proposal(c, l, p); w != nil && fits(w) {
			body.Proposals = append(body.Proposals, w)
		}
	}
	for _, result := range s.results {
		if fits(result.body) {
			body.Imports = append(body.Imports, result.body)
			r.results = append(r.results, result.body["id"].(string))
		}
	}
	// Last, the findings of at most four entries, and the account's version as this machine
	// found it: those not sent longest first, and by key once each was sent.
	var waiting []int
	for i, w := range body.Skills {
		if w.Review != nil || w.Found != nil {
			waiting = append(waiting, i)
		}
	}
	mark := func(i int) string {
		e := l.Skills[body.Skills[i].Key]
		mark := body.Skills[i].Key
		if e.Review != nil {
			mark += " " + e.Review.Digest
		}
		if e.Found != nil {
			mark += " " + e.Found.Digest
		}
		return mark
	}
	if slices.ContainsFunc(waiting, func(i int) bool { return s.sent[mark(i)] == 0 }) {
		slices.SortStableFunc(waiting, func(a, b int) int { return int(s.sent[mark(a)] - s.sent[mark(b)]) })
	}
	for n, i := range waiting {
		w := &body.Skills[i]
		name, _ := keyed(w.Key)
		e := l.Skills[w.Key]
		var review, found *[]finding
		var version *record
		if e.Review != nil {
			review = &e.Review.Flags
		}
		if e.Found != nil {
			found = &e.Found.Flags
			if v := c.described(name, e.Found.Digest, e); v != nil {
				rec := v.record(nil)
				version = &rec
			}
		}
		if n >= maxFlagged || !fits([]any{review, found, version}) {
			r.Cut = r.Cut || s.sent[mark(i)] == 0
			continue
		}
		if w.Review != nil {
			w.Review.Flags = review
		}
		if w.Found != nil {
			w.Found.Flags, w.Found.Version = found, version
		}
		r.flagged = append(r.flagged, mark(i))
	}
	r.Body = encoded(body)
	r.Sum = sha256.Sum256(r.Body)
	return r, nil
}

// Answered records that the account answered r: what it carried is sent.
func (s *Sync) Answered(r *Report) {
	s.clock++
	for _, mark := range r.flagged {
		s.sent[mark] = s.clock
	}
	s.results = slices.DeleteFunc(s.results, func(result importResult) bool { return slices.Contains(r.results, result.body["id"].(string)) })
}

// heldVersions are the versions of e kept here that a report names, last used first: not
// those from before this machine joined its team.
func heldVersions(e *entry) []string {
	held := []string{}
	for _, k := range e.Versions {
		if !e.before(k.Digest) && len(held) < maxHeld {
			held = append(held, k.Digest)
		}
	}
	return held
}

// versionsOf are the versions of e the lock names.
func versionsOf(e *entry) []string {
	var digests []string
	if e.Digest != nil {
		digests = append(digests, *e.Digest)
	}
	if e.Review != nil {
		digests = append(digests, e.Review.Digest)
	}
	if e.Found != nil {
		digests = append(digests, e.Found.Digest)
	}
	for _, k := range e.Versions {
		digests = append(digests, k.Digest)
	}
	return digests
}

// stagedVersions are the versions in .staged, newest first. A nil allowed set
// means all versions, as on a personal machine.
func (s *store) stagedVersions(allowed map[string]bool) []string {
	entries, _ := os.ReadDir(filepath.Join(s.scoped(), ".staged"))
	at := map[string]time.Time{}
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			at[e.Name()] = info.ModTime()
		}
	}
	slices.SortStableFunc(entries, func(a, b os.DirEntry) int { return at[b.Name()].Compare(at[a.Name()]) })
	staged := []string{}
	for _, e := range entries {
		if digest := "sha256:" + e.Name(); digestForm.MatchString(digest) && (allowed == nil || allowed[digest]) && len(staged) < maxStaged {
			if inside, _ := os.ReadDir(filepath.Join(s.scoped(), ".staged", e.Name())); len(inside) > 0 {
				staged = append(staged, digest)
			}
		}
	}
	return staged
}

// described reads the version of name this machine holds under digest, kept or staged, with
// its description, the findings its checks find now and e's source, at the commit the lock
// records for that version when it records one; nil when it is not held whole.
func (c *command) described(name, digest string, e *entry) *version {
	files, ok := c.held(name, digest)
	if !ok {
		return nil
	}
	v, refused := check(name, files)
	if refused != nil || v.digest != digest {
		return nil
	}
	v.source = e.Source
	if commit := commitOf(e, digest); commit != "" {
		v.source.Commit = commit
	}
	return v
}

// state is the first of a report's states that applies to e, and its detail: for failed,
// the code of the case and what its sentence names; for a link's conflict, the path another
// program has; for waiting, the holder waited for, connections, or null for the team space.
func (s *Sync) state(c *command, l *lock, name string, e *entry, links []linked) (string, any) {
	failed := func(f *failure) (string, any) {
		w := &wireFailure{Code: f.Code}
		if f.Path != nil && *f.Path != "" && utf8.RuneCountInString(*f.Path) <= maxPath {
			w.Path = f.Path
		}
		if f.Holder != nil && deviceForm.MatchString(*f.Holder) {
			w.Holder = f.Holder
		}
		if f.Name != nil && named(*f.Name) {
			w.Name = f.Name
		}
		return "failed", w
	}
	arrived := e.Digest != nil && e.Cloud != nil && e.Cloud.Version != nil && *e.Digest == *e.Cloud.Version
	switch {
	case s.mine(e) && e.Cloud.Failed != nil && !arrived && e.Pin == nil:
		return failed(e.Cloud.Failed)
	case e.Digest != nil && !isDir(c.work(name)):
		return failed(&failure{Code: "files_gone"})
	case slices.ContainsFunc(links, func(at linked) bool { return at.state == isFailed }):
		return failed(&failure{Code: "other"})
	}
	if i := slices.IndexFunc(links, func(at linked) bool { return at.state == isConflict }); i >= 0 {
		if path := links[i].path; len(path) <= 1024 {
			return "conflict", path
		}
		return "conflict", nil
	}
	switch {
	case e.Cloud != nil && e.Cloud.Device == "" && e.Cloud.Refused != "" && e.Cloud.Status != "":
		// The account has a skill of this name for this machine, from another source.
		return "conflict", nil
	case e.Review != nil || e.Found != nil:
		return "review", nil
	case s.mine(e) && e.Cloud.Waiting == "space" && !arrived && e.Pin == nil:
		return "waiting", nil
	case s.mine(e) && e.Cloud.Waiting != "" && !arrived && e.Pin == nil:
		return "waiting", e.Cloud.Waiting
	case e.Digest == nil:
		return failed(&failure{Code: "other"})
	case c.altered(name, *e.Digest):
		return "edited", nil
	case e.Off:
		return "off", nil
	}
	return "installed", nil
}

// offer is what an entry the account has not confirmed for this device offers it: its
// version in use, or the one held for review when none is. An entry the account removed
// offers nothing until a command changes it or the account has its key again, one here
// before this machine joined its team nothing until a command changes it, and one the
// account refused offers again once it changes, or with the day's pass. It returns the
// offer and its changes' base.
func (s *Sync) offer(c *command, l *lock, name string, e *entry, daily bool) (*wireOffer, *string) {
	switch {
	case s.mine(e):
		return nil, nil
	case e.Cloud != nil && e.Cloud.Removed && e.Cloud.Status == "":
		return nil, nil
	case e.Cloud != nil && e.Cloud.Device == "" && e.Cloud.Refused != "" && (!daily || e.Cloud.Refused == "joined_team"):
		return nil, nil
	}
	offer := &wireOffer{Via: "local"}
	// Never a version from before this machine joined its team.
	digest := ""
	if e.Digest != nil && !e.before(*e.Digest) {
		digest = *e.Digest
	} else if e.Review != nil && !e.before(e.Review.Digest) {
		digest = e.Review.Digest
	}
	v := c.described(name, digest, e)
	if digest == "" || v == nil {
		return nil, nil
	}
	// An own version of an earlier device's keeps the account version it followed as its base.
	var base *version
	if e.Pin != nil && e.Pin.Base != nil && e.Digest != nil && e.Pin.Digest == *e.Digest && *e.Pin.Base != digest && !e.before(*e.Pin.Base) {
		base = c.version(name, *e.Pin.Base)
	}
	offer.Version = v.record(base)
	if e.Digest != nil && *e.Digest == digest && e.Approved != nil {
		if e.Approved.Via == "draft" {
			offer.Via, offer.By = "draft", e.Approved.By
			if offer.By != nil && utf8.RuneCountInString(*offer.By) > 256 {
				cut := string([]rune(*offer.By)[:256])
				offer.By = &cut
			}
		}
		// When it was approved here; with findings no machine's approval counts.
		if at := e.Approved.At; len(v.findings) == 0 && timeForm.MatchString(at) {
			offer.At = &at
		}
	}
	if offer.Version.Changes != nil {
		return offer, offer.Version.Changes.Base
	}
	return offer, nil
}

// proposal is what this machine asks of the account as a report carries it: its version of
// a skill to review, with its changes against the account version it last followed, or to
// be taken off a skill.
func (s *Sync) proposal(c *command, l *lock, p pending) map[string]any {
	if p.Kind == "remove" {
		return map[string]any{"id": p.ID, "kind": "remove", "key": p.Key}
	}
	name, _ := keyed(p.Key)
	e := l.Skills[p.Key]
	if p.Kind == "scope" && e != nil && e.Scope != "" {
		return map[string]any{"id": p.ID, "kind": p.Kind, "key": p.Key, "scope": e.Scope, "scope_tag": p.ScopeTag}
	}
	if e == nil || p.Kind != "version" || e.before(p.Digest) {
		return nil
	}
	v := c.described(name, p.Digest, e)
	if v == nil {
		return nil
	}
	rec := v.record(nil)
	if base, commit := c.basis(name, e, p.Digest); base != nil {
		rec = v.record(base)
		rec.Changes.Compare = compare(e.Source, commit, commitOf(e, p.Digest))
	}
	w := map[string]any{"id": p.ID, "kind": "version", "key": p.Key, "version": rec}
	if p.UpdateTag != "" && e.Cloud != nil && p.UpdateTag == e.Cloud.UpdateTag {
		w["update_tag"] = p.UpdateTag
	}
	return w
}

// basis is the version a version of this machine's own is shown against: the account
// version it last followed, else the account's, else the one in use; nil when none of them
// is another version kept here, or one from before this machine joined its team. It returns
// that version's commit too.
func (c *command) basis(name string, e *entry, digest string) (*version, string) {
	var candidates []*string
	if e.Pin != nil {
		candidates = append(candidates, e.Pin.Base)
	}
	if e.Cloud != nil {
		candidates = append(candidates, e.Cloud.Version)
	}
	candidates = append(candidates, e.Digest)
	for _, candidate := range candidates {
		if candidate != nil && *candidate != digest && !e.before(*candidate) {
			if base := c.version(name, *candidate); base != nil {
				return base, commitOf(e, *candidate)
			}
		}
	}
	return nil, ""
}

// commitOf is the commit the lock records for a version of e, "" when it has none.
func commitOf(e *entry, digest string) string {
	for _, k := range e.Versions {
		if k.Digest == digest && k.Commit != nil {
			return *k.Commit
		}
	}
	if e.Review != nil && e.Review.Digest == digest {
		return e.Review.Commit
	}
	return ""
}

// compare is the page of a Git host that shows two commits of a repository side by side:
// GitHub's, GitLab's and Gitea's; nil for any other host, or without both commits.
func compare(from source, old, now string) *string {
	if from.Type != "git" || old == "" || now == "" || old == now {
		return nil
	}
	repository := strings.TrimSuffix(from.URL, ".git")
	page := ""
	switch {
	case strings.HasPrefix(repository, "https://github.com/"), strings.HasPrefix(repository, "https://gitea.com/"):
		page = repository + "/compare/" + old + "..." + now
	case strings.HasPrefix(repository, "https://gitlab.com/"):
		page = repository + "/-/compare/" + old + "..." + now
	default:
		return nil
	}
	return &page
}
