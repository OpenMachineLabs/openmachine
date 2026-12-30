package memory

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A Terminal is the person's terminal that view draws on. Its caller owns the system calls:
// Raw has it pass each key as typed and returns what sets it back, Size returns its columns
// and rows, and Copy, when set, puts text on the clipboard; when not, view asks the terminal
// to, with OSC 52. Skills supplies the inventory reader and the paths it watches.
type Terminal struct {
	Raw    func() (restore func(), err error)
	Size   func() (cols, rows int, err error)
	Copy   func(string) error
	Skills func(self, home string) (read func() ([]SkillPage, error), watch []string)
}

// view is om memory view: the store as a person reads it in a terminal, its folders on the
// left and the chosen file on the right. It only reads.
func (c *command) view() error {
	if c.tty == nil {
		return fmt.Errorf("view needs a terminal; an agent reads the store with %s memory query and %s memory get", c.self, c.self)
	}
	return c.browse(false)
}

// ViewSkills opens the same terminal on the Skill tab.
func ViewSkills(self, home string, tty *Terminal, in io.Reader, out, stderr io.Writer) error {
	c := &command{self: self, home: home, root: storeRoot(home), tty: tty, stdin: in, stdout: out, stderr: stderr}
	return c.browse(true)
}

func (c *command) browse(startSkills bool) error {
	mem := newViewer(func() string { return stamp(c.root) }, c.newShelf)
	skills := c.skillViewer()
	defer func() {
		io.WriteString(c.stderr, mem.said)
		io.WriteString(c.stderr, skills.said)
		if mem.store != nil {
			c.store = mem.store
			c.updates()
		}
	}()
	if startSkills {
		return skills.run(c.tty, c.stdin, c.stdout, mem)
	}
	return mem.run(c.tty, c.stdin, c.stdout, skills)
}

func newViewer(version func() string, read func() shelf) *viewer {
	return &viewer{version: version, read: read, open: map[string]bool{}, folded: map[string]bool{}, props: true, hideOld: true}
}

// Check the tab before handling any keys sent with the switch. Take the stamp
// before the read so a change during the read is picked up on the next check.
func (v *viewer) activate() error {
	last := v.version()
	if v.byID == nil || v.stamp != last {
		sh := v.read()
		if sh.err != nil {
			return sh.err
		}
		sh.stamp = last
		v.take(sh)
	} else if !v.refresh.IsZero() && time.Now().After(v.refresh) {
		v.build()
	}
	// Only the visible tab watches for changes. A late read stays on its old channel.
	done, fresh := make(chan struct{}), make(chan shelf)
	v.stop, v.fresh = done, fresh
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(time.Second):
			}
			if now := v.version(); now != last {
				last = now
				sh := v.read()
				sh.stamp = now
				select {
				case fresh <- sh:
				case <-done:
					return
				}
			}
		}
	}()
	return nil
}

