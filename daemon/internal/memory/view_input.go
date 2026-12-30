package memory

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The tab labels are ASCII. Only a press on the other label switches views.
func (v *viewer) switchTab(k key) bool {
	if k.name == "v" {
		return !v.typing && v.popup == ""
	}
	if k.name != "click" || k.y != 0 || v.w < 30 || v.h < 8 {
		return false
	}
	x := k.x - 1 - len(viewBrand)
	if v.skills != nil {
		return x >= 0 && x < len(memoryTab)
	}
	return x >= len(memoryTab) && x < len(memoryTab)+len(skillTab)
}

// handle acts on one key, and reports whether the view goes on.
func (v *viewer) handle(k key) bool {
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
	v.note = span{}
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
		if v.skills != nil {
			v.reading, v.zoom = false, false
		}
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
		if v.skills != nil && v.zoom {
			v.reading, v.zoom = false, false
		} else {
			v.reading = v.readable() && !v.reading
		}
	case "p":
		v.props = !v.props
	case "h":
		if v.skills != nil {
			return true
		}
		v.hideOld = !v.hideOld
		v.build()
	case "z":
		v.zoom = v.readable() && !v.zoom
	case "l":
		if d := v.doc(); d != nil && v.skills == nil {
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
		case !v.readable() || !reading && k.name == "right" && r.hasFiles():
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
		v.reveal(d)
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
	case (!v.readable() || r.hasFiles()) && v.isOpen(r.key):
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
		if r := v.rows[i]; r.hasFiles() && x <= 2*r.depth+2 {
			v.sel, v.reading = i, false
			v.setOpen(r.key, !v.isOpen(r.key))
			v.build()
			return
		}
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

// reveal opens the ancestors of a file, including nested skill folders.
func (v *viewer) reveal(d *doc) {
	if v.skills == nil {
		v.setOpen(d.domain, true)
		v.setOpen(d.domain+"/"+folderOf(d), true)
		return
	}
	for id := d.id; strings.LastIndexByte(id, '/') > 0; {
		id = id[:strings.LastIndexByte(id, '/')]
		v.setOpen(id, true)
	}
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
		v.reveal(d)
		v.build()
		if i := slices.IndexFunc(v.rows, func(r row) bool { return r.doc == d }); i >= 0 {
			v.sel = i
			return
		}
	}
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
