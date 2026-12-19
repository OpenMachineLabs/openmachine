package memory

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
)

// The values this om knows for the keys that decide how a file is read.
const (
	statuses = "baseline|adopted|rejected|failed|not_run|diagnostic|invalid"
	bases    = "experiment|user_stated|inferred"
	types    = "supersede|confirm|archive|restore"
	outcomes = "verified|failed|corrected|unverified"
)

// A field is one key of a document: whether it must be there, and what it holds: "string",
// "strings", "number", a whole number of at least "0" or "1", or its values between |.
type field struct {
	key  string
	need bool
	is   string
}

var (
	record     = []field{{"kind", true, "experiment|note|task"}, {"author", true, "string"}, {"project", false, "string"}, {"replaces", false, "string"}}
	experiment = []field{
		{"task", true, "string"}, {"workload", true, "string"}, {"machines", true, "strings"},
		{"gpu", true, "string"}, {"gpu_count", true, "0"}, {"software", false, "strings"}, {"hours", false, "number"},
		{"change", true, "string"}, {"status", true, statuses},
		// What a run measured: measured requires these of a run with a value or a baseline.
		{"measured", false, "e2e|component"}, {"input", false, "string"}, {"metric", false, "string"},
		{"metric_definition", false, "string"}, {"direction", false, "higher|lower"}, {"metric_kind", false, "quality|cost"},
		{"value", false, "number"}, {"runs", false, "1"}, {"baseline", false, "string"},
		{"correctness", false, "pass|fail|not_run"}, {"correctness_method", false, "string"},
	}
	note       = []field{{"title", true, "string"}, {"source", true, "user|agent|external"}}
	conclusion = []field{
		{"topic", true, "string"}, {"claim", true, "string"}, {"basis", true, bases}, {"evidence", false, "strings"}, {"author", true, "string"},
		{"gpu", false, "string"}, {"machine", false, "string"}, {"workload", false, "string"}, {"task", false, "string"}, {"project", false, "string"},
	}
)

// taskKeys are what a record says of a kind of task that comes back: the kind, how the task
// ended, and the skill it followed. A note and a task note take all three; an experiment,
// whose workload is its own, the last. taskChecked checks their forms.
var taskKeys = []field{{"workload", false, "string"}, {"outcome", false, outcomes}, {"skill", false, "string"}}

func oneOf(values, v string) bool { return slices.Contains(strings.Split(values, "|"), v) }

// verify refuses a document in which one of fields holds another type or value, or a
// needed one is absent or empty.
func verify(d *doc, fields []field) error {
	var missing []string
	for _, f := range fields {
		v, ok, want := d.val[f.key], false, ""
		switch f.is {
		case "string":
			_, ok = v.(string)
			want = "a string"
		case "strings":
			_, ok = v.([]string)
			want = "a list of strings"
		case "number":
			_, ok = v.(float64)
			want = "a number"
		case "0", "1":
			n, isNumber := v.(float64)
			ok = isNumber && n == math.Trunc(n) && n >= float64(f.is[0]-'0')
			want = "a whole number of at least " + f.is
		default:
			values := strings.Split(f.is, "|")
			ok = slices.Contains(values, d.str(f.key))
			want = `"` + strings.Join(values[:len(values)-1], `", "`) + `" or "` + values[len(values)-1] + `"`
		}
		if d.absent(f.key) {
			if f.need {
				missing = append(missing, f.key)
			}
		} else if !ok {
			return fmt.Errorf("%s must be %s", f.key, want)
		}
	}
	if missing != nil {
		return errors.New("missing " + strings.Join(missing, ", "))
	}
	return nil
}

// absent reports whether d leaves key out or holds it empty: "" or a list of none.
func (d *doc) absent(key string) bool {
	list, isList := d.val[key].([]string)
	return d.val[key] == nil || d.val[key] == "" || isList && len(list) == 0
}

// plain refuses a text that would not print on one line, or that holds a secret's shape.
func plain(name, text string) error {
	if control(text) {
		return fmt.Errorf("%s holds a control character; a value is one line of plain text", name)
	}
	return unsecret(text)
}

