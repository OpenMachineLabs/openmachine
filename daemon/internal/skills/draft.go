package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
	"go.yaml.in/yaml/v3"
)

// The two keys of a SKILL.md's metadata that om sets in a skill grown from memory: the
// workloads it covers, and the records and conclusions it rests on, each a list with commas.
const (
	workloadKey = "openmachine-workload"
	sourcesKey  = "openmachine-sources"
)

// drafts is where a draft waits for the person's answer, and where what they turned down is
// recorded. A draft is never in the store or in the lock.
func (s *store) drafts() string { return filepath.Join(s.base, "drafts") }

// errDrafts is a drafts folder this command cannot write, as in a Read only session.
var errDrafts = &refusal{text: "cannot write ~/.openmachine/drafts here"}

// errMoved is save finding that another command changed what waits since its draft was
// checked: the command reads again and decides again.
var errMoved = errors.New("the drafts changed")

// noCandidate refuses a draft nothing proposes.
func noCandidate(why string) *refusal { return &refusal{text: "no candidate yet: " + why} }

// An answer is one choice made when the person changed a draft with the agent.
type answer struct {
	Topic  string `json:"topic"`
	Choice string `json:"choice"`
	By     string `json:"by"` // person, records or agent
}

// A waiting is a draft's draft.json: the skill it updates, whether the person asked for it
// and from which records, why it changes that skill, what was chosen with the person, when
// its 14 days began, and when it was brought up a second time.
type waiting struct {
	Update  *string  `json:"update"`
	Asked   bool     `json:"asked"`
	From    []string `json:"from"`
	Reason  string   `json:"reason"`
	Answers []answer `json:"answers"`
	At      string   `json:"at"`
	Again   *string  `json:"again"`
}

// A draft is a skill written from memory that waits in drafts/<name>: its SKILL.md with the
// keys om set, and its draft.json.
type draft struct {
	name string
	text []byte
	waiting
	workloads []string // the workloads its SKILL.md names
	others    []string // what its folder holds beside the two files
	broken    string   // why it cannot be read, or ""
}

// saved reads the draft saved as name, nil when there is none.
func (s *store) saved(name string) *draft {
	dir := filepath.Join(s.drafts(), name)
	data, err := os.ReadFile(filepath.Join(dir, "draft.json"))
	if !named(name) || !isDir(dir) || err != nil {
		return nil
	}
	d := &draft{name: name}
	if json.Unmarshal(data, &d.waiting) != nil {
		d.broken = "its draft.json cannot be read"
	} else if _, err := time.Parse(time.RFC3339, d.At); err != nil {
		d.broken = "its draft.json says no time it was saved"
	}
	if d.text, err = readFile(filepath.Join(dir, skillFile)); err != nil {
		d.broken = "its SKILL.md cannot be read"
	} else if f, wrong := frontMatter(d.text); wrong == "" {
		d.workloads = listed(f.metadata[workloadKey])
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != skillFile && e.Name() != "draft.json" {
			d.others = append(d.others, e.Name())
		}
	}
	return d
}

// pending is the draft that waits, nil when none does: one waits at a time.
func (s *store) pending() *draft {
	entries, _ := os.ReadDir(s.drafts())
	for _, e := range entries {
		if d := s.saved(e.Name()); d != nil {
			return d
		}
	}
	return nil
}

// moved reports whether what waits is no longer what a command read: seen, the draft that
// waited then, or with nil none.
func (s *store) moved(seen *draft) bool {
	if seen == nil {
		return s.pending() != nil
	}
	now := s.saved(seen.name)
	return now == nil || now.broken != seen.broken || !bytes.Equal(now.text, seen.text) || !reflect.DeepEqual(now.waiting, seen.waiting)
}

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

// expired is when d's 14 days ended, and whether they have: an unanswered draft counts as
// rejected.
func (d *draft) expired(now time.Time) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339, d.At)
	if err != nil {
		return at, false
	}
	return at.Add(memory.DraftWait), !now.Before(at.Add(memory.DraftWait))
}

