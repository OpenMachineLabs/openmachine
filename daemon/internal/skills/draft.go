package skills

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// The keys of a SKILL.md's metadata that om sets in a skill grown from memory: the workloads
// it covers, and the records and conclusions it rests on, each a list with commas; and its
// scope, left out for every project. The scope is part of the version, so it syncs with it.
const (
	workloadKey = "openmachine-workload"
	sourcesKey  = "openmachine-sources"
	scopeKey    = "openmachine-scope"
)

// noCandidate refuses a draft nothing proposes.
func noCandidate(why string) *refusal { return &refusal{text: "no candidate yet: " + why} }

// target is what d would make: a new version of a skill, else a skill for a workload, the
// first it names.
func (d *draft) target() (workload, skill string) {
	if d.Update != nil {
		return "", *d.Update
	} else if len(d.workloads) > 0 {
		return d.workloads[0], ""
	}
	return "", ""
}

// same reports whether d is a draft for what a new draft would make: that skill, that
// workload, or, for one the person asked for from records alone, that name.
func (d *draft) same(workload, skill, name string) bool {
	w, s := d.target()
	return w == workload && s == skill && (w != "" || s != "" || d.name == name)
}

// turned is d as a rejection records it.
func (d *draft) turned() rejection {
	r := rejection{Name: d.name}
	if r.Workload, r.Skill = d.target(); r.Workload != "" {
		r.Scope = d.scope
	}
	return r
}

// expired is when d's 14 days ended, and whether they have: an unanswered draft counts as
// rejected.
func (d *draft) expired(now time.Time) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, d.At)
	if err != nil {
		return at, false
	}
	return at.Add(memory.DraftWait), !now.Before(at.Add(memory.DraftWait))
}

// listed are the values of a metadata key that holds a list with commas.
func listed(value string) []string {
	var values []string
	for _, v := range strings.Split(value, ",") {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(values, v) {
			values = append(values, v)
		}
	}
	return values
}

// Grown reads what candidates are counted against from the store in home, for om memory
// brief: the installed skills, the draft that waits and what the person turned down. A lock
// or a list of rejections it cannot read, or a lost lock, leaves nothing a candidate.
func Grown(home string, now time.Time) memory.Grown {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	s := newStore(home)
	l, state := readLock(s.lockFile())
	if state != lockFine || s.lost(l) {
		return memory.Grown{Now: now, Unread: true}
	}
	return s.grown(l, now)
}

func (s *store) grown(l *lock, now time.Time) memory.Grown {
	g := memory.Grown{Now: now}
	for _, k := range slices.Sorted(maps.Keys(l.Skills)) {
		name, _ := keyed(k)
		e := l.Skills[k]
		if e.Digest == nil {
			continue
		}
		installed := memory.Skill{Name: name, Promoted: e.Source.Type == "promoted", Active: !e.Off && !e.stopped()}
		if e.Approved != nil {
			installed.Approved, _ = time.Parse(time.RFC3339, e.Approved.At)
		}
		if i := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == *e.Digest }); i >= 0 {
			installed.Used, _ = time.Parse(time.RFC3339, e.Versions[i].At)
		}
		if moved, _ := time.Parse(time.RFC3339, e.ScopeAt); moved.After(installed.Used) {
			installed.Used = moved
		}
		installed.Edited = func() bool { return s.altered(name, *e.Digest) }
		var f *front
		if installed.Promoted || e.Scope != "" {
			f = s.promoted(name, *e.Digest)
		} else if data, err := readLimited(filepath.Join(s.kept(name, *e.Digest), skillFile), maxFile); err == nil {
			f, _ = frontMatter(data)
		}
		installed.Scope = e.audience(f)
		if f != nil {
			installed.Description = f.description
			installed.Workloads, installed.Sources = listed(f.metadata[workloadKey]), listed(f.metadata[sourcesKey])
		} else if installed.Promoted || e.Scope != "" {
			installed.Active = false
			// What a skill from memory covers is unknown without its file.
			g.Unread = true
		}
		g.Skills = append(g.Skills, installed)
	}
	rejected, ok := s.rejections()
	g.Unread = g.Unread || !ok
	for _, r := range rejected {
		at, _ := time.Parse(time.RFC3339, r.At)
		g.Rejected = append(g.Rejected, memory.Rejection{Workload: r.Workload, Skill: r.Skill, Scope: r.Scope, At: at})
	}
	if d, err := s.pending(); err != nil {
		g.Unread = true
	} else if d != nil {
		if end, over := d.expired(now); over {
			for _, r := range d.turned().projects(d.Members) {
				g.Rejected = append(g.Rejected, memory.Rejection{Workload: r.Workload, Skill: r.Skill, Scope: r.Scope, At: end})
			}
		} else {
			g.Draft, g.DraftScope = d.name, d.scope
		}
	}
	return g
}

