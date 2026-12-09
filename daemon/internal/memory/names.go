package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// omName is an Open Machine name; machineName, the name of any machine a document names.
	omName      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)?$`)
	machineName = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,251}[a-z0-9])?$`)
	// deviceID is a device's ID in Cloud, which never changes.
	deviceID = regexp.MustCompile(`^dev_[0-9a-f]{1,59}$`)
)

// A computer is what om knows of machines' names: this computer's, which is its Open Machine
// name, else its host name, or "" when Open Machine is installed but its name cannot be read;
// its host name; the aliases of each host Open Machine reaches, the canonical one first; and,
// for the files it writes, its name in Console and its device ID, each "" when it cannot be read.
type computer struct {
	self, host string
	hosts      [][]string
	name, id   string
}

// readComputer reads the names the daemon keeps in names.json, and never asks the daemon.
func readComputer(home string) computer {
	h, _ := os.Hostname()
	c := computer{host: strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), "."), ".local")}
	dir := filepath.Join(home, ".local", "state", "openmachine-om")
	var file struct {
		DeviceID string     `json:"device_id"`
		Self     string     `json:"self"`
		Name     string     `json:"name"`
		Hosts    [][]string `json:"hosts"`
	}
	if f, err := os.Open(filepath.Join(dir, "names.json")); err == nil {
		b, _ := io.ReadAll(io.LimitReader(f, 64<<10+1))
		f.Close()
		if len(b) <= 64<<10 && json.Unmarshal(b, &file) == nil {
			for _, aliases := range file.Hosts {
				if aliases = slices.DeleteFunc(aliases, func(a string) bool { return !omName.MatchString(a) }); len(aliases) > 0 {
					c.hosts = append(c.hosts, aliases)
				}
			}
			if consoleName(file.Name) {
				c.name = file.Name
			}
			if deviceID.MatchString(file.DeviceID) {
				c.id = file.DeviceID
			}
			if omName.MatchString(file.Self) {
				c.self = file.Self
				return c
			}
		}
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		c.self = c.host // Open Machine was never installed here
	}
	return c
}

// consoleName reports whether name is one Console gives a machine: 1 to 80 characters, trimmed,
// without control characters.
func consoleName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n > 0 && n <= 80 && name == strings.TrimSpace(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// foldMachine is a machine's name as om writes it: trimmed, in lower case, without a trailing
// . or .om. readMachine is one as reads compare it, without .local too.
func foldMachine(v string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "."), ".om")
}

func readMachine(v string) string { return strings.TrimSuffix(foldMachine(v), ".local") }

// nearMachine reports whether two folded names may be one machine's: equal in their letters and
// digits, less .local, or one the other's first label.
func nearMachine(a, b string) bool {
	letters := func(s string) string { return notSlug.ReplaceAllString(strings.TrimSuffix(s, ".local"), "") }
	first := func(s string) string { label, _, _ := strings.Cut(s, "."); return label }
	return letters(a) == letters(b) || first(a) == b || first(b) == a
}

// nearProject reports whether two projects' names hold the same letters and digits.
func nearProject(a, b string) bool {
	return notSlug.ReplaceAllString(strings.ToLower(a), "") == notSlug.ReplaceAllString(strings.ToLower(b), "")
}

// display is the name a host is shown by: its last alias.
func display(aliases []string) string { return aliases[len(aliases)-1] }

// stored is each value the store's files hold under keys, once, in the order read.
func (c *command) stored(keys ...string) []string {
	var values []string
	for _, d := range c.docs {
		for _, key := range keys {
			for _, v := range append([]string{d.str(key)}, d.list(key)...) {
				if v != "" && !slices.Contains(values, v) {
					values = append(values, v)
				}
			}
		}
	}
	return values
}

// options are a write's flags for the names it gives.
type options struct {
	global   bool
	english  string
	newNames []string
}