// A rejection is one entry of drafts/rejected.json: a draft, a candidate or a skill from
// memory the person turned down, and for a skill the conclusions it rested on that no longer
// stood then.
type rejection struct {
	Workload    string   `json:"workload,omitempty"`
	Skill       string   `json:"skill,omitempty"`
	Name        string   `json:"name"`
	Reason      string   `json:"reason"`
	Author      string   `json:"author"`
	At          string   `json:"at"`
	Conclusions []string `json:"conclusions"`
}

// rejections reads drafts/rejected.json, and reports whether it could: a missing one is empty.
func (s *store) rejections() ([]rejection, bool) {
	data, err := os.ReadFile(filepath.Join(s.drafts(), "rejected.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	var all []rejection
	if err != nil || json.Unmarshal(data, &all) != nil {
		return nil, false
	}
	for _, r := range all {
		if _, err := time.Parse(time.RFC3339, r.At); err != nil {
			return nil, false
		}
	}
	return all, true
}

// drafting runs change with the drafts folder made and its writers' lock held.
func (s *store) drafting(change func() error) error {
	if err := os.MkdirAll(s.drafts(), 0o700); err != nil {
		return errDrafts
	}
	release, err := exclusive(filepath.Join(s.drafts(), ".lck"))
	if err != nil {
		return errDrafts
	}
	defer release()
	return change()
}

// turnDown records rejections and deletes the draft gone, if any. It writes only drafts/.
func (s *store) turnDown(gone *draft, rejected ...rejection) error {
	return s.drafting(func() error {
		all, ok := s.rejections()
		if !ok {
			return &refusal{text: "~/.openmachine/drafts/rejected.json cannot be read; nothing was changed"}
		}
		for i := range rejected {
			if rejected[i].Conclusions == nil {
				rejected[i].Conclusions = []string{}
			}
		}
		data, _ := json.MarshalIndent(append(all, rejected...), "", "  ")
		if err := writeWhole(filepath.Join(s.drafts(), "rejected.json"), append(data, '\n')); err != nil {
			return errDrafts
		}
		if gone != nil && os.RemoveAll(filepath.Join(s.drafts(), gone.name)) != nil {
			return errDrafts
		}
		return nil
	})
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

// readFile reads a file a command line names, of at most a skill's file's size.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(data) > maxFile {
		err = errors.New("it is over 1 MB")
	}
	return data, err
}

// Grown reads what candidates are counted against from the store in home, for om memory
// brief: the installed skills, the draft that waits and what the person turned down. A lock
// or a list of rejections it cannot read leaves nothing a candidate.
func Grown(home string, now time.Time) memory.Grown {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	s := newStore(home)
	l, state := readLock(s.lockFile())
	if state != lockFine {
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
		installed := memory.Skill{Name: name, Promoted: e.Source.Type == "promoted"}
		if e.Approved != nil {
			installed.Approved, _ = time.Parse(time.RFC3339, e.Approved.At)
		}
		data, err := readFile(filepath.Join(s.kept(name, *e.Digest), skillFile))
		if f, wrong := frontMatter(data); err == nil && wrong == "" {
			installed.Workloads, installed.Sources = listed(f.metadata[workloadKey]), listed(f.metadata[sourcesKey])
		} else if installed.Promoted {
			// What a skill from memory covers is unknown without its file.
			g.Unread = true
		}
		g.Skills = append(g.Skills, installed)
	}
	rejected, ok := s.rejections()
	g.Unread = g.Unread || !ok
	for _, r := range rejected {
		at, _ := time.Parse(time.RFC3339, r.At)
		g.Rejected = append(g.Rejected, memory.Rejection{Workload: r.Workload, Skill: r.Skill, At: at, Conclusions: r.Conclusions})
	}
	if d := s.pending(); d != nil {
		if end, over := d.expired(now); over {
			workload, skill := d.target()
			g.Rejected = append(g.Rejected, memory.Rejection{Workload: workload, Skill: skill, At: end})
		} else {
			g.Draft, g.Again = d.name, d.Again != nil
		}
	}
	return g
}

// fallen are the conclusions the skill named rests on that this store holds and that no
// longer stand.
func fallen(g memory.Grown, r *memory.Records, name string) []string {
	gone := []string{}
	for _, s := range g.Skills {
		for _, id := range s.Sources {
			if held, stands := r.Stands(id); s.Name == name && strings.HasPrefix(id, "K-") && held && !stands {
				gone = append(gone, id)
			}
		}
	}
	return gone
}

// expire records a draft unanswered for 14 days as rejected, and deletes it. Where it
// cannot write, as in a restricted session, the draft stays and brief still counts it so.
func (c *command) expire() {
	d := c.pending()
	if d == nil || d.broken != "" {
		return
	}
	end, over := d.expired(c.sys.Now())
	if !over {
		return
	}
	turned := rejection{Name: d.name, Reason: "unanswered", At: stamp(end)}
	if turned.Workload, turned.Skill = d.target(); turned.Skill != "" {
		if l, state := readLock(c.lockFile()); state == lockFine {
			g := c.grown(l, c.sys.Now())
			turned.Conclusions = fallen(g, memory.Read(c.home, c.dir, g), turned.Skill)
		}
	}
	c.turnDown(d, turned)
}

// A drafted is a draft as its checks read it: the SKILL.md, the agent's file or the saved
// draft with the keys om set, and what the command line or draft.json says of it.
type drafted struct {
	text      []byte
	saved     bool
	workloads []string
	update    string
	reason    string
	asked     bool
	from      []string
	answers   []answer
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
	narrated = regexp.MustCompile(`(?i)\bthis time\b|\bI tried\b|\bwe tried\b|这次|我试了`)
	fence    = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	span     = regexp.MustCompile("``.*?``|`[^`]*`")
	// Steps written in a description.
	stepped = regexp.MustCompile(`(?i)(^|\s)1[.)]\s|\bfirst\b.*\bthen\b|先.*再`)
	omLine  = regexp.MustCompile(`^\s*` + workloadKey + `:|^\s*` + sourcesKey + `:`)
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

// checkAnswers refuses what --answers may not hold, naming the entry.
func checkAnswers(answers []answer) error {
	if len(answers) > memory.Answers {
		return fmt.Errorf("--answers holds %d entries: at most %d", len(answers), memory.Answers)
	}
	for i, a := range answers {
		switch {
		case a.By != "person" && a.By != "records" && a.By != "agent":
			return fmt.Errorf(`--answers entry %d: "by" must be "person", "records" or "agent"`, i+1)
		case utf8.RuneCountInString(a.Topic) > memory.AnswerText:
			return fmt.Errorf("--answers entry %d: its topic is over %d characters", i+1, memory.AnswerText)
		case utf8.RuneCountInString(a.Choice) > memory.AnswerText:
			return fmt.Errorf("--answers entry %d: its choice is over %d characters", i+1, memory.AnswerText)
		}
	}
	return nil
}

// examine is every check of a draft, for draft on the agent's file and again for approve on
// the saved draft. It refuses naming the line or the part missing, and returns the SKILL.md
// with the keys om sets, measured.
func (c *command) examine(in drafted, l *lock, r *memory.Records, g memory.Grown) (*measured, error) {
	switch {
	case r.Temporary():
		return nil, &refusal{text: "this is a temporary folder: run it in the project's folder"}
	case g.Unread:
		return nil, noCandidate("the skills and rejections on this machine cannot all be read")
	}
	m := &measured{}
	covering := func(w string) string {
		for _, s := range g.Skills {
			if slices.Contains(s.Workloads, w) {
				return s.Name
			}
		}
		return ""
	}
	candidates := r.Candidates()
	var evidence memory.Evidence
	var updated *memory.Skill
	if in.update != "" {
		if err := c.known(l, in.update); err != nil {
			return nil, err
		}
		i := slices.IndexFunc(g.Skills, func(s memory.Skill) bool { return s.Name == in.update })
		if i < 0 || !g.Skills[i].Promoted {
			return nil, &refusal{name: in.update, text: in.update + " is not a skill from memory: an imported skill updates from its source"}
		}
		updated = &g.Skills[i]
		if j := slices.IndexFunc(candidates, func(n memory.Candidate) bool { return n.Skill == in.update }); j >= 0 {
			m.candidate = &candidates[j]
		} else if !in.asked {
			return nil, noCandidate("nothing proposes a new version of " + in.update)
		}
		evidence = r.Update(*updated)
	}
	for i, w := range in.workloads {
		by := covering(w)
		j := slices.IndexFunc(candidates, func(n memory.Candidate) bool { return n.Kind == memory.New && n.Workload == w })
		switch {
		case in.update != "":
		case !memory.WorkloadName(w):
			return nil, &refusal{text: "workload " + shown(w) + " must be 1 to 64 of a-z, 0-9, _ and -"}
		case by != "" && i == 0 && in.asked:
			return nil, &refusal{text: "the skill " + by + " covers " + w + ": use --update " + by + " --asked"}
		case by != "" && i == 0:
			return nil, noCandidate("the skill " + by + " covers " + w + ": draft its new version with --update " + by)
		case by != "":
			return nil, &refusal{text: "the skill " + by + " covers the workload " + w + ": leave it out"}
		case i == 0 && j >= 0:
			m.candidate = &candidates[j]
		case i == 0 && !in.asked:
			return nil, noCandidate(w + " needs more records for a skill")
		case i > 0 && r.Of(w).Count == 0:
			return nil, &refusal{text: "the workload " + w + " has no record: leave it out"}
		}
		if in.update == "" {
			evidence.Add(r.Workload(w))
		}
	}
	if in.asked {
		from := slices.Clone(in.from)
		if updated != nil {
			// A change the person asks for still rests on the records the skill was approved on.
			for _, id := range updated.Sources {
				if held, stands := r.Stands(id); held && stands && !strings.HasPrefix(id, "K-") {
					from = append(from, id)
				}
			}
		}
		more, err := r.From(from)
		if err != nil {
			return nil, err
		}
		evidence.Add(more)
	}
	if err := checkAnswers(in.answers); err != nil {
		return nil, err
	}

	v, refused := check("", []file{{path: skillFile, data: in.text}})
	if refused != nil {
		return nil, refused
	}
	switch e := l.Skills[key(v.name)]; {
	case in.update != "" && v.name != in.update:
		return nil, &refusal{name: v.name, text: "the name in SKILL.md must be " + in.update + ", the skill this updates"}
	case in.update == "" && e != nil && e.Source.Type == "promoted":
		return nil, &refusal{name: v.name, text: "a skill named " + v.name + " is installed: draft its new version with --update " + v.name}
	case in.update == "" && e != nil:
		return nil, &refusal{name: v.name, text: "a skill named " + v.name + " is installed: an imported skill updates from its source"}
	}
	for _, key := range slices.Sorted(maps.Keys(v.metadata)) {
		if strings.HasPrefix(key, "openmachine-") && !(in.saved && (key == workloadKey || key == sourcesKey)) {
			return nil, &refusal{text: "metadata holds " + shown(key) + ": om sets the openmachine- keys itself; take it out"}
		}
	}
	if _, set := v.metadata[sourcesKey]; in.saved && !set {
		return nil, &refusal{text: "the saved draft lacks " + sourcesKey + ", which om set: save it again with draft"}
	}
	lines := split(in.text)
	for _, heading := range sections {
		if _, ok := section(lines, heading); !ok {
			return nil, &refusal{text: "SKILL.md has no section " + heading}
		}
	}
	open, opened := "", 0 // the fence of the code block a line is in, and the line it opened on
	for n, line := range lines {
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
		} else if words := narrated.FindString(line); words != "" {
			return nil, fmt.Errorf("SKILL.md line %d tells what happened (%q): write the step, not the story", n+1, words)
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
	switch {
	case evidence.Verified == 0:
		return nil, errors.New("no verified record yet: check the task worked, then note it")
	case evidence.Wrong > 0 && m.pitfalls == 0:
		return nil, errors.New("## Known pitfalls is empty, and a record of this failed or was corrected: say what goes wrong")
	}

	m.v, m.final = v, in.text
	if !in.saved {
		workload, sources := strings.Join(in.workloads, ","), evidence.IDs
		if updated != nil {
			workload, sources = strings.Join(updated.Workloads, ","), nil
			for _, id := range append(slices.Clone(updated.Sources), evidence.IDs...) {
				if held, stands := r.Stands(id); (!held || stands) && !slices.Contains(sources, id) {
					sources = append(sources, id)
				}
			}
		}
		var ok bool
		if m.final, ok = stamped(in.text, workload, strings.Join(sources, ",")); !ok {
			return nil, errors.New("om cannot set the metadata of this SKILL.md: write its front matter as plain key: value lines")
		}
		if m.v, refused = check("", []file{{path: skillFile, data: m.final}}); refused != nil {
			return nil, refused
		}
	}
	if m.lines = len(split(m.final)); m.lines > memory.DraftLines {
		return nil, fmt.Errorf("SKILL.md has %d lines: at most %d", m.lines, memory.DraftLines)
	}
	if updated != nil {
		base := c.version(in.update, *l.Skills[key(in.update)].Digest)
		if base == nil || base.file(skillFile) == nil {
			return nil, &refusal{name: in.update, text: "The files of " + in.update + " are gone from this machine."}
		}
		old := split(base.file(skillFile).data)
		before, _ := section(old, "## Steps")
		traps, _ := section(old, "## Known pitfalls")
		m.fewer = items(before) > m.steps || items(traps) > m.pitfalls
		removed := 0
		for _, line := range c.against(in.update, l, m.final) {
			if m.changed++; strings.HasPrefix(line, "-") {
				removed++
			}
		}
		// A rewrite drops over half the lines the person approved, the keys om set aside.
		m.rewrite = removed*2 > len(slices.DeleteFunc(old, omLine.MatchString))
	}
	return m, nil
}

// against is how the SKILL.md text differs from that of the version of name in use, the keys
// om sets aside: the lines gone, each after "-", and those added, each after "+".
func (c *command) against(name string, l *lock, text []byte) []string {
	e := l.Skills[key(name)]
	if e == nil || e.Digest == nil {
		return nil
	}
	base := c.version(name, *e.Digest)
	if base == nil || base.file(skillFile) == nil {
		return nil
	}
	own := func(lines []string) []string {
		return slices.DeleteFunc(lines, func(line string) bool { return omLine.MatchString(line) })
	}
	return diff(own(split(base.file(skillFile).data)), own(split(text)))
}

// stamped is the SKILL.md data with the two keys om sets in its metadata, and whether it
// could be written so: nothing else of the file changes but its line ends, which become \n.
func stamped(data []byte, workload, sources string) ([]byte, bool) {
	before, wrong := frontMatter(data)
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	rest, _ := strings.CutPrefix(text, "---\n")
	end := strings.Index("\n"+rest, "\n---\n")
	if wrong != "" || end < 0 {
		return nil, false
	}
	var document yaml.Node
	if yaml.Unmarshal([]byte(rest[:end]), &document) != nil || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, false
	}
	set := []string{sourcesKey + `: "` + sources + `"`}
	if workload != "" {
		set = []string{workloadKey + `: "` + workload + `"`, set[0]}
	}
	lines := strings.SplitAfter(rest[:end], "\n")
	block := func(indent string) string { return indent + strings.Join(set, "\n"+indent) + "\n" }
	pairs := document.Content[0].Content
	at := -1
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i].Value == "metadata" {
			at = i
		}
	}
	switch {
	case at < 0:
		lines = append(lines, "metadata:\n"+block("  "))
	case pairs[at+1].Kind == yaml.ScalarNode && pairs[at+1].Tag == "!!null":
		lines[pairs[at].Line-1] = "metadata:\n" + block("  ")
	case pairs[at+1].Kind != yaml.MappingNode:
		return nil, false
	case pairs[at+1].Style&yaml.FlowStyle != 0:
		// {a: b} takes the keys right after its brace.
		value := pairs[at+1]
		line := []rune(lines[value.Line-1])
		if value.Column > len(line) || line[value.Column-1] != '{' {
			return nil, false
		}
		added := strings.Join(set, ", ")
		if len(value.Content) > 0 {
			added += ", "
		}
		lines[value.Line-1] = string(line[:value.Column]) + added + string(line[value.Column:])
	case len(pairs[at+1].Content) > 0:
		first := pairs[at+1].Content[0]
		lines[first.Line-1] = block(strings.Repeat(" ", first.Column-1)) + lines[first.Line-1]
	default:
		return nil, false
	}
	front := strings.Join(lines, "")
	if !strings.HasSuffix(front, "\n") {
		front += "\n"
	}
	out := []byte("---\n" + front + rest[end:])
	// What was set is what a reader finds, and nothing else of the front matter changed.
	after, wrong := frontMatter(out)
	if wrong != "" || after.name != before.name || after.description != before.description || !maps.Equal(after.keys, withKey(before.keys, "metadata")) {
		return nil, false
	}
	want := maps.Clone(before.metadata)
	if want[sourcesKey] = sources; workload != "" {
		want[workloadKey] = workload
	}
	return out, maps.Equal(after.metadata, want)
}

