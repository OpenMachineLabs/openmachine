package memory

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// The thresholds of a skill grown from memory, all of them here.
const (
	Window         = 90 * 24 * time.Hour // how far back records count toward a candidate
	NewRecords     = 3                   // the records of one workload a new skill needs
	NewDates       = 2                   // the dates of this machine's time zone they are on
	NewSpan        = 8 * time.Hour       // from the first of them to the last, at least
	NewVerified    = 1                   // how many of them are verified
	UpdateWrong    = 2                   // the failed or corrected records naming a skill that propose a fix
	EvidenceNewest = 10                  // the newest records of a workload a draft rests on
	DraftWait      = 14 * 24 * time.Hour // how long a draft waits for an answer
	DraftAim       = 150                 // the lines of a draft's SKILL.md past which it is remarked on
	DraftLines     = 500                 // and past which it is refused

	briefCandidates = 3 // the candidates brief lists
	briefWorkloads  = 8 // the workloads that brief names in a line
)

// A Grown is what om skill holds that candidates are counted against: the skills installed,
// the draft that waits, and what the person turned down. om memory reads none of it itself.
type Grown struct {
	Now        time.Time
	Unread     bool // it could not be read: nothing is a candidate
	Skills     []Skill
	Draft      string // the draft that waits, by name, or ""
	DraftScope string
	Rejected   []Rejection
}

// A Skill is an installed skill: the workloads and the records and conclusions its metadata
// names, when the version in use was approved and when it was put in use, as with a new scope,
// whether it was grown from memory, the scope
// it is for, and whether agents may use it now.
type Skill struct {
	Name, Description  string
	Workloads, Sources []string
	Approved, Used     time.Time
	Promoted, Active   bool
	Edited             func() bool // its copy here is not the version in use
	Scope              string
}

// A Rejection is a draft, a candidate or a skill from memory the person turned down: of a
// workload, in the scope it was for, or of a skill.
type Rejection struct {
	Workload, Skill, Scope string
	At                     time.Time
}

// The kinds of a Candidate.
const (
	New      = "new"      // a workload no skill covers
	Failures = "failures" // a skill from memory that went wrong
	More     = "records"  // a skill from memory one of whose workloads has new records
)

// A Candidate is a skill worth drafting now: a new one for Workload in Project, or a new
// version of Skill. Count records since Since make it one, Verified and Wrong of them verified and
// failed or corrected. Here reports whether it bears on the place: brief lists no other.
type Candidate struct {
	Kind            string
	Workload, Skill string
	Project         string // of a new skill
	Local           int    // records from Project in a group count
	Group           string // the one confirmed group supplying evidence, independent of Project
	Members         []string
	Share           bool   // each member has verified the workload and none has a competing skill
	Wider           string // one existing procedure to compare before drafting
	Count           int
	Since           time.Time
	Verified, Wrong int
	Here            bool
	newest          time.Time
}

// A tally is a standing note or experiment as a candidate counts it.
type tally struct {
	d                        *doc
	at                       time.Time
	workload, outcome, skill string
}

func (r tally) project() string { return r.d.str("project") }

func (r tally) wrong() bool { return r.outcome == "failed" || r.outcome == "corrected" }