// settle gives a document's project, machines and GPUs their one spelling here, or refuses it
// with each problem it has.
func (c *command) settle(d *doc, o options) error {
	var problems []string
	say := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	matched := make([]bool, len(o.newNames))
	// named reports whether a --new-name admits v, each folded as v is.
	named := func(fold func(string) string, v string) bool {
		found := false
		for i, n := range o.newNames {
			if fold(n) == fold(v) {
				matched[i], found = true, true
			}
		}
		return found
	}
	project := d.str("project")
	admitted := project != "" && named(strings.ToLower, project)
	switch {
	case o.global && project != "":
		say("--global keeps it for every project, but the document names project %s. Remove one and run again", project)
	case o.global:
		d.set("project", nil)
	case project == "" && c.place.none:
		recent := ""
		if projects := c.recent(5); len(projects) > 0 {
			recent = " (recent: " + strings.Join(projects, ", ") + ")"
		}
		say(`this folder belongs to no project. Add "project": "NAME" for the project this work was for%s, or "project": "%s" for work of no project, or run again with --global for a fact about a machine or one that holds in every project`, recent, noProject)
	case project == "" || c.ours(project, false):
		if p, err := c.here(o.english); err != nil {
			problems = append(problems, err.Error())
		} else {
			d.set("project", p)
		}
	default:
		if p, problem := c.otherProject(project, admitted); problem != "" {
			problems = append(problems, problem)
		} else {
			d.set("project", p)
		}
	}
	if v := d.str("machine"); v != "" {
		if m, problem := c.machine(v, named(foldMachine, v)); problem != "" {
			problems = append(problems, problem)
		} else {
			d.set("machine", m)
		}
	}
	if list, ok := d.val["machines"].([]string); ok {
		var machines []string
		for _, v := range list {
			if m, problem := c.machine(v, named(foldMachine, v)); problem != "" {
				problems = append(problems, problem)
			} else if !slices.Contains(machines, m) {
				machines = append(machines, m)
			}
		}
		d.set("machines", machines)
	}
	if v := d.str("gpu"); v != "" {
		count, _ := d.num("gpu_count")
		if g, found := c.gpus(v, count, d.str("kind") == "experiment", named); found != nil {
			problems = append(problems, found...)
		} else {
			d.set("gpu", g)
		}
	}
	for i, n := range o.newNames {
		if !matched[i] {
			say("--new-name %q names no machine, gpu or project of this document", n)
		}
	}
	if problems != nil {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// recent are the projects of the newest records and conclusions, at most n.
func (c *command) recent(n int) []string {
	files := slices.Clone(c.docs)
	slices.SortFunc(files, func(a, b *doc) int { return strings.Compare(b.stamp(), a.stamp()) })
	var projects []string
	for _, d := range files {
		if p := d.str("project"); p != "" && d.folder != "events" && len(projects) < n && !slices.Contains(projects, p) {
			projects = append(projects, p)
		}
	}
	return projects
}

// noProject is the one project of work that belongs to no project, such as a personal errand.
// Only a query lists it.
const noProject = "no-project"

// otherProject is a project a document names that is not this place's: as stored, in any case,
// noProject, or a new one the person's --new-name admits.
func (c *command) otherProject(v string, admitted bool) (string, string) {
	others := slices.DeleteFunc(c.stored("project"), func(p string) bool { return strings.EqualFold(p, c.project) })
	if i := slices.IndexFunc(others, func(p string) bool { return strings.EqualFold(p, v) }); i >= 0 {
		return others[i], ""
	}
	if admitted || v == noProject {
		return v, ""
	}
	for _, p := range append([]string{c.project}, others...) {
		if p != "" && nearProject(p, v) {
			return "", fmt.Sprintf("project %q is written %q here: use that. If it is another project, run again with --new-name %s", v, p, word(v))
		}
	}
	slices.Sort(others)
	known := []string{"This place has no project"}
	if !c.place.none {
		known[0] = "This place is " + c.label()
	}
	if len(others) > 0 {
		known = append(known, "this store also names "+strings.Join(others[:min(10, len(others))], ", "))
	}
	return "", fmt.Sprintf("project %q is new here. %s. If the work belongs to another project, run again with --new-name %s", v, strings.Join(known, "; "), word(v))
}

// label is this place's project as brief names it: NAME-CODE in a place that has no English
// name yet.
func (c *command) label() string {
	if c.project == "" {
		return c.place.name + "-" + c.place.code
	}
	return c.project
}

// machine is a machine's name as om writes it, or why it cannot be: one name per machine, so
// that a later query finds all of its work.
func (c *command) machine(v string, admitted bool) (string, string) {
	m := foldMachine(v)
	if !machineName.MatchString(m) {
		rest := m
		if fields := strings.Fields(m); len(fields) > 1 && fields[0] == "ssh" {
			rest = fields[len(fields)-1]
		}
		rest, _, _ = strings.Cut(rest[strings.LastIndex(rest, "@")+1:], ":")
		if rest = foldMachine(rest); machineName.MatchString(rest) {
			return "", fmt.Sprintf("machine %q is not a machine's name: write %q", v, rest)
		}
		return "", fmt.Sprintf("machine %q is not a machine's name: write its Open Machine name without .om, or what hostname prints on it", v)
	}
	for _, aliases := range c.names.hosts {
		if len(aliases) > 1 && m == aliases[0] {
			return "", fmt.Sprintf("machine %q is %s's canonical alias: write %q", v, display(aliases), display(aliases))
		}
	}
	switch hostname := c.names.self != c.names.host && (m == c.names.host || m == c.names.host+".local"); {
	case hostname && c.names.self == "":
		return "", "this computer's Open Machine name cannot be read here (~/.local/state/openmachine-om/names.json), so work on it cannot be named yet. Connect Open Machine, or in a sandbox ask the person to allow reading that file; then run again"
	case hostname && !admitted:
		return "", fmt.Sprintf("machine %q is this computer's hostname, and this computer is named %q here: write that. If the work ran on another machine of that hostname, run again with --new-name %s", v, c.names.self, word(v))
	case hostname || m == c.names.self || slices.ContainsFunc(c.names.hosts, func(aliases []string) bool { return slices.Contains(aliases, m) }):
		return m, ""
	}
	stored := c.stored("machine", "machines")
	if i := slices.IndexFunc(stored, func(s string) bool { return foldMachine(s) == m }); i >= 0 {
		return stored[i], ""
	}
	if admitted {
		return m, ""
	}
	var listed []string
	for _, aliases := range c.names.hosts {
		listed = append(listed, display(aliases))
	}
	for _, known := range slices.Concat([]string{c.names.self}, slices.Concat(c.names.hosts...), stored) {
		if known != "" && nearMachine(m, foldMachine(known)) {
			return "", fmt.Sprintf("machine %q is written %q here: use that. If it is another machine, run again with --new-name %s", v, known, word(v))
		}
	}
	stored = slices.DeleteFunc(stored, func(s string) bool { return foldMachine(s) == c.names.self || slices.Contains(listed, foldMachine(s)) })
	slices.Sort(stored)
	known := []string{"This computer's Open Machine name cannot be read here"}
	if c.names.self != "" {
		known[0] = "This computer is " + c.names.self
	}
	if len(listed) > 0 {
		known = append(known, "Open Machine reaches "+strings.Join(listed[:min(10, len(listed))], ", "))
	}
	if len(stored) > 0 {
		known = append(known, "this store names "+strings.Join(stored[:min(10, len(stored))], ", "))
	}
	return "", fmt.Sprintf("machine %q is new here. %s. If the work ran on it, named as hostname prints it there, run again with --new-name %s", v, strings.Join(known, "; "), word(v))
}

// gpus is a gpu value as om writes it, each GPU an identity the store holds or a tool's line
// made, or the problems that keep it out. An experiment's gpu_count is count.
func (c *command) gpus(v string, count float64, experiment bool, named func(func(string) string, string) bool) (string, []string) {
	v = spaces.ReplaceAllString(strings.TrimSpace(v), " ")
	if none := strings.EqualFold(v, "none"); experiment && none != (count == 0) {
		return "", []string{`gpu_count 0 goes with gpu "none", and gpu "none" with gpu_count 0`}
	} else if none {
		return "none", nil
	}
	prints := "nvidia-smi --query-gpu=name,memory.total --format=csv,noheader (AMD, a Mac: " + c.self + " memory guide)"
	var identities []string // the store's, each once: a tool's line an older om kept, as it reads
	for _, s := range c.stored("gpu") {
		for _, part := range gpuParts(s) {
			if id, _, err := gpuOf(part.text); err == nil && !slices.Contains(identities, id) {
				identities = append(identities, id)
			}
		}
	}
	var problems []string
	ids, parts := map[string]int{}, gpuParts(v)
	for _, part := range parts {
		text := part.text
		id, fromLine, err := gpuOf(text)
		admitted := named(foldGPU, text)
		near := ""
		for _, s := range identities {
			if strings.EqualFold(s, id) {
				id = s
				break
			} else if near == "" && err == nil && loose(s) == loose(id) && strings.EqualFold(bracket(s), bracket(id)) {
				near = s
			}
		}
		switch stored := slices.Contains(identities, id); {
		case errors.Is(err, errUnknownGPU):
			m := toolLine.FindStringSubmatch(text)
			problems = append(problems, fmt.Sprintf("gpu %q is what a driver prints for a GPU it does not know, so it names no GPU. Write the card's name from lspci on that machine, or from the person, with the memory nvidia-smi prints (NAME, %s %s)", text, m[2], m[3]))
		case err != nil && strings.Contains(text, ","):
			problems = append(problems, fmt.Sprintf(`gpu %q is not a line om reads: NAME, MEMORY UNIT as the tool prints them, then ", MIG PROFILE" for a slice, ", N CU" for AMD or ", N-core GPU" for a Mac`, text))
		case err != nil:
			problem := fmt.Sprintf("gpu %q names no memory size. Copy the line the machine prints for a GPU the job used, letter for letter: %s", text, prints)
			var same []string
			for _, s := range identities {
				if loose(s) == loose(text) {
					same = append(same, strconv.Quote(s))
				}
			}
			if same != nil {
				problem += ". This store has " + strings.Join(same, ", ")
			}
			problems = append(problems, problem)
		case stored || fromLine && admitted:
		case near != "" && !admitted:
			problems = append(problems, fmt.Sprintf("gpu %q is written %q here: use that. If it is other hardware, run again with --new-name %s", id, near, quoted(id)))
		case fromLine:
			problems = append(problems, fmt.Sprintf("gpu %q (from %q) is new here. If the job ran on it, run again with --new-name %s", id, text, quoted(id)))
		default:
			problems = append(problems, fmt.Sprintf("gpu %q is new here, and om takes a new GPU only from the line the machine prints: %s", id, prints))
		}
		ids[id] += part.n
	}
	if problems != nil {
		return "", problems
	}
	value, each, total := gpuValue(ids)
	if experiment && (len(parts) > 1 || counted.MatchString(v)) && float64(total) != count {
		return "", []string{fmt.Sprintf(`gpu names %d GPUs (%s) and gpu_count is %s: give one line for each GPU the job used, joined with " + "`, total, each, strconv.FormatFloat(count, 'f', -1, 64))}
	}
	return value, nil
}

// quoted is s as one word of a shell command, in double quotes when they keep it as it is.
func quoted(s string) string {
	if strings.ContainsAny(s, "\"$`\\!") {
		return word(s)
	}
	return `"` + s + `"`
}

// set gives d's key the value v, in its place in the front matter or last; nil removes it.
func (d *doc) set(key string, v any) {
	if _, ok := d.raw[key]; !ok && v != nil {
		d.keys = append(d.keys, key)
	} else if v == nil {
		d.keys = slices.DeleteFunc(d.keys, func(k string) bool { return k == key })
	}
	delete(d.raw, key)
	delete(d.val, key)
	if list, ok := v.([]string); ok {
		d.raw[key], d.val[key] = quoteList(list), v
	} else if v != nil {
		d.raw[key], d.val[key] = quote(v.(string)), v
	}
	d.front = ""
	for _, k := range d.keys {
		d.front += k + ": " + d.raw[k] + "\n"
	}
}

// quoteList writes a list of strings as the JSON of one front matter line: [] when empty.
func quoteList(list []string) string {
	quoted := make([]string, len(list))
	for i, s := range list {
		quoted[i] = quote(s)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}