func unsecret(text string) error {
	if shape := secret.Found(text); shape != "" {
		return fmt.Errorf("the text holds what looks like %s. Remove it and run again", shape)
	}
	return nil
}

// input reads the one document a write takes, from the file it names or on standard input, and refuses the keys
// that only om sets: software too, in a conclusion.
func (c *command) input(set ...string) (*doc, error) {
	b, err := io.ReadAll(io.LimitReader(c.stdin, maxDoc+1))
	var d *doc
	switch {
	case err != nil:
		err = fmt.Errorf("it cannot be read: %s", reason(err))
	case len(b) > maxDoc:
		err = errors.New("it is over 1 MiB")
	case !utf8.Valid(b):
		err = errors.New("it is not UTF-8")
	default:
		d, err = parse(string(b))
	}
	if err != nil {
		return nil, fmt.Errorf("the input is not a document: %v", err)
	}
	d.text = string(b)
	for _, key := range d.keys {
		if strings.HasPrefix(key, "om_") || slices.Contains(append(set, "id", "created", "baseline_value", "change_pct"), key) {
			return nil, fmt.Errorf("%s is set by om; remove it", key)
		}
	}
	return d, nil
}

// check refuses an input whose headline, the one line query prints, is not one line of
// at most 300 characters, and one that holds a control character, a field of another
// form or a secret's shape.
func (d *doc) check(headline string, fields []field) error {
	if s := d.str(headline); utf8.RuneCountInString(s) > 300 || strings.ContainsAny(s, "\n\r") {
		return fmt.Errorf("%s is one line of at most 300 characters; put the rest in the body", headline)
	} else if key := d.controlled(); key != "" {
		return fmt.Errorf("%s holds a control character; a value is one line of plain text", key)
	} else if err := verify(d, fields); err != nil {
		return err
	}
	// A secret is one as written and as read: JSON can spell a character another way.
	return unsecret(d.text + "\n" + strings.Join(d.texts(), "\n"))
}

// ref returns the file a write names, which this om must have read in full.
func (c *command) ref(id string) (*doc, error) {
	d := c.byID[id]
	switch {
	case d == nil && c.exists(id):
		return nil, fmt.Errorf("%s cannot be read by this om: its file is damaged, or a later om wrote it", id)
	case d == nil && c.kept(id):
		return nil, fmt.Errorf("%s is in ~/.openmachine/memory, which om does not use in a temporary folder: run this write in the task's folder, giving --file the document's full path", id)
	case d == nil:
		return nil, fmt.Errorf("%s does not exist", id)
	case d.later || d.standing == "unknown":
		return nil, fmt.Errorf("%s is from a later om, or was changed by one; this om writes nothing about it. The person can update Open Machine: %s", id, c.how())
	}
	return d, nil
}

// kept reports whether the person's store holds a file of id while this command uses a
// temporary folder's own store; only the file's name is looked for.
func (c *command) kept(id string) bool {
	person := storeRoot(c.home)
	if c.root == person || !idForm.MatchString(id) {
		return false
	}
	found, _ := filepath.Glob(filepath.Join(person, "*", "*", id+".md"))
	return len(found) > 0
}

// conclusion returns the conclusion a write names.
func (c *command) conclusion(id string) (*doc, error) {
	d, err := c.ref(id)
	switch {
	case err != nil:
		return nil, err
	case d.folder == "records":
		return nil, fmt.Errorf("%s is a record; a record can only be archived", id)
	case d.folder == "events":
		return nil, fmt.Errorf("%s is an event; only a record or a conclusion is marked", id)
	}
	return d, nil
}

func live(d *doc) bool { return d.standing == "current" || d.standing == "disputed" }

// taskBody is the most bytes a task note's body holds: it is a summary, replaced by the
// task's later turns.
const taskBody = 4 << 10