// Keep a refusal with the projects that were shown to the person, even
// if those projects move to another group later.
func (r rejection) projects(members []string) []rejection {
	if r.Workload == "" || len(members) == 0 {
		return []rejection{r}
	}
	var out []rejection
	for _, project := range members {
		r.Scope = memory.ScopeOf(project)
		out = append(out, r)
	}
	return out
}

// expire records a draft unanswered for 14 days as rejected, and deletes it. Where it
// cannot write, as in a restricted session, the draft stays and brief still counts it so.
func (c *command) expire() {
	d, err := c.pending()
	if err != nil || d == nil || d.broken != "" {
		return
	}
	end, over := d.expired(c.sys.Now())
	if !over {
		return
	}
	turned := d.turned()
	turned.Reason, turned.At = "unanswered", stamp(end)
	c.turnDown(d, turned.projects(d.Members)...)
}

// A measured is a draft that passed its checks: the SKILL.md approve would install, its
// version, its size, and what is remarked on.
type measured struct {
	v                      *version
	final                  []byte
	lines, steps, pitfalls int
	changed                int               // with an update, the lines that differ from the version in use
	fewer, rewrite         bool              // with an update: a step or pitfall is gone; over half its lines are
	candidate              *memory.Candidate // what proposes it, nil when only the person asked
}

var (
	// The sections every draft has.
	sections = []string{"## When to use", "## Steps", "## Known pitfalls", "## How to check"}
	itemForm = regexp.MustCompile(`^(\d+[.)]|[-*+])\s+\S`)
	// A date, and the words of a story of what happened: a skill says how, not when. A date in
	// code, a fenced block or a code span, is a value the task needs, such as an API version.
	dated    = regexp.MustCompile(`\b(19|20)\d{2}[-/]\d{1,2}[-/]\d{1,2}\b|(19|20)\d{2}\s*年\s*\d{1,2}\s*月`)
	narrated = regexp.MustCompile(`(?i)(\bthis time|\bI tried|\bwe tried)([^-\w]|$)|(这次|我试了)`)
	fence    = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	span     = regexp.MustCompile("``.*?``|`[^`]*`")
	// Steps written in a description.
	stepped = regexp.MustCompile(`(?i)(^|\s)1[.)]\s|\bfirst\b.*\bthen\b|先.*再`)
	omLine  = regexp.MustCompile(`^\s*` + workloadKey + `:|^\s*` + sourcesKey + `:|^\s*` + scopeKey + `:`)
)

// section returns the lines under heading, up to the next heading of its level or above, and
// whether the heading is there.
func section(lines []string, heading string) ([]string, bool) {
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimRight(l, " \t") == heading })
	if i < 0 {
		return nil, false
	}
	rest := lines[i+1:]
	end := slices.IndexFunc(rest, func(l string) bool { return strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "# ") })
	if end < 0 {
		end = len(rest)
	}
	return rest[:end], true
}

// items counts what a section lists: its list items, or with none its lines of text.
func items(lines []string) int {
	inList, plain := 0, 0
	for _, l := range lines {
		if itemForm.MatchString(l) {
			inList++
		} else if strings.TrimSpace(l) != "" {
			plain++
		}
	}
	if inList > 0 {
		return inList
	}
	return plain
}

// split is a SKILL.md's lines, a last line end being no line of its own.
func split(text []byte) []string {
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n"), "\n")
}