// withKey is keys with one more.
func withKey(keys map[string]bool, key string) map[string]bool {
	keys = maps.Clone(keys)
	keys[key] = true
	return keys
}

// draft is om skills draft: a SKILL.md an agent wrote from the records of a kind of task,
// checked and saved in drafts/ for the person's answer. It writes nothing else.
func (c *command) draft(path string, workloads []string, update, reason string, asked bool, from []string, answers string) error {
	text, err := readFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %s", shown(path), cause(err))
	}
	in := drafted{text: text, workloads: workloads, update: update, reason: reason, asked: asked, from: from}
	if answers != "" {
		data, err := readFile(answers)
		if err != nil {
			return fmt.Errorf("cannot read %s: %s", shown(answers), cause(err))
		} else if json.Unmarshal(data, &in.answers) != nil || in.answers == nil {
			return errors.New("--answers is not a JSON list of {topic, choice, by}")
		}
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	workload, name := "", ""
	if f, wrong := frontMatter(text); wrong == "" {
		name = f.name
	}
	if update == "" && len(workloads) > 0 {
		workload = workloads[0]
	}
	var d *draft
	var m *measured
	for {
		g := c.grown(l, c.sys.Now())
		prior := c.pending()
		if prior != nil && !prior.same(workload, update, name) {
			return &refusal{name: prior.name, text: "the draft " + prior.name + " waits: approve or reject it first"}
		}
		if m, err = c.examine(in, l, memory.Read(c.home, c.dir, g), g); err != nil {
			return err
		}
		d = &draft{name: m.v.name, text: m.final, workloads: workloads}
		d.waiting = waiting{Asked: asked, From: append([]string{}, from...), Reason: reason, Answers: append([]answer{}, in.answers...), At: stamp(c.sys.Now())}
		if update != "" {
			d.Update = &update
		}
		if prior != nil && prior.broken == "" {
			// The draft it replaces keeps its second asking, and without new answers its 14 days.
			if d.Again = prior.Again; answers == "" {
				d.At, d.Answers = prior.At, append([]answer{}, prior.Answers...)
			}
		}
		// Another draft saved meanwhile is read as any that waits: this one is checked again.
		if err := c.save(d, prior); err != errMoved {
			if err != nil {
				return err
			}
			break
		}
	}
	c.remarks(d, m)
	fmt.Fprintf(c.stdout, "draft %s saved: version %s, %s, %s, %s. Try it, then ask once, at the end of your final message:\n", d.name, short(m.v.digest, 16),
		plural(m.lines, "line"), plural(m.steps, "step"), plural(m.pitfalls, "pitfall"))
	c.question(d, m)
	return nil
}