// counts are the standing notes and experiments, oldest first. A note counts under its
// workload; an experiment under a standing note's workload its own is near, else under its own
// when that has the key's form, verified with correctness pass, failed with fail and
// unverified with not_run.
func (c *command) counts() []tally {
	standing := func(d *doc) bool { return d.folder == "records" && d.standing == "standing" }
	var noted []string
	for _, d := range c.docs {
		if w := d.str("workload"); standing(d) && d.str("kind") == "note" && workloadName.MatchString(w) && !slices.Contains(noted, w) {
			noted = append(noted, w)
		}
	}
	var all []tally
	for _, d := range c.docs {
		at, err := time.Parse("20060102T150405.000000Z", strings.SplitN(d.stamp(), "-", 2)[0])
		if !standing(d) || err != nil {
			continue
		}
		r := tally{d: d, at: at}
		switch w := d.str("workload"); d.str("kind") {
		case "note":
			if workloadName.MatchString(w) {
				r.workload = w
			}
			if oneOf(outcomes, d.str("outcome")) {
				r.outcome = d.str("outcome")
			}
		case "experiment":
			if i := slices.IndexFunc(noted, func(n string) bool { return nearProject(n, w) }); i >= 0 {
				r.workload = noted[i]
			} else if workloadName.MatchString(w) {
				r.workload = w
			}
			r.outcome = map[string]string{"pass": "verified", "fail": "failed", "not_run": "unverified"}[d.str("correctness")]
		default:
			continue
		}
		if s := d.str("skill"); len(s) <= 64 && skillName.MatchString(s) {
			r.skill = s
		}
		all = append(all, r)
	}
	slices.SortFunc(all, func(a, b tally) int { return cmp.Compare(a.d.stamp(), b.d.stamp()) })
	return all
}

// enough reports whether records, oldest first, are what a new skill needs.
func enough(records []tally) bool {
	if len(records) < NewRecords || records[len(records)-1].at.Sub(records[0].at) < NewSpan {
		return false
	}
	var dates []string
	verified := 0
	for _, r := range records {
		if date := day(r.at); !slices.Contains(dates, date) {
			dates = append(dates, date)
		}
		if r.outcome == "verified" {
			verified++
		}
	}
	return len(dates) >= NewDates && verified >= NewVerified
}

// day is t's date in this machine's time zone.
func day(t time.Time) string { return t.In(time.Local).Format("2006-01-02") }

// after are those of records, oldest first, later than t.
func after(records []tally, t time.Time) []tally {
	i := slices.IndexFunc(records, func(r tally) bool { return r.at.After(t) })
	if i < 0 {
		return nil
	}
	return records[i:]
}

// stands reports whether this store holds id, and whether it still stands: a conclusion
// neither superseded nor archived, a record neither replaced nor archived.
func (c *command) stands(id string) (held, stands bool) {
	d := c.byID[id]
	if d == nil || d.folder == "events" {
		return false, false
	}
	return true, !oneOf("superseded|archived|replaced", d.standing)
}