// examine is every check of a draft d, naming the line or the part missing, and returns its
// SKILL.md with the keys om sets, measured. With the records r and what om skill holds g, for
// draft, it checks what d rests on and sets the keys. Without, for approve, it checks the
// saved text again: what it rests on was checked when it was saved.
func (c *command) examine(d *draft, l *lock, r *memory.Records, g memory.Grown) (*measured, error) {
	saved := r == nil
	_, update := d.target()
	if update != "" {
		if err := c.known(l, update); err != nil {
			return nil, err
		}
		if e := l.Skills[key(update)]; e.Digest == nil || e.Source.Type != "promoted" {
			return nil, &refusal{name: update, text: update + " is not a skill from memory: an imported skill updates from its source"}
		}
	}
	m := &measured{}
	var evidence memory.Evidence
	var updated *memory.Skill
	if !saved {
		var err error
		if updated, evidence, err = c.rests(d, m, r, g); err != nil {
			return nil, err
		}
	}
	v, refused := check("", []file{{path: skillFile, data: d.text}})
	if refused != nil {
		return nil, refused
	}
	switch e := l.Skills[key(v.name)]; {
	case update != "" && v.name != update:
		return nil, &refusal{name: v.name, text: "the name in SKILL.md must be " + update + ", the skill this updates"}
	case update == "" && e != nil && e.Source.Type == "promoted":
		if scope := c.scope(v.name, e); scope != "" && scope != d.scope {
			return nil, &refusal{name: v.name, text: v.name + " is already a skill for " + memory.Audience(scope) + ". Choose another name in SKILL.md."}
		}
		return nil, &refusal{name: v.name, text: "a skill named " + v.name + " is installed: draft its new version with --update " + v.name}
	case update == "" && e != nil:
		return nil, &refusal{name: v.name, text: "a skill named " + v.name + " is installed: an imported skill updates from its source"}
	}
	for _, key := range slices.Sorted(maps.Keys(v.metadata)) {
		if strings.HasPrefix(key, "openmachine-") && !(saved && (key == workloadKey || key == sourcesKey || key == scopeKey)) {
			return nil, &refusal{text: "metadata holds " + shown(key) + ": om sets the openmachine- keys itself; take it out"}
		}
	}
	if _, set := v.metadata[sourcesKey]; saved && !set {
		return nil, &refusal{text: "the saved draft lacks " + sourcesKey + ", which om set: save it again with draft"}
	}
	lines := split(d.text)
	for _, heading := range sections {
		if _, ok := section(lines, heading); !ok {
			return nil, &refusal{text: "SKILL.md has no section " + heading}
		}
	}
	open, opened := "", 0 // the fence of the code block a line is in, and the line it opened on
	for n, line := range lines {
		if saved && omLine.MatchString(line) {
			continue // om set it
		}
		prose := ""
		f := fence.FindStringSubmatch(line)
		switch {
		case open == "" && f != nil && !(f[1][0] == '`' && strings.Contains(line[len(f[0]):], "`")):
			open, opened = f[1], n+1
		case open != "" && f != nil && f[1][0] == open[0] && len(f[1]) >= len(open) && strings.TrimSpace(line[len(f[0]):]) == "":
			open = ""
		case open == "":
			prose = span.ReplaceAllString(line, "")
		}
		if dated.MatchString(prose) {
			return nil, fmt.Errorf("SKILL.md line %d holds a date: a skill says how to do the task, not when it was done", n+1)
		} else if told := narrated.FindStringSubmatch(line); told != nil {
			return nil, fmt.Errorf("SKILL.md line %d tells what happened (%q): write the step, not the story", n+1, told[1]+told[3])
		}
	}
	if open != "" {
		return nil, fmt.Errorf("SKILL.md line %d opens a code block that never closes", opened)
	}
	if len(v.findings) > 0 {
		f := v.findings[0]
		return nil, fmt.Errorf("SKILL.md line %d has a %s finding: take it out; a draft may have none", f.Line, f.Rule)
	}
	steps, _ := section(lines, "## Steps")
	pitfalls, _ := section(lines, "## Known pitfalls")
	m.steps, m.pitfalls = items(steps), items(pitfalls)
	m.v, m.final = v, d.text
	if !saved {
		switch {
		case evidence.Verified == 0:
			return nil, errors.New("no verified record yet: check the task worked, then note it")
		case evidence.Wrong > 0 && m.pitfalls == 0:
			return nil, errors.New("## Known pitfalls is empty, and a record of this failed or was corrected: say what goes wrong")
		}
		workload, sources := strings.Join(d.workloads, ","), evidence.IDs
		if updated != nil {
			workload, sources = strings.Join(updated.Workloads, ","), nil
			for _, id := range append(slices.Clone(updated.Sources), evidence.IDs...) {
				if held, stands := r.Stands(id); (!held || stands) && !slices.Contains(sources, id) {
					sources = append(sources, id)
				}
			}
		}
		var ok bool
		if m.final, ok = stamped(d.text, [2]string{workloadKey, workload}, [2]string{sourcesKey, strings.Join(sources, ",")}, [2]string{scopeKey, d.scope}); !ok {
			return nil, errors.New("om cannot set the metadata of this SKILL.md: write metadata as key: value lines")
		}
		if m.v, refused = check("", []file{{path: skillFile, data: m.final}}); refused != nil {
			return nil, refused
		}
	}
	if m.lines = len(split(m.final)); m.lines > memory.DraftLines {
		return nil, fmt.Errorf("SKILL.md has %d lines: at most %d", m.lines, memory.DraftLines)
	}
	if update != "" {
		in := c.inUse(update, l)
		if in == nil {
			return nil, &refusal{name: update, text: "The files of " + update + " are gone from this machine."}
		}
		old := split(in)
		before, _ := section(old, "## Steps")
		traps, _ := section(old, "## Known pitfalls")
		m.fewer = items(before) > m.steps || items(traps) > m.pitfalls
		removed := 0
		for _, line := range against(in, m.final) {
			if m.changed++; strings.HasPrefix(line, "-") {
				removed++
			}
		}
		// A rewrite drops over half the lines the person approved, the keys om set aside.
		m.rewrite = removed*2 > len(slices.DeleteFunc(old, omLine.MatchString))
	}
	return m, nil
}