// record is om memory record: one experiment, note or task note, checked and written. A task
// note is what one task did, for a search to find: a title and a short body, and neither a
// note's source nor an experiment's task.
func (c *command) record(o options) error {
	d, err := c.input()
	if err == nil {
		err = verify(d, record[:1])
	}
	if err != nil {
		return err
	}
	prefix, a, headline, fields := "NOTE", "a note", "title", slices.Concat(note, taskKeys)
	switch d.str("kind") {
	case "experiment":
		prefix, a, headline, fields = "EXP", "an experiment", "change", slices.Concat(experiment, taskKeys[2:])
	case "task":
		prefix, a, fields = "TASK", "a task note", slices.Concat(note[:1], taskKeys)
		for _, key := range []string{"source", "task"} {
			if _, given := d.raw[key]; given {
				return fmt.Errorf("a task note takes no %s: remove it", key)
			}
		}
		if len(d.body) > taskBody {
			return errors.New("a task note is a summary of at most 4 KiB: keep what matters and link the rest")
		}
	}
	if err := d.check(headline, slices.Concat(record, fields)); err != nil {
		return err
	}
	c.load(nil, io.Discard)
	if err := c.taskChecked(d); err != nil {
		return err
	}
	var old *doc
	if id := d.str("replaces"); id != "" {
		if old, err = c.ref(id); err != nil {
			return err
		} else if old.folder != "records" || old.str("kind") != d.str("kind") {
			return fmt.Errorf("replaces %s is not %s", id, a)
		}
	}
	if err := c.settle(d, o, old); err != nil {
		return err
	}
	front := d.front
	if prefix == "EXP" {
		computed, err := c.measured(d)
		if err != nil {
			return err
		}
		front += computed
	}
	written, err := c.write(c.folder(d.str("project")), prefix, front, d.body)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s\n%s\n", written.id, line(written))
	c.join(written)
	c.candidate(written)
	return nil
}

// taskChecked refuses a record whose task keys are not of their form: a note's or a task
// note's workload, 1 to 64 of a-z, 0-9, _ and -, and a skill's name. A workload has one
// spelling, that of the oldest standing note among those near it, with the same letters and
// digits: another is refused naming that one, and no --new-name admits it.
func (c *command) taskChecked(d *doc) error {
	if skill := d.str("skill"); skill != "" && (len(skill) > 64 || !skillName.MatchString(skill)) {
		return errors.New("skill must be a skill's name: 1 to 64 of a-z, 0-9 and -")
	}
	workload := d.str("workload")
	if d.str("kind") == "experiment" || workload == "" {
		return nil
	} else if !workloadName.MatchString(workload) {
		return errors.New("workload must be 1 to 64 of a-z, 0-9, _ and -")
	}
	var oldest *doc
	for _, n := range c.docs {
		if stored := n.str("workload"); n.folder == "records" && n.str("kind") == "note" && n.standing == "standing" &&
			workloadName.MatchString(stored) && nearProject(stored, workload) && (oldest == nil || n.stamp() < oldest.stamp()) {
			oldest = n
		}
	}
	if oldest != nil && oldest.str("workload") != workload {
		return fmt.Errorf("workload %q is written %q here: write that", workload, oldest.str("workload"))
	}
	return nil
}