// candidates are the skills worth drafting now, those for a skill installed first: counted
// over the standing records of the last 90 days against what om skill holds. A record this
// machine got from the person's other machines counts toward none: each proposes from its own
// work.
func (c *command) candidates(g Grown, localOnly bool) []Candidate {
	got, err := received(c.home)
	if g.Unread || err != nil {
		return nil
	}
	var recent []tally
	for _, r := range after(c.counts(), g.Now.Add(-Window)) {
		if !got[r.d.id] {
			recent = append(recent, r)
		}
	}
	of := func(keep func(tally) bool) []tally {
		var records []tally
		for _, r := range recent {
			if keep(r) {
				records = append(records, r)
			}
		}
		return records
	}
	covers := c.scopes()
	// rejected is when the person last turned down the workload in project, or the skill.
	rejected := func(workload, project, skill string) (at time.Time) {
		for _, r := range g.Rejected {
			if r.Workload == workload && r.Skill == skill && (skill != "" || covers(r.Scope, project)) && r.At.After(at) {
				at = r.At
			}
		}
		return at
	}
	// made is a candidate of records, oldest first.
	made := func(kind, workload, skill string, records []tally, since time.Time) Candidate {
		n := Candidate{Kind: kind, Workload: workload, Skill: skill, Count: len(records), Since: since}
		for _, r := range records {
			if r.outcome == "verified" {
				n.Verified++
			} else if r.wrong() {
				n.Wrong++
			}
			n.Here, n.newest = n.Here || c.holds(r.d), r.at
		}
		return n
	}
	var found []Candidate
	for _, s := range g.Skills {
		if !s.Promoted {
			continue
		}
		last := rejected("", "", s.Name)
		if wrong := of(func(r tally) bool { return r.skill == s.Name && r.wrong() && r.at.After(s.Approved) }); len(wrong) >= UpdateWrong && len(after(wrong, last)) >= UpdateWrong {
			n := made(Failures, "", s.Name, wrong, s.Approved)
			n.Here = len(of(func(r tally) bool { return r.skill == s.Name && c.holds(r.d) })) > 0
			found = append(found, n)
			continue
		}
		since := func(w string) []tally {
			return of(func(r tally) bool {
				return r.workload == w && r.at.After(s.Approved) && r.at.After(s.Used) && covers(s.Scope, r.project())
			})
		}
		more := slices.IndexFunc(s.Workloads, func(w string) bool {
			records := since(w)
			return enough(records) && len(after(records, last)) >= NewRecords
		})
		if more >= 0 {
			w := s.Workloads[more]
			start := s.Approved
			if s.Used.After(start) {
				start = s.Used
			}
			found = append(found, made(More, w, s.Name, since(w), start))
		}
	}
	// Count each project once. A direct group can supply the missing
	// evidence, but a refusal here still needs new work here.
	groups, memberships := c.grouped()
	if localOnly || c.unread || len(c.hidden) > 0 || c.later > 0 {
		memberships = nil
	}
	var fresh []Candidate
	seen := map[[2]string]bool{}
	for _, r := range recent {
		w, p := r.workload, r.project()
		at := [2]string{w, foldProject(p)}
		if w == "" || p == "" || strings.EqualFold(p, noProject) || seen[at] {
			continue
		}
		seen[at] = true
		if slices.ContainsFunc(g.Skills, func(s Skill) bool { return slices.Contains(s.Workloads, w) && covers(s.Scope, p) }) {
			continue
		}
		records := of(func(r tally) bool { return r.workload == w && strings.EqualFold(r.project(), p) })
		if last := rejected(w, p, ""); !last.IsZero() && len(after(records, last)) < NewRecords {
			continue
		}
		n := Candidate{Project: p}
		// Compare groups separately. Prefer the smallest qualifying one,
		// then its name. Never bridge groups via a common member.
		for _, name := range groupsIn(memberships[foldProject(p)]) {
			members := groups[name]
			if len(members) < 2 || !domainName.MatchString(name) || n.Group != "" && (len(n.Members) < len(members) || len(n.Members) == len(members) && n.Group <= name) {
				continue
			}
			pooled := of(func(r tally) bool { return r.workload == w && covers("group:"+name, r.project()) })
			if !enough(pooled) {
				continue
			}
			verified := map[string]bool{}
			for _, entry := range pooled {
				if entry.outcome == "verified" {
					verified[foldProject(entry.project())] = true
				}
			}
			if !verified[foldProject(p)] || len(verified) < 2 {
				continue
			}
			blocked := slices.ContainsFunc(members, func(q string) bool {
				last := rejected(w, q, "")
				if last.IsZero() {
					return false
				}
				count := 0
				for _, entry := range after(pooled, last) {
					if strings.EqualFold(entry.project(), q) {
						count++
					}
				}
				return count < NewRecords
			})
			n = made(New, w, "", pooled, pooled[0].at)
			n.Project, n.Here = p, strings.EqualFold(c.project, p)
			n.Group, n.Members, n.Local = name, members, len(records)
			if !blocked && len(verified) == len(members) {
				n.Share, n.Wider = groupOffer(g.Skills, w, members, groups, covers, records[len(records)-1].at)
			}
		}
		if n.Group == "" {
			if !enough(records) {
				continue
			}
			n = made(New, w, "", records, records[0].at)
			n.Project = p
		}
		fresh = append(fresh, n)
	}
	slices.SortStableFunc(found, func(a, b Candidate) int { return cmp.Compare(a.Skill, b.Skill) })
	slices.SortStableFunc(fresh, func(a, b Candidate) int {
		return cmp.Or(b.newest.Compare(a.newest), cmp.Compare(a.Workload, b.Workload), cmp.Compare(a.Project, b.Project))
	})
	return append(found, fresh...)
}