// rests checks what the new draft d rests on, for draft: the candidate that proposes it, set
// in m, nil when only the person asked; the skill it updates; and the records and conclusions.
// It sets d's scope: the skill's it updates, the one given, or the one those come from.
func (c *command) rests(d *draft, m *measured, r *memory.Records, g memory.Grown) (*memory.Skill, memory.Evidence, error) {
	var evidence memory.Evidence
	switch {
	case r.Temporary():
		return nil, evidence, &refusal{text: "this is a temporary folder: run it in the project's folder"}
	case g.Unread:
		return nil, evidence, noCandidate("the skills and rejections on this machine cannot all be read")
	}
	candidates := r.Candidates(d.given)
	if _, update := d.target(); update != "" {
		// grown lists every skill of the lock that has files, so the one examine checked is here.
		updated := &g.Skills[slices.IndexFunc(g.Skills, func(s memory.Skill) bool { return s.Name == update })]
		if j := slices.IndexFunc(candidates, func(n memory.Candidate) bool { return n.Skill == update }); j >= 0 {
			m.candidate = &candidates[j]
		} else if !d.Asked {
			return nil, evidence, noCandidate("nothing proposes a new version of " + update)
		}
		d.scope, evidence = updated.Scope, r.Update(*updated)
		if d.Asked {
			from := slices.Clone(d.From)
			// A change the person asks for still rests on the records the skill was approved on.
			for _, id := range updated.Sources {
				if held, stands := r.Stands(id); held && stands && !strings.HasPrefix(id, "K-") {
					from = append(from, id)
				}
			}
			more, err := r.From(from)
			if err != nil {
				return nil, evidence, err
			}
			evidence.Add(more)
		}
		return updated, evidence, nil
	}
	// The records of its workloads are the scope's, the folder's project unless one is given.
	var err error
	if d.given != "" {
		d.scope, err = r.Scope(d.given)
	} else {
		var project string
		project, err = r.Project()
		if d.scope = memory.ScopeOf(project); err == nil && project == "" && !d.Asked {
			err = noProject
		}
	}
	if err != nil {
		return nil, evidence, err
	}
	for i, w := range d.workloads {
		if !memory.WorkloadName(w) {
			return nil, evidence, &refusal{text: "workload " + shown(w) + " must be 1 to 64 of a-z, 0-9, _ and -"}
		}
		learn := d.scope
		if !d.Asked && d.given == "" && i == 0 {
			for _, n := range candidates {
				if n.Kind == memory.New && n.Workload == w && n.Here && n.Group != "" {
					learn = "group:" + n.Group
					break
				}
			}
		}
		records := r.Workload(w, learn)
		if i > 0 && records.Records == 0 {
			return nil, evidence, &refusal{text: "the workload " + w + " has no record: leave it out"}
		}
		evidence.Add(records)
	}
	if d.Asked {
		more, err := r.From(d.From)
		if err != nil {
			return nil, evidence, err
		}
		evidence.Add(more)
		if d.given == "" {
			if d.scope = r.Default(evidence); d.scope == "" {
				return nil, evidence, &refusal{text: "this folder has no project, and the records are not all one project's: name who the skill is for with --scope project:KEY, group:NAME or all"}
			}
		}
	}
	for i, w := range d.workloads {
		// Prefer a skill from memory in this scope. Only it can take --update.
		by, promoted := "", false
		for _, s := range g.Skills {
			if !slices.Contains(s.Workloads, w) || !r.Includes(s.Scope, d.scope) {
				continue
			}
			if by == "" || s.Promoted {
				by, promoted = s.Name, s.Promoted
			}
			if promoted {
				break
			}
		}
		j := slices.IndexFunc(candidates, func(n memory.Candidate) bool {
			return n.Kind == memory.New && n.Workload == w && (strings.EqualFold(memory.ScopeOf(n.Project), d.scope) || n.Share && d.scope == "group:"+n.Group)
		})
		switch {
		case !d.Asked && i > 0 && strings.HasPrefix(d.scope, "group:") && j < 0:
			return nil, evidence, noCandidate(w + " has not been verified across the group")
		case by != "" && i == 0 && !promoted:
			return nil, evidence, &refusal{text: "the skill " + by + " covers " + w + ": use it as it is; only a skill from memory takes a new version from a draft"}
		case by != "" && i == 0 && d.Asked:
			return nil, evidence, &refusal{text: "the skill " + by + " covers " + w + ": use --update " + by + " --asked"}
		case by != "" && i == 0:
			return nil, evidence, noCandidate("the skill " + by + " covers " + w + ": draft its new version with --update " + by)
		case by != "":
			return nil, evidence, &refusal{text: "the skill " + by + " covers the workload " + w + ": leave it out"}
		case i == 0 && j >= 0:
			m.candidate = &candidates[j]
		case i == 0 && !d.Asked:
			return nil, evidence, noCandidate(w + " needs more records for a skill")
		}
	}
	return nil, evidence, nil
}

