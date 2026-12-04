package memory

import (
	"cmp"
	"fmt"
	"io"
	"path/filepath"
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
	Answers        = 20                  // the entries of a draft's --answers
	AnswerText     = 200                 // the characters of each text in one

	briefCandidates = 3 // the candidate lines brief prints
	briefWorkloads  = 8 // the workloads brief names
)

// A Grown is what om skills holds that candidates are counted against: the skills installed,
// the draft that waits, and what the person turned down. om memory reads none of it itself.
type Grown struct {
	Now      time.Time
	Unread   bool // it could not be read: nothing is a candidate
	Skills   []Skill
	Draft    string // the draft that waits, by name, or ""
	Again    bool   // it was brought up a second time
	Rejected []Rejection
}

// A Skill is an installed skill: the workloads and the records and conclusions its metadata
// names, when the version in use was approved, and whether it was grown from memory.
type Skill struct {
	Name               string
	Workloads, Sources []string
	Approved           time.Time
	Promoted           bool
}

// A Rejection is a draft, a candidate or a skill from memory the person turned down: of a
// workload or of a skill, with the conclusions that skill rested on which no longer stood.
type Rejection struct {
	Workload, Skill string
	At              time.Time
	Conclusions     []string
}

// The kinds of a Candidate.
const (
	New      = "new"      // a workload no skill covers
	Failures = "failures" // a skill from memory that went wrong
	More     = "records"  // a skill from memory one of whose workloads has new records
	Stale    = "stale"    // a skill from memory that rests on a conclusion which no longer stands
)

// A Candidate is a skill worth drafting now: a new one for Workload, or a new version of
// Skill. Count records since Since make it one, Verified and Wrong of them verified and
// failed or corrected; a stale one names the conclusion, Source. Here reports whether it
// bears on the place: brief lists no other.
type Candidate struct {
	Kind            string
	Workload, Skill string
	Count           int
	Since           time.Time
	Verified, Wrong int
	Source          string
	Here            bool
	newest          time.Time
}