// briefed are the candidates brief lists: those that bear on this place, at most three, and
// none while a draft waits, in a temporary place or when what om skill holds cannot be
// read. It also returns what om skill holds, nothing in a temporary place.
func (c *command) briefed(filter string) (here []Candidate, g Grown) {
	if c.place.key != "" || c.grown == nil {
		return nil, g
	}
	if g = c.grown(); g.Draft != "" {
		// Only one draft can wait, but its reminder belongs to its audience.
		if g.DraftScope != "" && !c.scopes()(g.DraftScope, c.project) {
			g.Draft = ""
		}
		return nil, g
	}
	for _, n := range c.candidates(g, false) {
		if n.Here && (filter == "" || strings.EqualFold(n.Workload, filter)) && len(here) < briefCandidates {
			here = append(here, n)
		}
	}
	return here, g
}

// skillHint gives all candidates one instruction. If even their names do not fit,
// brief --skill prints the details without competing with the person's decisions.
func (b *brief) skillHint(self string) string {
	if b.draft != "" {
		return "Pending skill draft " + b.draft + ". If relevant and the user is here, read " + self + " memory guide skill and ask once."
	}
	if len(b.candidates) == 0 {
		return ""
	}
	var ideas []string
	for _, n := range b.candidates {
		switch n.Kind {
		case New:
			ideas = append(ideas, n.Workload+" (new skill)")
		case Failures:
			ideas = append(ideas, "use of "+n.Skill+" (fix)")
		case More:
			ideas = append(ideas, n.Workload+" (update "+n.Skill+")")
		}
	}
	hint := "For " + strings.Join(ideas, " or ") + ", run " + self + " memory guide skill before replying if the user is present."
	if len(hint) >= b.left {
		return plural(len(b.candidates), "skill suggestion") + ". If the user is present, check " + self + " memory brief --skill --for project:" + word(b.project) + " before replying."
	}
	return hint
}

// grownLines is the detailed output of brief --skill.
func (c *command) grownLines(w io.Writer, here []Candidate, g Grown) {
	guide := c.self + " memory guide skill"
	if draft := g.Draft; draft != "" {
		fmt.Fprintf(w, "The draft of the skill %s waits for the person's answer: when you finish a task of its kind with the person answering you, read %s before your final message and ask them once.\n", draft, guide)
	}
	for _, n := range here {
		switch n.Kind {
		case New:
			fmt.Fprintf(w, "A skill for %s is worth drafting (%d records since %s, %d verified): when you finish a task of that kind with the person answering you, read %s before your final message.\n", n.Workload, n.Count, day(n.Since), n.Verified, guide)
			fmt.Fprint(w, n.groupAdvice(c.self))
		case Failures:
			fmt.Fprintf(w, "The skill %s went wrong %d times since %s: when you finish a task that used it with the person answering you, read %s before your final message to propose a fix.\n", n.Skill, n.Count, day(n.Since), guide)
		case More:
			fmt.Fprintf(w, "The skill %s has %d more records of %s since %s: when you finish a task of that kind with the person answering you, read %s before your final message to propose an update.\n", n.Skill, n.Count, n.Workload, day(n.Since), guide)
		}
	}
	if workloads := c.workloads(c.project); workloads != "" {
		fmt.Fprintf(w, "workloads noted here: %s (reuse one when you note a task of that kind)\n", workloads)
	}
}

func (c *command) workloads(project string) string {
	if c.place.key != "" || c.grown == nil || project == noProject {
		return ""
	}
	var workloads []string
	for _, r := range slices.Backward(c.counts()) {
		if r.workload != "" && strings.EqualFold(r.d.str("project"), project) && !slices.Contains(workloads, r.workload) {
			workloads = append(workloads, r.workload)
			if len(workloads) == briefWorkloads {
				break
			}
		}
	}
	return strings.Join(workloads, ", ")
}