// measured checks what an experiment's status claims, against its baseline when it names
// one, and returns the lines om computes: baseline_value and change_pct.
func (c *command) measured(d *doc) (string, error) {
	status := d.str("status")
	value, hasValue := d.num("value")
	kept := status == "adopted" || status == "rejected"
	_, named := d.val["baseline"]
	var missing []string
	need := func(keys ...string) {
		for _, key := range keys {
			if d.absent(key) {
				missing = append(missing, key)
			}
		}
	}
	// A run that ran says what it ran on; one with a value or a baseline says what was measured
	// and how. A number no tool gave, such as hours not logged, is left out, never made up.
	if status != "not_run" {
		need("software")
	}
	if hasValue || named {
		need("measured", "input", "metric", "metric_definition", "direction", "correctness")
	}
	if oneOf("pass|fail", d.str("correctness")) {
		need("correctness_method")
	}
	switch hours, _ := d.num("hours"); {
	case missing != nil:
		return "", errors.New("missing " + strings.Join(missing, ", "))
	case hours < 0:
		return "", errors.New("hours must be a number of at least 0")
	case status == "adopted" && d.str("correctness") != "pass":
		return "", errors.New(`an adopted change needs correctness "pass"`)
	case status == "adopted" && d.str("measured") != "e2e":
		return "", errors.New(`a faster part is not a faster job: only an "e2e" result can be adopted`)
	case (kept || status == "baseline") && !hasValue:
		return "", fmt.Errorf("status %q needs a value", status)
	case kept && d.str("baseline") == "":
		// Name the runs this one may compare with: the newest that stand, of this task and workload.
		var runs []string
		for _, b := range c.docs {
			if b.folder == "records" && b.standing == "standing" && oneOf("baseline|adopted", b.str("status")) && b.str("task") == d.str("task") && b.str("workload") == d.str("workload") {
				runs = append(runs, b.id)
			}
		}
		slices.Sort(runs) // an experiment's ID starts with its instant
		slices.Reverse(runs)
		listed := ""
		if len(runs) > 0 {
			listed = " (" + strings.Join(runs[:min(3, len(runs))], ", ") + ")"
		}
		return "", fmt.Errorf("status %q needs a baseline: name a standing \"baseline\" or \"adopted\" run of this task and workload%s, or record the reference run first", status, listed)
	case status == "baseline" && named:
		return "", errors.New("a baseline run names no baseline")
	case d.str("baseline") == "":
		return "", nil
	}
	b, err := c.ref(d.str("baseline"))
	if err != nil {
		return "", err
	}
	base, measured := b.num("value")
	switch {
	case b.forgotten():
		return "", fmt.Errorf("baseline %s is forgotten: name a baseline that stands", b.id)
	case b.folder != "records" || b.str("kind") != "experiment" || !measured:
		return "", fmt.Errorf("baseline %s is not a measured experiment", b.id)
	case b.standing == "replaced":
		return "", fmt.Errorf("baseline %s is replaced by %s: name that one, or another that stands", b.id, b.by)
	case b.standing != "standing":
		return "", fmt.Errorf("baseline %s is %s: name a baseline that stands", b.id, b.standing)
	case !oneOf("baseline|adopted", b.str("status")):
		// What the job runs is a reference run or an adopted change; a rejected or diagnostic run
		// is not, and a failed, invalid or unrun one measured nothing to trust.
		return "", fmt.Errorf("baseline %s is %q: a baseline is a run of status \"baseline\" or \"adopted\"", b.id, b.str("status"))
	}
	for _, key := range []string{"task", "workload"} {
		if b.str(key) != d.str(key) {
			return "", fmt.Errorf("baseline %s is of other work: its %s is %s, this one's is %s. Name a baseline of the same task and workload", b.id, key, b.str(key), d.str(key))
		}
	}
	// A metric is a cost (a time, a speed, memory), which the hardware moves, as every run before
	// metric_kind was, or a quality (an accuracy, a loss), which compares across GPUs.
	of := func(e *doc, key string) string {
		if key == "metric_kind" {
			return cmp.Or(e.str(key), "cost")
		}
		return e.str(key)
	}
	for _, key := range []string{"metric", "metric_definition", "direction", "metric_kind", "input", "measured"} {
		if of(b, key) != of(d, key) {
			return "", fmt.Errorf("baseline %s is not comparable: its %s is %s, this one's is %s. Copy it if the measurement is the same; if it changed, record the reference run again", b.id, key, of(b, key), of(d, key))
		}
	}
	theirs, _ := b.num("gpu_count")
	if ours, _ := d.num("gpu_count"); kept && of(d, "metric_kind") == "cost" && (foldGPU(b.str("gpu")) != foldGPU(d.str("gpu")) || theirs != ours) {
		return "", fmt.Errorf("baseline %s ran on %s %s, this one on %s %s: a cost compared across hardware is \"diagnostic\", not %q. A quality the GPU does not move, such as an accuracy, is metric_kind \"quality\" in both runs", b.id, b.raw["gpu_count"], b.str("gpu"), d.raw["gpu_count"], d.str("gpu"), status)
	}
	if !hasValue {
		return "", nil
	}
	if higher := d.str("direction") == "higher"; status == "adopted" && (higher && value <= base || !higher && value >= base) {
		return "", fmt.Errorf("an adopted change must beat its baseline: %s is better when %s, and %s is not better than %s. Record it as \"rejected\"", d.str("metric"), d.str("direction"), d.raw["value"], b.raw["value"])
	}
	computed := "baseline_value: " + b.raw["value"] + "\n"
	if pct := math.Round((value-base)/math.Abs(base)*1e4) / 100; base != 0 && !math.IsInf(pct, 0) && !math.IsNaN(pct) {
		if pct == 0 {
			pct = 0 // never -0.00
		}
		computed += "change_pct: " + strconv.FormatFloat(pct, 'f', 2, 64) + "\n"
	}
	return computed, nil
}

