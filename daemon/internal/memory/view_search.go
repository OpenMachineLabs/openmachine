package memory

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// styled is the search as typed: a key in blue, and a term left out in red.
func (v *viewer) styled() []span {
	var spans []span
	quoted := false
	for i, word := range strings.Split(v.query, " ") {
		if i > 0 {
			spans = append(spans, span{" ", ""})
		}
		lead, rest := splitTerm(word)
		style := bold + fg(255)
		if strings.HasPrefix(lead, "-") && rest != "" && !quoted {
			style = bold + fg(203)
		}
		if key, _, ok := strings.Cut(rest, ":"); ok && !quoted && (v.isKey[strings.ToLower(key)] || strings.HasSuffix(lead, "[")) {
			spans = append(spans, span{lead + key + ":", bold + fg(110)}, span{rest[len(key)+1:], style})
		} else {
			spans = append(spans, span{word, style})
		}
		quoted = quoted != (strings.Count(word, `"`)%2 == 1)
	}
	return spans
}

// files are a folder's files that the search and hideOld leave, and of the files the search
// leaves, how many are in use and how many there are.
func (v *viewer) files(key string) (found []*doc, use, all int) {
	for _, d := range v.folders[key] {
		if !v.matches(d, v.filter) {
			continue
		}
		all++
		if inUse(d) {
			use++
		}
		if !v.hideOld || !old(d) {
			found = append(found, d)
		}
	}
	return found, use, all
}

// A term is one part of a search: a word or phrase the file holds, or with a key, a value
// the file holds under it, or with exact, that value and no other. With not, the files that
// match it are left out.
type term struct {
	key, value string
	exact, not bool
	since      *cutoff
}

// terms reads a search: words, "a phrase", key:value or [key:value], each after - to leave
// out what matches. key:"value" is that value exactly, and a closed [key] any file with key.
// A word is a key only when some file has it, so that a URL stays a word, and a closed
// [key:value] whose key none has is a key none has, which matches none. A term with nothing
// to match yet, such as a lone -, or a [ still open with no key, leaves the files as they are.
func (v *viewer) terms(q string) []term {
	var terms []term
	for q = strings.TrimLeft(q, " "); q != ""; q = strings.TrimLeft(q, " ") {
		var t term
		if t.not = q[0] == '-'; t.not {
			q = q[1:]
		}
		bracket := strings.HasPrefix(q, "[")
		q = strings.TrimPrefix(q, "[")
		if i := strings.IndexAny(q, ` :"]`); i > 0 && q[i] == ':' && v.isKey[strings.ToLower(q[:i])] {
			t.key, q = strings.ToLower(q[:i]), q[i+1:]
		}
		stop := " "
		if bracket {
			stop = "]"
		}
		if strings.HasPrefix(q, `"`) {
			q, stop, t.exact = q[1:], `"`, t.key != ""
		}
		end := strings.Index(q, stop)
		closed := end >= 0 && stop == "]"
		if end < 0 {
			end = len(q)
		}
		t.value, q = strings.ToLower(q[:end]), q[min(len(q), end+1):]
		if bracket && stop != "]" {
			closed, q = strings.HasPrefix(q, "]"), strings.TrimPrefix(q, "]")
		}
		switch {
		case bracket && t.key == "" && closed && t.value != "":
			t.key, t.value = t.value, ""
		case bracket && t.key == "", t.key == "" && t.value == "":
			continue
		}
		if t.key == "since" && !bracket {
			t.since = v.parseSince(t.value)
		}
		terms = append(terms, t)
	}
	return terms
}

func (v *viewer) matches(d *doc, terms []term) bool {
	for _, t := range terms {
		var in bool
		switch {
		case t.since != nil:
			if t.since.invalid {
				return false
			}
			in = v.since(d, t.since)
		case t.key != "":
			// A key alone is any file with it, also one whose list is empty.
			_, has := d.raw[t.key]
			values := v.held(d, t.key)
			if v.skills != nil && t.key == "scope" && v.skills[d.domain].Scope != "" {
				values = append(values, v.skills[d.domain].Scope)
			}
			if t.key == "folder" || t.key == "project" {
				k := d.str("project")
				if t.key == "folder" {
					k = d.domain
				}
				if k != "" && v.name(k) != k {
					values = append(values, k, v.labels[k])
				}
			}
			in = t.value == "" && !t.exact && has || slices.ContainsFunc(values, func(val string) bool {
				val = strings.ToLower(val)
				return val == t.value || !t.exact && strings.Contains(val, t.value)
			})
		default:
			in = strings.Contains(v.lower[d], t.value)
		}
		if in == t.not {
			return false
		}
	}
	return true
}

// docTime returns when d was written: its created field, or the UTC instant in its ID.
func docTime(d *doc) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, d.str("created")); err == nil {
		return t
	}
	ts, _, _ := strings.Cut(d.stamp(), "-")
	t, _ := time.Parse("20060102T150405.000000Z", ts)
	return t
}