// inUse is the SKILL.md of the version of name in use, nil when its files are gone.
func (c *command) inUse(name string, l *lock) []byte {
	if e := l.Skills[key(name)]; e != nil && e.Digest != nil {
		if v := c.version(name, *e.Digest); v != nil && v.file(skillFile) != nil {
			return v.file(skillFile).data
		}
	}
	return nil
}

// against is how the SKILL.md text differs from old, the keys om sets aside: the lines gone,
// each after "-", and those added, each after "+"; nil without old.
func against(old, text []byte) []string {
	if old == nil {
		return nil
	}
	own := func(text []byte) []string { return slices.DeleteFunc(split(text), omLine.MatchString) }
	return diff(own(old), own(text))
}

// stamped is the SKILL.md data with each key om sets in its metadata at the value given, or
// without it for "", and whether it could be written so: nothing else of the file changes but
// its line ends, which become \n. om adds the keys under a metadata: line, or adds that line.
func stamped(data []byte, set ...[2]string) ([]byte, bool) {
	before, wrong := frontMatter(data)
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	rest, _ := strings.CutPrefix(text, "---\n")
	end := strings.Index("\n"+rest, "\n---\n")
	if wrong != "" || end < 0 {
		return nil, false
	}
	keys, want := maps.Clone(before.keys), maps.Clone(before.metadata)
	keys["metadata"] = true
	lines := strings.SplitAfter(rest[:end], "\n")
	for _, kv := range set {
		if _, held := want[kv[0]]; held {
			lines = slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimLeft(l, " "), kv[0]+":") })
		}
		if delete(want, kv[0]); kv[1] != "" {
			want[kv[0]] = kv[1]
		}
	}
	at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "metadata:") })
	switch {
	case at < 0:
		lines, at = append(lines, "metadata:\n"), len(lines)
	case strings.TrimSpace(lines[at][len("metadata:"):]) != "":
		return nil, false
	}
	// The keys take the indent of the metadata already there.
	indent := "  "
	if next := slices.IndexFunc(lines[at+1:], func(l string) bool { return strings.TrimSpace(l) != "" }); next >= 0 {
		if l := lines[at+1+next]; l[0] == ' ' {
			indent = l[:len(l)-len(strings.TrimLeft(l, " "))]
		}
	}
	for _, kv := range set {
		if kv[1] != "" {
			lines[at] += indent + kv[0] + ": " + strconv.Quote(kv[1]) + "\n"
		}
	}
	out := []byte("---\n" + strings.Join(lines, "") + rest[end:])
	// What was set is what a reader finds, and nothing else of the front matter changed.
	after, wrong := frontMatter(out)
	return out, wrong == "" && after.name == before.name && after.description == before.description && maps.Equal(after.keys, keys) && maps.Equal(after.metadata, want)
}

