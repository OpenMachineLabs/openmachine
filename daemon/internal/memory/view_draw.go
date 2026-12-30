package memory

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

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
	if d.folder == "skills" {
		switch d.standing {
		case "active":
			if d.id != d.domain {
				return 111
			}
			return 79
		case "draft", "waiting":
			return 221
		case "off", "paused", "disabled":
			return 241
		default:
			return 203
		}
	}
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
		unit := "file"
		if v.skills != nil {
			unit = "skill"
		}
		matched := plural(v.count, unit) + map[bool]string{true: " matches", false: " match"}[v.count == 1]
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
		help := help
		if v.skills != nil {
			help = slices.DeleteFunc(slices.Clone(help), func(k [2]string) bool { return k[0] == "l" || k[0] == "h" || k[0] == "backspace" })
		}
		x, y, w, h := s.box(62, len(help)+4, max(1, (v.h-len(help)-4)/2), "Keys")
		for i, k := range help[:max(0, min(len(help), h-2))] {
			if v.skills != nil && k[0] == "c" {
				k[1] = "copy the file"
			}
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
	{"v", "switch between memory and skill"},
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
	case v.skills != nil:
		s.put(2, 2, w-3, span{map[bool]string{true: "No skill matches", false: "No skills yet"}[v.query != ""], fg(243)})
	default:
		s.put(2, 2, w-3, span{map[bool]string{true: "No file matches", false: "No files yet"}[v.query != ""], fg(243)})
	}
	for i := v.top; i < min(len(v.rows), v.top+h); i++ {
		r, y, x := v.rows[i], 1+i-v.top, 1+2*v.rows[i].depth
		if i == v.sel {
			s.fill(0, y, w, 1, bg(map[bool]int{true: 236, false: 238}[v.reading]))
		}
		if v.skills != nil && (r.doc != nil || r.depth >= 2) {
			x += 2 // reserve a column for the skill's own expand arrow
		}
		if r.doc == nil {
			arrow := map[bool]string{true: "▾ ", false: "▸ "}[v.isOpen(r.key)]
			name, style := v.name(r.key), bold+fg(253)
			if r.key == groupsKey {
				name, style = "Groups", bold+fg(110)
				if v.skills == nil || !v.isOpen(r.key) {
					arrow = "◆ "
				}
			} else if r.depth > 0 {
				name, style = r.key[strings.LastIndex(r.key, "/")+1:], fg(250)
			}
			n := strconv.Itoa(r.n)
			if v.skills != nil && r.n == 0 {
				n = ""
			}
			s.put(w-1-len(n), y, len(n), span{n, fg(242)})
			s.put(x, y, w-x-len(n)-2, span{arrow, fg(243)}, span{name, style})
			continue
		}
		date := when(r.doc, false)
		if v.skills != nil {
			if r.doc.id != r.doc.domain {
				date = ""
			}
			if r.hasFiles() {
				s.put(x-2, y, 2, span{map[bool]string{true: "▾ ", false: "▸ "}[v.isOpen(r.key)], fg(243)})
			}
			if w-x < cells(label(r.doc))+cells(date)+4 {
				date = ""
			}
			if r.doc.standing == "draft" {
				date = "draft"
			}
		}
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
	if v.skills != nil {
		v.skillPage(t, d, w)
		return
	}
	t.add(nil, wrap([]span{{title(d), bold + fg(255)}}, w)...)
	facts := v.about(d)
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
	if v.skills != nil {
		return d.text
	}
	parts := []string{"# " + title(d), strings.Join(v.about(d), " · "), d.id, lead(d)}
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
func (v *viewer) about(d *doc) []string {
	facts := []string{status(d)}
	if d.mark != "" {
		facts = append(facts, "evidence "+d.mark)
	}
	project := d.str("project")
	if project == d.domain && v.name(project) != project {
		project = ""
	}
	for _, m := range []string{v.name(d.domain) + " › " + folderOf(d), when(d, true), d.str("author"), d.str("om_machine"), v.name(project)} {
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
		if !slices.Contains(naming, k) && !oneOf("id|created|kind|author|om_machine|om_machine_id|project|om_project_label|title|topic|claim|change|status|type|metric|value|direction|correctness", k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// folder lists a domain's folders, or a folder's files, each file a link.
func (v *viewer) folder(t *text, r row, w int) {
	if v.skills != nil {
		v.skillScope(t, r, w)
		return
	}
	if r.key == groupsKey {
		v.groups(t, w)
		return
	}
	key, sub, _ := strings.Cut(r.key, "/")
	heading := v.name(key)
	if sub != "" {
		heading += " › " + sub
	}
	t.add(nil, []span{{heading, bold + fg(255)}}, []span{{inUseOf(r.use, r.all), fg(246)}})
	if r.depth == 0 && len(v.in) > 0 && r.key != "global" {
		m := v.member[r.key]
		groups := groupsIn(m)
		if len(groups) == 0 {
			t.add(nil, []span{{shownGroups(groups), fg(243)}})
		}
		for _, g := range groups {
			line := []span{{"group ", fg(246)}, {g, bold + fg(110)}}
			if others := slices.DeleteFunc(slices.Clone(v.in[g]), func(q string) bool { return strings.EqualFold(q, m.str("project")) }); len(others) > 0 {
				for i, p := range others {
					others[i] = v.name(p)
				}
				if slices.Contains(others, g) {
					t.add(nil, line)
					line = []span{{"Other projects  " + strings.Join(others, ", "), fg(246)}}
				} else {
					line = append(line, span{", with " + strings.Join(others, ", "), fg(246)})
				}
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

func (v *viewer) groups(t *text, w int) {
	t.add(nil, []span{{"Groups", bold + fg(255)}})
	t.add(nil, wrap([]span{{plural(len(v.in), "group") + " · to change one, tell your agent", fg(246)}}, w)...)
	if v.many {
		t.add(nil, []span{{"+", bold + fg(221)}, {" in more than one group", fg(246)}})
	}
	for _, row := range v.table {
		t.gap()
		name, style := strings.TrimSuffix(row[0], ":"), bold+fg(110)
		if name == "no group" {
			name, style = "Ungrouped", bold+fg(249)
		}
		projects := row[1:]
		t.add(nil, wrap([]span{{name, style}, {"  " + plural(len(projects), "project"), fg(246)}}, w)...)
		for i, p := range projects {
			branch, continuation := "├─ ", "│  "
			if i == len(projects)-1 {
				branch, continuation = "└─ ", "   "
			}
			key, shared := strings.CutSuffix(p, "+")
			width := w - 3
			if shared {
				width-- // Keep the + with the name, even at the right edge.
			}
			lines := wrap([]span{{v.name(key), fg(252)}}, width)
			if shared {
				last := len(lines) - 1
				lines[last] = append(lines[last], span{"+", bold + fg(221)})
			}
			for _, line := range lines {
				t.add(nil, append([]span{{branch, fg(243)}}, line...))
				branch = continuation
			}
		}
	}
}

const (
	viewBrand = "om "
	memoryTab = " memory "
	skillTab  = " skill "
)

func (v *viewer) drawBars(s *screen, where string) {
	s.fill(0, 0, v.w, 1, bg(235))
	root := "~/.openmachine/memory"
	mem, skill := bold+fg(235)+bg(110), fg(250)
	if v.skills != nil {
		root = "~/.openmachine/skills"
		mem, skill = skill, mem
	}
	x := s.put(1, 0, v.w, span{viewBrand, bold + fg(252)}, span{memoryTab, mem}, span{skillTab, skill})
	// The projects listed: one with only old files is hidden with them.
	projects := 0
	for _, r := range v.rows {
		if r.depth == 0 && r.key != groupsKey && (v.skills == nil || strings.HasPrefix(r.key, "project:")) {
			projects++
		}
	}
	right := inUseOf(v.used, v.total)
	if projects > 0 || v.skills == nil {
		right += " · " + plural(projects, "project")
	}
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
		s.put(x+2, 0, v.w, span{root, fg(245)})
	}
	s.put(from, 0, v.w-1-from, span{right, fg(250)})
	// The last copy's note takes the place of where the page is.
	tail := map[bool]span{true: v.note, false: {where, fg(243)}}[v.note.s != ""]
	at := max(1, v.w-1-cells(tail.s))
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
	case v.skills != nil:
		hints = v.skillHints(at - 1)
	case v.reading || v.zoom:
		hints = []string{"↑↓", "scroll", "space", "page", "←", "list", "c", "copy", "z", "full width", "l", "links", "p", "properties", "?", "help"}
	default:
		hints = []string{"↑↓", "move", "→←", "open", "enter", "read", "/", "search", "l", "links", "h", map[bool]string{true: "show old", false: "hide old"}[v.hideOld], "?", "help", "q", "quit"}
	}
	if len(v.history) > 0 && !v.typing && v.popup == "" {
		hints = append([]string{"⌫", "back"}, hints...)
	}
	gap := "   "
	if v.skills != nil {
		gap = "  "
	}
	var spans []span
	for i := 0; i < len(hints); i += 2 {
		spans = append(spans, span{hints[i], bold + fg(252)}, span{" " + hints[i+1] + gap, fg(243)})
	}
	s.put(1, v.h-1, at-1, spans...)
	s.put(at, v.h-1, v.w-1-at, tail)
}