// run keeps one terminal and input reader for both tabs.
func (v *viewer) run(tty *Terminal, in io.Reader, out io.Writer, other *viewer) error {
	if err := v.activate(); err != nil {
		return err
	}
	defer func() { close(v.stop) }()
	if v.clip = tty.Copy; v.clip == nil {
		v.clip = func(s string) error {
			_, err := io.WriteString(out, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(s))+"\a")
			return err
		}
	}
	other.clip = v.clip
	// A signal from outside ends the view, so the terminal is set back.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, stops...)
	defer signal.Stop(stop)
	restore, err := tty.Raw()
	if err != nil {
		return err
	}
	defer restore()
	// The other screen, no cursor, no wrap at the right edge, and clicks, drags and the wheel sent as SGR mouse reports.
	io.WriteString(out, "\x1b[?1049h\x1b[?25l\x1b[?7l\x1b[?1000h\x1b[?1002h\x1b[?1006h")
	defer io.WriteString(out, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?7h\x1b[?25h\x1b[?1049l")
	input, done := make(chan []byte), make(chan struct{})
	defer close(done)
	go func() {
		defer close(input)
		for {
			b := make([]byte, 1024)
			n, err := in.Read(b)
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
	// The size is read again at each tick, so a resized window is drawn again.
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	pending := "" // the start of a key sequence the next read ends
	held := false // pending was there at the last tick
	afterCR := false
	for dirty := true; ; {
		cols, rows, err := tty.Size()
		if err != nil {
			return err
		}
		if dirty || cols != v.w || rows != v.h {
			v.w, v.h = cols, rows
			if _, err := io.WriteString(out, v.draw()); err != nil {
				return err
			}
		}
		dirty = false
		// A new read waits while the button is held or a popup is open: they hold what was read before.
		ready := v.fresh
		if v.down != nil || v.popup != "" {
			ready = nil
		}
		select {
		case sh := <-ready:
			if sh.err != nil {
				return sh.err
			}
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
				if v.switchTab(k) {
					if err := other.activate(); err != nil {
						v.note = span{err.Error(), fg(203)}
						continue
					}
					close(v.stop)
					v.down, v.mark, v.note, v.popup = nil, nil, span{}, ""
					v, other = other, v
					v.w, v.h = cols, rows
					continue
				}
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
	stamp   string
	err     error
	skills  map[string]*SkillPage // non-nil only for om skill view
	store   *store
	said    string // what the read said on standard error, a line for each file or folder it skipped
	domains []string
	labels  labels
	display map[string]string // local, human-readable names, including any disambiguation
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
	version  func() string
	read     func() shelf
	stop     chan struct{}
	fresh    <-chan shelf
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

	visible map[string][]*doc // matching skills and their files by folder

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

func (r row) hasFiles() bool { return r.doc != nil && r.n > 0 }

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

// kinds are the folders view shows under a project: experiments are records on disk, shown apart.
var kinds = []string{"knowledge", "experiments", "records", "events"}

// Only homonyms need a qualifier. Prefer the local repository owner or
// folder, then a short ordinal for copies with no distinct local hint.
func (names labels) forView(links []binding, home string) map[string]string {
	hints := map[string]string{}
	for _, b := range links {
		if b.Key == "" || hints[b.Key] != "" {
			continue
		}
		hint := cmp.Or(b.Owner, filepath.Base(b.Path))
		if strings.EqualFold(hint, b.Label) && filepath.Dir(b.Path) != home {
			hint = filepath.Base(filepath.Dir(b.Path))
		}
		if validLabel(hint) && !strings.EqualFold(hint, b.Label) {
			hints[b.Key] = hint
		}
	}
	byName := map[string][]string{}
	for key, name := range names {
		if name != "" {
			byName[foldProject(name)] = append(byName[foldProject(name)], key)
		}
	}
	display := map[string]string{}
	for _, keys := range byName {
		slices.Sort(keys)
		for i, key := range keys {
			label := names[key]
			if len(keys) > 1 {
				hint := hints[key]
				if hint == "" || slices.ContainsFunc(keys, func(other string) bool { return other != key && strings.EqualFold(hints[other], hint) }) {
					hint = fmt.Sprintf("#%d", i+1)
				}
				label += " · " + hint
			}
			display[key] = label
		}
	}
	return display
}

func (v *shelf) name(key string) string { return cmp.Or(v.display[key], key) }

// newShelf reads the store under root, and works out what view shows of it.
func (c *command) newShelf() shelf {
	var warn strings.Builder
	s := load(c.root, func(string) bool { return true }, &warn)
	s.attachSources(true)
	v := shelf{store: s, labels: s.labels(nil), said: warn.String(), domains: s.domains, byID: s.byID, folders: map[string][]*doc{}, lower: map[*doc]string{}, back: map[string][]link{}}
	links, err := c.bindings()
	if err != nil {
		v.said += err.Error() + "\n"
	}
	v.display = v.labels.forView(links, c.home)
	// Group commands also embed the keys in the generated text. Render those
	// with the same names as the tree, leaving authored notes untouched.
	var pairs []string
	for key, name := range v.display {
		if key != name {
			pairs = append(pairs, key, name)
		}
	}
	friendly := strings.NewReplacer(pairs...)
	docs := slices.DeleteFunc(slices.Clone(s.docs), func(d *doc) bool { return d.bare })
	slices.SortFunc(docs, func(a, b *doc) int { return strings.Compare(b.stamp(), a.stamp()) })
	v.all, v.isKey = docs, map[string]bool{"kind": true, "status": true, "folder": true, "id": true, "contributor": true, "from": true}
	for _, d := range docs {
		if membership(d) {
			d.val["claim"] = claimOf(v.name(d.str("project")), d.list("groups"))
			if strings.TrimSpace(d.body) == "Written by "+d.str("reason")+"." {
				d.val["reason"] = friendly.Replace(d.str("reason"))
			}
			if strings.HasPrefix(d.body, "Written by ") {
				d.body = friendly.Replace(d.body)
			}
		}
		for _, key := range d.keys {
			if !v.isKey[key] {
				v.keyList = append(v.keyList, key)
			}
			v.isKey[key] = true
		}
		v.folders[d.domain+"/"+folderOf(d)] = append(v.folders[d.domain+"/"+folderOf(d)], d)
		v.lower[d] = strings.ToLower(d.text)
		if label := v.name(d.domain); label != d.domain {
			v.lower[d] += "\n" + strings.ToLower(label)
		}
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
	in, current := s.grouped()
	v.table, v.many = groupTable(s.projects(), in, current)
	v.in, v.member = in, map[string]*doc{}
	for _, m := range current {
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
	if v.skills != nil {
		v.skillRows()
	} else {
		v.memoryRows()
	}
	if v.sel = slices.IndexFunc(v.rows, func(r row) bool { return r.id() == keep }); v.sel < 0 {
		v.sel = max(0, slices.IndexFunc(v.rows, func(r row) bool { return r.doc != nil && (v.skills == nil || v.matches(r.doc, v.filter)) }))
	}
}

func (v *viewer) memoryRows() {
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
}

func (v *viewer) doc() *doc {
	if r := v.row(); r != nil {
		return r.doc
	}
	return nil
}

// readable reports whether the chosen row is read as a page: a file, or the Memory Groups row.
func (v *viewer) readable() bool {
	r := v.row()
	return r != nil && (r.doc != nil || r.key == groupsKey && v.skills == nil)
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
