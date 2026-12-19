package daemon

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// memForgotten is what forget prints after the files that name the file.
const memForgotten = "Its text is gone from this store; the files above that name it are unchanged. om cannot reach other copies: your machines that do not sync memory, an open om memory view, backups such as Time Machine, a tool's transcript of a command that printed it, an editor's or Obsidian's history, or what a model already read. If it held a password, key or token, change it now.\n"

// history is each line query --history prints, of records and of conclusions, by ID.
func (m *mem) history() map[string]string {
	lines := map[string]string{}
	for _, folder := range []string{"records", "knowledge"} {
		for _, line := range strings.SplitAfter(m.ok("", "query", folder, "--history"), "\n") {
			id, _, _ := strings.Cut(line, "\t")
			lines[id] = line
		}
	}
	return lines
}

// holders are the files under the home's .openmachine, dot files too, that hold text.
func (m *mem) holders(text string) []string {
	var found []string
	filepath.WalkDir(filepath.Dir(m.store), func(path string, entry fs.DirEntry, err error) error {
		if b, _ := os.ReadFile(path); err == nil && !entry.IsDir() && strings.Contains(string(b), text) {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// path is the file of id in the store.
func (m *mem) path(id string) string {
	found, _ := filepath.Glob(filepath.Join(m.store, "*", "*", id+".md"))
	if len(found) != 1 {
		m.t.Fatalf("%s is in %v", id, found)
	}
	return found[0]
}

// Forget leaves a stub of the keys that say how a file stands, and none of its text; nothing
// else changes how it stands, and only the person's reason is kept.
func TestMemoryForget(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.use("inference")
	note := m.new(strings.Replace(memDoc(memNote, `project: "inference"`), "The body.", "The cluster is moonbeam-4471.", 1), "record")
	cited := m.new(memDoc(memConclusion, `evidence: ["`+note+`"]`), "propose")
	mention := m.new(strings.Replace(memDoc(memNote), "The body.", "As "+note+" says.", 1), "record")
	before := m.history()
	out := m.ok("", "forget", note, "--author", "person", "--reason", "it named a private host")
	lines := memLines(out)
	if len(lines) != 5 || strings.Join(lines[0], "\t") != note+"\tforgotten" || strings.Join(lines[1], "\t") != "evidence for "+cited ||
		strings.Join(lines[2], "\t") != "mentioned in "+mention || !strings.HasSuffix(lines[3][0], " archive person: forgotten") || !strings.HasSuffix(out, "\n"+memForgotten) {
		t.Errorf("forget printed %q", out)
	}
	// The stub: the keys that stay, in order, provenance without the machine's name, the forget, and no body; 0600
	// but on Windows, where the profile's access list keeps it private.
	keys := func(id string, stay ...string) bool {
		b, _ := os.ReadFile(m.path(id))
		var got []string
		for _, line := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(string(b), "---\n"), "---\n"), "\n") {
			if key, _, ok := strings.Cut(line, ": "); ok {
				got = append(got, key)
			}
		}
		return slices.Equal(got, append(append([]string{"id", "created"}, stay...), "om_tool", "om_version", "om_machine_id", "om_forgotten", "om_forgotten_by", "om_forgotten_reason"))
	}
	b, _ := os.ReadFile(m.path(note))
	if !keys(note, "kind") || !strings.HasSuffix(string(b), "\nom_forgotten_reason: \"it named a private host\"\n---\n") ||
		!strings.Contains(string(b), "\nkind: \"note\"\nom_tool: \"test-tool\"\nom_version: \"0.0.0\"\n") {
		t.Errorf("the stub holds %q", b)
	}
	if info, _ := os.Stat(m.path(note)); info.Mode() != 0o600 && runtime.GOOS != "windows" {
		t.Errorf("the stub has mode %v", info.Mode())
	}
	// Its text is in no file; reads hide it, --history marks it, and a conclusion that cites it says so.
	if found := m.holders("moonbeam"); found != nil {
		t.Errorf("after forget %v hold its text", found)
	}
	if m.ok("", "query", "records", "--text", "moonbeam", "--history") != "" || strings.Contains(m.ok("", "query", "records"), note) || strings.Contains(m.ok("", "brief"), note) {
		t.Errorf("reads still find %s", note)
	}
	after := m.history()
	for id, line := range after {
		want := before[id]
		switch id {
		case note:
			want = note + "\tnote\tinference\t (forgotten)\n"
		case cited:
			want = strings.Replace(want, "\n", " (evidence forgotten)\n", 1)
		}
		if line != want {
			t.Errorf("after forget %s reads %q, want %q", id, line, want)
		}
	}
	if len(after) != len(before) {
		t.Errorf("after forget the store reads %v, was %v", after, before)
	}
	if got := m.ok("", "get", note); !strings.HasPrefix(got, string(b)) || !strings.Contains(got, "evidence for "+cited+"\n") {
		t.Errorf("get prints %q", got)
	}

	// An event is forgotten with no archive, and still archives what it archived; a record or a
	// conclusion gets one only when no archive of it counts.
	archived := m.new(memDoc(memNote), "record")
	event := m.new("", "mark", "archive", archived, "--author", "a", "--reason", "r")
	m.ok("", "forget", event, "--author", "person", "--reason", "r")
	m.ok("", "forget", archived, "--author", "person", "--reason", "r")
	if !keys(event, "type", "target") || !slices.Equal(m.holders(`target: "`+archived+`"`), []string{m.path(event)}) ||
		m.holders(`target: "`+event+`"`) != nil || len(m.holders(`target: "`+note+`"`)) != 1 {
		t.Errorf("forget of an event and what it archived left %v", m.holders(`target: "`+archived+`"`))
	}
	// A key of known values keeps only one of them.
	loose := m.new(memDoc(memNote, `status: "Ana Lopez 555-0100"`), "record")
	m.ok("", "forget", loose, "--author", "person", "--reason", "r")
	if !keys(loose, "kind") || m.holders("Ana Lopez") != nil {
		t.Errorf("a note's own status stays in %v", m.holders("Ana Lopez"))
	}

	// What a forgotten conclusion superseded stays so, after the newer is forgotten too; a
	// disputed partner is current again.
	first := m.new(memDoc(memConclusion, `topic: "chain"`), "propose")
	second := m.new(memDoc(memConclusion, `topic: "chain"`, `claim: "Second."`), "propose", "--supersede", first, "--reason", "r")
	third := m.new(memDoc(memConclusion, `topic: "chain"`, `claim: "Third."`), "propose", "--supersede", second, "--reason", "r")
	m.ok("", "forget", second, "--author", "person", "--reason", "r")
	m.ok("", "forget", third, "--author", "person", "--reason", "r")
	disputed := m.new(memDoc(memConclusion, `topic: "pair"`), "propose")
	partner := m.new(memDoc(memConclusion, `topic: "pair"`, `claim: "Other."`), "propose", "--dispute")
	m.ok("", "forget", disputed, "--author", "person", "--reason", "r")
	lines2 := m.history()
	for id, want := range map[string]string{first: "superseded", second: "archived", third: "archived", disputed: "archived", partner: "current"} {
		if !strings.HasPrefix(lines2[id], id+"\t"+want+"\t") {
			t.Errorf("%s reads %q, want %s", id, lines2[id], want)
		}
	}
	if !strings.HasPrefix(lines2[third], third+"\tarchived\tinference\tforgotten\t (forgotten)") {
		t.Errorf("a forgotten conclusion reads %q", lines2[third])
	}

	// A forgotten record is no evidence, baseline or live predecessor.
	base := m.new(memDoc(memExperiment), "record")
	m.ok("", "forget", base, "--author", "person", "--reason", "r")
	m.refused(note+" is forgotten: its text is gone, so it is no evidence", memDoc(memConclusion, `topic: "t"`, `evidence: ["`+note+`"]`), "propose")
	m.refused("baseline "+base+" is forgotten: name a baseline that stands", memDoc(memExperiment, `status: "adopted"`, `change: "Batch 24"`, `value: 0.2`, `baseline: "`+base+`"`), "record")
	m.refused("replaces "+note+" is archived; choose a standing record", memDoc(memNote, `replaces: "`+note+`"`), "record")

	// Refusals write nothing.
	later := "K-20260101T000000.000000Z-0000000f"
	memPut(t, m.store, "inference", "knowledge", later, "om_format: 2\n")
	memPut(t, m.store, "inference", "knowledge", "K-20260101T000000.000000Z-0000000e", "not: a document\n")
	// A file a later om's event names stands unknown, so it is refused as that om's.
	governed := m.new(memDoc(memNote), "record")
	memPut(t, m.store, "inference", "events", "EV-20260101T000000.000000Z-0000000c", "om_format: 2\ntype: \"archive\"\ntarget: \""+governed+"\"\n")
	kept := m.new(strings.Replace(memDoc(memNote), "The body.", "Reach it at node-77.internal.", 1), "record")
	// A value written with escapes is read as it is decoded.
	escaped := m.new(memDoc(memNote, `title: "Key at C:\\Users\\ana\\vault-key.txt, phrase gr\u00fcn-katze-77"`), "record")
	for _, c := range []struct{ want, id, reason string }{
		{"K-20260101T000000.000000Z-0000000d does not exist", "K-20260101T000000.000000Z-0000000d", "r"},
		{"K-20260101T000000.000000Z-0000000e cannot be read by this om: its file is damaged, or a later om wrote it", "K-20260101T000000.000000Z-0000000e", "r"},
		{later + " is from a later om, or was changed by one; this om writes nothing about it. The person can update Open Machine: " + memHow(), later, "r"},
		{note + " is forgotten already", note, "r"},
		{governed + " is from a later om, or was changed by one; this om writes nothing about it. The person can update Open Machine: " + memHow(), governed, "r"},
		{"the reason repeats what the file held: give it in general words", kept, "it said node-77.internal by mistake"},
		{"the reason repeats what the file held: give it in general words", kept, "it said (node-77.internal)"},
		{"the reason repeats what the file held: give it in general words", kept, `it said "NODE-77.INTERNAL"`},
		{"the reason repeats what the file held: give it in general words", escaped, `it named C:\Users\ana\vault-key.txt`},
		{"the reason repeats what the file held: give it in general words", escaped, "it held grün-katze-77"},
		{"the text holds what looks like a password in a URL. Remove it and run again", kept, "https://ana:hunter2@registry.example/v2"},
		{"--reason holds a control character; a value is one line of plain text", kept, "a\nb"},
	} {
		m.refused(c.want, "", "forget", c.id, "--author", "person", "--reason", c.reason)
	}
	// A reason of general words, naming the file, or of what the stub keeps, is kept.
	m.ok("", "forget", kept, "--author", "person", "--reason", "It named an internal host, "+kept+", by test-tool")
	// A link is not rewritten.
	elsewhere := filepath.Join(t.TempDir(), "x.md")
	linked := m.new(memDoc(memNote), "record")
	os.Rename(m.path(linked), elsewhere)
	os.Symlink(elsewhere, filepath.Join(m.store, "inference", "records", linked+".md"))
	m.refused(linked+" is a link, not a file of the store: om forgets only a file it wrote", "", "forget", linked, "--author", "person", "--reason", "r")
}

// Each step of forget finishes what an interrupted one left, and two names of one file are said.
func TestMemoryForgetResume(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.use("inference")
	// Stopped after its archive: no second one. Stopped before a write's own cleanup: its
	// temporary name, another name of the text, goes too.
	note := m.new(strings.Replace(memDoc(memNote), "The body.", "moonbeam-4471", 1), "record")
	m.ok("", "mark", "archive", note, "--author", "person", "--reason", "forgotten")
	path := m.path(note)
	os.Link(path, filepath.Join(filepath.Dir(path), "."+note+".tmp"))
	out := m.ok("", "forget", note, "--author", "person", "--reason", "r")
	if strings.Contains(out, "other names") || m.holders("moonbeam") != nil || len(m.holders(`target: "`+note+`"`)) != 1 {
		t.Errorf("forget after an archive printed %q; %v hold its text", out, m.holders("moonbeam"))
	}
	// A name om cannot find keeps the text, and forget says so.
	other := m.new(strings.Replace(memDoc(memNote), "The body.", "sunbeam-1234", 1), "record")
	backup := filepath.Join(t.TempDir(), "backup.md")
	os.Link(m.path(other), backup)
	if out := m.ok("", "forget", other, "--author", "person", "--reason", "r"); !strings.Contains(out, "\n1 other names of the file still hold its old text, such as a backup that links files; om cannot find them.\n"+memForgotten) {
		t.Errorf("forget of a linked file printed %q", out)
	}
	// Eight at once leave one archive, one stub and no temporary file, and a read meanwhile
	// skips nothing.
	many := m.new(strings.Replace(memDoc(memNote), "The body.", "starbeam-9876", 1), "record")
	var wg sync.WaitGroup
	done, stopped := make(chan bool), make(chan bool)
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				if _, _, errs := m.run("", "query", "records", "--history"); errs != "" {
					t.Errorf("a read during forget: %q", errs)
				}
			}
		}
	}()
	var forgot sync.Map
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, _, errs := m.run("", "forget", many, "--author", "person", "--reason", "r"); code == 0 {
				forgot.Store(i, true)
			} else if errs != "om: "+many+" is forgotten already\n" {
				t.Errorf("a forget at once: exit %d, %q", code, errs)
			}
		}()
	}
	wg.Wait()
	close(done)
	// The last read ends before the test's folder goes, or it would find files missing.
	<-stopped
	n := 0
	forgot.Range(func(any, any) bool { n++; return true })
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(m.path(many)), ".*"))
	if b, _ := os.ReadFile(m.path(many)); n != 1 || len(m.holders(`target: "`+many+`"`)) != 1 || !strings.Contains(string(b), "om_forgotten: ") || left != nil || m.holders("starbeam") != nil {
		t.Errorf("after 8 forgets, %d did: %q, %v, archives %v", n, b, left, m.holders(`target: "`+many+`"`))
	}
}