// A tally is a standing note or experiment as a candidate counts it.
type tally struct {
	d                        *doc
	at                       time.Time
	workload, outcome, skill string
}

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
// over the standing records of the last 90 days against what om skills holds.
func (c *command) candidates(g Grown) []Candidate {
	if g.Unread {
		return nil
	}
	recent := after(c.counts(), g.Now.Add(-Window))
	of := func(keep func(tally) bool) []tally {
		var records []tally
		for _, r := range recent {
			if keep(r) {
				records = append(records, r)
			}
		}
		return records
	}
	// rejected is when the person last turned down the workload or the skill, and the
	// conclusions every such time names.
	rejected := func(workload, skill string) (at time.Time, conclusions []string) {
		for _, r := range g.Rejected {
			if r.Workload == workload && r.Skill == skill {
				conclusions = append(conclusions, r.Conclusions...)
				if r.At.After(at) {
					at = r.At
				}
			}
		}
		return at, conclusions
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
	covered := map[string]bool{}
	for _, s := range g.Skills {
		for _, w := range s.Workloads {
			covered[w] = true
		}
		if !s.Promoted {
			continue
		}
		last, turned := rejected("", s.Name)
		if wrong := of(func(r tally) bool { return r.skill == s.Name && r.wrong() && r.at.After(s.Approved) }); len(wrong) >= UpdateWrong && len(after(wrong, last)) >= UpdateWrong {
			n := made(Failures, "", s.Name, wrong, s.Approved)
			n.Here = len(of(func(r tally) bool { return r.skill == s.Name && c.holds(r.d) })) > 0
			found = append(found, n)
			continue
		}
		more := slices.IndexFunc(s.Workloads, func(w string) bool {
			records := of(func(r tally) bool { return r.workload == w && r.at.After(s.Approved) })
			return enough(records) && len(after(records, last)) >= NewRecords
		})
		if more >= 0 {
			w := s.Workloads[more]
			found = append(found, made(More, w, s.Name, of(func(r tally) bool { return r.workload == w && r.at.After(s.Approved) }), s.Approved))
			continue
		}
		for _, id := range s.Sources {
			if held, stands := c.stands(id); held && !stands && c.byID[id].folder == "knowledge" && !slices.Contains(turned, id) {
				found = append(found, Candidate{Kind: Stale, Skill: s.Name, Source: id, Here: c.holds(c.byID[id])})
				break
			}
		}
	}
	var fresh []Candidate
	for _, r := range recent {
		w := r.workload
		if w == "" || covered[w] {
			continue
		}
		covered[w] = true
		records := of(func(r tally) bool { return r.workload == w })
		if last, _ := rejected(w, ""); enough(records) && (last.IsZero() || len(after(records, last)) >= NewRecords) {
			fresh = append(fresh, made(New, w, "", records, records[0].at))
		}
	}
	slices.SortStableFunc(found, func(a, b Candidate) int { return cmp.Compare(a.Skill, b.Skill) })
	slices.SortStableFunc(fresh, func(a, b Candidate) int {
		return cmp.Or(b.newest.Compare(a.newest), cmp.Compare(a.Workload, b.Workload))
	})
	return append(found, fresh...)
}

// grownLines are brief's lines on skills: the draft that waits, until it was brought up a
// second time, else the candidates that bear on this place, at most three; then the place's
// newest workloads. A temporary place gets none.
func (c *command) grownLines() {
	if c.place.key != "" || c.grown == nil {
		return
	}
	guide := c.self + " memory guide skill"
	switch g := c.grown(); {
	case g.Unread:
	case g.Draft != "" && !g.Again:
		fmt.Fprintf(c.stdout, "The skill draft %s is saved and not yet installed: if this task is of its kind and the person is answering you, ask once more at its end, the last time (%s).\n", g.Draft, guide)
	case g.Draft != "":
	default:
		listed := 0
		for _, n := range c.candidates(g) {
			if !n.Here || listed == briefCandidates {
				continue
			}
			listed++
			switch n.Kind {
			case New:
				fmt.Fprintf(c.stdout, "A skill may be worth making for %s (%d records since %s, %d verified): if this task is of that kind and the person is answering you, %s says how to draft it and ask them once the task is done.\n", n.Workload, n.Count, day(n.Since), n.Verified, guide)
			case Failures:
				fmt.Fprintf(c.stdout, "The skill %s went wrong %d times since %s: if this task uses it, %s says how to propose a fix.\n", n.Skill, n.Count, day(n.Since), guide)
			case More:
				fmt.Fprintf(c.stdout, "The skill %s has %d more records of %s since %s: if this task uses it, %s says how to propose an update.\n", n.Skill, n.Count, n.Workload, day(n.Since), guide)
			case Stale:
				fmt.Fprintf(c.stdout, "The skill %s rests on %s, which no longer stands: if this task uses it, %s says how to propose a fix.\n", n.Skill, n.Source, guide)
			}
		}
	}
	var workloads []string
	for _, r := range slices.Backward(c.counts()) {
		if r.workload != "" && c.holds(r.d) && !slices.Contains(workloads, r.workload) && len(workloads) < briefWorkloads {
			workloads = append(workloads, r.workload)
		}
	}
	if len(workloads) > 0 {
		fmt.Fprintf(c.stdout, "workloads noted here: %s (reuse one when you note a task of that kind)\n", strings.Join(workloads, ", "))
	}
}

// Records are the person's store as om skills reads it, in the folder om runs in: the
// candidates, and what a draft rests on. It is the person's store in a temporary place too,
// where nothing is a candidate.
type Records struct {
	c *command
	g Grown
}

// Read reads the store in home for a command run in dir, against what om skills holds.
func Read(home, dir string, g Grown) *Records {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	c := &command{home: home, place: locate(dir, home), root: filepath.Join(home, ".openmachine", "memory")}
	c.load(nil, io.Discard)
	return &Records{c, g}
}

// Temporary reports whether the folder om runs in is a temporary place, which has a store of
// its own and no candidate.
func (r *Records) Temporary() bool { return r.c.place.key != "" }

// Candidates are the skills worth drafting now, whichever place they bear on.
func (r *Records) Candidates() []Candidate { return r.c.candidates(r.g) }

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

// Workload is the evidence of a workload: its 10 newest counted records, its newest verified
// one, and the live conclusions scoped to it.
func (r *Records) Workload(w string) Evidence {
	var records []tally
	for _, n := range after(r.c.counts(), r.g.Now.Add(-Window)) {
		if n.workload == w {
			records = append(records, n)
		}
	}
	newest := records[max(0, len(records)-EvidenceNewest):]
	for _, n := range slices.Backward(records[:len(records)-len(newest)]) {
		if n.outcome == "verified" && !slices.ContainsFunc(newest, func(n tally) bool { return n.outcome == "verified" }) {
			newest = append([]tally{n}, newest...)
		}
	}
	var e Evidence
	e.add(newest, r.scoped(w)...)
	return e
}

// scoped are the live conclusions scoped to the workload w.
func (r *Records) scoped(w string) []*doc {
	var conclusions []*doc
	for _, d := range r.c.docs {
		if d.folder == "knowledge" && live(d) && d.str("workload") == w {
			conclusions = append(conclusions, d)
		}
	}
	return conclusions
}

// Update is the evidence of a new version of the skill s: the records that name it and its
// workloads' records, since its version in use was approved, and the live conclusions that
// replaced its sources.
func (r *Records) Update(s Skill) Evidence {
	var records []tally
	for _, n := range after(r.c.counts(), r.g.Now.Add(-Window)) {
		if n.at.After(s.Approved) && (n.skill == s.Name || n.workload != "" && slices.Contains(s.Workloads, n.workload)) {
			records = append(records, n)
		}
	}
	// What replaced a source is followed until it stands.
	var conclusions []*doc
	seen := map[string]bool{}
	for next := slices.Clone(s.Sources); len(next) > 0; next = next[1:] {
		id := next[0]
		d := r.c.byID[id]
		if seen[id] || d == nil || d.folder != "knowledge" {
			continue
		}
		seen[id] = true
		if live(d) {
			if !slices.Contains(s.Sources, id) {
				conclusions = append(conclusions, d)
			}
			continue
		}
		for _, d := range r.c.docs {
			switch {
			case d.folder == "knowledge" && d.str("supersedes") == id:
				next = append(next, d.id)
			case d.folder == "events" && d.str("type") == "supersede" && d.str("target") == id:
				next = append(next, d.str("by"))
			}
		}
	}
	var e Evidence
	e.add(records, conclusions...)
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

// Of counts the workload w as a new candidate counts it, whether or not it is one.
func (r *Records) Of(w string) Candidate {
	n := Candidate{Kind: New, Workload: w}
	for _, t := range after(r.c.counts(), r.g.Now.Add(-Window)) {
		if t.workload != w {
			continue
		}
		if n.Count++; n.Count == 1 {
			n.Since = t.at
		}
		if t.outcome == "verified" {
			n.Verified++
		} else if t.wrong() {
			n.Wrong++
		}
	}
	return n
}

// Day is t's date in this machine's time zone, as brief prints it.
func Day(t time.Time) string { return day(t) }