// propose is om memory propose: one conclusion, checked and written, which names the
// conclusion it supersedes, if any.
func (c *command) propose(o options, supersede, why string, dispute bool) error {
	d, err := c.input("software", "supersedes", "reason")
	if err == nil {
		err = d.check("claim", conclusion)
	}
	if err == nil {
		err = plain("--reason", why)
	}
	switch {
	case err != nil:
		return err
	case !topicName.MatchString(d.str("topic")):
		return errors.New("topic must be 1 to 64 of a-z, 0-9 and -")
	case d.str("topic") == "group":
		return fmt.Errorf("topic group is kept by om memory group: on the person's word, run %s memory group GROUP PROJECT...", c.self)
	case d.str("workload") != "" && !workloadName.MatchString(d.str("workload")):
		return errors.New("workload must be 1 to 64 of a-z, 0-9, _ and -")
	case supersede != "" && d.str("basis") == "inferred":
		return errors.New("an inferred conclusion waits for its person. Propose it without --supersede; after their yes, mark confirm, then mark supersede")
	}
	c.load(nil, io.Discard)
	var old *doc
	if supersede != "" {
		if old, err = c.conclusion(supersede); err != nil {
			return err
		} else if !live(old) {
			return fmt.Errorf("%s is %s; only a standing conclusion can be superseded", old.id, old.standing)
		}
	}
	if err := c.settle(d, o, old); err != nil {
		return err
	}
	var newest *doc // the newest experiment in evidence
	for _, id := range d.list("evidence") {
		e, err := c.ref(id)
		if err != nil {
			return err
		} else if e.forgotten() {
			return fmt.Errorf("%s is forgotten: its text is gone, so it is no evidence", id)
		} else if e.folder != "records" {
			return errors.New("evidence must be a list of record IDs")
		} else if e.str("kind") == "experiment" && (newest == nil || e.stamp() > newest.stamp()) {
			newest = e
		}
	}
	if d.str("basis") == "experiment" && newest == nil {
		return errors.New(`basis "experiment" needs an experiment record in evidence`)
	}
	if old != nil {
		if p := c.projectOf(old); p != "" && p != c.projectOf(d) {
			return fmt.Errorf(`%s is a conclusion of project %s, so this one cannot supersede it. To replace it, write yours with "project": %s`, old.id, p, quote(p))
		} else if err := c.sameScope(old, d, "this one"); err != nil && !c.resized(old, d) {
			return err
		}
	}
	for _, k := range c.docs {
		if k.folder == "knowledge" && k != old && live(k) && c.scope(k) == c.scope(d) && d.str("basis") != "inferred" && !dispute {
			// Two already in dispute: superseding either names the other, so say how to settle them.
			if old != nil {
				return fmt.Errorf("%s also stands for this topic and scope, in dispute with %s. Settle them first with mark supersede LOSER --by WINNER --author NAME --reason TEXT, then supersede the one that is left", k.id, old.id)
			}
			return fmt.Errorf("%s already stands for this topic and scope. If your evidence is newer and like for like, run again with --supersede %s --reason TEXT; if its conditions differ, give a narrower scope; if you cannot tell, use --dispute and tell the person", k.id, k.id)
		}
	}
	front := d.front
	if newest != nil && newest.raw["software"] != "" {
		front += "software: " + newest.raw["software"] + "\n"
	}
	// The conclusion names what it supersedes, so that one file, written whole or not at
	// all, retires the old one.
	if old != nil {
		front += "supersedes: " + quote(old.id) + "\nreason: " + quote(why) + "\n"
	}
	written, err := c.write(c.folder(d.str("project")), "K", front, d.body)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s\t%s\n", written.id, written.standing)
	if written.standing == "pending" {
		fmt.Fprintf(c.stdout, "It waits for the person's yes. In your final message, show them its claim and ask once whether it holds. For yes: %[1]s memory mark confirm %[2]s --author NAME --reason TEXT; for no: %[1]s memory mark archive %[2]s --author NAME --reason TEXT\n", c.self, written.id)
	}
	c.join(written)
	return nil
}