// save writes d as drafts/<name>, whole, in place of the draft it replaces: the one that
// waited when d was checked, nil for none. Where what waits has changed since, it writes
// nothing and returns errMoved.
func (c *command) save(d *draft, replaced *draft) error {
	return c.drafting(func() error {
		if c.moved(replaced) {
			return errMoved
		}
		temporary := filepath.Join(c.drafts(), "."+d.name+"."+random()+".tmp")
		if err := os.Mkdir(temporary, 0o700); err != nil {
			return errDrafts
		}
		defer os.RemoveAll(temporary)
		record, _ := json.MarshalIndent(d.waiting, "", "  ")
		if os.WriteFile(filepath.Join(temporary, skillFile), d.text, 0o600) != nil || os.WriteFile(filepath.Join(temporary, "draft.json"), append(record, '\n'), 0o600) != nil {
			return errDrafts
		}
		for _, old := range []*draft{replaced, d} {
			if old != nil && os.RemoveAll(filepath.Join(c.drafts(), old.name)) != nil {
				return errDrafts
			}
		}
		if os.Rename(temporary, filepath.Join(c.drafts(), d.name)) != nil {
			return errDrafts
		}
		return nil
	})
}

// remarks prints what the person turned down before for what d would make, and what of d is
// worth a second look.
func (c *command) remarks(d *draft, m *measured) {
	rejected, _ := c.rejections()
	workload, skill := d.target()
	for _, r := range slices.Backward(rejected) {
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

// question prints the one question to ask the person about d, its three options, and the
// command their yes runs.
func (c *command) question(d *draft, m *measured) {
	change := plural(m.changed, "line") + " change"
	if m.changed == 1 {
		change += "s"
	}
	n := m.candidate
	switch {
	case d.Update != nil && d.Asked:
		fmt.Fprintf(c.stdout, "  Use the new version of %q, as you asked? %s.\n", d.name, change)
	case d.Update != nil && n.Kind == memory.Failures:
		fmt.Fprintf(c.stdout, "  Use the new version of %q? It went wrong %d times; %s.\n", d.name, n.Count, change)
	case d.Update != nil && n.Kind == memory.More:
		fmt.Fprintf(c.stdout, "  Use the new version of %q? %d more records of %s since %s; %s.\n", d.name, n.Count, n.Workload, memory.Day(n.Since), change)
	case d.Update != nil:
		fmt.Fprintf(c.stdout, "  Use the new version of %q? It rests on %s, which no longer stands; %s.\n", d.name, n.Source, change)
	case d.Asked:
		fmt.Fprintf(c.stdout, "  Make %q a skill for every agent on this computer, as you asked?\n", d.name)
	default:
		fmt.Fprintf(c.stdout, "  Make %q a skill for every agent on this computer? Done %d times since %s; %d went wrong.\n", d.name, n.Count, memory.Day(n.Since), n.Wrong)
	}
	fmt.Fprintln(c.stdout, "options: install; show me a summary first; I want to change it together")
	fmt.Fprintf(c.stdout, "install: %s skills approve %s --version %s --author PERSON\n", c.self, d.name, short(m.v.digest, 16))
}

// reexamine runs every check again on the saved draft d.
func (c *command) reexamine(d *draft, l *lock) (*measured, error) {
	switch {
	case d.broken != "":
		return nil, &refusal{name: d.name, text: "the draft " + d.name + " cannot be used: " + d.broken + ". Save it again with draft, or reject it"}
	case len(d.others) > 0:
		return nil, &refusal{name: d.name, text: "the draft " + d.name + " holds another file, " + shown(d.others[0]) + ": a draft is one SKILL.md"}
	}
	in := drafted{text: d.text, saved: true, workloads: d.workloads, reason: d.Reason, asked: d.Asked, from: d.From, answers: d.Answers}
	if d.Update != nil {
		in.update = *d.Update
	}
	g := c.grown(l, c.sys.Now())
	m, err := c.examine(in, l, memory.Read(c.home, c.dir, g), g)
	if err == nil && m.v.name != d.name {
		err = &refusal{name: d.name, text: "the draft " + d.name + " holds a skill named " + m.v.name + ": save it again with draft"}
	}
	return m, err
}

// again is om skills draft --again: the saved draft brought up a second time, the last. It
// records that, then prints the question once more; where it cannot record it, it prints
// only why.
func (c *command) again(name string) error {
	var d *draft
	var m *measured
	for {
		d = c.saved(name)
		switch {
		case d == nil:
			return &refusal{name: name, text: "no draft waits as " + shown(name)}
		case d.Again != nil:
			return &refusal{name: name, text: "already brought up again: " + name + " is not asked about a third time"}
		}
		l, err := c.current()
		if err != nil {
			return err
		}
		if m, err = c.reexamine(d, l); err != nil {
			return err
		}
		read := *d
		now := stamp(c.sys.Now())
		d.Again = &now
		if err := c.save(d, &read); err != errMoved {
			if err != nil {
				return err
			}
			break
		}
	}
	fmt.Fprintf(c.stdout, "draft %s waits: version %s, %s, %s, %s. Ask once more, at the end of your final message:\n", d.name, short(m.v.digest, 16),
		plural(m.lines, "line"), plural(m.steps, "step"), plural(m.pitfalls, "pitfall"))
	c.question(d, m)
	return nil
}

// approve is om skills approve: the saved draft, checked again, installed on this machine
// as approved from a draft by author, and the draft deleted. version is the ID draft
// printed, which the saved draft must still have.
func (c *command) approve(name, version, author string) error {
	if err := c.writable(); err != nil {
		return err
	}
	d := c.saved(name)
	switch {
	case d == nil:
		return &refusal{name: name, text: "no draft waits as " + shown(name)}
	case !versionForm.MatchString(version):
		return shortVersion
	case !strings.HasPrefix(id(identify([]file{{path: skillFile, data: d.text}})), version):
		return &refusal{name: name, text: "The draft " + name + " is no longer version " + version + ". Save it again with draft, and ask about the version that prints."}
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	m, err := c.reexamine(d, l)
	if err != nil {
		return err
	}
	from := source{Type: "promoted"}
	m.v.source = from
	report, err := c.install(&proposal{name: name, v: m.v, was: decided(l.Skills[key(name)]), source: &from, flags: []finding{}, via: "draft", by: &author})
	if err != nil {
		return err
	}
	c.drafting(func() error { return os.RemoveAll(filepath.Join(c.drafts(), name)) })
	c.outcome("installed", name, report)
	return c.said(c.complain(report))
}

// reject is om skills reject: the person wants no skill for a workload, or not this draft, or
// no new version of a skill from memory. It deletes the draft it names, if one is saved, and
// records the rejection; it writes only drafts/.
func (c *command) reject(name, workload, author, reason string) error {
	l, err := c.current()
	if err != nil {
		return err
	}
	turned := rejection{Workload: workload, Name: name, Reason: reason, Author: author, At: stamp(c.sys.Now())}
	var gone *draft
	if workload != "" {
		if !memory.WorkloadName(workload) {
			return &refusal{text: "workload " + shown(workload) + " must be 1 to 64 of a-z, 0-9, _ and -"}
		}
		if d := c.pending(); d != nil && d.same(workload, "", "") {
			gone, turned.Name = d, d.name
		}
	} else if d := c.saved(name); d != nil {
		gone = d
		turned.Workload, turned.Skill = d.target()
	} else if e := l.Skills[key(name)]; e != nil && e.Digest != nil && e.Source.Type == "promoted" {
		turned.Skill = name
	} else {
		return &refusal{name: name, text: "no draft waits as " + shown(name) + ", and no skill from memory has that name"}
	}
	if turned.Skill != "" {
		g := c.grown(l, c.sys.Now())
		turned.Conclusions = fallen(g, memory.Read(c.home, c.dir, g), turned.Skill)
	}
	if err := c.turnDown(gone, turned); err != nil {
		return err
	}
	switch {
	case gone != nil:
		fmt.Fprintf(c.stdout, "rejected the draft %s: it is deleted\n", gone.name)
	case turned.Skill != "":
		fmt.Fprintf(c.stdout, "recorded: no new version of %s for now\n", turned.Skill)
	default:
		fmt.Fprintf(c.stdout, "recorded: no skill for %s for now\n", workload)
	}
	return nil
}

// showDraft prints the draft d: what it is for, what was chosen with the person, and its
// text, or for a new version of a skill how it differs from the one in use.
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
	saved := "saved: " + shown(d.At)
	if d.Asked {
		saved += ", asked for by the person"
	}
	if d.Again != nil {
		saved += ", brought up again " + shown(*d.Again)
	}
	fmt.Fprintln(c.stdout, saved)
	if len(d.Answers) > 0 {
		fmt.Fprintln(c.stdout, "chosen together:")
		for _, a := range d.Answers {
			fmt.Fprintf(c.stdout, "  %s: %s (%s)\n", shown(a.Topic), shown(a.Choice), shown(a.By))
		}
	}
	fmt.Fprintln(c.stdout)
	if d.Update != nil {
		for i, line := range c.against(*d.Update, l, d.text) {
			if i == maxDiff {
				fmt.Fprintln(c.stdout, "...")
				break
			}
			fmt.Fprintln(c.stdout, shown(line))
		}
		return nil
	}
	fmt.Fprint(c.stdout, text(d.text))
	if len(d.text) > 0 && d.text[len(d.text)-1] != '\n' {
		fmt.Fprintln(c.stdout)
	}
	return nil
}
