package memory

import (
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A Terminal is the person's terminal that view draws on. Its caller owns the system calls:
// Raw has it pass each key as typed and returns what sets it back, Size returns its columns
// and rows, and Copy, when set, puts text on the clipboard; when not, view asks the terminal
// to, with OSC 52.
type Terminal struct {
	Raw  func() (restore func(), err error)
	Size func() (cols, rows int, err error)
	Copy func(string) error
}

// view is om memory view: the store as a person reads it in a terminal, its folders on the
// left and the chosen file on the right. It only reads.
func (c *command) view() error {
	if c.tty == nil {
		return fmt.Errorf("view needs a terminal; an agent reads the store with %s memory query and %s memory get", c.self, c.self)
	}
	// The stamp is taken before the read, so a file written during it is read again.
	last := stamp(c.root)
	v := &viewer{open: map[string]bool{}, folded: map[string]bool{}, props: true, hideOld: true}
	v.take(newShelf(c.root))
	// What the last read says on standard error is said once the terminal is set back.
	defer func() {
		io.WriteString(c.stderr, v.said)
		c.store = v.store
		c.updates()
	}()
	if v.clip = c.tty.Copy; v.clip == nil {
		v.clip = func(s string) error {
			_, err := io.WriteString(c.stdout, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(s))+"\a")
			return err
		}
	}
	// A signal from outside ends the view, so the terminal is set back.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, stops...)
	defer signal.Stop(stop)
	restore, err := c.tty.Raw()
	if err != nil {
		return err
	}
	defer restore()
	// The other screen, no cursor, no wrap at the right edge, and clicks, drags and the wheel sent as SGR mouse reports.
	io.WriteString(c.stdout, "\x1b[?1049h\x1b[?25l\x1b[?7l\x1b[?1000h\x1b[?1002h\x1b[?1006h")
	defer io.WriteString(c.stdout, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?7h\x1b[?25h\x1b[?1049l")
	input, done := make(chan []byte), make(chan struct{})
	defer close(done)
	go func() {
		defer close(input)
		for {
			b := make([]byte, 1024)
			n, err := c.stdin.Read(b)
			if n > 0 {
				select {
				case input <- b[:n]:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// Once a second the store is read again, away from the keys, when its stamp has changed.
	fresh := make(chan shelf)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Second):
			}
			if now := stamp(c.root); now != last {
				last = now
				select {
				case fresh <- newShelf(c.root):
				case <-done:
					return
				}
			}
		}
	}()
	// The size is read again at each tick, so a resized window is drawn again.
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	pending := "" // the start of a key sequence the next read ends
	held := false // pending was there at the last tick
	afterCR := false
	for dirty := true; ; {
		cols, rows, err := c.tty.Size()
		if err != nil {
			return err
		}
		if dirty || cols != v.w || rows != v.h {
			v.w, v.h = cols, rows
			if _, err := io.WriteString(c.stdout, v.draw()); err != nil {
				return err
			}
		}
		dirty = false
		// A new read waits while the button is held or a popup is open: they hold what was read before.
		ready := fresh
		if v.down != nil || v.popup != "" {
			ready = nil
		}
		select {
		case sh := <-ready:
			v.take(sh)
			dirty = true
		case b, open := <-input:
			if !open {
				return nil
			}
			// CRLF is one Enter even when the read ends at CR.
			s := string(b)
			if afterCR {
				s = strings.TrimPrefix(s, "\n")
			}
			afterCR = strings.HasSuffix(s, "\r")
			var got []key
			got, pending = keys(pending + strings.ReplaceAll(s, "\r\n", "\r"))
			held = false
			for _, k := range got {
				if !v.handle(k) {
					return nil
				}
			}
			dirty = true
		case now := <-tick.C:
			if ready != nil && !v.refresh.IsZero() && now.After(v.refresh) {
				v.build()
				dirty = true
			}
			// A lone ESC that nothing followed for a whole tick is the Esc key.
			if pending == "\x1b" && held {
				pending, dirty = "", true
				if !v.handle(key{name: "esc"}) {
					return nil
				}
			}
			held = pending != ""
			// A drag held on the bar above or below the page goes on scrolling it.
			if d := v.down; d != nil && (d.y < 1 || d.y > v.h-2) {
				v.drag(*d)
				dirty = true
			}
		case <-stop:
			return nil
		}
	}
}

// A shelf is one read of the store, and what view shows of it.
type shelf struct {
	store   *store
	said    string // what the read said on standard error, a line for each file or folder it skipped
	domains []string
	byID    map[string]*doc
	folders map[string][]*doc // each domain/folder's files, newest first
	lower   map[*doc]string   // each file's text in lower case, for search
	back    map[string][]link // the files that name each file
	all     []*doc            // every file shown, newest first
	isKey   map[string]bool   // the keys a search can name
	keyList []string          // the properties the files have, sorted

	// The Groups page as om memory groups lists it, whether a project there is in two groups
	// or more, each group's projects, and each top folder's project's membership.
	table  [][]string
	many   bool
	in     map[string][]string
	member map[string]*doc
}

// A viewer is what view shows and where the person is in it.
type viewer struct {
	shelf
	open     map[string]bool // the folders open, by domain or domain/folder
	folded   map[string]bool // folders closed in the current search
	rows     []row           // the list on the left
	count    int             // the files in it
	used     int             // of the files the search leaves, those in use
	total    int             // the files the search leaves
	sel, top int             // the chosen row, and the first on screen
	scroll   int             // the first line of the right pane on screen
	shown    string          // the row the right pane was drawn for
	history  []string        // the files links were followed from, by ID
	reading  bool            // the keys scroll the right pane, not the list
	zoom     bool            // the right pane at full width, without the list
	props    bool            // properties shown
	hideOld  bool            // hide replaced, superseded and archived files
	query    string          // the search: words, "a phrase", key:value or [key:value], each after - to leave out
	filter   []term          // query parsed for the current list and folder pages
	now      time.Time       // one clock reading for the list and its hints
	refresh  time.Time       // next time a relative filter or hint can change
	hintAt   [4]int          // the search hints as drawn: from and to column, first row, how many
	hintBox  [4]int          // the search box as drawn: from and to column, top and bottom row
	hintPick int             // the chosen search hint, or -1 for the input line
	hintTop  int             // the first search hint shown
	typing   bool            // keys go to the search
	popup    string          // "help" or "links"
	links    []link          // the links popup's
	pick     int             // the chosen link
	pickTop  int             // the first link the popup shows
	pickBox  [3]int          // the popup's columns as drawn, from and to, and how many links it shows
	w, h     int
	listW    int // the list's width as last drawn, 0 when hidden

	pane         text               // the right pane's lines as last drawn
	pageX, pageW int                // the column they start at, and their width
	down         *key               // the left button's press on the right pane, then where it was dragged, until it comes up
	from         int                // where in pane the press was, as spot gives it
	mark         *[2]int            // the selection: where the drag began and where it is, each a line of pane times pageW plus a cell
	note         span               // what the last copy says in the bar, until the next key or report
	clip         func(string) error // what puts text on the clipboard
}

// groupsKey is the Groups row's, which no folder's name can be.
const groupsKey = "/groups"

type row struct {
	depth int
	key   string // a folder's domain or domain/folder
	doc   *doc
	n     int // the files shown in it; for Groups, its groups
	use   int // of the files the search leaves, those in use
	all   int // the files the search leaves
}

func (r row) id() string {
	if r.doc != nil {
		return r.doc.id
	}
	return r.key
}

type link struct {
	rel string
	doc *doc   // nil when no file of id is read
	id  string // the file it leads to
}

// file draws where l leads: the file's color and label in style, or the ID of a file that is missing.
func (l link) file(style string) []span {
	if l.doc == nil {
		return []span{{"○ ", fg(240)}, {"missing " + l.id, fg(243)}}
	}
	return []span{{"● ", fg(hue(l.doc))}, {label(l.doc), style}}
}

var (
	// kinds are the folders view shows under a project: experiments are records on disk, shown apart.
	kinds = []string{"knowledge", "experiments", "records", "events"}
	// backName says what a file is to one that names it under a key.
	backName = map[string]string{"evidence": "evidence for", "replaces": "replaced by", "supersedes": "superseded by", "baseline": "baseline of", "target": "event", "by": "named by", "archives": "undone by"}
)

// newShelf reads the store under root, and works out what view shows of it.
func newShelf(root string) shelf {
	var warn strings.Builder
	s := load(root, func(string) bool { return true }, &warn)
	v := shelf{store: s, said: warn.String(), domains: s.domains, byID: s.byID, folders: map[string][]*doc{}, lower: map[*doc]string{}, back: map[string][]link{}}
	docs := slices.DeleteFunc(slices.Clone(s.docs), func(d *doc) bool { return d.bare })
	slices.SortFunc(docs, func(a, b *doc) int { return strings.Compare(b.stamp(), a.stamp()) })
	v.all, v.isKey = docs, map[string]bool{"kind": true, "status": true, "folder": true, "id": true}
	for _, d := range docs {
		for _, key := range d.keys {
			if !v.isKey[key] {
				v.keyList = append(v.keyList, key)
			}
			v.isKey[key] = true
		}
		v.folders[d.domain+"/"+folderOf(d)] = append(v.folders[d.domain+"/"+folderOf(d)], d)
		v.lower[d] = strings.ToLower(d.text)
		for _, key := range naming {
			for _, id := range d.names(key) {
				v.back[id] = append(v.back[id], link{backName[key], d, d.id})
			}
		}
		for _, id := range d.mentions() {
			v.back[id] = append(v.back[id], link{"mentioned in", d, d.id})
		}
	}
	// [since] is a property only when a file has it. Bare since: is always a filter.
	v.isKey["since"] = true
	v.table, v.many = s.table()
	v.in, v.member = s.grouped(), map[string]*doc{}
	for _, m := range s.memberships() {
		v.member[m.domain] = m
	}
	slices.Sort(v.keyList)
	return v
}

// take shows sh in place of what was shown, where the person is: the chosen file and its row
// on screen, the search, the folders opened and closed, and where the page is. The selection
// and the page's links are let go, as they are in the page drawn from the read before.
func (v *viewer) take(sh shelf) {
	v.shelf, v.mark, v.pane.to = sh, nil, nil
	// Top folders start closed. A folder first seen with files starts open when it holds
	// conclusions or a few files, and then stays as the person leaves it.
	for key, files := range v.folders {
		if _, known := v.open[key]; !known {
			v.open[key] = strings.HasSuffix(key, "/knowledge") || len(files) <= 5
		}
	}
	sel := v.sel
	v.build()
	v.top = max(0, v.top+v.sel-sel)
}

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
			in = t.value == "" && !t.exact && has || slices.ContainsFunc(held(d, t.key), func(val string) bool {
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
func held(d *doc, key string) []string {
	s := ""
	switch key {
	case "status":
		s = status(d)
	case "folder":
		s = d.domain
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
	var eligible []*doc
	for _, d := range v.all {
		if !(v.hideOld && old(d)) && v.matches(d, prior) {
			eligible = append(eligible, d)
		}
	}
	if !named {
		count := map[string]int{}
		for _, d := range eligible {
			for _, k := range d.keys {
				count[k]++
			}
		}
		var out []hint
		for _, k := range v.keyList {
			if count[k] > 0 && strings.HasPrefix(k, key) {
				out = append(out, hint{text: k + ":", note: plural(count[k], "file")})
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
			out = append(out, hint{text: "since:" + val, note: fmt.Sprintf("%-10s %s", plural(n, "file"), label), done: true})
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
		for _, val := range held(d, key) {
			// A value with a quote cannot be written as one, so it is left out.
			low := strings.ToLower(val)
			if seen[low] || strings.Contains(val, `"`) || !strings.Contains(low, part) {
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
		h := hint{text: key + `:"` + val + `"`, note: plural(count[low], "file"), done: true}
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

func old(d *doc) bool { return oneOf("replaced|superseded|archived", d.standing) }

// inUse reports whether d is memory in use: not old, and not an event, which only says what
// became of another file.
func inUse(d *doc) bool { return d.folder != "events" && !old(d) }

// folderOf is the folder view shows d in: its own, but experiments for an experiment.
func folderOf(d *doc) string {
	if d.str("kind") == "experiment" {
		return "experiments"
	}
	return d.folder
}

func (v *viewer) isOpen(key string) bool {
	if v.query != "" {
		return !v.folded[key]
	}
	return v.open[key]
}

func (v *viewer) setOpen(key string, open bool) {
	if v.query != "" {
		v.folded[key] = !open
	} else {
		v.open[key] = open
	}
}

// build lays out the list again, keeping the chosen row when it is still there, else
// choosing the first file.
func (v *viewer) build() {
	v.now, v.refresh = time.Now(), time.Time{}
	v.filter = v.terms(v.query)
	keep := ""
	if r := v.row(); r != nil {
		keep = r.id()
	}
	v.rows, v.count, v.used, v.total = nil, 0, 0, 0
	if len(v.in) > 0 && v.query == "" {
		v.rows = append(v.rows, row{key: groupsKey, n: len(v.in)})
	}
	for _, domain := range v.domains {
		var inner []row
		n, used, total := 0, 0, 0
		for _, kind := range kinds {
			key := domain + "/" + kind
			files, u, a := v.files(key)
			used, total = used+u, total+a
			if len(files) == 0 {
				continue
			}
			n += len(files)
			inner = append(inner, row{depth: 1, key: key, n: len(files), use: u, all: a})
			if v.isOpen(key) {
				for _, d := range files {
					inner = append(inner, row{depth: 2, doc: d})
				}
			}
		}
		v.used, v.total = v.used+used, v.total+total
		if n > 0 {
			v.count += n
			v.rows = append(v.rows, row{key: domain, n: n, use: used, all: total})
			if v.isOpen(domain) {
				v.rows = append(v.rows, inner...)
			}
		}
	}
	if v.sel = slices.IndexFunc(v.rows, func(r row) bool { return r.id() == keep }); v.sel < 0 {
		v.sel = max(0, slices.IndexFunc(v.rows, func(r row) bool { return r.doc != nil }))
	}
}

func (v *viewer) doc() *doc {
	if r := v.row(); r != nil {
		return r.doc
	}
	return nil
}

// readable reports whether the chosen row is read as a page: a file, or the Groups row.
func (v *viewer) readable() bool {
	r := v.row()
	return r != nil && (r.doc != nil || r.key == groupsKey)
}

// handle acts on one key, and reports whether the view goes on.
func (v *viewer) handle(k key) bool {
	v.note = span{}
	switch k.name {
	case "drag", "release":
		// They count only after a press on the right pane, which a key or another press forgets.
		if v.down != nil {
			v.drag(k)
		}
		return true
	case "wheelup", "wheeldown":
	default:
		v.mark, v.down = nil, nil
	}
	switch {
	case k.name == "ctrl-c":
		return false
	case v.popup == "help":
		v.popup = ""
	case v.popup == "links":
		v.popup = ""
		switch i := v.pickTop + k.y - linksY - 2; k.name {
		case "up", "k":
			v.pick, v.popup = max(0, v.pick-1), "links"
		case "down", "j":
			v.pick, v.popup = min(len(v.links)-1, v.pick+1), "links"
		case "enter", "right":
			v.follow(v.links[v.pick].doc)
		case "click":
			if inside := k.x >= v.pickBox[0] && k.x < v.pickBox[1]; inside && i >= v.pickTop && i < min(len(v.links), v.pickTop+v.pickBox[2]) {
				v.follow(v.links[i].doc)
			}
		}
	case v.typing:
		switch k.name {
		case "esc":
			v.typing = false
			v.endSearch()
			return true
		case "enter":
			if _, hs := v.hints(); v.h > 10 && v.hintPick >= 0 && v.hintPick < len(hs) {
				v.complete(hs[v.hintPick])
				break
			}
			v.typing = false
			return true
		case "backspace":
			_, size := utf8.DecodeLastRuneInString(v.query)
			v.query = v.query[:len(v.query)-size]
		case "up", "down":
			delta := map[string]int{"up": -1, "down": 1}[k.name]
			if _, hs := v.hints(); !v.moveHint(hs, delta) {
				v.move(delta)
			}
			return true
		case "wheelup", "wheeldown":
			delta := map[string]int{"wheelup": -1, "wheeldown": 1}[k.name]
			if k.x >= v.hintBox[0] && k.x < v.hintBox[1] && k.y >= v.hintBox[2] && k.y < v.hintBox[3] {
				if _, hs := v.hints(); v.moveHint(hs, delta) {
					return true
				}
			}
			if k.x < v.listW {
				v.move(delta)
			}
			return true
		case "tab":
			_, hs := v.hints()
			if len(hs) == 0 {
				return true
			}
			i := 0
			if v.h > 10 && v.hintPick >= 0 && v.hintPick < len(hs) {
				i = v.hintPick
			}
			v.complete(hs[i])
		case "click":
			_, hs := v.hints()
			i := v.hintTop + k.y - v.hintAt[2]
			if k.x < v.hintAt[0] || k.x >= v.hintAt[1] || k.y < v.hintAt[2] || k.y >= v.hintAt[2]+v.hintAt[3] || i < 0 || i >= len(hs) {
				return true
			}
			v.complete(hs[i])
		default:
			if utf8.RuneCountInString(k.name) != 1 {
				return true
			}
			v.query += k.name
		}
		clear(v.folded)
		v.hintPick, v.hintTop, v.sel = -1, 0, len(v.rows) // so that build chooses the first file
		v.build()
	default:
		return v.key(k)
	}
	return true
}

func (v *viewer) key(k key) bool {
	reading := v.reading || v.zoom
	switch k.name {
	case "q":
		return false
	case "?":
		v.popup = "help"
	case "/":
		v.typing, v.hintPick, v.hintTop = true, -1, 0
	case "esc":
		switch {
		case v.zoom:
			v.zoom = false
		case v.reading:
			v.reading = false
		case v.query != "":
			v.endSearch()
		}
	case "tab", "btab":
		v.reading = v.readable() && !v.reading
	case "p":
		v.props = !v.props
	case "h":
		v.hideOld = !v.hideOld
		v.build()
	case "z":
		v.zoom = v.readable() && !v.zoom
	case "l":
		if d := v.doc(); d != nil {
			if v.links = v.linksOf(d); len(v.links) > 0 {
				v.popup, v.pick, v.pickTop = "links", 0, 0
			}
		}
	case "backspace":
		if n := len(v.history); n > 0 {
			d := v.byID[v.history[n-1]]
			v.history = v.history[:n-1]
			if d != nil {
				v.jump(d)
			}
		}
	case "up", "k", "down", "j":
		n := map[string]int{"up": -1, "k": -1, "down": 1, "j": 1}[k.name]
		if reading {
			v.scrollBy(n)
		} else {
			v.move(n)
		}
	case "pgup", "b":
		v.scrollBy(-max(1, v.h-4))
	case "pgdn", " ":
		v.scrollBy(max(1, v.h-4))
	case "home", "g", "end", "G":
		n := map[string]int{"home": -1 << 30, "g": -1 << 30, "end": 1 << 30, "G": 1 << 30}[k.name]
		if reading {
			v.scrollBy(n)
		} else {
			v.move(n)
		}
	case "right", "enter":
		switch r := v.row(); {
		case r == nil:
		case !v.readable():
			v.setOpen(r.key, k.name == "right" || !v.isOpen(r.key))
			v.build()
		case v.reading && k.name == "enter":
			v.zoom = true
		default:
			v.reading = true
		}
	case "left":
		v.left()
	case "c":
		if d := v.doc(); d != nil {
			v.toClipboard(v.copyText(d), "the file")
		}
	case "click":
		// A press on the right pane acts when the button comes up: a click, unless it drags.
		if k.x >= v.listW && k.y >= 1 && k.y <= v.h-2 {
			v.down, v.from = &k, v.spot(k.x, k.y)
		} else {
			v.click(k.x, k.y)
		}
	case "wheelup", "wheeldown":
		n := map[string]int{"wheelup": -1, "wheeldown": 1}[k.name]
		if k.x >= v.listW {
			v.scrollBy(3 * n)
		} else {
			v.move(n)
		}
	}
	return true
}

func (v *viewer) row() *row {
	if v.sel >= 0 && v.sel < len(v.rows) {
		return &v.rows[v.sel]
	}
	return nil
}

// endSearch clears the search and keeps the chosen file, opening its folders.
func (v *viewer) endSearch() {
	v.query = ""
	if d := v.doc(); d != nil {
		v.open[d.domain], v.open[d.domain+"/"+folderOf(d)] = true, true
	}
	v.build()
}

func (v *viewer) move(n int) { v.sel = max(0, min(len(v.rows)-1, v.sel+n)) }

// scrollBy scrolls the right pane by n lines, within the lines last drawn.
func (v *viewer) scrollBy(n int) { v.scroll = max(0, min(v.scroll+n, len(v.pane.lines)-(v.h-2))) }

func (v *viewer) left() {
	r := v.row()
	switch {
	case v.zoom:
		v.zoom = false
	case v.reading:
		v.reading = false
	case r == nil:
	case !v.readable() && v.isOpen(r.key):
		v.setOpen(r.key, false)
		v.build()
	default:
		for i := v.sel - 1; i >= 0; i-- {
			if v.rows[i].depth < r.depth {
				v.sel = i
				return
			}
		}
	}
}

// click acts on a click at the cell x, y: in the list it chooses a row, and opens or closes
// a folder; on the right it follows the link it is on.
func (v *viewer) click(x, y int) {
	switch i := v.top + y - 1; {
	case y < 1 || y > v.h-2:
	case x >= v.listW:
		if line := v.scroll + y - 1; line >= 0 && line < len(v.pane.to) && v.pane.to[line] != nil {
			v.follow(v.pane.to[line])
		} else {
			v.reading = v.readable()
		}
	case i < len(v.rows):
		if i == v.sel && v.readable() {
			v.reading = true
			return
		}
		v.sel, v.reading = i, false
		if r := v.rows[i]; !v.readable() {
			v.setOpen(r.key, !v.isOpen(r.key))
			v.build()
		}
	}
}

// drag moves the selection's end to where the button was dragged or let go, scrolling the
// page a line when that is on the bar above or below it. Let go, it copies what it selected,
// or, when it never moved, clicks where it was pressed.
func (v *viewer) drag(k key) {
	if v.mark == nil && (k.x != v.down.x || k.y != v.down.y) {
		v.reading, v.mark = v.readable(), &[2]int{v.from, v.from}
	}
	if v.mark != nil {
		switch {
		case k.name == "release": // the edges scroll only while the button is held
		case k.y < 1:
			v.scrollBy(-1)
		case k.y > v.h-2:
			v.scrollBy(1)
		}
		v.mark[1], v.down = v.spot(k.x, k.y), &k
	}
	if k.name == "release" {
		if v.mark == nil {
			v.click(k.x, k.y)
		} else if s, n := v.copied(); s != "" {
			v.toClipboard(s, plural(n, "line"))
		}
		v.down = nil
	}
}

// spot is where in pane x, y is, held inside the right pane: its line times pageW plus its
// cell. Below the text it is just past the text's end.
func (v *viewer) spot(x, y int) int {
	line := v.scroll + max(0, min(v.h-3, y-1))
	if line >= len(v.pane.lines) {
		return len(v.pane.lines) * v.pageW
	}
	return line*v.pageW + max(0, min(v.pageW-1, x-v.pageX))
}

// marked are the first and last of cells, pane's line i as drawn, that the selection holds;
// the first is after the last when it holds none. A wide character's right half holds it.
func (v *viewer) marked(i int, cells []cell) (int, int) {
	if v.mark == nil {
		return 0, -1
	}
	from, to := max(0, min(v.mark[0], v.mark[1])-i*v.pageW), min(v.pageW-1, max(v.mark[0], v.mark[1])-i*v.pageW)
	if from <= to && cells[from].s == "" {
		from--
	}
	return from, to
}

// copied is the selected text as the screen shows it, and how many lines it spans. A line
// that wrap broke off joins the one before it, without what was put before its mark, as one
// paragraph; other lines keep apart.
func (v *viewer) copied() (string, int) {
	var b strings.Builder
	n := 0
	for i, line := range v.pane.lines {
		row := newScreen(v.pageW, 1)
		end := row.put(0, 0, v.pageW, line...)
		from, to := v.marked(i, row.c)
		if from > to {
			continue
		}
		join, at := "\n", 0
		for _, sp := range line {
			if eaten, ok := strings.CutPrefix(sp.style, wrapped); ok {
				join, from = eaten, max(from, at)
			}
			at += cells(sp.s)
		}
		if n++; n > 1 {
			b.WriteString(join)
		}
		text := ""
		for c := from; c <= to && c < end; c++ {
			text += row.c[c].s
		}
		b.WriteString(strings.TrimRight(text, " "))
	}
	return strings.TrimRight(b.String(), " "), n
}

// toClipboard puts s on the clipboard, and says in the bar that it copied what, or why not.
func (v *viewer) toClipboard(s, what string) {
	v.note = span{"copied " + what, fg(114)}
	if err := v.clip(s); err != nil {
		v.note = span{"could not copy: " + err.Error(), fg(203)}
	}
}

// follow opens d from a link, so that backspace returns to the file it was followed from.
// A link to a missing file opens nothing.
func (v *viewer) follow(d *doc) {
	if d == nil {
		return
	}
	if from := v.doc(); from != nil && from != d {
		v.history = append(v.history, from.id)
	}
	v.jump(d)
}

// jump chooses d in the list, opening its folders, showing old files when d is old, and
// clearing the search when it hides d.
func (v *viewer) jump(d *doc) {
	if old(d) {
		v.hideOld = false
	}
	for _, clear := range []bool{false, true} {
		if clear {
			v.query = ""
		}
		v.setOpen(d.domain, true)
		v.setOpen(d.domain+"/"+folderOf(d), true)
		v.build()
		if i := slices.IndexFunc(v.rows, func(r row) bool { return r.doc == d }); i >= 0 {
			v.sel = i
			return
		}
	}
}

// linksOf lists the files d names, under a key and then in its text, and then the files that
// name it. A file that is missing is listed by its ID.
func (v *viewer) linksOf(d *doc) []link {
	var links []link
	add := func(rel, id string) {
		if to := v.byID[id]; to != nil && !to.bare {
			links = append(links, link{rel, to, id})
		} else if !v.store.exists(id) {
			links = append(links, link{rel, nil, id})
		}
	}
	for _, key := range naming {
		for _, id := range d.names(key) {
			add(key, id)
		}
	}
	for _, id := range d.mentions() {
		add("mentions", id)
	}
	return append(links, v.back[d.id]...)
}

// What a file is called, and how it stands.

func title(d *doc) string {
	switch {
	case d.folder == "knowledge":
		return d.str("topic")
	case d.folder == "events":
		return d.str("type") + " " + d.str("target")
	case d.str("kind") == "experiment":
		return d.str("change")
	}
	return d.str("title")
}

func label(d *doc) string {
	if pct, ok := d.raw["change_pct"]; ok {
		if !strings.HasPrefix(pct, "-") {
			pct = "+" + pct
		}
		return title(d) + "  " + pct + "%"
	}
	return title(d)
}

func status(d *doc) string {
	switch {
	case d.folder == "events":
		return d.str("type")
	case d.folder == "knowledge" || old(d):
		return d.standing
	case d.str("kind") == "experiment":
		return d.str("status")
	}
	return d.str("kind")
}

// hue is the color of how d stands; its folder says what it is: green what holds, yellow what
// waits for the person, red what is not kept, grey what is not in use, blue the rest. Each pair
// stays apart for the common kinds of color blindness.
func hue(d *doc) int {
	if !inUse(d) {
		return 241
	}
	if c, ok := map[string]int{"current": 79, "adopted": 79, "pending": 221, "disputed": 221, "rejected": 203, "failed": 203, "invalid": 203, "not_run": 241}[status(d)]; ok {
		return c
	}
	return 111
}

func when(d *doc, long bool) string {
	t, err := time.Parse(time.RFC3339Nano, d.str("created"))
	now := time.Now()
	switch t = t.Local(); {
	case err != nil:
		return ""
	case long:
		return t.Format("Jan 2, 2006 15:04")
	case t.YearDay() == now.YearDay() && t.Year() == now.Year():
		return t.Format("15:04")
	}
	return t.Format("Jan 2")
}

// Drawing.

type span struct{ s, style string }

// inUseOf says how many files are in use, and when some are old, how many there are in all.
func inUseOf(use, all int) string {
	if use == all {
		return strconv.Itoa(use) + " in use"
	}
	return strconv.Itoa(use) + " in use · " + strconv.Itoa(all) + " in all"
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func fg(n int) string { return "\x1b[38;5;" + strconv.Itoa(n) + "m" }
func bg(n int) string { return "\x1b[48;5;" + strconv.Itoa(n) + "m" }

const bold, underline = "\x1b[1m", "\x1b[4m"

func (v *viewer) draw() string {
	s := newScreen(v.w, v.h)
	v.hintAt, v.hintBox = [4]int{}, [4]int{}
	if v.w < 30 || v.h < 8 {
		v.pageW = 0 // so that a drag selects nothing
		s.put(0, 0, v.w, span{"Make the window larger", ""})
		return s.String()
	}
	listW, list, page := min(46, max(30, v.w*2/5)), true, true
	if v.w < 80 {
		listW, list, page = v.w, !v.reading, v.reading
	}
	if v.zoom {
		list, page = false, true
	}
	v.listW = 0
	if list {
		v.listW = listW
		v.drawList(s, listW)
	}
	if list && page {
		for y := 1; y < v.h-1; y++ {
			s.put(listW, y, 1, span{"│", fg(map[bool]int{true: 240, false: 237}[v.reading])})
		}
	}
	where := ""
	if page {
		x, w := listW+2, v.w-listW-4
		if !list {
			w = min(v.w-6, 100)
			x = (v.w - w) / 2
		}
		where = v.drawPage(s, x, w)
	}
	switch {
	case v.typing:
		heading, hs := v.hints()
		tip := 0
		if heading == "Search options" && v.h > 11 {
			tip = 1
		}
		shown := max(0, min(len(hs), v.h-10-tip))
		extra := 0
		if shown > 0 {
			extra = shown + 2 + tip
		}
		x, y, w, h := s.box(74, 4+extra, 2, "Search")
		v.hintBox = [4]int{x - 2, x + w + 2, y - 1, y + h + 1}
		s.put(x, y, w, append(append([]span{{"/ ", fg(110)}}, v.styled()...), span{"▏", fg(110)})...)
		matched := plural(v.count, "file") + map[bool]string{true: " matches", false: " match"}[v.count == 1]
		if v.hideOld && v.total > v.count {
			matched += fmt.Sprintf(" (%d old hidden)", v.total-v.count)
		}
		s.put(x, y+1, w, span{matched, fg(243)})
		v.hintAt = [4]int{x - 2, x + w + 2, y + 4, shown}
		if shown == 0 {
			v.hintPick, v.hintTop = -1, 0
		} else {
			if v.hintPick >= len(hs) {
				v.hintPick = len(hs) - 1
			}
			if v.hintPick >= 0 {
				v.hintTop = max(0, min(v.hintTop, v.hintPick), v.hintPick-shown+1)
			}
			v.hintTop = max(0, min(v.hintTop, len(hs)-shown))
			head := []span{{heading, bold + fg(245)}}
			if len(hs) > shown {
				head = append(head, span{fmt.Sprintf("  %d–%d of %d · ↑↓/wheel scroll", v.hintTop+1, v.hintTop+shown, len(hs)), fg(242)})
			}
			s.put(x, y+3, w, head...)
			padW := 0
			for _, hn := range hs[v.hintTop : v.hintTop+shown] {
				tw := cells(hn.text)
				if hn.dot != 0 {
					tw += 2
				}
				padW = max(padW, tw)
			}
			padW = min(26, padW+2)
			for i := 0; i < shown; i++ {
				idx := v.hintTop + i
				hn := hs[idx]
				if idx == v.hintPick {
					s.fill(x-1, y+4+i, w+2, 1, bg(239))
				}
				var spans []span
				tw := cells(hn.text)
				if hn.dot != 0 {
					spans = append(spans, span{"● ", fg(hn.dot)})
					tw += 2
				}
				spans = append(spans, span{hn.text + strings.Repeat(" ", max(1, padW-tw)), bold + fg(110)}, span{hn.note, fg(246)})
				s.put(x, y+4+i, w, spans...)
			}
			if tip > 0 {
				s.put(x, y+4+shown, w, span{searchTip, fg(242)})
			}
		}
	case v.popup == "help":
		x, y, w, h := s.box(62, len(help)+4, max(1, (v.h-len(help)-4)/2), "Keys")
		for i, k := range help[:max(0, min(len(help), h-2))] {
			s.put(x, y+1+i, w, span{fmt.Sprintf("%-15s", k[0]), bold + fg(252)}, span{k[1], fg(246)})
		}
	case v.popup == "links":
		x, y, w, h := s.box(76, len(v.links)+4, linksY, "Links")
		shown := max(0, min(len(v.links), h-2))
		v.pickBox = [3]int{x - 2, x + w + 2, shown}
		v.pickTop = max(0, min(v.pickTop, v.pick, len(v.links)-shown), v.pick-shown+1)
		for i := 0; i < shown; i++ {
			l := v.links[v.pickTop+i]
			if v.pickTop+i == v.pick {
				s.fill(x-1, y+1+i, w+2, 1, bg(239))
			}
			s.put(x, y+1+i, w, append([]span{{fmt.Sprintf("%-14s", l.rel), fg(245)}}, l.file(fg(253))...)...)
		}
	}
	v.drawBars(s, where)
	return s.String()
}

// linksY is the row the links popup starts at.
const linksY = 3

var help = [][2]string{
	{"↑ ↓   j k", "move, or scroll the file"},
	{"→ ←   click", "open and close a folder"},
	{"enter  tab", "read the file; enter again for full width"},
	{"space  b", "page down and up"},
	{"click a link", "open the file it names"},
	{"drag", "select text in the file and copy it"},
	{"c", "copy the file as Markdown"},
	{"l", "list the links to and from the file"},
	{"backspace", "back to the file the link was in"},
	{"/", "search words, key:value, since:3h, -word"},
	{"p", "show or hide properties"},
	{"h", "show or hide old files"},
	{"z", "full width"},
	{"esc  ←", "back"},
	{"q", "quit"},
}

func (v *viewer) drawList(s *screen, w int) {
	h := v.h - 2
	if v.sel < v.top {
		v.top = v.sel
	} else if v.sel >= v.top+h {
		v.top = v.sel - h + 1
	}
	v.top = max(0, min(v.top, len(v.rows)-h))
	switch {
	case len(v.rows) > 0 || v.typing && v.total > 0:
	case v.total > 0:
		s.put(2, 2, w-3, span{"Only old files; h shows them", fg(243)})
	default:
		s.put(2, 2, w-3, span{map[bool]string{true: "No file matches", false: "No files yet"}[v.query != ""], fg(243)})
	}
	for i := v.top; i < min(len(v.rows), v.top+h); i++ {
		r, y, x := v.rows[i], 1+i-v.top, 1+2*v.rows[i].depth
		if i == v.sel {
			s.fill(0, y, w, 1, bg(map[bool]int{true: 236, false: 238}[v.reading]))
		}
		if r.doc == nil {
			arrow := map[bool]string{true: "▾ ", false: "▸ "}[v.isOpen(r.key)]
			name, style := r.key, bold+fg(253)
			if r.key == groupsKey {
				arrow, name, style = "◆ ", "Groups", bold+fg(110)
			} else if r.depth > 0 {
				name, style = r.key[strings.Index(r.key, "/")+1:], fg(250)
			}
			n := strconv.Itoa(r.n)
			s.put(w-1-len(n), y, len(n), span{n, fg(242)})
			s.put(x, y, w-x-len(n)-2, span{arrow, fg(243)}, span{name, style})
			continue
		}
		date := when(r.doc, false)
		s.put(w-1-cells(date), y, cells(date), span{date, fg(241)})
		s.put(x, y, w-x-cells(date)-2, span{"● ", fg(hue(r.doc))}, span{label(r.doc), fg(map[bool]int{true: 243, false: 252}[old(r.doc)])})
	}
}

// drawPage draws the chosen file, or the chosen folder's files, and returns where in it the screen is.
func (v *viewer) drawPage(s *screen, x, w int) string {
	h := v.h - 2
	var t text
	if r := v.row(); r != nil && r.doc != nil {
		v.page(&t, r.doc, w)
	} else if r != nil {
		v.folder(&t, *r, w)
	}
	if r := v.row(); r != nil && r.id() != v.shown {
		v.scroll, v.shown, v.mark, v.down = 0, r.id(), nil, nil
	}
	// A selection is in the text as wrapped at one width.
	if w != v.pageW {
		v.mark, v.down = nil, nil
	}
	v.pane, v.pageX, v.pageW = t, x, w
	end := max(0, len(t.lines)-h)
	v.scroll = max(0, min(v.scroll, end))
	for i := v.scroll; i < min(len(t.lines), v.scroll+h); i++ {
		y := 1 + i - v.scroll
		n := s.put(x, y, w, t.lines[i]...)
		for c, last := v.marked(i, s.c[y*s.w+x:]); c <= last && c < n; c++ {
			s.c[y*s.w+x+c].bg = bg(24)
		}
	}
	if end == 0 {
		return ""
	}
	// A scroll bar on the window's edge.
	thumb := max(1, h*h/len(t.lines))
	at := v.scroll * (h - thumb) / end
	for y := 0; y < h; y++ {
		on := y >= at && y < at+thumb
		s.put(v.w-1, 1+y, 1, span{map[bool]string{true: "┃", false: "│"}[on], fg(map[bool]int{true: 244, false: 236}[on])})
	}
	switch v.scroll {
	case 0:
		return "top"
	case end:
		return "end"
	}
	return strconv.Itoa(100*v.scroll/end) + "%"
}

// A text is the right pane's lines, each with the file a click on it opens, if any.
type text struct {
	lines [][]span
	to    []*doc
}

func (t *text) add(to *doc, lines ...[]span) {
	for _, line := range lines {
		t.lines, t.to = append(t.lines, line), append(t.to, to)
	}
}

func (t *text) gap() {
	if n := len(t.lines); n > 0 && t.lines[n-1] != nil {
		t.lines, t.to = append(t.lines, nil), append(t.to, nil)
	}
}

// page is d as Obsidian shows a note: its title and how it stands, its properties, its body, then its links.
func (v *viewer) page(t *text, d *doc, w int) {
	t.add(nil, wrap([]span{{title(d), bold + fg(255)}}, w)...)
	facts := about(d)
	meta := []span{{"● " + facts[0], fg(hue(d))}}
	for i, m := range facts[1:] {
		color := fg(246)
		if i == 0 && d.mark != "" {
			color = fg(221)
		}
		meta = append(meta, span{"  ·  ", fg(239)}, span{m, color})
	}
	t.add(nil, wrap(meta, w)...)
	t.add(nil, []span{{d.id, fg(239)}})
	if lead := lead(d); lead != "" {
		t.gap()
		t.add(nil, wrap(inline(lead, fg(254)), w)...)
	}
	if keys := shownKeys(d); v.props && len(keys) > 0 {
		t.gap()
		t.add(nil, []span{{"Properties", bold + fg(245)}})
		kw := 0
		for _, k := range keys {
			kw = max(kw, len(k))
		}
		for _, k := range keys {
			for i, line := range wrap([]span{{value(d, k), fg(251)}}, w-kw-2) {
				t.add(nil, append([]span{{fmt.Sprintf("%-*s  ", kw, map[bool]string{true: k}[i == 0]), fg(243)}}, line...))
			}
		}
	}
	if body := strings.TrimSpace(d.body); body != "" {
		t.gap()
		t.add(nil, markdown(body, w)...)
	}
	if links := v.linksOf(d); len(links) > 0 {
		t.gap()
		t.add(nil, []span{{"Links", bold + fg(245)}, {"   click one, or press l", fg(240)}})
		for _, l := range links {
			t.add(l.doc, wrap(append([]span{{l.rel + "  ", fg(243)}}, l.file(underline+fg(111))...), w)...)
		}
	}
}

// copyText is d's page as Markdown, to copy: its title, how it stands, its lead, all its
// properties, its body and its links.
func (v *viewer) copyText(d *doc) string {
	parts := []string{"# " + title(d), strings.Join(about(d), " · "), d.id, lead(d)}
	if keys := shownKeys(d); len(keys) > 0 {
		props := "**Properties**"
		for _, k := range keys {
			props += "\n- " + k + ": " + value(d, k)
		}
		parts = append(parts, props)
	}
	parts = append(parts, strings.TrimSpace(d.body))
	if links := v.linksOf(d); len(links) > 0 {
		s := "**Links**"
		for _, l := range links {
			to := "missing " + l.id
			if l.doc != nil {
				to = label(l.doc)
			}
			s += "\n- " + l.rel + ": " + to
		}
		parts = append(parts, s)
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n\n")
}

// about is what a page says under a file's title: how it stands, what became of its evidence,
// then where, when, by whom, on which machine and for which project.
func about(d *doc) []string {
	facts := []string{status(d)}
	if d.mark != "" {
		facts = append(facts, "evidence "+d.mark)
	}
	for _, m := range []string{d.domain + " › " + folderOf(d), when(d, true), d.str("author"), d.str("om_machine"), d.str("project")} {
		if m != "" {
			facts = append(facts, m)
		}
	}
	return facts
}

// value is the text of d's key k: a list's items joined, a string unquoted, else its JSON.
func value(d *doc, k string) string {
	if list := d.list(k); list != nil {
		return strings.Join(list, ", ")
	}
	if _, ok := d.val[k].(string); ok {
		return d.str(k)
	}
	return d.raw[k]
}

// lead is what a file says first: a conclusion's claim, or an experiment's result.
func lead(d *doc) string {
	if d.folder == "knowledge" {
		return d.str("claim")
	}
	value, ok := d.raw["value"]
	if !ok || d.str("metric") == "" {
		return ""
	}
	lead := "**" + d.str("metric") + " " + value + "**"
	if dir := d.str("direction"); dir != "" {
		lead += " (" + dir + " is better)"
	}
	if c := d.str("correctness"); c != "" {
		lead += " · correctness " + c
	}
	return lead
}

// shownKeys are d's keys the page does not show elsewhere: not in its title, status line
// or lead, and not a link.
func shownKeys(d *doc) []string {
	var keys []string
	for _, k := range d.keys {
		if !slices.Contains(naming, k) && !oneOf("id|created|kind|author|om_machine|om_machine_id|project|title|topic|claim|change|status|type|metric|value|direction|correctness", k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// folder lists a domain's folders, or a folder's files, each file a link.
func (v *viewer) folder(t *text, r row, w int) {
	if r.key == groupsKey {
		v.groups(t, w)
		return
	}
	t.add(nil, []span{{strings.ReplaceAll(r.key, "/", " › "), bold + fg(255)}}, []span{{inUseOf(r.use, r.all), fg(246)}})
	if r.depth == 0 && len(v.in) > 0 && r.key != "global" {
		m := v.member[r.key]
		if len(groupsIn(m)) == 0 {
			t.add(nil, []span{{shownGroups(groupsIn(m)), fg(243)}})
		}
		for _, g := range groupsIn(m) {
			line := []span{{"group ", fg(246)}, {g, bold + fg(110)}}
			if others := slices.DeleteFunc(slices.Clone(v.in[g]), func(q string) bool { return strings.EqualFold(q, m.str("project")) }); len(others) > 0 {
				line = append(line, span{", with " + strings.Join(others, ", "), fg(246)})
			}
			t.add(nil, wrap(line, w)...)
		}
	}
	t.add(nil, nil)
	if r.depth == 0 {
		for _, kind := range kinds {
			if files, _, _ := v.files(r.key + "/" + kind); len(files) > 0 {
				t.add(nil, []span{{"▸ ", fg(243)}, {kind, fg(250)}, {"  " + strconv.Itoa(len(files)), fg(242)}})
			}
		}
		return
	}
	files, _, _ := v.files(r.key)
	for _, d := range files {
		t.add(d, wrap([]span{{"● ", fg(hue(d))}, {label(d), fg(252)}, {"  " + when(d, false), fg(241)}}, w)...)
	}
}

// groups is the Groups page: each group and its projects as om memory groups lists them,
// wrapped at w.
func (v *viewer) groups(t *text, w int) {
	t.add(nil, []span{{"Groups", bold + fg(255)}}, []span{{plural(len(v.in), "group") + " · to change one, tell your agent", fg(246)}}, nil)
	width := 0
	for _, row := range v.table {
		width = max(width, cells(row[0])+1)
	}
	for _, row := range v.table {
		style := bold + fg(110)
		if row[0] == "no group:" {
			style = bold + fg(245)
		}
		line, n := []span{{fmt.Sprintf("%-*s", width, row[0]), style}}, width
		for i, p := range row[1:] {
			if i > 0 && n+1+cells(p) > w {
				t.add(nil, line)
				line, n = []span{{strings.Repeat(" ", width), ""}, {"", wrapped + " "}}, width
			} else if i > 0 {
				line, n = append(line, span{" ", ""}), n+1
			}
			name, many := strings.CutSuffix(p, "+")
			line, n = append(line, span{name, fg(252)}), n+cells(p)
			if many {
				line = append(line, span{"+", bold + fg(221)})
			}
		}
		t.add(nil, line)
	}
	if v.many {
		t.gap()
		t.add(nil, []span{{"+", bold + fg(221)}, {" in more than one group", fg(243)}})
	}
}

func (v *viewer) drawBars(s *screen, where string) {
	s.fill(0, 0, v.w, 1, bg(235))
	x := s.put(1, 0, v.w, span{" om memory ", bold + fg(235) + bg(110)})
	// The projects listed: one with only old files is hidden with them.
	projects := 0
	for _, r := range v.rows {
		if r.depth == 0 && r.key != groupsKey {
			projects++
		}
	}
	right := inUseOf(v.used, v.total) + " · " + plural(projects, "project")
	if len(v.in) > 0 {
		right += " · " + plural(len(v.in), "group")
	}
	if v.query != "" {
		right = "search “" + strings.TrimSpace(v.query) + "” · " + inUseOf(v.used, v.total)
	}
	if !v.hideOld && v.used < v.total {
		right += " · old shown"
	}
	if n := strings.Count(v.said, "\n"); n > 0 {
		right += " · " + strconv.Itoa(n) + " unreadable"
	}
	// The store's path only where the counts leave room for it.
	from := max(x+2, v.w-1-cells(right))
	if from >= x+24 {
		s.put(x+2, 0, v.w, span{"~/.openmachine/memory", fg(245)})
	}
	s.put(from, 0, v.w-1-from, span{right, fg(250)})
	var hints []string
	switch {
	case v.typing:
		if v.hintPick >= 0 {
			hints = []string{"↑↓", "choose", "enter/tab", "pick", "esc", "clear"}
		} else {
			hints = []string{"type", "to search", "↑↓", "options", "tab", "complete", "enter", "keep", "esc", "clear"}
		}
	case v.popup == "links":
		hints = []string{"↑↓", "choose", "enter", "open", "esc", "close"}
	case v.reading || v.zoom:
		hints = []string{"↑↓", "scroll", "space", "page", "←", "list", "c", "copy", "z", "full width", "l", "links", "p", "properties", "?", "help"}
	default:
		hints = []string{"↑↓", "move", "→←", "open", "enter", "read", "/", "search", "l", "links", "h", map[bool]string{true: "show old", false: "hide old"}[v.hideOld], "?", "help", "q", "quit"}
	}
	if len(v.history) > 0 && !v.typing && v.popup == "" {
		hints = append([]string{"⌫", "back"}, hints...)
	}
	var spans []span
	for i := 0; i < len(hints); i += 2 {
		spans = append(spans, span{hints[i], bold + fg(252)}, span{" " + hints[i+1] + "   ", fg(243)})
	}
	// The last copy's note takes the place of where the page is.
	tail := map[bool]span{true: v.note, false: {where, fg(243)}}[v.note.s != ""]
	at := max(1, v.w-1-cells(tail.s))
	s.put(1, v.h-1, at-1, spans...)
	s.put(at, v.h-1, v.w-1-at, tail)
}

// box draws a framed popup in the middle at row y, and returns where its inside starts, and its width and height.
func (s *screen) box(w, h, y int, name string) (int, int, int, int) {
	w, h = min(w, s.w-4), min(h, s.h-1-y)
	x, line := (s.w-w)/2, fg(244)
	s.fill(x, y, w, h, bg(235))
	s.put(x, y, w, span{"╭─ ", line}, span{name, bold + fg(253)}, span{" " + strings.Repeat("─", max(0, w-5-cells(name))) + "╮", line})
	for j := y + 1; j < y+h-1; j++ {
		s.put(x, j, 1, span{"│", line})
		s.put(x+w-1, j, 1, span{"│", line})
	}
	s.put(x, y+h-1, w, span{"╰" + strings.Repeat("─", w-2) + "╯", line})
	return x + 2, y + 1, w - 4, h - 2
}

// Markdown, as lines of styled text no wider than w.

var (
	headingLine = regexp.MustCompile(`^#{1,6}\s+`)
	itemLine    = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+(.*)$`)
	inlineForm  = regexp.MustCompile("\\*\\*[^*]+\\*\\*|`[^`]+`|\\[[^\\]]+\\]\\([^)]+\\)|https?://[^\\s)>\\]]+|" + mentionForm.String())
)

func markdown(body string, w int) [][]span {
	var lines [][]span
	var para []string
	flush := func() {
		if len(para) > 0 {
			lines = append(lines, wrap(inline(strings.Join(para, " "), fg(252)), w)...)
			para = nil
		}
	}
	fence := false
	for _, line := range strings.Split(body, "\n") {
		trim := strings.TrimSpace(line)
		item := itemLine.FindStringSubmatch(line)
		if strings.HasPrefix(trim, "```") || fence || trim == "" || headingLine.MatchString(trim) || item != nil || strings.HasPrefix(trim, ">") {
			flush()
		}
		switch {
		case strings.HasPrefix(trim, "```"):
			fence = !fence
		case fence:
			lines = append(lines, []span{{"  " + line, fg(180)}})
		case trim == "":
			if len(lines) > 0 && lines[len(lines)-1] != nil {
				lines = append(lines, nil)
			}
		case headingLine.MatchString(trim):
			lines = append(lines, wrap([]span{{headingLine.ReplaceAllString(trim, ""), bold + fg(255)}}, w)...)
		case item != nil:
			mark := map[bool]string{true: item[2], false: "•"}[item[2][0] >= '0' && item[2][0] <= '9']
			indent := 2 + len(item[1])/2*2
			for i, l := range wrap(inline(item[3], fg(252)), w-indent-cells(mark)-1) {
				lead := strings.Repeat(" ", indent+cells(mark)+1)
				if i == 0 {
					lead = strings.Repeat(" ", indent) + mark + " "
				}
				lines = append(lines, append([]span{{lead, fg(244)}}, l...))
			}
		case strings.HasPrefix(trim, ">"):
			for _, l := range wrap(inline(strings.TrimSpace(trim[1:]), fg(246)), w-2) {
				lines = append(lines, append([]span{{"│ ", fg(240)}}, l...))
			}
		default:
			para = append(para, trim)
		}
	}
	flush()
	return lines
}

// inline styles **bold**, `code`, [links](...), bare URLs and IDs, which the page's links list.
func inline(s, base string) []span {
	var out []span
	last := 0
	for _, m := range inlineForm.FindAllStringIndex(s, -1) {
		out = append(out, span{s[last:m[0]], base})
		switch t := s[m[0]:m[1]]; {
		case strings.HasPrefix(t, "**"):
			out = append(out, span{t[2 : len(t)-2], bold + base})
		case t[0] == '`':
			out = append(out, span{t[1 : len(t)-1], fg(180)})
		case t[0] == '[':
			out = append(out, span{t[1:strings.Index(t, "](")], underline + fg(111)})
		case idForm.MatchString(t):
			out = append(out, span{t, fg(111)})
		default:
			out = append(out, span{t, underline + fg(111)})
		}
		last = m[1]
	}
	return append(out, span{s[last:], base})
}

// A line that wrap broke off starts with an empty span, which put draws as nothing, in the
// style wrapped and then what the break left out: a space, or nothing inside a word.
const wrapped = "wrapped:"

// wrap breaks spans into lines of at most w cells: between words, and inside a word longer than a line.
func wrap(spans []span, w int) [][]span {
	w = max(1, w)
	var lines [][]span
	var line []span
	n := 0
	add := func(t, style string) {
		if k := len(line); k > 0 && line[k-1].style == style {
			line[k-1].s += t
		} else {
			line = append(line, span{t, style})
		}
		n += cells(t)
	}
	next := func(eaten string) { lines, line, n = append(lines, line), []span{{"", wrapped + eaten}}, 0 }
	for _, sp := range spans {
		for _, t := range tokens(sp.s) {
			if t[0] == ' ' {
				if n > 0 && n+cells(t) <= w {
					add(t, sp.style)
				} else if n > 0 {
					next(" ")
				}
				continue
			}
			if n > 0 && n+cells(t) > w {
				next(map[bool]string{true: " "}[strings.HasSuffix(line[len(line)-1].s, " ")])
			}
			for cells(t) > w {
				head := cut(t, w)
				add(head, sp.style)
				next("")
				t = t[len(head):]
			}
			add(t, sp.style)
		}
	}
	if len(lines) == 0 || len(line) > 1 {
		next("")
	}
	return lines
}

// tokens splits s into runs of spaces, runs of other text, and single wide characters. A
// character of no width, such as a combining mark, stays with the one before it.
func tokens(s string) []string {
	var out []string
	start, prev := 0, -1
	for i, r := range s {
		if i > 0 && runeCells(r) == 0 {
			continue
		}
		kind := 1
		if r == ' ' {
			kind = 0
		} else if runeCells(r) == 2 {
			kind = 2
		}
		if i > start && (kind != prev || kind == 2) {
			out, start = append(out, s[start:i]), i
		}
		prev = kind
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// cut is the longest start of s, of at least one character, that fits in w cells.
func cut(s string, w int) string {
	n := 0
	for i, r := range s {
		if n += runeCells(r); n > w && i > 0 {
			return s[:i]
		}
	}
	return s
}

func cells(s string) int {
	n := 0
	for _, r := range s {
		n += runeCells(r)
	}
	return n
}

// wide are the characters a terminal gives two cells: East Asian wide characters and emoji.
var wide = [][2]rune{{0x1100, 0x115f}, {0x231a, 0x231b}, {0x23e9, 0x23ec}, {0x23f0, 0x23f0}, {0x23f3, 0x23f3},
	{0x25fd, 0x25fe}, {0x2614, 0x2615}, {0x2648, 0x2653}, {0x267f, 0x267f}, {0x2693, 0x2693}, {0x26a1, 0x26a1},
	{0x26aa, 0x26ab}, {0x26bd, 0x26be}, {0x26c4, 0x26c5}, {0x26ce, 0x26ce}, {0x26d4, 0x26d4}, {0x26ea, 0x26ea},
	{0x26f2, 0x26f3}, {0x26f5, 0x26f5}, {0x26fa, 0x26fa}, {0x26fd, 0x26fd}, {0x2705, 0x2705}, {0x270a, 0x270b},
	{0x2728, 0x2728}, {0x274c, 0x274c}, {0x274e, 0x274e}, {0x2753, 0x2755}, {0x2757, 0x2757}, {0x2795, 0x2797},
	{0x27b0, 0x27b0}, {0x27bf, 0x27bf}, {0x2b1b, 0x2b1c}, {0x2b50, 0x2b50}, {0x2b55, 0x2b55}, {0x2e80, 0x303e},
	{0x3040, 0xa4cf}, {0xac00, 0xd7a3}, {0xf900, 0xfaff}, {0xfe30, 0xfe6f}, {0xff00, 0xff60}, {0xffe0, 0xffe6},
	{0x1f004, 0x1f004}, {0x1f0cf, 0x1f0cf}, {0x1f18e, 0x1f18e}, {0x1f191, 0x1f19a}, {0x1f200, 0x1f251},
	{0x1f300, 0x1f64f}, {0x1f680, 0x1f6ff}, {0x1f7e0, 0x1f7eb}, {0x1f90c, 0x1f9ff}, {0x1fa70, 0x1faff}, {0x20000, 0x3fffd}}

// runeCells is how many cells r takes as put draws it.
func runeCells(r rune) int {
	switch {
	case r == '\t' || inert(r):
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	}
	for _, span := range wide {
		if r >= span[0] && r <= span[1] {
			return 2
		}
	}
	return 1
}

// A screen is one frame, cell by cell, written to the terminal at once.
type screen struct {
	w, h int
	c    []cell
}

// A cell holds one character, or "" for the right half of the wide character before it.
type cell struct{ s, style, bg string }

func newScreen(w, h int) *screen {
	s := &screen{w, h, make([]cell, w*h)}
	for i := range s.c {
		s.c[i].s = " "
	}
	return s
}

// set writes ch at cell i, and a wide character's right half after it, blanking a wide
// character it cuts in two.
func (s *screen) set(i int, ch, style string, wide bool) {
	if s.c[i].s == "" {
		s.c[i-1].s = " "
	}
	s.c[i].s, s.c[i].style = ch, style
	if wide {
		i++
		s.c[i].s, s.c[i].style = "", style
	}
	if i+1 < len(s.c) && s.c[i+1].s == "" {
		s.c[i+1].s = " "
	}
}

func (s *screen) fill(x, y, w, h int, background string) {
	for j := max(0, y); j < min(s.h, y+h); j++ {
		for i := max(0, x); i < min(s.w, x+w); i++ {
			s.set(j*s.w+i, " ", "", false)
			s.c[j*s.w+i].bg = background
		}
	}
}

// put writes spans at x, y in at most w cells, ending in … when they do not fit, and returns
// the cells written. A control or bidirectional formatting character prints as ·, so that a
// file cannot drive the terminal or reorder what it shows. A combining mark joins the
// character before it, and other characters of no width are left out.
func (s *screen) put(x, y, w int, spans ...span) int {
	if w = min(w, s.w-x); y < 0 || y >= s.h || x < 0 || w <= 0 || len(spans) == 0 {
		return 0
	}
	total := 0
	for _, sp := range spans {
		total += cells(sp.s)
	}
	limit, n, last := w, 0, -1
	if total > w {
		limit = w - 1
	}
write:
	for _, sp := range spans {
		for _, r := range sp.s {
			switch {
			case r == '\t':
				r = ' '
			case inert(r):
				r = '·'
			}
			rw := runeCells(r)
			if rw == 0 {
				if last >= 0 && unicode.In(r, unicode.Mn, unicode.Me) {
					s.c[last].s += string(r)
				}
				continue
			} else if n+rw > limit {
				break write
			}
			last = y*s.w + x + n
			s.set(last, string(r), sp.style, rw == 2)
			n += rw
		}
	}
	if total > w {
		s.set(y*s.w+x+n, "…", spans[len(spans)-1].style, false)
		n++
	}
	return n
}

// inert reports whether put draws r as ·: a control character, or a bidirectional
// formatting character, which would reorder what the terminal shows.
func inert(r rune) bool {
	return controlRune(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
}

func (s *screen) String() string {
	var b strings.Builder
	b.WriteString("\x1b[H")
	style := ""
	for y := 0; y < s.h; y++ {
		if y > 0 {
			b.WriteString("\r\n")
		}
		for _, c := range s.c[y*s.w : (y+1)*s.w] {
			if c.s == "" {
				continue
			}
			if c.bg+c.style != style {
				style = c.bg + c.style
				b.WriteString("\x1b[0m" + style)
			}
			b.WriteString(c.s)
		}
	}
	return b.String() + "\x1b[0m"
}

// A key is one key pressed, or a press, drag or release of the button or a turn of the wheel at the cell x, y.
type key struct {
	name string
	x, y int
}

var (
	mouseReport = regexp.MustCompile(`^\x1b\[<(\d+);(\d+);(\d+)([Mm])`)
	keyNames    = map[string]string{"[A": "up", "[B": "down", "[C": "right", "[D": "left", "OA": "up", "OB": "down", "OC": "right", "OD": "left",
		"[5~": "pgup", "[6~": "pgdn", "[H": "home", "[F": "end", "OH": "home", "OF": "end", "[1~": "home", "[4~": "end", "[Z": "btab"}
	byteNames = map[rune]string{0x1b: "esc", '\r': "enter", '\n': "enter", '\t': "tab", 0x7f: "backspace", 0x08: "backspace", 0x03: "ctrl-c"}
)

// keys reads what the terminal sent: a character, a key's escape sequence or a mouse report
// each, and returns the start of a sequence that the next read ends.
func keys(s string) ([]key, string) {
	var out []key
	for s != "" {
		if m := mouseReport.FindStringSubmatch(s); m != nil {
			button, _ := strconv.Atoi(m[1])
			x, _ := strconv.Atoi(m[2])
			y, _ := strconv.Atoi(m[3])
			out = append(out, mouse(button, x, y, m[4] == "M")...)
			s = s[len(m[0]):]
			continue
		}
		if len(s) >= 2 && s[0] == 0x1b && (s[1] == '[' || s[1] == 'O') {
			j := 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			switch {
			case j == len(s), s[1:j+1] == "[M" && len(s) < j+4:
				return out, s
			case s[1:j+1] == "[M": // a mouse report in the older form: button, column and row, each plus 32
				b := int(s[3]) - 32 // 3 is a release, but 67 is the wheel turning right
				out = append(out, mouse(b, int(s[4])-32, int(s[5])-32, b&3 != 3 || b&64 != 0)...)
				s = s[j+4:]
			default:
				if name, ok := keyNames[s[1:j+1]]; ok {
					out = append(out, key{name: name})
				}
				s = s[j+1:]
			}
			continue
		}
		if s == "\x1b" || !utf8.FullRuneInString(s) {
			return out, s
		}
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if name := byteNames[r]; name != "" {
			out = append(out, key{name: name})
		} else if r >= 0x20 && r != utf8.RuneError {
			out = append(out, key{name: string(r)})
		}
	}
	return out, ""
}

// mouse is a press or drag of the left button, a release, or a turn of the wheel, at column x
// and row y, counted from 1. Any release ends a drag, whatever keys are held: the older form
// does not say which button came up.
func mouse(button, x, y int, press bool) []key {
	name := "release"
	if press {
		name = map[int]string{0: "click", 32: "drag", 64: "wheelup", 65: "wheeldown"}[button]
	}
	if name == "" {
		return nil
	}
	return []key{{name, x - 1, y - 1}}
}
