package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

var (
	deviceForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	timeForm   = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z$`)
	importForm = regexp.MustCompile(`^im_[0-9a-f]{24}$`)
)

// A reply is the account's answer to a report.
type reply struct {
	V      int          `json:"v"`
	Tag    string       `json:"tag"`
	Active bool         `json:"active"`
	Skills []replySkill `json:"skills"`
	Keep   []string     `json:"keep"`
	Send   []sendItem   `json:"send"`
	Offers []struct {
		Key    string  `json:"key"`
		Result string  `json:"result"`
		Code   *string `json:"code"`
	} `json:"offers"`
	Results []struct {
		ID     string  `json:"id"`
		Result string  `json:"result"`
		Code   *string `json:"code"`
	} `json:"results"`
	Imports []job `json:"imports"`
}

// A replySkill is a skill this device is wanted for. Approved, Source and Holders come only
// for a key the report does not have in use at Version, and may wait for a later reply.
// Space says its versions come from the team space, never a holder.
type replySkill struct {
	Scope     string      `json:"scope"`
	ScopeTag  string      `json:"scope_tag"`
	UpdateTag string      `json:"update_tag"`
	Origin    string      `json:"origin"`
	Key       string      `json:"key"`
	Version   *string     `json:"version"`
	Change    int64       `json:"change"`
	Status    string      `json:"status"`
	Check     bool        `json:"check"`
	Approved  *approval   `json:"approved"`
	Source    *wireSource `json:"source"`
	Holders   *[]string   `json:"holders"`
	Space     bool        `json:"space"`
	Drop      *string     `json:"drop"`
}

// A sendItem is a version the account asks this machine to send the team space.
type sendItem struct {
	Key     string `json:"key"`
	Version string `json:"version"`
}

// A job is an import the account asks this machine to check.
type job struct {
	ID     string      `json:"id"`
	Kind   string      `json:"kind"` // link, upload or update
	Link   string      `json:"link"`
	Ref    string      `json:"ref"`    // with Commit, what the Console read of a link: a hint
	Commit string      `json:"commit"` // the commit Ref named then
	Key    string      `json:"key"`
	Source *wireSource `json:"source"`
}

// readReply reads a reply, and refuses one this om cannot act on whole.
func readReply(body []byte) (*reply, error) {
	r := &reply{}
	if err := json.Unmarshal(body, r); err != nil || r.V != 1 {
		return nil, errors.New("skills: a reply this om cannot read")
	}
	for i := range r.Skills {
		s := &r.Skills[i]
		if _, ok := keyed(s.Key); !ok || s.Version != nil && !digestForm.MatchString(*s.Version) || s.Drop != nil && !digestForm.MatchString(*s.Drop) ||
			!slices.Contains([]string{"active", "disabled", "paused"}, s.Status) ||
			len(s.ScopeTag) > 64 || len(s.UpdateTag) > 64 || s.Scope != "" && (s.ScopeTag == "" || !memory.ValidSkillScope(s.Scope)) ||
			slices.ContainsFunc(r.Skills[:i], func(o replySkill) bool { return o.Key == s.Key }) {
			return nil, errors.New("skills: a reply this om cannot read")
		}
		if s.Approved != nil && s.Approved.Flags == nil {
			s.Approved.Flags = []finding{}
		}
	}
	r.Keep = slices.DeleteFunc(r.Keep, func(digest string) bool { return !digestForm.MatchString(digest) })
	if r.Keep == nil {
		r.Keep = []string{}
	}
	r.Send = slices.DeleteFunc(r.Send, func(asked sendItem) bool {
		_, ok := keyed(asked.Key)
		return !ok || !digestForm.MatchString(asked.Version)
	})
	return r, nil
}

// An Outcome is what applying a reply left for the daemon to act on.
type Outcome struct {
	Tag     string // the account's tag as the reply gives it
	Cut     bool   // the reply left something for a later one
	Waiting bool   // a skill waits for a holder or the team space that may yet give it: a later pass asks again
	Changed bool   // skills.lock is not as the report read it: the next report differs
}

// A step is what a reply means for one of its skills, decided with no lock held.
type step struct {
	key, name string
	skill     *replySkill
	was       []byte   // the entry when the report was made, as decided gives it
	ours      bool     // the key is this device's: it has no entry of that name, or one the account confirmed or now takes
	offer     string   // the answer to this report's offer of it: created, joined or review
	refused   string   // the code of a refused offer
	pin       *pin     // the entry's own version as the reply leaves it
	unreview  bool     // the Console undid the version held for review
	install   *version // the account's version, checked, to put in use
	adopt     bool     // the working copy already holds it
	found     *lacked  // the findings this machine found that the account's approval lacks
	stage     *version // the version those findings are of
	failed    *failure // why the account's version could not be had
	waiting   string   // the holder waited for, or connections
	holder    string   // the name of the machine failed or waiting names
	fetched   bool     // the account's version was looked for in this pass
	newer     *upstream
}

// Apply acts on the account's reply to r: what it needs is fetched, imported and checked
// first, with no lock held, so a command never waits on the network; each change is then
// committed to entries not changed since the report and with no ask waiting. fresh is the
// reply to r itself, whose answers to offers, asks and imports apply; a reply kept from an
// earlier report says only what the account has. daily also checks the sources the account
// names for newer versions.
func (s *Sync) Apply(r *Report, body []byte, fresh, daily bool) (*Outcome, error) {
	R, err := readReply(body)
	if err != nil {
		return nil, err
	} else if !fresh && r.lock.Team != s.replied {
		// A reply kept from before this machine's team changed is another account's word.
		return &Outcome{Tag: R.Tag}, nil
	}
	c, read := s.command(), s.seen
	out := &Outcome{Tag: R.Tag}
	s.tag = R.Tag
	offers, refusals, answered := map[string]string{}, map[string]string{}, map[string]bool{}
	refusedScope := map[string]bool{}
	if fresh {
		for _, o := range R.Offers {
			if _, offered := r.offered[o.Key]; !offered {
				continue
			} else if o.Result == "refused" {
				refusals[o.Key] = "other"
				if o.Code != nil {
					refusals[o.Key] = *o.Code
				}
			} else if slices.Contains([]string{"created", "joined", "review"}, o.Result) {
				offers[o.Key] = o.Result
			}
		}
		for _, result := range R.Results {
			answered[result.ID] = true
			if result.Code != nil && *result.Code == "scope_changed" {
				for _, p := range r.lock.Proposals {
					if p.ID == result.ID && p.Kind == "scope" {
						refusedScope[p.Key] = true
					}
				}
			}
		}
	}
	leaving := func(key string) bool {
		return slices.ContainsFunc(r.lock.Proposals, func(p pending) bool { return p.Key == key && p.Kind == "remove" && !answered[p.ID] })
	}
	s.send(r, R)
	var steps []*step
	bySkill := map[string]*replySkill{}
	for i := range R.Skills {
		sk := &R.Skills[i]
		bySkill[sk.Key] = sk
		name, _ := keyed(sk.Key)
		e := r.lock.Skills[sk.Key]
		st := &step{key: sk.Key, name: name, skill: sk, was: decided(e), refused: refusals[sk.Key]}
		switch {
		case e == nil:
			// A folder of that name the lock does not hold is the person's to enter or remove first.
			_, err := os.Lstat(c.work(name))
			st.ours = err != nil
		case s.mine(e):
			st.ours = true
		case offers[sk.Key] != "":
			st.ours, st.offer = true, offers[sk.Key]
		case R.Active && r.lock.Recovered != nil && r.lock.Team != "" && joined(e) && sk.Space &&
			sk.Version != nil && e.Digest != nil && *sk.Version == *e.Digest:
			// After recovery, only rejoin a matching version the team space can supply.
			// Naming its ID alone cannot give the team this machine's copy.
			v, _, waiting := s.fetch(name, *sk.Version, nil, true)
			st.ours, st.waiting = v != nil, waiting
		}
		steps = append(steps, st)
		if st.ours && R.Active && !leaving(sk.Key) {
			s.plan(c, r, st, out)
			if daily && sk.Check && sk.Source != nil && sk.Version != nil {
				st.newer = s.check(c, st, sk)
			}
		}
	}
	// A refused offer whose key the reply does not return is answered too.
	for k, code := range refusals {
		if bySkill[k] == nil {
			steps = append(steps, &step{key: k, was: decided(r.lock.Skills[k]), refused: code})
		}
	}
	s.heads = nil
	if fresh && R.Active {
		for _, j := range R.Imports {
			s.run(c, r.lock, j, bySkill)
		}
	}

	now := c.sys.Now()
	crossed := false // a command changed the lock since the report
	_, err = c.commit(func(l *lock) error {
		crossed = !bytes.Equal(l.bytes(), r.lock.bytes())
		s.tidy(l)
		at := stamp(now)
		if !fresh && l.Account != nil && l.Account.Device == s.m.Device && l.Account.Code == nil {
			at = l.Account.At // a reply kept from an earlier report: when the account answered stays
		}
		l.Account = &account{Device: s.m.Device, At: at, Active: R.Active}
		l.Keep, l.Recovered = R.Keep, nil
		// Keep a scope request when a concurrent command prevents settling
		// its answer. Repeating the same choice is idempotent.
		l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool {
			return answered[p.ID] && (p.Kind != "scope" || !crossed ||
				bytes.Equal(decided(l.Skills[p.Key]), decided(r.lock.Skills[p.Key])))
		})
		returned := map[string]bool{}
		for _, st := range steps {
			if st.skill != nil {
				returned[st.key] = true
			}
			e := l.Skills[st.key]
			if !bytes.Equal(decided(e), st.was) {
				// A command changed it since the report: the next pass reports it as it is now.
				continue
			}
			if !st.ours && st.waiting != "" {
				// Retry recovery when the space is reachable again.
				l.Recovered = r.lock.Recovered
			}
			s.settle(c, l, e, st, R.Active, now)
			if st.ours && s.mine(e) && refusedScope[st.key] {
				e.Cloud.ScopeConflict = true
			}
		}
		for k, e := range l.Skills {
			switch {
			case e.Cloud != nil && e.Cloud.Refused == "joined_team" && !returned[k]:
				// The team no longer has a skill of that name for this machine.
				e.Cloud.Status = ""
			case !s.mine(e) || returned[k]:
			case !R.Active:
				// A deactivated machine deletes nothing: the skill only comes off.
				e.Cloud.Status, e.Cloud.UpdateTag = "disabled", ""
			case bytes.Equal(decided(e), decided(r.lock.Skills[k])):
				team, known := s.m.Team()
				s.leave(c, l, k, e, R.Keep, known && team != "" && team == r.lock.Team && team == l.Team)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if fresh {
		s.replied = r.lock.Team
	}
	if _, _, err := s.read(); err != nil {
		return nil, err
	}
	out.Changed = !bytes.Equal(read, s.seen)
	if crossed {
		s.seen = read // so the next look at the lock finds what the command changed, even after a pass's last round
	}
	out.Waiting = slices.ContainsFunc(steps, func(st *step) bool { return st.waiting != "" && st.waiting != "connections" })
	return out, nil
}

// plan decides what the reply means for a skill that is this device's, from the lock as the
// report read it: its own version as the answer leaves it, and the account's version, read
// from what this machine holds or fetched from a machine that has it, then checked.
func (s *Sync) plan(c *command, r *Report, st *step, out *Outcome) {
	e, sk := r.lock.Skills[st.key], st.skill
	// An own version stays while the account's change is the one it was set against.
	switch {
	case s.mine(e) && e.Pin != nil:
		own := *e.Pin
		st.pin = &own
	case st.offer == "review" && sk.Version != nil && e.Digest != nil:
		// The account took the offer as this machine's version to review: the version in use
		// stays its own, never one held for review.
		st.pin = &pin{Digest: *e.Digest, Base: r.offered[st.key], Against: sk.Change}
	}
	if p := st.pin; p != nil && (p.Against != sk.Change || sk.Version != nil && p.Digest == *sk.Version || e.Digest == nil || p.Digest != *e.Digest) {
		// The Console set the account version since, even to one it had before: this machine follows it.
		st.pin = nil
	}
	if sk.Drop != nil {
		if st.pin != nil && st.pin.Digest == *sk.Drop {
			st.pin = nil
		}
		st.unreview = e != nil && e.Review != nil && e.Review.Digest == *sk.Drop
	}
	if sk.Version == nil || st.pin != nil || e != nil && e.Digest != nil && *e.Digest == *sk.Version {
		return
	}
	want := *sk.Version
	// A team's machine takes the account's version from its own store only as holds lets it
	// give Cloud: one from before it joined the team, or the person's account left it, is the
	// team's only as its holders or space send it, since once in use this machine gives Cloud
	// it too. Nor is an edited copy adopted as one of those.
	files, held := c.held(st.name, want)
	local := r.lock.Team == "" || !held && (e == nil || !e.before(want))
	if r.lock.Team != "" && held {
		files, local = c.holds(r.lock)(st.name, want)
	}
	var v *version
	var refused *refusal
	if e != nil && e.Digest != nil && c.altered(st.name, *e.Digest) {
		// An edited copy is never replaced, but one whose content is the account's version is adopted as it.
		files, err := readTree(c.work(st.name))
		if err != nil {
			return
		} else if v, refused = check(st.name, files); refused != nil || v.digest != want || !local {
			return
		}
		st.adopt = true
	} else if held && local {
		v, refused = check(st.name, files)
	} else if sk.Holders == nil {
		// The reply left this key's holders for a later one.
		out.Cut = true
		return
	} else {
		st.fetched = true
		if v, st.failed, st.waiting = s.fetch(st.name, want, *sk.Holders, sk.Space); v == nil {
			if st.failed != nil && st.failed.Holder != nil {
				st.holder = s.m.Name(*st.failed.Holder)
			} else if st.waiting != "" && st.waiting != "connections" && st.waiting != "space" {
				st.holder = s.m.Name(st.waiting)
			}
			return
		}
	}
	switch {
	case refused != nil:
		st.failed = failureOf(refused)
		return
	case !v.fits(nil):
		st.failed = failureOf(recordTooLarge)
		return
	case sk.Approved == nil:
		out.Cut = true
		return
	}
	var lacking []finding
	for _, f := range v.findings {
		if !covers(sk.Approved.Flags, []finding{f}) {
			lacking = append(lacking, f)
		}
	}
	if len(lacking) > 0 {
		// Findings found here that the approval lacks: not installed, staged, and told to the
		// account, which pauses the skill everywhere.
		st.found, st.stage = &lacked{Digest: want, Flags: lacking}, v
		return
	}
	st.install = v
}

// failureOf is a refusal as a machine reports it: its code, other for one that has none, and
// what its sentence names.
func failureOf(r *refusal) *failure {
	f := &failure{Code: r.code, Reason: r.text}
	if f.Code == "" {
		f.Code = "other"
	}
	if r.path != "" {
		f.Path = &r.path
	}
	if r.name != "" {
		f.Name = &r.name
	}
	return f
}

// settle writes, under the lock, what the reply means for one skill whose entry is as the
// report read it.
func (s *Sync) settle(c *command, l *lock, e *entry, st *step, active bool, now time.Time) {
	sk := st.skill
	if !st.ours {
		// The key is not this device's: its entry of that name is not confirmed, or its offer was refused.
		switch {
		case e == nil:
		case st.refused != "":
			e.Cloud = &cloud{Refused: st.refused}
			if sk != nil {
				// The account has a skill of that name for this machine: it is followed only
				// once this entry is removed.
				e.Cloud.Status = sk.Status
			}
		case sk != nil && e.Cloud != nil && e.Cloud.Device == "" && e.Cloud.Refused != "":
			e.Cloud.Status = sk.Status
		case sk != nil && e.Cloud != nil && e.Cloud.Removed:
			// The account has its key again: it is offered.
			e.Cloud.Status = "returned"
		}
		return
	}
	if !active {
		if s.mine(e) {
			e.Cloud.Status, e.Cloud.UpdateTag = sk.Status, ""
		}
		return
	}
	waits := slices.ContainsFunc(l.Proposals, func(p pending) bool { return p.Key == st.key && p.Kind != "scope" })
	if e == nil {
		if st.install == nil && st.found == nil && st.failed == nil && st.waiting == "" {
			return
		}
		e = &entry{Versions: []kept{}, Links: []string{}}
		if sk.Source != nil {
			e.Source = sk.Source.source()
		}
		l.Skills[st.key] = e
	}
	// A recovered copy without links may look like a personal skill from
	// memory. An exact match needs no install, but still needs its source.
	if src := sk.Source; src != nil && sk.Version != nil && e.Digest != nil && *sk.Version == *e.Digest {
		recovered := e.Source.Type == "dir" && e.Source.Path == c.work(st.name)
		if src.Type == "team" || src.Type == "shared" || (st.offer == "joined" || recovered) && src.Type != e.Source.Type {
			e.Source = src.source()
		}
	}
	if joined(e) {
		// Only the recovered version verified above belongs to the team, not its history.
		e.unjoin(*sk.Version)
	}
	was := e.Cloud
	e.Cloud = &cloud{Device: s.m.Device, Version: sk.Version, Change: sk.Change, Status: sk.Status, UpdateTag: sk.UpdateTag}
	// A scope can change without the version changing. A cached reply
	// must not undo a local choice still waiting for its own answer.
	if l.Team != "" || sk.Source != nil && !personalScope(sk.Source.Type) {
		e.Scope, e.ScopeAt = "", ""
		l.withdraw("scope", st.key)
	} else if sk.ScopeTag != "" {
		e.Cloud.ScopeTag, e.Cloud.Origin = sk.ScopeTag, sk.Origin
		if e.Scope != sk.Scope && !slices.ContainsFunc(l.Proposals, func(p pending) bool { return p.Key == st.key && p.Kind == "scope" }) {
			e.Scope, e.ScopeAt = sk.Scope, stamp(now)
		}
	}
	if was != nil && was.Device == s.m.Device {
		e.Cloud.ScopeConflict = was.ScopeConflict && e.Cloud.ScopeTag != ""
		e.Cloud.Failed, e.Cloud.Waiting, e.Cloud.Holder = was.Failed, was.Waiting, was.Holder
	}
	if st.offer != "" {
		if was != nil && was.Removed {
			e.Off = false
		}
		if src := sk.Source; st.offer == "joined" && src != nil && (src.Type == "git" || src.Type == "url") {
			e.Source = src.source()
		}
		if e.Review != nil && e.Digest != nil {
			// A version held for review beside the one in use is asked of the account once the offer is confirmed.
			l.propose("version", st.key, e.Review.Digest, now)
		}
	}
	if waits {
		// What this machine asks comes first: its version does not change until that is answered.
		return
	}
	e.Pin = st.pin
	if st.unreview && e.Review != nil {
		e.Review = nil
		l.withdraw("version", st.key)
	}
	if e.Found != nil && (sk.Version == nil || e.Found.Digest != *sk.Version) {
		e.Found = nil
	}
	if st.newer != nil {
		// A daily check may repeat the preview between the command and its confirmation.
		if next := st.newer.Newer; next != nil && e.Digest != nil && e.Upstream.previewed(*e.Digest, next.Digest) {
			st.newer.PreviewBase = *e.Digest
		}
		e.Upstream = st.newer
	}
	switch {
	case st.install != nil:
		if !st.adopt && e.Digest != nil && c.altered(st.name, *e.Digest) {
			return // edited since the report: never replaced
		}
		from := e.Source
		if src := sk.Source; src != nil && (src.Type == "git" || src.Type == "url" || src.Type != from.Type) {
			from = src.source()
		}
		var commit *string
		if from.Type == "git" && from.Commit != "" {
			commit = &from.Commit
		}
		approved := approval{Via: sk.Approved.Via, By: sk.Approved.By, At: sk.Approved.At, Flags: append([]finding{}, sk.Approved.Flags...)}
		if c.use(e, st.name, st.install, approved, commit, st.adopt) != nil {
			return
		}
		e.Source = from
	case st.found != nil:
		if c.stage(st.name, st.found.Digest, st.stage.files) == nil {
			e.Found = st.found
			e.Cloud.Failed, e.Cloud.Waiting, e.Cloud.Holder = nil, "", ""
		}
	case st.fetched || st.failed != nil:
		e.Cloud.Failed, e.Cloud.Waiting, e.Cloud.Holder = st.failed, st.waiting, st.holder
	}
	if e.Digest != nil && sk.Version != nil && *e.Digest == *sk.Version {
		// The account's version is in use: why it was not, and a version held for review that it is, go.
		e.Cloud.Failed, e.Cloud.Waiting, e.Cloud.Holder, e.Found = nil, "", "", nil
		if e.Review != nil && e.Review.Digest == *e.Digest {
			e.Review = nil
		}
	}
}

// leave removes from this machine a skill the account confirmed for it and now leaves out:
// its links, working copy and versions, but a version the account says to keep moves to
// .staged, where this machine still serves it, recorded as staged for the team when ours
// says the team is leaving it out; a skill from memory records a rejection of its workloads.
// A copy edited here is kept, off, and is neither offered nor linked again until a command
// changes it or the account has its key again.
func (s *Sync) leave(c *command, l *lock, k string, e *entry, keep []string, ours bool) {
	name, _ := keyed(k)
	l.withdraw("", k)
	if e.Digest != nil && c.altered(name, *e.Digest) {
		e.Off, e.Pin, e.Found = true, nil, nil
		e.Cloud = &cloud{Removed: true}
		return
	}
	// A version from before this machine joined its team neither moves to .staged nor stays
	// there: with the entry gone, nothing would tell it from the team's.
	keep = slices.DeleteFunc(slices.Clone(keep), e.before)
	for _, k := range e.Versions {
		if slices.Contains(keep, k.Digest) {
			if files, ok := load(c.kept(name, k.Digest), k.Digest); ok && c.stage(name, k.Digest, files) == nil && ours && slices.Contains(teamVersions(e), k.Digest) && !slices.Contains(l.Staged, k.Digest) {
				l.Staged = append(l.Staged, k.Digest)
			}
		}
	}
	recorded, turned := e.Links, c.turned(name, e)
	delete(l.Skills, k)
	c.after = append(c.after, func() error {
		// Best effort: one skill left behind, or a rejection unrecorded, does not undo the reply.
		c.forget(name, recorded, keep)
		c.left(name, turned)
		return nil
	})
}