// candidate says, once the record d is written, the first candidate brief lists here that d
// concerns, by its workload or by the skill it names: a new version of that skill or of
// the skill for that workload, else a new skill for the workload. It is said at the end of
// a task of that kind, while the person can still answer, and never of a store read in part.
func (c *command) candidate(d *doc) {
	workload, skill := d.str("workload"), d.str("skill")
	if c.unread || workload == "" && skill == "" {
		return
	}
	// A workload is the one d names when it is spelled so, or near it, as an experiment's is counted.
	same := func(w string) bool { return workload != "" && nearProject(w, workload) }
	guide := c.self + " memory guide skill"
	here, g := c.briefed("")
	for _, n := range here {
		of := n.Skill == skill || slices.ContainsFunc(g.Skills, func(s Skill) bool { return s.Name == n.Skill && slices.ContainsFunc(s.Workloads, same) })
		switch {
		case n.Kind == New && same(n.Workload):
			fmt.Fprintf(c.stdout, "om memory: a skill for %s is now worth drafting (%d records since %s, %d verified). If the person is answering you in this session, then before your final message read %s and do as it says: draft, try, then ask them once. In a run nobody watches, do nothing.\n", n.Workload, n.Count, day(n.Since), n.Verified, guide)
			fmt.Fprint(c.stdout, n.groupAdvice(c.self))
		case n.Kind == Failures && of:
			fmt.Fprintf(c.stdout, "om memory: the skill %s went wrong %d times since %s. If the person is answering you in this session, then before your final message read %s to propose a fix, and ask them once. In a run nobody watches, do nothing.\n", n.Skill, n.Count, day(n.Since), guide)
		case n.Kind == More && of:
			fmt.Fprintf(c.stdout, "om memory: the skill %s has %d more records of %s since %s. If the person is answering you in this session, then before your final message read %s to propose an update, and ask them once. In a run nobody watches, do nothing.\n", n.Skill, n.Count, n.Workload, day(n.Since), guide)
		default:
			continue
		}
		return
	}
}

// Records are the person's store as om skill reads it, in the folder om runs in: the
// candidates, and what a draft rests on. It is the person's store in a temporary place too,
// where nothing is a candidate.
type Records struct {
	c       *command
	g       Grown
	project string // the folder's, "" for none
	unknown error  // why the folder's project cannot be told
}

// Read reads the store in home for a command run in dir, against what om skill holds.
func Read(home, dir string, g Grown) *Records {
	home = realHome(home)
	c := &command{home: home, place: locate(dir, home), root: storeRoot(home)}
	c.load(nil, io.Discard)
	r := &Records{c: c, g: g}
	links, err := c.bindings()
	b := binding{Key: noProject}
	if err == nil && c.place.dir != "" {
		b, err = c.target("here", links, c.labels(links))
	}
	if r.unknown = err; err == nil && b.Key != noProject {
		c.project, r.project = b.Key, b.Key
	}
	return r
}

// Temporary reports whether the folder om runs in is a temporary place, which has a store of
// its own and no candidate.
func (r *Records) Temporary() bool { return r.c.place.key != "" }

// Candidates are the skills worth drafting now, whichever place they bear on.
func (r *Records) Candidates(scope string) []Candidate {
	// An explicitly project-only draft cannot rely on a group's count.
	return r.c.candidates(r.g, strings.HasPrefix(scope, "project:"))
}

// Stands reports whether the store holds the record or conclusion id, and whether it still
// stands.
func (r *Records) Stands(id string) (held, stands bool) { return r.c.stands(id) }

// An Evidence is what a draft rests on: the IDs of records and conclusions, and of the
// records how many there are, are verified, and failed or were corrected.
type Evidence struct {
	IDs                      []string
	Records, Verified, Wrong int
}