type cutoff struct {
	start   time.Time
	window  time.Duration // nonzero for a rolling window
	invalid bool          // matches nothing even under negation
}

func (v *viewer) refreshAt(at time.Time) {
	if v.refresh.IsZero() || at.Before(v.refresh) {
		v.refresh = at
	}
}

// A file leaves a rolling window just after its timestamp plus the window.
func (v *viewer) since(d *doc, cut *cutoff) bool {
	if cut.start.IsZero() {
		return true
	}
	at := docTime(d)
	if at.IsZero() || at.Before(cut.start) {
		return false
	}
	if cut.window > 0 {
		v.refreshAt(at.Add(cut.window))
	}
	return true
}

func (v *viewer) parseSince(val string) *cutoff {
	loc := v.now.Location()
	switch val {
	case "":
		return &cutoff{}
	case "today", "yesterday":
		year, month, day := v.now.Date()
		v.refreshAt(time.Date(year, month, day+1, 0, 0, 0, 0, loc))
		if val == "yesterday" {
			day--
		}
		return &cutoff{start: time.Date(year, month, day, 0, 0, 0, 0, loc)}
	}
	if len(val) >= 2 && val[0] >= '0' && val[0] <= '9' {
		unit := map[byte]time.Duration{'m': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}[val[len(val)-1]]
		if n, err := strconv.ParseInt(val[:len(val)-1], 10, 64); err == nil && unit > 0 && n > 0 && n <= math.MaxInt64/int64(unit) {
			window := time.Duration(n) * unit
			return &cutoff{start: v.now.Add(-window), window: window}
		}
	}
	for _, layout := range []string{"2006-01-02", "2006-01-02t15:04"} {
		if t, err := time.ParseInLocation(layout, val, loc); err == nil {
			return &cutoff{start: t}
		}
	}
	return &cutoff{invalid: true}
}

// held are the values d holds under key as a search reads them: how it stands, its kind,
// top folder or ID, or a property's.
func (v *viewer) held(d *doc, key string) []string {
	s := ""
	switch key {
	case "status":
		s = status(d)
	case "folder":
		s = v.name(d.domain)
	case "project":
		s = v.name(d.str("project"))
	case "id":
		s = d.id
	case "kind":
		if s = d.str("kind"); s == "" {
			s = map[string]string{"knowledge": "conclusion", "events": "event"}[d.folder]
		}
	default:
		if l := d.list(key); l != nil {
			return l
		}
		if s = d.str(key); s == "" {
			s = d.raw[key]
		}
	}
	if s == "" {
		return nil
	}
	return []string{s}
}

// A hint is a line under the search box. Choosing it puts text in place of the term being
// typed, and when done, ends the term.
type hint struct {
	text, note string
	done       bool
	dot        int // the color of a status's dot, or 0
}

const searchTip = `-term excludes · "a b" phrase · key:"exact"`

var (
	searchHints = []hint{
		{"since:", "1h, 3h, today, 7d", false, 0},
		{"kind:", "note, task, experiment, conclusion, event", false, 0},
		{"status:", "current, pending, adopted, failed…", false, 0},
		{"folder:", "top folder in the list (global, a project)", false, 0},
		{"author:", "who wrote it", false, 0},
		{"project:", "project field in the file", false, 0},
		{"[", "any property: [basis:user_stated] or [key]", false, 0},
	}
	sincePresets = [][2]string{
		{"1h", "last hour"},
		{"3h", "last 3 hours"},
		{"6h", "last 6 hours"},
		{"today", "since midnight"},
		{"24h", "last 24 hours"},
		{"7d", "last 7 days"},
		{"30d", "last 30 days"},
	}
)