// Restore has an archived file stand as before its archives; it is undone by archiving again.
func TestMemoryRestore(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.use("inference")
	archive := func(id string) string { return m.new("", "mark", "archive", id, "--author", "person", "--reason", "r") }
	restore := func(id, want string) string {
		t.Helper()
		out := m.ok("", "restore", id, "--author", "person", "--reason", "the person wants it back")
		if lines := memLines(out); len(lines) != 1 || len(lines[0]) != 2 || lines[0][1] != want {
			t.Errorf("restore %s printed %q, want %s", id, out, want)
		}
		return strings.Fields(out)[0]
	}
	record := m.new(memDoc(memNote, `project: "inference"`), "record")
	replaced := m.new(memDoc(memNote), "record")
	m.new(memDoc(memNote, `replaces: "`+replaced+`"`), "record")
	current := m.new(memDoc(memConclusion), "propose")
	pending := m.new(memDoc(memConclusion, `topic: "waits"`, `basis: "inferred"`), "propose")
	old := m.new(memDoc(memConclusion, `topic: "old"`), "propose")
	m.new(memDoc(memConclusion, `topic: "old"`, `claim: "New."`), "propose", "--supersede", old, "--reason", "r")
	disputed := m.new(memDoc(memConclusion, `topic: "pair"`), "propose")
	m.new(memDoc(memConclusion, `topic: "pair"`, `claim: "Other."`), "propose", "--dispute")
	for _, id := range []string{record, replaced, current, pending, old, disputed} {
		archive(id)
	}
	twice := "EV-20260101T000000.000000Z-00000001" // as an older om could write it
	memPut(t, m.store, "inference", "events", twice, "type: \"archive\"\ntarget: \""+current+"\"\nauthor: \"a\"\nreason: \"r\"\n")
	restore(record, "standing")
	restore(replaced, "replaced")
	restore(pending, "pending")
	restore(old, "superseded")
	restore(disputed, "disputed")
	undo := restore(current, "current")
	// Both archives are listed, and each says what undid it, in get and in view.
	b, _ := os.ReadFile(m.path(undo))
	if !strings.Contains(string(b), "\ntype: \"restore\"\ntarget: \""+current+"\"\narchives: [\"") || !strings.Contains(string(b), twice) || !strings.Contains(m.ok("", "get", twice), "undone by "+undo+"\n") {
		t.Errorf("the restore holds %q", b)
	}
	v := memView(t, m, 110, 30)
	// A replaced record stays hidden, but both events are visible without h.
	v.send("/id:" + replaced + "\r")
	v.screen("0 in use · 1 in all", "Only old files; h shows them")
	v.send("\x1b/" + twice + "\r")
	v.screen("0 in use · 2 in all", "archives  ● archive")
	v.send("\x1b[B")
	v.screen("undone by  ● restore")
	v.send("l\x1b[B\r")
	v.screen("archives  ● archive", "!old shown")
	v.send("q")
	// Archived again, it is archived; forgotten, the restore keeps its effect.
	archive(current)
	if !strings.HasPrefix(m.history()[current], current+"\tarchived\t") {
		t.Errorf("archived again: %q", m.history()[current])
	}
	restore(current, "current")
	m.ok("", "forget", undo, "--author", "person", "--reason", "r")
	if !strings.HasPrefix(m.history()[current], current+"\tcurrent\t") || strings.Contains(m.ok("", "query", "knowledge", "--history"), "(later om)") {
		t.Errorf("after its first restore is forgotten: %q", m.history()[current])
	}
	// F3, and a restore with no archives is skipped.
	forgotten := m.new(memDoc(memNote), "record")
	m.ok("", "forget", forgotten, "--author", "person", "--reason", "r")
	m.new(memDoc(memNote, `project: "other"`), "record")
	m.ok("", "group", "g", "inference", "other")
	member := strings.Fields(m.ok("", "query", "knowledge", "topic=group", "project=inference"))[0]
	for _, c := range []struct{ want, id string }{
		{undo + " is an event; only a record or a conclusion is restored", undo},
		{forgotten + " is forgotten: its text is gone for good, so it cannot be restored. Record what still holds again", forgotten},
		{current + " is current, not archived: only an archived file is restored", current},
		{member + " says which groups inference is in; change groups with om memory group, on the person's word", member},
	} {
		m.refused(c.want, "", "restore", c.id, "--author", "person", "--reason", "r")
	}
	memPut(t, m.store, "inference", "events", "EV-20260101T000000.000000Z-0000000a", "type: \"restore\"\ntarget: \""+record+"\"\n")
	if _, _, errs := m.run("", "query", "records"); !strings.Contains(errs, "EV-20260101T000000.000000Z-0000000a.md: it lacks a key its folder needs; it is left as it is") {
		t.Errorf("a restore with no archives: %q", errs)
	}
}
