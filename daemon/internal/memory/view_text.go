package memory

import (
	"regexp"
	"strings"
	"unicode"
)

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
			if indent+cells(mark)+1 >= w {
				lines = append(lines, wrap(inline(trim, fg(252)), w)...)
				continue
			}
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
			// A minified skill file can be one long token. Do not
			// measure the entire remaining suffix again on each line.
			for width := cells(t); width > w; {
				head := cut(t, w)
				width -= cells(head)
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
