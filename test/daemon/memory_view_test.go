package daemon

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// A person reads the store in a terminal: a conclusion with its properties and links, a
// click on a link that opens its evidence, backspace back to the conclusion, and a search.
// A file's text cannot drive the terminal, and the terminal is set back at the end.
func TestMemoryView(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	const (
		conclusion = "K-20261201T100000.000000Z-0000000a"
		experiment = "EXP-20261201T090000.000000Z-0000000b"
		note       = "NOTE-20261201T080000.000000Z-0000000c"
	)
	put := func(folder, id, doc string) {
		dir := filepath.Join(m.store, "training", folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".md"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The conclusion's text names its own evidence and itself, which add no link.
	put("knowledge", conclusion, strings.Replace(memDoc(memConclusion, `id: "`+conclusion+`"`, `evidence: ["`+experiment+`", "`+note+`", "EXP-20261201T070000.000000Z-0000000d"]`), "The body.", "Shown by "+experiment+"; see "+conclusion+".", 1))
	put("records", experiment, memDoc(memExperiment, `id: "`+experiment+`"`, `change: "Batch 24"`, `change_pct: -12.5`, `status: "adopted"`, `project: "asr-v2"`))
	put("records", note, "---\nid: \""+note+"\"\nkind: \"note\"\nauthor: \"claude\"\nproject: \"asr\"\ntitle: \"An old process held the GPU\"\ntags: []\n---\n"+
		"before \x1b]52;c;aGk=\x07 after \x1b[2J and \u202egnirts\u202c.\n\nneedle 中文 cafe\u0301 か\u3099\n\nSee https://example.com/gpu\n\nRan as "+experiment+" and "+experiment+", then NOTE-20261201T050000.000000Z-0000000f.\n")
	put("records", "NOTE-20261201T060000.000000Z-0000000e", "not a document")

	v := memView(t, m, 110, 30)

	// Top folders start closed, each counted as a project; with no group, no Groups row and no
	// project's groups. In one, its conclusion comes first: its claim, properties and the links
	// to its evidence.
	v.screen("▸ training", "3 in use · 1 project · 1 unreadable", "!Groups", "!no group")
	v.send("\x1b[C")
	v.screen("▾ training")
	v.send("\x1b[B\x1b[B")
	rows := v.screen("Batch 24 is the largest that fits")
	page := strings.Join(rows, "\n")
	for _, want := range []string{"asr-batch-size", "● current  ·  evidence missing", "Properties", "basis", "user_stated", "Links", "evidence  ● An old process held the GPU", "evidence  ○ missing EXP-20261201T070000.000000Z-0000000d"} {
		if !strings.Contains(page, want) {
			t.Errorf("the conclusion's page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "mentions") || strings.Contains(page, "mentioned in") {
		t.Errorf("the conclusion's text added a link:\n%s", page)
	}
	// A click on its evidence opens the experiment, also when the click comes in two reads.
	clicked := false
	for y, row := range rows {
		if i := strings.Index(row, "evidence  ● Batch 24  -12.5%"); i >= 0 {
			x := utf8.RuneCountInString(row[:i]) + 1
			v.send("\x1b[<0;")
			time.Sleep(50 * time.Millisecond)
			v.send(fmt.Sprintf("%d;%dM\x1b[<0;%d;%dm", x, y+1, x, y+1))
			clicked = true
		}
	}
	if !clicked {
		t.Fatalf("no link to the experiment:\n%s", page)
	}
	page = strings.Join(v.screen("audio_hours_per_wall_sec 0.153 (higher is better)"), "\n")
	// An experiment is a record on disk, and the view shows it in a folder of its own.
	if !strings.Contains(page, "evidence for  ● asr-batch-size") || !strings.Contains(page, "● adopted  ·  training › experiments") || strings.Count(page, "mentioned in  ● An old process held the GPU") != 1 {
		t.Errorf("the experiment's page:\n%s", page)
	}
	// Esc, with nothing typed, leaves a search on the file it started from.
	v.send("/")
	v.screen("3 files match")
	v.send("\x1b")
	v.screen("audio_hours_per_wall_sec 0.153 (higher is better)", "!files match")
	// Backspace returns to the conclusion the link was in.
	v.send("\x7f")
	v.screen("Batch 24 is the largest that fits")
	// The links popup, scrolled down in a short window, is drawn whole when the window grows.
	v.resize(110, 9)
	v.send("l")
	v.screen("evidence      ● Batch 24", "!evidence      ● An old process")
	v.send("\x1b[B")
	v.screen("evidence      ● An old process", "!evidence      ● Batch 24")
	v.resize(110, 30)
	v.screen("evidence      ● Batch 24", "evidence      ● An old process")
	v.send("q")
	v.screen("!evidence      ●")
	// A link to a missing file opens nothing.
	v.send("l")
	v.screen("evidence      ○ missing EXP-20261201T070000.000000Z-0000000d")
	v.send("\x1b[B\x1b[B\r")
	v.screen("Batch 24 is the largest that fits", "!evidence      ○")
	// In a search, enter keeps the file chosen among the matches.
	v.send("/batch")
	v.screen("2 files match")
	v.send("\x1b[B\x1b[B\r")
	v.screen("search “batch” · 2 in use", "audio_hours_per_wall_sec 0.153 (higher is better)")
	// Close experiments, then follow the conclusion's link back into it without losing the search.
	v.send("\x1b[D\r/\t\r") // Tab has no completion for "batch" and leaves the folder closed.
	v.screen("search “batch”", "▸ experiments", "!▾ experiments")
	v.send("kl\r")
	v.screen("search “batch”", "▾ experiments", "audio_hours_per_wall_sec 0.153 (higher is better)")
	// A search finds the note by its text, which shows with its control characters inert.
	v.send("\x1b")
	rows = v.screen("!search “batch”")
	// A click closes the records folder; a search still finds the note, and ending it keeps the note.
	for y, row := range rows {
		if i := strings.Index(row, "▾ records"); i >= 0 {
			x := utf8.RuneCountInString(row[:i]) + 1
			v.send(fmt.Sprintf("\x1b[<0;%d;%dM", x, y+1))
		}
	}
	v.screen("▸ records")
	v.send("/needle\r")
	page = strings.Join(v.screen("before ·]52;c;aGk=· after ·[2J and ·gnirts·."), "\n")
	// Combining marks stay with the character before them.
	if !strings.Contains(page, "needle 中文 cafe\u0301 か\u3099") || !strings.Contains(page, "· 1 in use") ||
		strings.Count(page, "mentions  ● Batch 24") != 1 || !strings.Contains(page, "mentions  ○ missing NOTE-20261201T050000.000000Z-0000000f") {
		t.Errorf("the search's page:\n%s", page)
	}
	v.send("\x1b")
	v.screen("needle 中文", "!search “needle”", "▾ records")
	// Under the search box are its options. A word begins a key, tab puts it in, and the
	// values of that key show with how many files hold each.
	v.send("/")
	v.screen("Search options", "status:", "folder:", "!domain:", "[basis:user_stated]")
	v.send("sta\t")
	v.screen("Values of status", `● status:"adopted"`, `● status:"current"`, `status:"note"`)
	// A click on a value puts it in, which matches that value and no other, as many files as
	// it says; - leaves out the files that match what follows.
	v.send("\x1b/project:")
	rows = v.screen(`project:"asr-v2"`, `project:"asr"     1 file`)
	for y, row := range rows {
		if i := strings.Index(row, `project:"asr"`); i >= 0 {
			v.send(fmt.Sprintf("\x1b[<0;%d;%dM", utf8.RuneCountInString(row[:i])+1, y+1))
		}
	}
	v.screen(`/ project:"asr" `, "1 file matches")
	v.send("-kind:note")
	v.screen("-kind:note▏", "0 files match")
	// In brackets a key is a key, so one no file has matches none.
	v.send("\x1b/[nokey:x]")
	v.screen("/ [nokey:x]▏", "0 files match")
	// Inside a phrase a word is not a key, so tab puts none in.
	v.send("\x1b/\"needle k\t")
	v.screen(`/ "needle k▏`)
	// A property, a phrase and a URL, which is a word since no file has a key https.
	for search, want := range map[string]string{"[basis:user_stated]": "Batch 24 is the largest that fits", `"held the"`: "An old process held the GPU", "https://example.com/gpu": "An old process held the GPU", "[tags]": "An old process held the GPU"} {
		v.send("\x1b/" + search + "\r")
		v.screen("search “"+search+"” · 1 in use", want)
	}
	// [key] is any file with the key, also one whose list is empty.
	v.send("\x1b/-[tags]\r")
	v.screen("search “-[tags]” · 2 in use")
	// What the read could not, it says once the terminal is set back.
	if code := v.quit(); code != 0 || !strings.HasPrefix(v.errs.String(), "om: skipped ") || !strings.Contains(v.errs.String(), "0000000e.md: line 1 is not ---") || strings.Count(v.errs.String(), "\n") != 1 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.HasSuffix(v.written(), "\x1b[?1049l") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	s := v.written()
	if !strings.HasSuffix(s, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?7h\x1b[?25h\x1b[?1049l") {
		t.Errorf("the view did not leave the other screen and mouse reports: ends %q", s[max(0, len(s)-40):])
	}
	for _, injected := range []string{"\x1b]52", "\x1b[2J", "\u202e"} {
		if strings.Contains(s, injected) {
			t.Errorf("a file's text reached the terminal: %q", injected)
		}
	}
	after, err := termSettings(v.slave)
	if err != nil || *after != *v.before {
		t.Errorf("the terminal was not set back: %+v, %v; was %+v", after, err, v.before)
	}
}

// A drag over the file's text copies it as the file has it: a paragraph wrapped over lines
// whole, Chinese joined with no space, and paragraphs apart with a list item's lines joined
// without their indent. A drag in the list copies nothing, and c copies the page as Markdown.
func TestMemoryViewCopy(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	para := "The first paragraph is long enough that the page has to wrap it over three lines at this width."
	chinese := "中文段落在这里被折行切开，接回的地方不能多出空格，也不能少任何一个字。"
	item := "A list item long enough to wrap onto a second line under its bullet."
	body := para + "\n\n" + chinese + "\n\n- " + item + "\n- Short.\n"
	id := m.new(strings.TrimSuffix(memDoc(memConclusion, `project: "inference"`), "The body.\n")+body, "propose")
	created, err := time.Parse("20060102T150405.000000Z", strings.Split(id, "-")[1])
	if err != nil {
		t.Fatal(err)
	}

	// At 80 columns the page is 44 wide, from column 34. Each drag starts on its first line's
	// first cell and lets go past its last line's end: the second starts on the right half of
	// 中 and lets go with Ctrl held, and the third lets go on a row below the text.
	v := memView(t, m, 80, 40)
	v.send("\x1b[C\x1b[B\x1b[B")
	rows := v.screen("The first paragraph")
	row := func(text string) int {
		return slices.IndexFunc(rows, func(r string) bool { return strings.Contains(r, text) }) + 1
	}
	for i, c := range []struct{ drag, from, to, want string }{
		{"\x1b[<0;35;%[1]dM\x1b[<32;50;%[2]dM\x1b[<0;80;%[2]dm", "The first paragraph", "│ width.", para},
		{"\x1b[<0;36;%[1]dM\x1b[<32;50;%[2]dM\x1b[<16;80;%[2]dm", "中文段落", "一个字。", chinese},
		{"\x1b[<0;35;%[1]dM\x1b[<32;50;%[2]dM\x1b[<0;40;%[3]dm", "中文段落", "• Short.", chinese + "\n\n  • " + item + "\n  • Short."},
	} {
		from, to := row(c.from), row(c.to)
		v.send(fmt.Sprintf(c.drag, from, to, to+3))
		if got := v.copied(i + 1); got != c.want {
			t.Errorf("a drag from %q to %q copied %q; want %q", c.from, c.to, got, c.want)
		}
		v.screen(fmt.Sprintf("copied %d lines", to-from+1))
	}
	// In the older form of report, 67 is the wheel turned right, not the button coming up.
	from := row("The first paragraph")
	v.send(fmt.Sprintf("\x1b[M %c%c\x1b[M@%c%c\x1b[Mc%c%c\x1b[M#%c%c", 35+32, from+32, 50+32, from+32, 40+32, from+32, 80+32, from+2+32))
	if got := v.copied(4); got != para {
		t.Errorf("a drag in the older form copied %q; want %q", got, para)
	}
	// A drag that starts in the list copies nothing.
	file := row("● asr-batch-size")
	v.send(fmt.Sprintf("\x1b[<0;6;%dM\x1b[<32;20;%dM\x1b[<0;20;%dm", file, file+1, file+1))
	v.send("c")
	if got, want := v.copied(5), "# asr-batch-size\n\ncurrent · inference › knowledge · "+created.Local().Format("Jan 2, 2006 15:04")+" · codex · Alice's Mac · inference\n\n"+id+
		"\n\nBatch 24 is the largest that fits; 32 runs out of memory.\n\n**Properties**\n- om_tool: test-tool\n- om_version: 0.0.0\n- basis: user_stated\n- gpu: "+memGPU+"\n\n"+strings.TrimSpace(body); got != want {
		t.Errorf("c copied %q; want %q", got, want)
	}
	v.screen("copied the file")
	// With 11 rows of page, a wheel turned before the drag moves no part of the selection,
	// and the button let go on the bar below scrolls no further: the copy runs from the
	// press to the last row the drag showed, the one under gpu.
	v.resize(80, 13)
	v.screen("!Short.")
	v.send("\x1b[<0;35;2M\x1b[<65;50;5M\x1b[<32;80;13M\x1b[<0;80;13m")
	if got := v.copied(6); !strings.HasPrefix(got, "asr-batch-size\n") || !strings.HasSuffix(got, "[32GB]\n") {
		t.Errorf("a drag past the page's foot copied %q; want it from asr-batch-size to the row under gpu", got)
	}
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

// view refuses to run where no person reads, and says what an agent runs instead.
func TestMemoryViewNeedsATerminal(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	code, out, errs := m.run("", "view")
	if want := "om: view needs a terminal; an agent reads the store with om memory query and om memory get\n"; code != 1 || out != "" || errs != want {
		t.Errorf("om memory view without a terminal: exit %d, %q, %q; want 1 and %q", code, out, errs, want)
	}
}

func TestMemoryViewRepositoryGroup(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	main := m.saveRepo("app", "https://github.com/north/atlas.git")
	infra := m.saveRepo("ops", "https://github.com/north/atlas-infra.git", "atlas-infra")
	internal := m.saveRepo("team", "https://github.com/north/atlas-internal.git", "atlas-internal")
	m.ok("", "group", "atlas", main, infra, internal, "--also")
	v := memView(t, m, 80, 20)
	defer v.quit()
	v.screen("3 projects · 1 group", "atlas  3 projects", "├─ atlas", "├─ atlas-infra", "└─ atlas-internal", "!"+main, "!"+infra, "!"+internal)
	v.send("jj")
	v.screen("group atlas", "Other projects  atlas, atlas-internal", "!"+main, "!"+internal)
	v.send("k")
	v.screen("group atlas, with atlas-infra", "!"+infra, "!"+internal)
	m.ok("", "group", "alone", infra)
	v.screen("group atlas, with atlas-internal", "!with atlas-infra")
}

// The Groups row comes first. Each group gets a tree, even without a project of the
// same name. A project's page names its groups and their other projects.
func TestMemoryViewGroups(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	const shared = "shared-design-library"
	for _, p := range []string{"acme-api", "acme-cloud", "acme-desktop", "acme-web", "admin-api", "admin-web", shared, "shop-api", "shop-web", "blog", "dotfiles", "voice-app"} {
		m.conclude(p, "t")
	}
	m.ok("", "group", "acme", "acme-api", "acme-cloud", "acme-desktop", "acme-web")
	m.ok("", "group", "admin", "admin-api", "admin-web", shared)
	m.ok("", "group", "storefront", "shop-api", "shop-web", shared, "--also")
	m.ok("", "group", "alone", "voice-app")
	groups := strings.Split(`Groups
3 groups · to change one, tell your agent
+ in more than one group

acme  4 projects
├─ acme-api
├─ acme-cloud
├─ acme-desktop
└─ acme-web

admin  3 projects
├─ admin-api
├─ admin-web
└─ shared-design-library+

storefront  3 projects
├─ shared-design-library+
├─ shop-api
└─ shop-web

Ungrouped  3 projects
├─ blog
├─ dotfiles
└─ voice-app`, "\n")

	// At 80 columns the list is 32 wide and the page 44, from column 34.
	v := memView(t, m, 80, 30)
	rows := v.screen("12 projects · 3 groups", "3 groups · to change one, tell your agent", "→← open")
	if first := strings.Fields(memCut(rows[1], 0, 32)); !slices.Equal(first, []string{"◆", "Groups", "3"}) {
		t.Errorf("the list's first row is %q", first)
	}
	page := memPage(rows, 34)
	if !slices.Equal(page, groups) {
		t.Errorf("the Groups page at 44 columns:\n%s\nwant\n%s", strings.Join(page, "\n"), strings.Join(groups, "\n"))
	}
	// Tab, right and enter read it, enter again and z show it full width.
	for _, keys := range []string{"\t", "\x1b[C", "\r"} {
		v.send(keys)
		v.screen("← list", "◆ Groups")
		v.send("\x1b")
		v.screen("→← open")
	}
	for _, keys := range []string{"\r\r", "z"} {
		v.send(keys)
		if page := memPage(v.screen("!◆ Groups", "└─ voice-app"), 3); !slices.Equal(page, groups) {
			t.Errorf("the Groups page full width:\n%s", strings.Join(page, "\n"))
		}
		v.send("\x1b\x1b")
		v.screen("◆ Groups", "→← open")
	}
	// At minimum width the name alone would fill the line. Keep the + attached.
	v.resize(30, 32)
	v.send("z")
	v.screen("└─ shared-design-librar", "   y+", "├─ shared-design-librar", "│  y+", "└─ voice-app")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}

	// Blog alone in a group, and a file of no project.
	m.ok("", "group", "journal", "blog")
	m.dir = m.home
	m.ok(memDoc(memNote), "record", "--global")
	v = memView(t, m, 140, 50)
	v.screen("13 projects · 4 groups", "◆ Groups", "journal  1 project", "└─ blog")
	for name, want := range map[string][]string{
		"acme-api":  {"group acme, with acme-cloud, acme-desktop, acme-web"},
		shared:      {"group admin, with admin-api, admin-web", "group storefront, with shop-api, shop-web"},
		"blog":      {"group journal"},
		"dotfiles":  {"no group"},
		"voice-app": {"alone"},
		"global":    nil,
	} {
		// A click on a top folder opens it, and shows its page from column 48.
		for y, row := range v.screen() {
			if strings.HasPrefix(memCut(row, 1, 46), "▸ "+name+" ") {
				v.send(fmt.Sprintf("\x1b[<0;2;%dM", y+1))
			}
		}
		page := memPage(v.screen("▾ "+name+" "), 48)
		if len(page) < 3+len(want) || page[0] != name || !regexp.MustCompile(`^[0-9]+ in use( · [0-9]+ in all)?$`).MatchString(page[1]) || !slices.Equal(page[2:2+len(want)], want) || page[2+len(want)] != "" {
			t.Errorf("%s's page:\n%s\nwant its groups %q", name, strings.Join(page, "\n"), want)
		}
	}
	// A search hides the row, also once kept; ending it shows the row again.
	v.send("/")
	v.screen("◆ Groups", "Search options")
	v.send("acme")
	v.screen("!◆ Groups", "files match")
	v.send("\r")
	v.screen("!◆ Groups", "search “acme”")
	v.send("\x1b")
	v.screen("◆ Groups", "!search “acme”")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

// memCut is row's cells from to to, without the spaces at its end; each character here is one cell.
func memCut(row string, from, to int) string {
	r := []rune(row)
	return strings.TrimRight(string(r[min(from, len(r)):min(to, len(r))]), " ")
}

// memPage is the page's lines on rows, from column x, without the blank lines at its end.
func memPage(rows []string, x int) []string {
	var page []string
	for _, row := range rows[1 : len(rows)-1] {
		page = append(page, memCut(row, x, 1<<20))
	}
	for len(page) > 0 && page[len(page)-1] == "" {
		page = page[:len(page)-1]
	}
	return page
}

// A viewTerm runs Memory View or Skill View on a store in a terminal of its own.
type viewTerm struct {
	t             *testing.T
	master, slave *os.File
	before        *termState // the terminal's settings before view ran
	height        int
	mu            sync.Mutex
	out           strings.Builder
	errs          strings.Builder
	exit          chan int
}

// memView runs om memory view on m's store in a terminal cols wide and rows high.
func memView(t *testing.T, m *mem, cols, rows int) *viewTerm {
	t.Helper()
	return startView(t, cols, rows, func(v *viewTerm) int {
		return daemon.Memory(m.self, m.home, m.dir, []string{"view"}, m.now, v.slave, v.slave, &v.errs)
	})
}

func startView(t *testing.T, cols, rows int, run func(*viewTerm) int) *viewTerm {
	t.Helper()
	v := &viewTerm{t: t, exit: make(chan int, 1)}
	v.master, v.slave = terminalPair(t)
	v.resize(cols, rows)
	var err error
	if v.before, err = termSettings(v.slave); err != nil {
		t.Fatal(err)
	}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := v.master.Read(b)
			v.mu.Lock()
			v.out.Write(b[:n])
			v.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() {
		v.exit <- run(v)
	}()
	return v
}

func (v *viewTerm) resize(cols, rows int) {
	v.t.Helper()
	if err := setSize(v.master, cols, rows); err != nil {
		v.t.Fatal(err)
	}
	v.height = rows
}

func (v *viewTerm) written() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.out.String()
}

// viewSequence is a control sequence the view writes.
var viewSequence = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// screen waits until the last frame, drawn whole, shows each of wants, and none that starts
// with !, and returns its rows as plain text.
func (v *viewTerm) screen(wants ...string) []string {
	v.t.Helper()
	frame := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s := v.written()
		if i := strings.LastIndex(s, "\x1b[H"); i >= 0 && strings.HasSuffix(s, "\x1b[0m") && strings.Count(s[i:], "\r\n") == v.height-1 {
			frame = viewSequence.ReplaceAllString(s[i+3:], "")
			if !slices.ContainsFunc(wants, func(want string) bool {
				absent, negated := strings.CutPrefix(want, "!")
				return strings.Contains(frame, absent) == negated
			}) {
				return strings.Split(frame, "\r\n")
			}
		}
	}
	v.t.Fatalf("the screen never showed %q; it shows:\n%s", wants, frame)
	return nil
}

// viewCopy is what the view writes to put text on the clipboard: OSC 52 with the text in base64.
var viewCopy = regexp.MustCompile("\x1b]52;c;([A-Za-z0-9+/=]*)\a")

// copied waits for the view's nth copy, counted from 1, and returns its text.
func (v *viewTerm) copied(n int) string {
	v.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if found := viewCopy.FindAllStringSubmatch(v.written(), -1); len(found) >= n {
			text, err := base64.StdEncoding.DecodeString(found[n-1][1])
			if err != nil {
				v.t.Fatal(err)
			}
			return string(text)
		}
	}
	v.t.Fatalf("the view never copied %d times", n)
	return ""
}

func (v *viewTerm) send(keys string) {
	v.t.Helper()
	if _, err := v.master.WriteString(keys); err != nil {
		v.t.Fatal(err)
	}
}

// quit presses q and returns how view ended.
func (v *viewTerm) quit() int {
	v.t.Helper()
	v.send("q")
	select {
	case code := <-v.exit:
		return code
	case <-time.After(10 * time.Second):
		v.t.Fatal("view did not end on q")
	}
	return 0
}

// A view left open reads the store again when a file is written or forgotten, and keeps the
// file the person reads while it is in use. Events stay visible when old files are hidden.
func TestMemoryViewReadsAgain(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.dir = m.home
	note := m.new(memDoc(memNote), "record")
	v := memView(t, m, 110, 30)
	v.send("\x1b[C\x1b[B\x1b[B\r")
	v.screen("Training would not start", "1 in use ·", "c copy", "The body.")
	m.new(memDoc(memConclusion, `evidence: ["`+note+`"]`), "propose")
	v.screen("2 in use ·", "c copy", note, "evidence for  ● asr-batch-size")
	m.ok("", "forget", note, "--author", "person", "--reason", "it named a private host")
	// The forgotten note leaves the list. Its event appears immediately.
	v.screen("1 in use · 3 in all · 1 project", "c copy", "evidence forgotten", "!▾ records", "▾ events")
	v.send("\x1b")
	v.screen("h show old", "!old shown")
	v.send("h")
	v.screen("1 in use · 3 in all · 1 project · old shown", "h hide old", "▾ records", "▾ events")
	v.send("h")
	v.screen("h show old", "!old shown", "!▾ records", "▾ events")
	v.send("/kind:ev")
	v.screen(`kind:"event"`, "1 file matches")
	v.send("\x1b")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

// Old files show after h, or when a link opens one, which keeps a search the file matches. A
// narrow window drops the store's path before the counts.
func TestMemoryViewOldLink(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	old := m.new(memDoc(memConclusion, `project: "inference"`), "propose")
	m.new(memDoc(memConclusion, `claim: "Batch 20 is the largest that fits."`), "propose", "--supersede", old, "--reason", "r")
	m.in("scratch")
	m.new("", "mark", "archive", m.new(memDoc(memConclusion, `topic: "t"`, `project: "scratch"`), "propose"), "--author", "a", "--reason", "r")
	// The archive event keeps the project visible even with its conclusion hidden.
	v := memView(t, m, 110, 30)
	v.screen("~/.openmachine/memory", "1 in use · 4 in all · 2 projects", "▸ scratch", "!old shown")
	v.send("h")
	v.screen("1 in use · 4 in all · 2 projects · old shown", "▸ scratch")
	v.send("h/Batch\r")
	v.screen("search “Batch” · 1 in use · 3 in all", "Batch 20 is the largest", "!old shown")
	v.send("l")
	v.screen("supersedes    ● asr-batch-size")
	v.send("\r")
	v.screen("search “Batch” · 1 in use · 3 in all · old shown", "Batch 24 is the largest", "● superseded")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
	// A narrow window drops the store's path before the counts.
	v = memView(t, m, 60, 20)
	v.screen("1 in use · 4 in all · 2 projects", "!~/.openmachine/memory")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

// Search hints scroll and select inside the search box with arrows, wheel, enter and click,
// count values within earlier terms, note hidden old files, and since: filters by time in the
// folder tree.
func TestMemoryViewSearchBoxAndSince(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	now := time.Now().UTC()
	put := func(domain, folder, prefix string, at time.Time, front string) {
		id := fmt.Sprintf("%s-%s-%08x", prefix, at.Format("20060102T150405.000000Z"), at.UnixNano()&0xffffffff)
		memPut(t, m.store, domain, folder, id, fmt.Sprintf("created: %q\n%s", at.Format(time.RFC3339Nano), front))
	}
	put("alpha", "records", "NOTE", now.Add(-20*time.Minute), "kind: \"note\"\nauthor: \"claude\"\nproject: \"alpha\"\ntitle: \"Fresh alpha note\"\nsince: \"launch\"\n")
	put("beta", "knowledge", "K", now.Add(-2*time.Hour), "topic: \"beta-topic\"\nclaim: \"Beta claim.\"\nbasis: \"user_stated\"\nauthor: \"codex\"\nproject: \"beta\"\n")
	put("alpha", "records", "NOTE", now.Add(-96*time.Hour), "kind: \"note\"\nauthor: \"claude\"\nproject: \"alpha\"\ntitle: \"Older alpha note\"\n")
	// An archived conclusion so the search box notes hidden old files.
	m.in("beta")
	old := m.new(memDoc(memConclusion, `topic: "old-topic"`), "propose", "--for", "project:beta")
	m.new("", "mark", "archive", old, "--author", "a", "--reason", "r")

	v := memView(t, m, 110, 18)
	v.screen("3 in use · 5 in all · 2 projects")

	// Arrow keys pick status: then a value via Enter; Up returns to the input line.
	v.send("/")
	v.screen("Search options", "since:", "(1 old hidden)", "!h shows", "↑↓ options")
	v.send("\x1b[B")
	v.screen("↑↓ choose", "enter/tab pick")
	v.send("\x1b[A")
	v.screen("↑↓ options", "!enter/tab pick")
	v.send("\x1b[B\x1b[B\x1b[B")
	v.screen("↑↓ choose", "enter/tab pick")
	v.send("\r\n") // CRLF counts as one Enter
	v.screen("Values of status", `status:"note"`, `status:"current"`, "↑↓ options")
	// Wheel down inside the search box highlights the first value; Tab inserts it and stays open.
	v.send("\x1b[<65;40;8M\t")
	v.screen(`/ status:"note" `, "2 files match", "Search options")
	// Chaining author: counts only files matching status:"note".
	v.send("author:")
	v.screen("Values of author", `author:"claude"  2 files`, "!codex")
	v.send("\x1b[B\r\r")
	v.screen(`search “status:"note" author:"claude"” · 2 in use`, "!Search options")

	// Long property list under [ scrolls inside the box and a scrolled item can be clicked.
	v.send("\x1b/[")
	v.screen("Properties", "↑↓/wheel scroll", "author:")
	v.send(strings.Repeat("\x1b[B", 15))
	rows := v.screen("topic:", "type:")
	for y, row := range rows {
		if i := strings.Index(row, "topic:"); i >= 0 {
			v.send(fmt.Sprintf("\x1b[<0;%d;%dM", utf8.RuneCountInString(row[:i])+1, y+1))
			break
		}
	}
	v.screen(`/ [topic:`, `topic:"beta-topic"`)

	// Brackets still find a real since property, including through completion.
	v.send("\x1b/[since]\r")
	v.screen(`search “[since]” · 1 in use`, "Fresh alpha note")
	v.send("\x1b/[sin")
	v.screen("Properties", "since:", "1 file")
	v.send("\t")
	v.screen(`/ [since:`, `since:"launch"`, "!since:1h")
	v.send("\t\r")
	v.screen(`search “[since:"launch"]” · 1 in use`, "Fresh alpha note")

	// Resizing to <=10 rows hides hints and resets the selection on the same frame.
	v.send("\x1b/\x1b[B")
	v.screen("↑↓ choose")
	v.resize(110, 10)
	v.screen("↑↓ options", "!Search options")
	v.resize(110, 18)
	v.screen("Search options")

	// since: presets show live counts and filter by time in the folder tree.
	v.send("\x1b[B\r")
	v.screen("Values of since", "since:1h", "since:3h", "since:30d")
	// The LF of the same Enter arrives in the next read. Tab keeps 4h, not 24h.
	v.send("\n4h\t")
	v.screen("/ since:4h ", "Search options")
	v.send("\x1b/since:3h\r")
	v.screen(`search “since:3h”`, "▾ alpha", "▾ records", "Fresh alpha note", "▾ beta", "▾ knowledge", "beta-topic", "!Older alpha note")
	// Fold beta with a click and alpha's records with the keyboard. Editing the search opens both again.
	v.send("\x1b[<0;2;5M")
	v.screen(`search “since:3h” · 2 in use`, "Fresh alpha note", "▸ beta", "!beta-topic")
	v.send("gj\x1b[D")
	v.screen("▸ records", "▸ beta", "!▾ records")
	// Switching tabs keeps both the relative filter and the folded folders.
	v.send("\x1b[<0;15;1M\x1b[<0;15;1m")
	v.screen("~/.openmachine/skills", "No skills yet", "!since:3h")
	v.send("v")
	v.screen("search “since:3h”", "▸ records", "▸ beta")
	v.send("\x1b[C")
	v.screen("▾ records", "▸ beta")
	v.send("/ -older\r")
	v.screen(`search “since:3h -older”`, "▾ beta", "beta-topic", "Fresh alpha note")
	cutoff := now.Add(-48 * time.Hour).Local().Format("2006-01-02")
	v.send("\x1b/since:" + cutoff + "\r")
	v.screen(`search “since:`+cutoff+`”`, "Fresh alpha note", "!Older alpha note")
	// Showing old files with h clears the hidden-old note inside search.
	v.send("\x1b")
	v.screen("!search “")
	v.send("h/")
	v.screen("5 files match", "!old hidden")
	v.send("\x1b")
	v.screen("!Search options")
	v.send("h")
	v.screen("!old shown")

	// Negation, invalid, leading + and overflowing durations fail closed (also when negated).
	v.send("/-since:24h\r")
	v.screen("Older alpha note", "!Fresh alpha note", "!beta-topic")
	for _, bad := range []string{"since:nope", "since:+3h", "since:20000w", "-since:nope", "-since:20000w"} {
		v.send("\x1b/" + bad)
		v.screen("/ "+bad+"▏", "0 files match")
	}

	v.send("\x1b")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

// With no more writes or keys, the list and the open hint lose the file together.
func TestMemoryViewSinceExpires(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	id := memNoteID(time.Now().Add(-55*time.Second), 1)
	memPut(t, m.store, "app", "records", id, memNote+"\n")
	v := memView(t, m, 110, 24)
	v.screen("1 in use")
	v.send("/since:1m")
	v.screen("1 file matches", "1 file     custom")
	v.screen("0 files match", "0 files    custom", "No file matches")
	v.send("\x1b")
	v.screen("!search “")
	if code := v.quit(); code != 0 {
		t.Errorf("om memory view: exit %d, %q", code, v.errs.String())
	}
}

func TestMemoryViewProjectLabel(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	key := strings.TrimSpace(m.ok("", "project", "create", "Paper notes", "."))
	old := m.new(memDoc(memNote), "record", "--for", "project:"+key)
	m.new(memDoc(memNote, `replaces: "`+old+`"`), "record")
	v := memView(t, m, 110, 20)
	v.screen("▸ Paper notes", "!"+key)
	v.send("h")
	v.screen("▸ Paper notes", "old shown", "!"+key)
	v.send("h")
	v.send(`/project:"Paper notes"` + "\r")
	v.screen("Paper notes › records", "!"+key, "!om_project_label")
	v.send("\x1b")
	v.screen("!search “", "Paper notes")
	v.send(`/folder:"Paper notes"` + "\r")
	v.screen("Paper notes › records", "!"+key)

	if code := v.quit(); code != 0 {
		t.Fatal(code)
	}
}

func TestMemoryViewSameName(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	var keys []string
	for _, client := range []string{"North", "South"} {
		path := filepath.Join(m.home, client, "Website")
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		key := strings.TrimSpace(m.ok("", "project", "create", "Website", path))
		keys = append(keys, key)
		m.new(memDoc(memNote, `title: "`+client+` site"`), "record", "--for", "project:"+key)
	}
	m.ok("", "group", "clients", keys[0], keys[1])
	v := memView(t, m, 110, 20)
	defer v.quit()
	v.screen("▸ Website · North", "▸ Website · South", "clients  2 projects", "├─ Website · ", "└─ Website · ", "!Ungrouped", "!"+keys[0], "!"+keys[1])
	v.send("j")
	v.screen("group clients, with Website ·", "!"+keys[0], "!"+keys[1])
	v.send(`/project:"Website · North"` + "\r")
	v.screen("North site", "!South site", "!"+keys[0])
	v.send("\x1b")
	v.screen("!search “")
	v.send(`/project:"Website"` + "\r")
	v.screen("North site", "South site")
	v.send("\x1b")
	v.screen("!search “")
	v.send(`/"Website · South"` + "\r")
	v.screen("South site", "!North site")
}
