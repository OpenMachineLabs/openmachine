package memory

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A filter keeps a file whose value for key, as fold makes it, is one of values, and each file
// also keeps.
type filter struct {
	key    string
	values []string
	fold   func(string) string
}

// matches reports whether d passes every filter: a string as itself, a list when an
// element does, a number or a boolean as its JSON. A missing key matches an empty value
// only, but a conclusion that leaves out a scope key holds anywhere.
func (d *doc) matches(filters []filter) bool {
	for _, f := range filters {
		var have []string
		switch v := d.val[f.key].(type) {
		case string:
			have = []string{v}
		case []string:
			have = v
		case float64, bool:
			have = []string{d.raw[f.key]}
		}
		switch {
		case f.key == "domain":
			have = []string{d.domain}
		case f.key == "standing":
			have = []string{d.standing}
		case d.folder == "knowledge" && slices.Contains(scopeKeys, f.key) && d.str(f.key) == "":
			continue
		case len(have) == 0:
			have = []string{""}
		}
		if !slices.ContainsFunc(have, func(v string) bool { return slices.Contains(f.values, f.fold(v)) }) {
			return false
		}
	}
	return true
}

// shown reports whether a default read prints d: what stands, and what this om cannot judge.
func shown(d *doc) bool {
	return slices.Contains([]string{"standing", "current", "disputed", "unknown"}, d.standing)
}

// line is what query prints for a record or a conclusion.
func line(d *doc) string {
	if d.bare {
		return d.id + "\t" + d.domain + " (later om)"
	}
	fields := []string{d.id, d.standing, d.domain, d.str("topic")}
	text := d.str("claim")
	if d.folder == "records" {
		fields[1], fields[3], text = d.str("kind"), d.str("title"), ""
		if fields[1] == "experiment" {
			fields[1], fields[3] = d.str("status"), d.str("change")
		}
		if _, measured := d.num("change_pct"); measured {
			pct := d.raw["change_pct"]
			if !strings.HasPrefix(pct, "-") {
				pct = "+" + pct
			}
			text = " (" + pct + "% " + d.str("metric")
			if correctness := d.str("correctness"); correctness == "fail" || correctness == "not_run" {
				text += ", correctness " + correctness
			}
			text += ")"
		}
		// Where it ran: a line of another machine or other GPUs is one to test again, not a result.
		if machines := d.list("machines"); len(machines) > 0 {
			text += " on " + strings.Join(machines, ", ")
			if n, _ := d.num("gpu_count"); n > 0 && d.str("gpu") != "" {
				text += " (" + d.raw["gpu_count"] + " " + d.str("gpu") + ")"
			}
		}
	} else {
		for _, key := range scopeKeys {
			if d.str(key) != "" {
				fields[3] += " " + key + "=" + d.str(key)
			}
		}
	}
	if software := d.list("software"); len(software) > 0 {
		text += " [" + strings.Join(software, ", ") + "]"
	}
	switch {
	case d.standing == "replaced":
		text += " (replaced by " + d.by + ")"
	case d.forgotten():
		text += " (forgotten)"
	case d.standing == "archived" && d.folder == "records":
		text += " (archived)"
	case d.mark != "":
		text += " (evidence " + d.mark + ")"
	}
	if d.later || d.standing == "unknown" {
		text += " (later om)"
	}
	if d.folder == "records" {
		return strings.Join(fields, "\t") + text
	}
	return strings.Join(fields, "\t") + "\t" + text
}

// query is om memory query: one line for each record or conclusion that stands and
// passes the filters; with history, or a filter on standing, for those that do not stand too.
func (c *command) query(folder string, filters []filter, text string, history bool) error {
	// Words found apart, as grep finds them, each in any case.
	words := strings.Fields(strings.ToLower(text))
	sources := slices.ContainsFunc(filters, func(f filter) bool { return f.key == "contributor" || f.key == "from" })
	c.load(func(string) bool { return sources || len(words) > 0 }, c.stderr)
	if sources {
		c.attachSources(false)
	}
	if err := c.fold(filters); err != nil {
		return err
	}
	// One project's conclusions include, as data after its own, those its groups share, as
	// brief lists them, but not their memberships or what awaits a yes there; a list of
	// projects is just those.
	shared := map[string]bool{}
	if i := slices.IndexFunc(filters, func(f filter) bool { return f.key == "project" }); folder == "knowledge" && i >= 0 && len(filters[i].values) == 1 &&
		!slices.ContainsFunc(filters[i+1:], func(f filter) bool { return f.key == "project" }) {
		grouped, current := c.grouped()
		for _, g := range groupsIn(current[filters[i].values[0]]) {
			for _, q := range grouped[g] {
				if q = foldProject(q); !slices.Contains(filters[i].values, q) {
					filters[i].values = append(filters[i].values, q)
					shared[q] = true
				}
			}
		}
	}
	away := func(d *doc) int {
		if shared[foldProject(d.str("project"))] {
			return 1
		}
		return 0
	}
	history = history || slices.ContainsFunc(filters, func(f filter) bool { return f.key == "standing" })
	var found []*doc
	for _, d := range c.docs {
		if d.folder == folder && (history || shown(d)) && d.matches(filters) && (len(words) == 0 || d.holds(words)) && !(away(d) == 1 && (membership(d) || d.standing == "pending")) {
			found = append(found, d)
		}
	}
	// A conclusion that names the value a scope filter asks for comes before those that hold
	// for any, which the filter lists too, so that 50 lines do not hide it.
	named := func(d *doc) (n int) {
		for _, f := range filters {
			if f.key != "project" && slices.Contains(scopeKeys, f.key) && d.str(f.key) != "" {
				n++
			}
		}
		return n
	}
	slices.SortFunc(found, func(a, b *doc) int {
		if folder == "records" {
			return cmp.Compare(b.stamp(), a.stamp()) // newest first
		}
		// By domain, topic, then age; a topic's scopes apart, so that two in dispute in one domain are on adjacent lines.
		return cmp.Or(cmp.Compare(away(a), away(b)), cmp.Compare(named(b), named(a)), cmp.Compare(a.domain, b.domain), cmp.Compare(a.scope(), b.scope()), cmp.Compare(a.stamp(), b.stamp()))
	})
	for _, d := range found[:min(50, len(found))] {
		fmt.Fprintln(c.stdout, line(d))
	}
	if len(found) > 50 {
		fmt.Fprintf(c.stdout, "(%d more; add a filter)\n", len(found)-50)
	}
	if len(found) == 0 && len(words) > 1 {
		fmt.Fprintln(c.stdout, "(nothing holds every word; fewer words find more)")
	}
	c.updates()
	return nil
}

