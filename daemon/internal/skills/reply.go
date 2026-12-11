package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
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
	Key      string      `json:"key"`
	Version  *string     `json:"version"`
	Change   int64       `json:"change"`
	Status   string      `json:"status"`
	Check    bool        `json:"check"`
	Approved *approval   `json:"approved"`
	Source   *wireSource `json:"source"`
	Holders  *[]string   `json:"holders"`
	Space    bool        `json:"space"`
	Drop     *string     `json:"drop"`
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
	}
	c, read := s.command(), s.seen
	out := &Outcome{Tag: R.Tag}
	s.tag = R.Tag
	offers, refusals, answered := map[string]string{}, map[string]string{}, map[string]bool{}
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
		}
	}
	leaving := func(key string) bool {
		return slices.ContainsFunc(r.lock.Proposals, func(p pending) bool { return p.Key == key && p.Kind == "remove" && !answered[p.ID] })
	}
	s.send(R)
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
		// Answered asks leave the lock.
		l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return answered[p.ID] })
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
			s.settle(c, l, e, st, R.Active, now)
		}
		for k, e := range l.Skills {
			switch {
			case e.Cloud != nil && e.Cloud.Refused == "joined_team" && !returned[k]:
				// The team no longer has a skill of that name for this machine.
				e.Cloud.Status = ""
			case !s.mine(e) || returned[k]:
			case !R.Active:
				// A deactivated machine deletes nothing: the skill only comes off.
				e.Cloud.Status = "disabled"
			case bytes.Equal(decided(e), decided(r.lock.Skills[k])):
				s.leave(c, l, k, e, R.Keep)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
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
	var v *version
	var refused *refusal
	if e != nil && e.Digest != nil && c.altered(st.name, *e.Digest) {
		// An edited copy is never replaced, but one whose content is the account's version is adopted as it.
		files, err := readTree(c.work(st.name))
		if err != nil {
			return
		} else if v, refused = check(st.name, files); refused != nil || v.digest != want {
			return
		}
		st.adopt = true
	} else if files, held := c.held(st.name, want); held {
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
			e.Cloud.Status = sk.Status
		}
		return
	}
	waits := slices.ContainsFunc(l.Proposals, func(p pending) bool { return p.Key == st.key })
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
	was := e.Cloud
	e.Cloud = &cloud{Device: s.m.Device, Version: sk.Version, Change: sk.Change, Status: sk.Status}
	if was != nil && was.Device == s.m.Device {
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
// .staged, where this machine still serves it; a skill from memory records a rejection of
// its workloads. A copy edited here is kept, off, and is
// neither offered nor linked again until a command changes it or the account has its key again.
func (s *Sync) leave(c *command, l *lock, k string, e *entry, keep []string) {
	name, _ := keyed(k)
	l.withdraw("", k)
	if e.Digest != nil && c.altered(name, *e.Digest) {
		e.Off, e.Pin, e.Found = true, nil, nil
		e.Cloud = &cloud{Removed: true}
		return
	}
	for _, k := range e.Versions {
		if slices.Contains(keep, k.Digest) {
			if files, ok := load(c.kept(name, k.Digest), k.Digest); ok {
				c.stage(name, k.Digest, files)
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

// fetch asks for the version each holder the lease lets this machine reach, in order, or,
// for a key whose versions come from the team space, that space alone: an export's tar,
// whose content must be that ID, then this machine's checks. A holder that answered with a
// failure is asked for that version again once a day; one that only could not be reached, or
// does not hold it, on the next pass, and the team space once the daemon's waiting ends. A
// version the checks refuse is refused whoever sends it. With none left it returns why: the
// holder waited for, space, connections when the lease lists none of them, or the failure.
func (s *Sync) fetch(name, digest string, holders []string, space bool) (*version, *failure, string) {
	if space {
		holders = []string{"space"}
	} else if len(holders) == 0 {
		return nil, &failure{Code: "no_holder"}, ""
	}
	now := s.sys.Now()
	if was, ok := s.asked[digest]; ok && now.Sub(was.at) < 24*time.Hour {
		return nil, was.failed, "" // this machine's checks refused the version, whoever sends it
	}
	var last *failure
	waiting, reachable := "", false
	for _, holder := range holders {
		if !space && (!deviceForm.MatchString(holder) || !s.m.Reach(holder)) {
			continue
		}
		reachable = true
		mark := holder + " " + digest
		if was, ok := s.asked[mark]; ok && now.Sub(was.at) < 24*time.Hour {
			last = was.failed
			continue
		}
		fail := func(code, reason string) {
			last = &failure{Code: code, Reason: reason}
			if !space {
				h := holder
				last.Holder = &h
			}
			s.asked[mark] = holderFailure{at: now, failed: last}
		}
		wrong := func() {
			if space {
				fail("other", "the team space sent another version")
			} else {
				fail("wrong_version", "")
			}
		}
		var data []byte
		var exit int
		var err error
		if space {
			var given bool
			if data, given = s.m.Version(key(name), digest, s.tag); !given {
				exit = 3
			}
		} else {
			data, exit, err = s.m.Export(holder, name+"@"+digest)
		}
		switch {
		case err != nil || exit == 3:
			// Unreachable, or it holds no copy now: asked again later.
			if waiting == "" {
				waiting = holder
			}
		case exit == 126:
			fail("holder_blocked", "")
		case exit == 127 || exit == 2:
			fail("holder_old", "")
		case exit != 0:
			fail("other", "om skills export failed there")
		default:
			files, refused := exported(name, digest, data)
			if refused != nil {
				wrong()
				continue
			}
			v, refused := check(name, files)
			switch {
			case refused != nil:
				// This machine's checks refuse the version, whoever sends it: it is asked for again tomorrow.
				s.asked[digest] = holderFailure{at: now, failed: failureOf(refused)}
				return nil, s.asked[digest].failed, ""
			case v.digest != digest:
				wrong()
				continue
			}
			return v, nil, ""
		}
	}
	switch {
	case waiting != "":
		return nil, nil, waiting
	case !reachable:
		return nil, nil, "connections"
	}
	return nil, last, ""
}

// send gives the team space, one at a time, each version the account asks this machine for
// that it holds whole, kept or staged and hashed first, never the working copy: the tar
// export prints. One the space took or no longer wants is not sent again for that reply's
// tag, one it refused not that day. Once one gets another answer or none, or the minute's
// signed requests leave none, the rest wait with it for the daemon's retry.
func (s *Sync) send(R *reply) {
	now := s.sys.Now()
	maps.DeleteFunc(s.stored, func(_, tag string) bool { return tag != R.Tag })
	for _, asked := range R.Send {
		name, _ := keyed(asked.Key)
		mark := asked.Key + " " + asked.Version
		if tag, took := s.stored[mark]; took && tag == R.Tag {
			continue
		} else if was, refused := s.asked["store "+mark]; refused && now.Sub(was.at) < 24*time.Hour {
			continue
		}
		files, held := s.store.held(name, asked.Version)
		var tar bytes.Buffer
		if !held || writeExport(&tar, name, files) != nil {
			continue
		}
		switch s.m.Store(tar.Bytes()) {
		case 204, 409:
			s.stored[mark] = R.Tag
		case 400:
			s.asked["store "+mark] = holderFailure{at: now}
		default:
			return
		}
	}
}

// check reads a skill's source for a version newer than the account's, as the day's pass
// does for the skills the account names: the head of its repository and ref, and only when
// that is not the account version's commit, the skill's folder; a download, whole. It
// returns what the lock then holds of the source, nil when the check failed, which leaves
// newer as it was.
func (s *Sync) check(c *command, st *step, sk *replySkill) *upstream {
	from := sk.Source.source()
	p, done, err := c.privately(s.m)
	if err != nil {
		return nil
	}
	defer done()
	checked := &upstream{CheckedAt: stamp(c.sys.Now())}
	var r *request
	switch from.Type {
	case "git":
		if !strings.HasPrefix(strings.ToLower(from.URL), "https://") || commitForm.MatchString(from.Ref) {
			return nil
		}
		if s.heads == nil {
			s.heads = map[string]string{}
		}
		mark := from.URL + " " + from.Ref
		head, known := s.heads[mark]
		if !known {
			if head, err = p.head(from.URL, from.Ref); err != nil {
				return nil
			}
			s.heads[mark] = head
		}
		if head == from.Commit {
			return checked
		}
		r = &request{given: from.URL, kind: "git", repository: from.URL, ref: from.Ref, folder: from.Path}
	case "url":
		r = &request{given: from.URL, kind: "url", link: from.URL}
	default:
		return nil
	}
	h, err := p.gather(r, []string{st.name})
	if err != nil {
		return nil
	}
	i := slices.IndexFunc(h.found, func(f found) bool { return f.name == st.name && f.version != nil })
	if i < 0 {
		return nil
	}
	if v := h.found[i].version; v.digest != *sk.Version {
		checked.Newer = &newer{Digest: v.digest}
		if v.source.Commit != "" {
			checked.Newer.Commit = &v.source.Commit
		}
	}
	return checked
}

// Take queues an import a notice gives this machine, for the next pass to run before its
// report, and returns its ID: "" for one that is not a link's or an upload's, one queued
// already, or while the lock's account is not this device's, active and with no code. It is
// called only while no pass runs.
func (s *Sync) Take(raw json.RawMessage) string {
	var j job
	if json.Unmarshal(raw, &j) != nil || j.Kind != "link" && j.Kind != "upload" || !importForm.MatchString(j.ID) ||
		slices.ContainsFunc(s.queued, func(q job) bool { return q.ID == j.ID }) {
		return ""
	}
	if l, state := readLock(s.store.lockFile()); state != lockFine || l.Account == nil || l.Account.Device != s.m.Device || !l.Account.Active || l.Account.Code != nil {
		return ""
	}
	s.queued = append(s.queued, j)
	return j.ID
}

// run checks one import the account asks of this machine, once: a link or an uploaded file
// with the skills it holds, or a skill's source for its newer version. What it finds is
// staged, never installed, and its result waits for the next report.
func (s *Sync) run(c *command, l *lock, j job, skills map[string]*replySkill) {
	if !importForm.MatchString(j.ID) || s.ran[j.ID] {
		return
	}
	failed := func(err error) {
		var refused *refusal
		if !errors.As(err, &refused) {
			refused = &refusal{code: "other", text: err.Error()}
		}
		result := map[string]any{"id": j.ID, "state": "failed", "code": refused.code, "path": nil, "name": nil}
		if refused.code == "" {
			result["code"] = "other"
		}
		if refused.path != "" && len([]rune(refused.path)) <= maxPath {
			result["path"] = refused.path
		}
		if refused.name != "" {
			result["name"] = refused.name
		}
		s.results = append(s.results, result)
	}
	p, done, err := c.privately(s.m)
	if err != nil {
		return
	}
	defer done()
	var h *haul
	only := ""
	switch j.Kind {
	case "link":
		var r *request
		if r, err = remote(j.Link); err == nil {
			r.hintRef, r.hintCommit = j.Ref, j.Commit
			h, err = p.gather(r, nil)
		}
	case "upload":
		data, name, gone, failure := s.m.Upload(j.ID)
		if gone {
			// Cancelled, or past its time: the account has failed it already.
			s.ran[j.ID] = true
			return
		} else if failure != nil {
			return // asked again with the next reply that names it
		}
		from := source{Type: "upload"}
		switch files, refused := unpack(data); {
		case strings.EqualFold(filepath.Ext(name), ".md"):
			if len(data) > maxFile {
				err = fileTooLarge(skillFile)
			} else {
				h = single(data, from)
			}
		case refused != nil:
			err = refused
		case files == nil:
			err = fileUnread
		default:
			h = packed(files, from)
		}
		if err == nil && len(h.found) == 0 {
			err = noSkill
		}
	case "update":
		name, ok := keyed(j.Key)
		if !ok || j.Source == nil {
			return
		}
		only = name
		from := j.Source.source()
		var r *request
		switch {
		case from.Type == "git" && strings.HasPrefix(strings.ToLower(from.URL), "https://"):
			r = &request{given: from.URL, kind: "git", repository: from.URL, ref: from.Ref, folder: from.Path}
		case from.Type == "url":
			r = &request{given: from.URL, kind: "url", link: from.URL}
		default:
			err = notHTTPS
		}
		if err == nil {
			h, err = p.gather(r, []string{name})
		}
		if err == nil {
			h.found = slices.DeleteFunc(h.found, func(f found) bool { return f.name != name })
			if len(h.found) == 0 {
				err = noSkill
			}
		}
	default:
		return
	}
	s.ran[j.ID] = true
	if err != nil {
		failed(err)
		return
	} else if len(h.found) > maxFound {
		failed(tooManySkills)
		return
	}
	list := []any{}
	var stage []*version
	for _, f := range h.found {
		if f.refusal != nil {
			item := map[string]any{"name": f.name, "code": f.refusal.code, "path": nil}
			if f.refusal.code == "" {
				item["code"] = "other"
			}
			if f.refusal.path != "" && len([]rune(f.refusal.path)) <= maxPath {
				item["path"] = f.refusal.path
			}
			if len(f.name) > 255 {
				item["name"] = ""
			}
			list = append(list, item)
			continue
		}
		v := f.version
		rec := v.record(nil)
		// Shown against what the skill is now: for an update, the account's version, which a
		// holder has; for a link or an upload, this machine's version of a skill of that name.
		e := l.Skills[key(v.name)]
		var base *version
		old := ""
		switch {
		case j.Kind == "update":
			if sk := skills[j.Key]; sk != nil && sk.Version != nil && *sk.Version != v.digest {
				if files, held := c.held(v.name, *sk.Version); held {
					base = &version{name: v.name, files: files, digest: *sk.Version}
				} else if sk.Holders != nil {
					base, _, _ = s.fetch(v.name, *sk.Version, *sk.Holders, sk.Space)
				}
			}
			if j.Source.Commit != nil {
				old = *j.Source.Commit
			}
		case e != nil && e.Digest != nil && *e.Digest != v.digest:
			base, old = c.version(v.name, *e.Digest), commitOf(e, *e.Digest)
		}
		if base != nil {
			rec = v.record(base)
			rec.Changes.Compare = compare(v.source, old, v.source.Commit)
			if len(encoded(rec)) > maxRecord {
				list = append(list, map[string]any{"name": v.name, "code": recordTooLarge.code, "path": nil})
				continue
			}
		}
		list = append(list, map[string]any{"name": v.name, "version": rec})
		stage = append(stage, v)
	}
	result := map[string]any{"id": j.ID, "state": "ready", "found": list}
	if only == "" && len(encoded(result)) > maxReport-reportLimit*(maxEntry+256) {
		// A result that would not fit beside the entries.
		failed(tooManySkills)
		return
	} else if only != "" && len(stage) == 0 {
		refusal := h.found[0].refusal
		if refusal == nil {
			refusal = recordTooLarge
		}
		failed(refusal)
		return
	}
	// Nothing staged is installed until the account names it.
	if _, err := c.commit(func(*lock) error {
		for _, v := range stage {
			if c.stage(v.name, v.digest, v.files) != nil {
				return errUnwritable
			}
		}
		return nil
	}); err != nil {
		failed(err)
		return
	}
	s.results = append(s.results, result)
}