// hints are the lines under the search box for the term being typed, with their heading: the
// options while it is empty, the keys it begins, or the values of the key it names, the most
// common first, each with the files it would match among the earlier terms.
func (v *viewer) hints() (string, []hint) {
	searchHints := searchHints
	if v.skills != nil {
		searchHints = []hint{
			{"name:", "skill name", false, 0},
			{"scope:", "global, group or project", false, 0},
			{"source:", "where it came from", false, 0},
			{"file:", "file name or path", false, 0},
			{"since:", "approval or draft date", false, 0},
			{"status:", "active, draft, off", false, 0},
			{"version:", "version ID or number", false, 0},
			{"workload:", "what the skill covers", false, 0},
		}
	}
	at := typed(v.query)
	lead, word := splitTerm(v.query[at:])
	bracket := strings.HasSuffix(lead, "[")
	if word == "" && !bracket {
		return "Search options", searchHints
	}
	key, part, named := strings.Cut(strings.ToLower(word), ":")
	if !named && !bracket {
		var out []hint
		for _, h := range searchHints {
			if k, ok := strings.CutSuffix(h.text, ":"); ok && strings.HasPrefix(k, key) {
				out = append(out, h)
			}
		}
		if strings.HasPrefix("id", key) {
			out = append(out, hint{text: "id:", note: "the file's ID"})
		}
		return "Keys", out
	}
	if named && !v.isKey[key] {
		return "", nil
	}
	prior := v.terms(v.query[:at])
	// Companion files are adjacent and share their skill's properties.
	// Count a skill just once unless the hint is for an individual file.
	unit := "file"
	if v.skills != nil && (!named || key != "file" && key != "id") {
		unit = "skill"
	}
	var eligible []*doc
	for _, d := range v.all {
		if unit == "skill" && len(eligible) > 0 && eligible[len(eligible)-1].domain == d.domain {
			continue
		}
		if !(v.hideOld && old(d)) && v.matches(d, prior) {
			if unit == "skill" {
				d = v.byID[d.domain]
			}
			eligible = append(eligible, d)
		}
	}
	if !named {
		count := map[string]int{}
		for _, d := range eligible {
			for _, k := range d.keys {
				if v.skills == nil || len(v.held(d, k)) > 0 {
					count[k]++
				}
			}
		}
		var out []hint
		for _, k := range v.keyList {
			if count[k] > 0 && strings.HasPrefix(k, key) {
				out = append(out, hint{text: k + ":", note: plural(count[k], unit)})
			}
		}
		return "Properties", out
	}
	part = strings.Trim(part, `"]`)
	if key == "since" && !bracket {
		var out []hint
		addPreset := func(val, label string) {
			cut := v.parseSince(val)
			if cut.invalid {
				return
			}
			n := 0
			for _, d := range eligible {
				if v.since(d, cut) {
					n++
				}
			}
			out = append(out, hint{text: "since:" + val, note: fmt.Sprintf("%-10s %s", plural(n, unit), label), done: true})
		}
		// Tab takes the first hint. A complete 4h must win over 24h.
		if part != "" && !slices.ContainsFunc(sincePresets, func(p [2]string) bool { return p[0] == part }) {
			addPreset(part, "custom")
		}
		for _, p := range sincePresets {
			if strings.Contains(p[0], part) {
				addPreset(p[0], p[1])
			}
		}
		return "Values of since", out
	}
	count, first := map[string]int{}, map[string]*doc{}
	var found []string
	for _, d := range eligible {
		seen := map[string]bool{}
		// A project key or group:NAME can complete to its display name.
		scope := v.skills != nil && key == "scope" && strings.Contains(strings.ToLower(v.skills[d.domain].Scope), part)
		for _, val := range v.held(d, key) {
			// A value with a quote cannot be written as one, so it is left out.
			low := strings.ToLower(val)
			if seen[low] || strings.Contains(val, `"`) || !scope && !strings.Contains(low, part) {
				continue
			}
			seen[low] = true
			if count[low]++; count[low] == 1 {
				found, first[low] = append(found, val), d
			}
		}
	}
	slices.SortStableFunc(found, func(a, b string) int { return count[strings.ToLower(b)] - count[strings.ToLower(a)] })
	var out []hint
	for _, val := range found {
		low := strings.ToLower(val)
		h := hint{text: key + `:"` + val + `"`, note: plural(count[low], unit), done: true}
		if key == "status" {
			h.dot = hue(first[low])
		}
		out = append(out, h)
	}
	return "Values of " + key, out
}

// moveHint moves the search box's selection by delta, returning false when no hint is shown.
func (v *viewer) moveHint(hs []hint, delta int) bool {
	if v.h <= 10 || len(hs) == 0 {
		return false
	}
	v.hintPick = max(-1, min(len(hs)-1, v.hintPick+delta))
	return true
}

// typed is where the term being typed begins: after the last space outside a phrase or
// brackets.
func typed(q string) int {
	start, quoted, bracket := 0, false, false
	for i, r := range q {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '[' && strings.TrimPrefix(q[start:i], "-") == "":
			bracket = true
		case r == ']':
			bracket = false
		case r == ' ' && !bracket:
			start = i + 1
		}
	}
	return start
}

// splitTerm splits a term as typed into the - and [ before it, and the rest.
func splitTerm(word string) (string, string) {
	rest := strings.TrimPrefix(strings.TrimPrefix(word, "-"), "[")
	return word[:len(word)-len(rest)], rest
}

// complete puts h in place of the term being typed.
func (v *viewer) complete(h hint) {
	if h.text == "" {
		return
	}
	i := typed(v.query)
	lead, _ := splitTerm(v.query[i:])
	v.query = v.query[:i] + lead + h.text
	if h.done {
		if strings.HasSuffix(lead, "[") {
			v.query += "]"
		}
		v.query += " "
	}
}