// add adds each of records to e once, and its conclusions.
func (e *Evidence) add(records []tally, conclusions ...*doc) {
	for _, r := range records {
		if slices.Contains(e.IDs, r.d.id) {
			continue
		}
		e.IDs, e.Records = append(e.IDs, r.d.id), e.Records+1
		if r.outcome == "verified" {
			e.Verified++
		} else if r.wrong() {
			e.Wrong++
		}
	}
	for _, d := range conclusions {
		if !slices.Contains(e.IDs, d.id) {
			e.IDs = append(e.IDs, d.id)
		}
	}
}

// Add adds what more holds to e, each ID once.
func (e *Evidence) Add(more Evidence) {
	for _, id := range more.IDs {
		if !slices.Contains(e.IDs, id) {
			e.IDs = append(e.IDs, id)
		}
	}
	e.Records, e.Verified, e.Wrong = e.Records+more.Records, e.Verified+more.Verified, e.Wrong+more.Wrong
}

// Workload keeps the latest records and a verified example per member.
// Group evidence must be independent of the folder that requested it.
func (r *Records) Workload(w, scope string) Evidence {
	covers := r.c.scopes()
	group := strings.HasPrefix(scope, "group:")
	count := map[string]int{}
	verified := map[string]bool{}
	var newest []tally
	for _, n := range slices.Backward(after(r.c.counts(), r.g.Now.Add(-Window))) {
		if n.workload != w || !covers(scope, n.project()) {
			continue
		}
		bucket := ""
		if group {
			bucket = foldProject(n.project())
		}
		if count[bucket] >= EvidenceNewest && (n.outcome != "verified" || verified[bucket]) {
			continue
		}
		count[bucket]++
		if n.outcome == "verified" {
			verified[bucket] = true
		}
		newest = append(newest, n)
	}
	slices.Reverse(newest)
	var conclusions []*doc
	for _, d := range r.c.docs {
		if p := d.str("project"); d.folder == "knowledge" && live(d) && d.str("workload") == w && (p == "" && !group || covers(scope, p)) {
			conclusions = append(conclusions, d)
		}
	}
	var e Evidence
	e.add(newest, conclusions...)
	return e
}

// Update is the evidence of a new version of the skill s: the records that name it and its
// workloads' records within its scope, since approval. Moving a skill
// resets the prompt for more work, not the evidence for a later revision.
func (r *Records) Update(s Skill) Evidence {
	covers := r.c.scopes()
	var records []tally
	for _, n := range after(r.c.counts(), r.g.Now.Add(-Window)) {
		if n.at.After(s.Approved) && (n.skill == s.Name || n.workload != "" && slices.Contains(s.Workloads, n.workload) && covers(s.Scope, n.project())) {
			records = append(records, n)
		}
	}
	var e Evidence
	e.add(records)
	return e
}

// From is the evidence the person's own request names: each of ids a record or a conclusion
// that stands in this store.
func (r *Records) From(ids []string) (Evidence, error) {
	all := r.c.counts()
	var e Evidence
	for _, id := range ids {
		d := r.c.byID[id]
		switch {
		case d == nil || d.folder == "events":
			return e, fmt.Errorf("--from %s: no record or conclusion of that ID is kept here", printable(oneLine(id)))
		case d.folder == "knowledge" && live(d):
			e.add(nil, d)
		case d.folder == "records" && d.standing == "standing":
			if i := slices.IndexFunc(all, func(n tally) bool { return n.d == d }); i >= 0 {
				e.add(all[i : i+1])
			} else {
				e.add(nil, d)
			}
		default:
			return e, fmt.Errorf("--from %s no longer stands", id)
		}
	}
	return e, nil
}

// WorkloadName reports whether w has the form of a note's workload.
func WorkloadName(w string) bool { return workloadName.MatchString(w) }

// Day is t's date in this machine's time zone, as brief prints it.
func Day(t time.Time) string { return day(t) }