// draft is om skill draft: a SKILL.md an agent wrote from the records of a kind of task,
// checked and saved in drafts/ for the person's answer. It writes nothing else.
func (c *command) draft(path string, workloads []string, update, reason, scope string, asked bool, from []string) error {
	text, err := readLimited(path, maxFile)
	if err != nil {
		return fmt.Errorf("cannot read %s: %s", shown(path), cause(err))
	}
	in := &draft{text: text, workloads: workloads, given: scope, waiting: waiting{Asked: asked, From: append([]string{}, from...), Reason: reason}}
	if update != "" {
		in.Update = &update
	}
	workload, name := "", ""
	if f, wrong := frontMatter(text); wrong == "" {
		name = f.name
	}
	if update == "" && len(workloads) > 0 {
		workload = workloads[0]
	}
	var d draft
	var m *measured
	for {
		prior, err := c.pending()
		if err != nil {
			return err
		}
		if prior != nil && !prior.same(workload, update, name) {
			return &refusal{name: prior.name, text: "the draft " + prior.name + " waits: approve or reject it first"}
		}
		// Read after what waits: a draft approve deleted is a skill installed.
		l, err := c.current()
		if err != nil {
			return err
		}
		g := c.grown(l, c.sys.Now())
		records := memory.Read(c.home, c.dir, g)
		if m, err = c.examine(in, l, records, g); err != nil {
			return err
		} else if prior != nil && prior.broken == "" && update == "" && prior.scope != in.scope && (prior.scope != "" || prior.Asked) &&
			!(prior.name == name && strings.HasPrefix(prior.scope, "group:") && strings.HasPrefix(in.scope, "project:") && slices.Contains(prior.Members, strings.TrimPrefix(in.scope, "project:"))) {
			// One with no scope that nobody asked for is an earlier om's: it is replaced.
			return &refusal{name: prior.name, text: "the draft " + prior.name + " waits, for " + memory.Audience(prior.scope) + ": approve or reject it first"}
		}
		d = *in
		if update != "" {
			d.Base = *l.Skills[key(update)].Digest
		}
		d.Members = records.Members(d.scope)
		if strings.HasPrefix(d.scope, "group:") && len(d.Members) == 0 {
			return &refusal{text: "cannot verify the group members. Check om memory groups"}
		}
		d.name, d.text, d.At = m.v.name, m.final, stamp(c.sys.Now())
		if prior != nil && prior.broken == "" {
			d.At = prior.At // a draft that replaces another keeps its 14 days
		}
		// Another draft saved meanwhile is read as any that waits: this one is checked again.
		if err := c.save(&d, prior); err != errMoved {
			if err != nil {
				return err
			}
			break
		}
	}
	c.remarks(&d, m)
	fmt.Fprintf(c.stdout, "draft %s saved: version %s, %s, %s, %s. Try it, then ask once, at the end of your final message:\n", d.name, short(m.v.digest, 16),
		plural(m.lines, "line"), plural(m.steps, "step"), plural(m.pitfalls, "pitfall"))
	c.question(&d, m)
	return nil
}

// remarks prints what the person turned down before for what d would make, and what of d is
// worth a second look.
func (c *command) remarks(d *draft, m *measured) {
	rejected, _ := c.rejections()
	workload, skill := d.target()
	for _, r := range slices.Backward(rejected) {
		if r.Scope != "" && r.Scope != d.scope && !slices.ContainsFunc(d.Members, func(p string) bool { return memory.ScopeOf(p) == r.Scope }) {
			continue
		}
		if at, err := time.Parse(time.RFC3339, r.At); err == nil && (workload != "" || skill != "") && r.Workload == workload && r.Skill == skill {
			reason := r.Reason
			if reason == "" {
				reason = "no reason given"
			}
			fmt.Fprintf(c.stdout, "rejected before (%s): %s\n", memory.Day(at), shown(reason))
			break
		}
	}
	if m.lines > memory.DraftAim {
		fmt.Fprintf(c.stdout, "remark: %d lines; aim for %d\n", m.lines, memory.DraftAim)
	}
	if stepped.MatchString(m.v.description) {
		fmt.Fprintln(c.stdout, "remark: steps belong under Steps, not in the description")
	}
	if m.fewer && d.Reason == "" {
		fmt.Fprintln(c.stdout, "remark: a pitfall or step is removed; say why with --reason")
	}
	if m.rewrite {
		fmt.Fprintln(c.stdout, "remark: this looks like a rewrite")
	}
}

func (d *draft) audience() string {
	who := memory.Audience(d.scope)
	if len(d.Members) > 0 {
		who += " (" + shown(strings.Join(d.Members, ", ")) + ")"
	}
	return who
}

// question prints the one question to ask the person about d, its three options, and the
// command their yes runs.
func (c *command) question(d *draft, m *measured) {
	change := plural(m.changed, "line") + " change"
	if m.changed == 1 {
		change += "s"
	}
	n := m.candidate
	who := d.audience()
	switch {
	case d.Update != nil && d.Asked:
		fmt.Fprintf(c.stdout, "  Use the new version of %q for %s, as you asked? %s.\n", d.name, who, change)
	case d.Update != nil && n.Kind == memory.Failures:
		fmt.Fprintf(c.stdout, "  Use the new version of %q for %s? It went wrong %d times; %s.\n", d.name, who, n.Count, change)
	case d.Update != nil:
		fmt.Fprintf(c.stdout, "  Use the new version of %q for %s? %d more records of %s since %s; %s.\n", d.name, who, n.Count, n.Workload, memory.Day(n.Since), change)
	case d.Asked:
		fmt.Fprintf(c.stdout, "  Make %q a skill for %s, as you asked?\n", d.name, who)
	default:
		where := ""
		if n.Group != "" && !strings.HasPrefix(d.scope, "group:") {
			where = fmt.Sprintf(" across group:%s (%d in %s)", n.Group, n.Local, shown(n.Project))
		}
		fmt.Fprintf(c.stdout, "  Make %q a skill for %s? Done %d times%s since %s; %d went wrong.\n", d.name, who, n.Count, where, memory.Day(n.Since), n.Wrong)
	}
	fmt.Fprintln(c.stdout, "options: install; show me a summary first; I want to change it together")
	fmt.Fprintf(c.stdout, "install: %s skill approve %s --version %s --author PERSON", c.self, d.name, short(m.v.digest, 16))
	if len(d.Members) > 0 {
		fmt.Fprint(c.stdout, " --members "+word(strings.Join(d.Members, ",")))
	}
	fmt.Fprintln(c.stdout)
	if len(d.Members) > 0 && d.Update == nil {
		fmt.Fprintln(c.stdout, "for a project only, replace --members and its list with --scope project:KEY")
	} else if d.scope != "" && d.Update == nil {
		fmt.Fprintln(c.stdout, "only if they want it wider: review om memory groups and add --scope group:NAME --members KEY1,KEY2, or --scope all for every project")
	}
}