// mark is om memory mark: one event that changes how its target stands.
func (c *command) mark(kind, id, by, author, why string) error {
	if err := plain("--author", author); err != nil {
		return err
	} else if err := plain("--reason", why); err != nil {
		return err
	}
	c.load(nil, io.Discard)
	// A record can only be archived; an event is never a target.
	target, err := c.ref(id)
	if kind != "archive" || err == nil && target.folder == "events" {
		target, err = c.conclusion(id)
	}
	switch {
	case err != nil:
		return err
	case membership(target):
		return fmt.Errorf("%s says which groups %s is in; change it with %s memory group GROUP|alone %s, on the person's word", id, target.str("project"), c.self, word(target.str("project")))
	case kind == "archive" && target.standing == "archived":
		return fmt.Errorf("%s is archived already", id)
	case kind == "confirm" && target.standing != "pending":
		return fmt.Errorf("%s is not waiting to be confirmed", id)
	case kind == "supersede" && !live(target):
		return fmt.Errorf("%s is %s; only a standing conclusion can be superseded", id, target.standing)
	case kind == "supersede" && id == by:
		return fmt.Errorf("%s cannot supersede itself", id)
	case kind == "supersede":
		if other, err := c.conclusion(by); err != nil {
			return err
		} else if !live(other) {
			return fmt.Errorf("%s is %s; only a standing conclusion can supersede another", by, other.standing)
		} else if err := c.sameScope(target, other, by); err != nil {
			return err
		}
	}
	written, err := c.write(target.domain, "EV", event(kind, id, by, why, author), "")
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s\t%s\n", written.id, target.standing)
	return nil
}

// sameScope refuses a conclusion, named, that would supersede old with another topic or scope:
// a narrower scope stands beside old, and what no longer holds anywhere is archived.
func (c *command) sameScope(old, by *doc, named string) error {
	if c.scope(old) == c.scope(by) {
		return nil
	}
	return fmt.Errorf("%s is not of the topic and scope of %s, so it cannot supersede it. A conclusion of a narrower scope stands beside it; archive one that no longer holds", named, old.id)
}

// projectOf is d's project, one of this place's reading set counted as this place's project.
func (c *command) projectOf(d *doc) string {
	if p := d.str("project"); p == "" || c.project == "" || !c.holds(d) {
		return p
	}
	return c.project
}

// scope is d's scope as a write compares it: its project as projectOf says, so a conclusion kept
// under an older name of this place's project holds for the project, and its machine and GPU as
// a query folds them, so one an older om spelled otherwise holds for the same ones.
func (c *command) scope(d *doc) string {
	folded := *d
	folded.val = maps.Clone(d.val)
	folded.val["machine"], folded.val["gpu"], folded.val["project"] = readMachine(d.str("machine")), foldGPU(d.str("gpu")), c.projectOf(d)
	return folded.scope()
}

// resized reports whether by may supersede old once, across scopes: old names a GPU with no
// size, by one identity of it, and their scopes are equal with old's GPU so named.
func (c *command) resized(old, by *doc) bool {
	gpu := old.str("gpu")
	if gpu == "" || strings.Contains(gpu, "[") || !identity.MatchString(by.str("gpu")) || loose(gpu) != loose(by.str("gpu")) {
		return false
	}
	was := *old
	was.val = maps.Clone(old.val)
	was.val["gpu"] = by.str("gpu")
	return c.scope(&was) == c.scope(by)
}

// event is the front matter of an event, which has no body.
func event(kind, target, by, why, author string) string {
	front := "type: " + quote(kind) + "\ntarget: " + quote(target) + "\n"
	if by != "" {
		front += "by: " + quote(by) + "\n"
	}
	return front + "reason: " + quote(why) + "\nauthor: " + quote(author) + "\n"
}
