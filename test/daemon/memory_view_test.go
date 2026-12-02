package daemon

import (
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
	"golang.org/x/sys/unix"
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
	put("knowledge", conclusion, memDoc(memConclusion, `id: "`+conclusion+`"`, `evidence: ["`+experiment+`", "`+note+`", "EXP-20261201T070000.000000Z-0000000d"]`))
	put("records", experiment, memDoc(memExperiment, `id: "`+experiment+`"`, `change: "Batch 24"`, `change_pct: -12.5`, `status: "adopted"`, `project: "asr-v2"`))
	put("records", note, "---\nid: \""+note+"\"\nkind: \"note\"\nauthor: \"claude\"\nproject: \"asr\"\ntitle: \"An old process held the GPU\"\ntags: []\n---\n"+
		"before \x1b]52;c;aGk=\x07 after \x1b[2J and \u202egnirts\u202c.\n\nneedle 中文 cafe\u0301 か\u3099\n\nSee https://example.com/gpu\n")
	put("records", "NOTE-20261201T060000.000000Z-0000000e", "not a document")

	master, slave := terminalPair(t)
	height := 0
	resize := func(rows int) {
		t.Helper()
		if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: 110}); err != nil {
			t.Fatal(err)
		}
		height = rows
	}
	resize(30)
	before, err := unix.IoctlGetTermios(int(slave.Fd()), getTermios)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var out strings.Builder
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := master.Read(b)
			mu.Lock()
			out.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	written := func() string {
		mu.Lock()
		defer mu.Unlock()
		return out.String()
	}
	var errs strings.Builder
	exit := make(chan int, 1)
	go func() { exit <- daemon.Memory(m.self, m.home, m.dir, []string{"view"}, slave, slave, &errs) }()

	// screen waits until the last frame, drawn whole, shows each of wants, and none that starts
	// with !, and returns its rows as plain text.
	sequence := regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	screen := func(wants ...string) []string {
		t.Helper()
		frame := ""
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			s := written()
			if i := strings.LastIndex(s, "\x1b[H"); i >= 0 && strings.HasSuffix(s, "\x1b[0m") && strings.Count(s[i:], "\r\n") == height-1 {
				frame = sequence.ReplaceAllString(s[i+3:], "")
				if !slices.ContainsFunc(wants, func(want string) bool {
					absent, negated := strings.CutPrefix(want, "!")
					return strings.Contains(frame, absent) == negated
				}) {
					return strings.Split(frame, "\r\n")
				}
			}
		}
		t.Fatalf("the screen never showed %q; it shows:\n%s", wants, frame)
		return nil
	}
	send := func(keys string) {
		t.Helper()
		if _, err := master.WriteString(keys); err != nil {
			t.Fatal(err)
		}
	}

	// Top folders start closed, each counted as a project. In one, its conclusion comes first:
	// its claim, properties and the links to its evidence.
	screen("▸ training", "3 files · 1 project · 1 unreadable")
	send("\x1b[C")
	screen("▾ training")
	send("\x1b[B\x1b[B")
	rows := screen("Batch 24 is the largest that fits")
	page := strings.Join(rows, "\n")
	for _, want := range []string{"asr-batch-size", "● current  ·  evidence missing", "Properties", "basis", "user_stated", "Links", "evidence  ● An old process held the GPU"} {
		if !strings.Contains(page, want) {
			t.Errorf("the conclusion's page lacks %q:\n%s", want, page)
		}
	}
	// A click on its evidence opens the experiment, also when the click comes in two reads.
	clicked := false
	for y, row := range rows {
		if i := strings.Index(row, "evidence  ● Batch 24  -12.5%"); i >= 0 {
			x := utf8.RuneCountInString(row[:i]) + 1
			send("\x1b[<0;")
			time.Sleep(50 * time.Millisecond)
			send(fmt.Sprintf("%d;%dM\x1b[<0;%d;%dm", x, y+1, x, y+1))
			clicked = true
		}
	}
	if !clicked {
		t.Fatalf("no link to the experiment:\n%s", page)
	}
	page = strings.Join(screen("audio_hours_per_wall_sec 0.153 (higher is better)"), "\n")
	if !strings.Contains(page, "evidence for  ● asr-batch-size") || !strings.Contains(page, "● adopted") {
		t.Errorf("the experiment's page:\n%s", page)
	}
	// Esc, with nothing typed, leaves a search on the file it started from.
	send("/")
	screen("3 files match")
	send("\x1b")
	screen("audio_hours_per_wall_sec 0.153 (higher is better)", "!files match")
	// Backspace returns to the conclusion the link was in.
	send("\x7f")
	screen("Batch 24 is the largest that fits")
	// The links popup, scrolled down in a short window, is drawn whole when the window grows.
	resize(9)
	send("l")
	screen("evidence      ● Batch 24", "!evidence      ● An old process")
	send("\x1b[B")
	screen("evidence      ● An old process", "!evidence      ● Batch 24")
	resize(30)
	screen("evidence      ● Batch 24", "evidence      ● An old process")
	send("q")
	screen("!evidence      ●")
	// In a search, enter keeps the file chosen among the matches.
	send("/batch")
	screen("2 files match")
	send("\x1b[B\x1b[B\r")
	screen("search “batch” · 2 files", "audio_hours_per_wall_sec 0.153 (higher is better)")
	// A search finds the note by its text, which shows with its control characters inert.
	send("\x1b")
	rows = screen("!search “batch”")
	// A click closes the records folder; a search still finds the note, and ending it keeps the note.
	for y, row := range rows {
		if i := strings.Index(row, "▾ records"); i >= 0 {
			x := utf8.RuneCountInString(row[:i]) + 1
			send(fmt.Sprintf("\x1b[<0;%d;%dM", x, y+1))
		}
	}
	screen("▸ records")
	send("/needle\r")
	page = strings.Join(screen("before ·]52;c;aGk=· after ·[2J and ·gnirts·."), "\n")
	// Combining marks stay with the character before them.
	if !strings.Contains(page, "needle 中文 cafe\u0301 か\u3099") || !strings.Contains(page, "1 file") {
		t.Errorf("the search's page:\n%s", page)
	}
	send("\x1b")
	screen("needle 中文", "!search “needle”", "▾ records")
	// Under the search box are its options. A word begins a key, tab puts it in, and the
	// values of that key show with how many files hold each.
	send("/")
	screen("Search options", "status:", "folder:", "!domain:", "[basis:user_stated]")
	send("sta\t")
	screen("Values of status", `● status:"adopted"`, `● status:"current"`, `status:"note"`)
	// A click on a value puts it in, which matches that value and no other, as many files as
	// it says; - leaves out the files that match what follows.
	send("\x1b/project:")
	rows = screen(`project:"asr-v2"`, `project:"asr"     1 file`)
	for y, row := range rows {
		if i := strings.Index(row, `project:"asr"`); i >= 0 {
			send(fmt.Sprintf("\x1b[<0;%d;%dM", utf8.RuneCountInString(row[:i])+1, y+1))
		}
	}
	screen(`/ project:"asr" `, "1 file matches")
	send("-kind:note")
	screen("-kind:note▏", "0 files match")
	// In brackets a key is a key, so one no file has matches none.
	send("\x1b/[nokey:x]")
	screen("/ [nokey:x]▏", "0 files match")
	// Inside a phrase a word is not a key, so tab puts none in.
	send("\x1b/\"needle k\t")
	screen(`/ "needle k▏`)
	// A property, a phrase and a URL, which is a word since no file has a key https.
	for search, want := range map[string]string{"[basis:user_stated]": "Batch 24 is the largest that fits", `"held the"`: "An old process held the GPU", "https://example.com/gpu": "An old process held the GPU", "[tags]": "An old process held the GPU"} {
		send("\x1b/" + search + "\r")
		screen("search “"+search+"” · 1 file", want)
	}
	// [key] is any file with the key, also one whose list is empty.
	send("\x1b/-[tags]\r")
	screen("search “-[tags]” · 2 files")
	send("q")
	select {
	case code := <-exit:
		// What the read could not, it says once the terminal is set back.
		if code != 0 || !strings.HasPrefix(errs.String(), "om: skipped ") || !strings.Contains(errs.String(), "0000000e.md: line 1 is not ---") || strings.Count(errs.String(), "\n") != 1 {
			t.Errorf("om memory view: exit %d, %q", code, errs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("om memory view did not end on q")
	}
	for deadline := time.Now().Add(10 * time.Second); !strings.HasSuffix(written(), "\x1b[?1049l") && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	s := written()
	if !strings.HasSuffix(s, "\x1b[?1006l\x1b[?1000l\x1b[?7h\x1b[?25h\x1b[?1049l") {
		t.Errorf("the view did not leave the other screen and mouse reports: ends %q", s[max(0, len(s)-40):])
	}
	for _, injected := range []string{"\x1b]52", "\x1b[2J", "\u202e"} {
		if strings.Contains(s, injected) {
			t.Errorf("a file's text reached the terminal: %q", injected)
		}
	}
	after, err := unix.IoctlGetTermios(int(slave.Fd()), getTermios)
	if err != nil || *after != *before {
		t.Errorf("the terminal was not set back: %+v, %v; was %+v", after, err, before)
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