// fold has each filter compare values as their key's are spelled: a machine, a GPU or a project
// in any of its spellings. A close miss reports the stored name.
func (c *command) fold(filters []filter) error {
	for i := range filters {
		f := &filters[i]
		near, keys := func(a, b string) bool { return false }, []string{f.key}
		switch f.fold = func(v string) string { return v }; f.key {
		case "machine", "machines":
			f.fold, near, keys = readMachine, nearMachine, []string{"machine", "machines"}
		case "gpu":
			f.fold, near = foldGPU, func(a, b string) bool { return loose(a) == loose(b) && (bracket(a) == "" || bracket(a) == bracket(b)) }
		case "project":
			f.fold, near = foldProject, nearProject
			names, err := c.projectLabels()
			if err != nil {
				return err
			}
			if err := names.canonicalize(f.values); err != nil {
				return err
			}
		case "contributor", "from":
			f.fold = strings.ToLower
		}
		stored := c.stored(keys...)
		for j, v := range f.values {
			if v != "" && !slices.ContainsFunc(stored, func(s string) bool { return f.fold(s) == f.fold(v) }) {
				if k := slices.IndexFunc(stored, func(s string) bool { return near(f.fold(v), f.fold(s)) }); k >= 0 {
					return fmt.Errorf("%s %q is written %q here: query %s=%s", f.key, v, stored[k], f.key, word(stored[k]))
				}
			}
			f.values[j] = f.fold(v)
		}
	}
	return nil
}

// get is om memory get: one file as stored, its control characters escaped, then the files
// that name it, the IDs it names that have no file and, for a conclusion, how it stands; then
// its events.
func (c *command) get(id string) error {
	c.load(func(string) bool { return true }, c.stderr) // the other files' text may mention id
	d := c.byID[id]
	if d == nil && c.exists(id) {
		return fmt.Errorf("%s cannot be read by this om: its file is damaged, or a later om wrote it", id)
	} else if d == nil {
		return fmt.Errorf("%s does not exist", id)
	}
	fmt.Fprint(c.stdout, printable(d.text))
	if !strings.HasSuffix(d.text, "\n") {
		fmt.Fprintln(c.stdout)
	}
	if src, ok := c.sources()[id][digest([]byte(d.text))]; ok && !d.forgotten() {
		if src.by != "" && src.by != d.str("contributor") {
			fmt.Fprintln(c.stdout, "contributor:", src.by)
		}
		if src.from != "" && src.from != src.by && src.from != d.str("from") {
			fmt.Fprintln(c.stdout, "from:", src.from)
		}
	}
	links, events := c.named(id)
	if len(links) > 50 {
		links = append(links[:50], fmt.Sprintf("(%d more)", len(links)-50))
	}
	for _, key := range naming {
		for _, named := range d.names(key) {
			if !c.exists(named) {
				links = append(links, "missing: "+named)
			}
		}
	}
	if d.folder == "knowledge" {
		links = append(links, "standing: "+d.standing)
		for _, other := range c.docs {
			if other != d && d.standing == "disputed" && other.standing == "disputed" && other.scope() == d.scope() {
				links = append(links, "disputed with: "+other.id)
			}
		}
	}
	// A later om's file is kept as written, so what it names may hold anything.
	for _, line := range append(links, events...) {
		fmt.Fprintln(c.stdout, printable(line))
	}
	c.updates()
	return nil
}

// named returns the lines that say which files name id, as get prints them: what each is to
// it, those whose text mentions it, and the events that target it, oldest first.
func (c *command) named(id string) (links, events []string) {
	for _, key := range naming {
		for _, other := range c.docs {
			if !slices.Contains(other.names(key), id) {
			} else if key != "target" || other.folder != "events" {
				links = append(links, backName[key]+" "+other.id)
			} else if other.bare {
				events = append(events, other.id+" (later om)")
			} else {
				event := other.id + " " + other.str("type")
				if other.str("by") != "" {
					event += " by " + other.str("by")
				}
				events = append(events, event+" "+other.str("author")+": "+other.str("reason"))
			}
		}
	}
	for _, other := range c.docs {
		if strings.Contains(other.body, id) && slices.Contains(other.mentions(), id) {
			links = append(links, "mentioned in "+other.id)
		}
	}
	slices.Sort(events) // an event's ID starts with its instant
	return links, events
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// printable is s with each control character but a newline and a tab written as Go escapes
// it, so that a file's text cannot drive the terminal it is printed on.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && control(string(r)) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var plainWord = regexp.MustCompile(`^[\w./-]+$`)

// word writes s as one word of a shell command.
func word(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