// approve is om skill approve: the saved draft, its text checked again, installed on this
// machine as approved from a draft by author, and the draft deleted. version is the ID draft
// printed, which the saved draft must still have; scope, the one the person chose instead of
// the draft's, "" for none.
func (c *command) approve(name, version, author, scope string) error {
	if err := c.writable(); err != nil {
		return err
	}
	d, err := c.pending()
	switch {
	case err != nil:
		return err
	case d == nil || d.name != name:
		return &refusal{name: name, text: "no draft waits as " + shown(name)}
	case d.broken != "":
		return &refusal{name: name, text: "the draft " + name + " cannot be used: " + d.broken + ". Save it again with draft, or reject it"}
	case !versionForm.MatchString(version):
		return shortVersion
	case !strings.HasPrefix(id(identify([]file{{path: skillFile, data: d.text}})), version):
		return &refusal{name: name, text: "The draft " + name + " is no longer version " + version + ". Save it again with draft, and ask about the version that prints."}
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	m, err := c.examine(d, l, nil, memory.Grown{})
	if err == nil && m.v.name != name {
		err = &refusal{name: name, text: "the draft " + name + " holds a skill named " + m.v.name + ": save it again with draft"}
	}
	if err != nil {
		return err
	}
	var members []string
	if d.Update != nil && c.scope(name, l.Skills[key(name)]) != d.scope {
		return &refusal{name: name, text: "The scope of " + name + " changed since the draft. Save it again with draft, and ask about the version that prints."}
	}
	if scope != "" {
		to, err := memory.Read(c.home, c.dir, memory.Grown{}).Scope(scope)
		if err != nil {
			return err
		} else if d.Update != nil && to != d.scope {
			return &refusal{name: name, text: "this update keeps its scope. To change it separately, use " + c.self + " skill scope " + name + " SCOPE"}
		} else if d.Update == nil {
			if m.v, err = scoped(m.v, to); err != nil {
				return err
			}
		}
	}
	target := m.v.metadata[scopeKey]
	if strings.HasPrefix(target, "group:") {
		members = memory.Read(c.home, c.dir, memory.Grown{}).Members(target)
		if len(members) == 0 {
			return &refusal{name: name, text: "cannot verify the group members. Check om memory groups"}
		}
		if target == d.scope {
			if !slices.Equal(members, d.Members) {
				return &refusal{name: name, text: "the group changed or cannot be verified. Save the draft again and confirm its audience"}
			}
		}
		if len(c.members) == 0 {
			return &refusal{name: name, text: "review the current and future audience of " + target + " and confirm its current projects with --members " + word(strings.Join(members, ","))}
		}
		if c.members[0] != strings.Join(members, ",") {
			return &refusal{name: name, text: "the group changed. Confirm the current members with om memory groups"}
		}
	} else if len(c.members) > 0 {
		return errUsage
	}
	// The draft records the audience the person approved. Keep their
	// personal choice out of the version other people can receive.
	if e := l.Skills[key(name)]; d.Update != nil && e.Scope != "" {
		f := c.promoted(name, *e.Digest)
		if f == nil {
			return &refusal{name: name, text: "cannot read the skill in use"}
		}
		if m.v, err = scoped(m.v, f.metadata[scopeKey]); err != nil {
			return err
		}
	}
	from := source{Type: "promoted"}
	m.v.source = from
	entry := l.Skills[key(name)]
	report, err := c.install(&proposal{group: target, members: members, name: name, v: m.v, was: decided(entry),
		source: &from, flags: []finding{}, via: "draft", by: &author, manual: d.Update != nil && d.Base != *entry.Digest})
	if err != nil {
		return err
	}
	err = c.clearDraft(d)
	c.outcome("installed", name, report)
	failed := c.complain(report)
	if err != nil {
		fmt.Fprintf(c.stderr, "om: the draft %s stays: %v\n", name, err)
		failed = true
	}
	return c.said(failed)
}

// noProject refuses what is one project's in a folder of none.
var noProject = &refusal{text: "this folder has no project yet: run it in the project's folder, or name it with --scope project:KEY"}

// reject is om skill reject: the person wants no skill for a workload, or not this draft, or
// no new version of a skill from memory. It deletes the draft it names, if one is saved, and
// records the rejection; it writes only drafts/. A workload is turned down in scope, the
// folder's project for "".
func (c *command) reject(name, workload, scope, author, reason string) error {
	l, err := c.current()
	if err != nil {
		return err
	}
	turned := rejection{Workload: workload, Name: name, Reason: reason, Author: author, At: stamp(c.sys.Now())}
	d, err := c.pending()
	if err != nil {
		return err
	}
	var gone *draft
	var members []string
	if workload != "" {
		if !memory.WorkloadName(workload) {
			return &refusal{text: "workload " + shown(workload) + " must be 1 to 64 of a-z, 0-9, _ and -"}
		}
		r := memory.Read(c.home, c.dir, memory.Grown{})
		if scope != "" {
			turned.Scope, err = r.Scope(scope)
			members = r.Members(turned.Scope)
		} else if project, unknown := r.Project(); unknown != nil {
			err = unknown
		} else if project == "" {
			err = noProject
		} else {
			turned.Scope = memory.ScopeOf(project)
		}
		if err != nil {
			return err
		}
		if d != nil && d.same(workload, "", "") && (r.Includes(turned.Scope, d.scope) || r.Includes(d.scope, turned.Scope)) {
			gone, turned.Name = d, d.name
		}
	} else if d != nil && d.name == name {
		gone, turned = d, d.turned()
		members = d.Members
		turned.Reason, turned.Author, turned.At = reason, author, stamp(c.sys.Now())
	} else if e := l.Skills[key(name)]; e != nil && e.Digest != nil && e.Source.Type == "promoted" {
		turned.Skill = name
	} else {
		return &refusal{name: name, text: "no draft waits as " + shown(name) + ", and no skill from memory has that name"}
	}
	if err := c.turnDown(gone, turned.projects(members)...); err != nil {
		return err
	}
	switch {
	case gone != nil:
		fmt.Fprintf(c.stdout, "rejected the draft %s: it is deleted\n", gone.name)
	case turned.Skill != "":
		fmt.Fprintf(c.stdout, "recorded: no new version of %s for now\n", turned.Skill)
	default:
		fmt.Fprintf(c.stdout, "recorded: no skill for %s for now, for %s\n", workload, memory.Audience(turned.Scope))
	}
	return nil
}

// showDraft prints the draft d: what it is for, and its text, or for a new version of a
// skill how it differs from the one in use, then that one.
func (c *command) showDraft(d *draft, l *lock) error {
	if d.broken != "" {
		return &refusal{name: d.name, text: "the draft " + d.name + " cannot be shown: " + d.broken}
	}
	digest := identify([]file{{path: skillFile, data: d.text}})
	fmt.Fprintf(c.stdout, "%s draft, version %s, not installed\n", d.name, short(digest, 16))
	switch workload, skill := d.target(); {
	case skill != "" && d.Reason != "":
		fmt.Fprintf(c.stdout, "for: a new version of %s: %s\n", skill, shown(d.Reason))
	case skill != "":
		fmt.Fprintf(c.stdout, "for: a new version of %s\n", skill)
	case workload != "":
		fmt.Fprintf(c.stdout, "for: %s\n", strings.Join(d.workloads, ", "))
	}
	fmt.Fprintf(c.stdout, "scope: %s\n", d.audience())
	saved := "saved: " + shown(d.At)
	if d.Asked {
		saved += ", asked for by the person"
	}
	fmt.Fprintln(c.stdout, saved)
	fmt.Fprintln(c.stdout)
	body := d.text
	if d.Update != nil {
		for i, line := range against(c.inUse(*d.Update, l), d.text) {
			if i == maxDiff {
				fmt.Fprintln(c.stdout, "...")
				break
			}
			fmt.Fprintln(c.stdout, shown(line))
		}
		body = c.inUse(*d.Update, l)
		switch e := l.Skills[key(*d.Update)]; {
		case body == nil:
			fmt.Fprint(c.stdout, "\nThe previous version is unavailable.\n")
		case e.Off || e.stopped():
			fmt.Fprint(c.stdout, "\nApproved version (disabled):\n\n")
		default:
			fmt.Fprint(c.stdout, "\nIn use until the draft is approved:\n\n")
		}
	}
	fmt.Fprint(c.stdout, text(body))
	if len(body) > 0 && body[len(body)-1] != '\n' {
		fmt.Fprintln(c.stdout)
	}
	return nil
}
