package daemon

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// memZip writes at path a zip of entries, each deflated; one of flag tar.TypeSymlink is a link.
func memZip(t *testing.T, path string, entries ...memEntry) {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.flag == tar.TypeSymlink {
			h.SetMode(os.ModeSymlink | 0o777)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, e.text)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// memUnzip is each entry of the zip at path, by name, with its text: each must be deflated.
func memUnzip(t *testing.T, path string) map[string]string {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	entries := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil || f.Method != zip.Deflate {
			t.Errorf("entry %s: %v, method %d", f.Name, err, f.Method)
		}
		entries[f.Name] = string(b)
	}
	return entries
}

// memOf is the files of stored whose IDs are ids, and the events whose target is one of them.
func memOf(stored map[string]string, ids ...string) map[string]string {
	files := map[string]string{}
	for path, text := range stored {
		id := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".md")
		if slices.ContainsFunc(ids, func(want string) bool { return id == want || strings.Contains(text, "\ntarget: \""+want+"\"\n") }) {
			files[path] = text
		}
	}
	return files
}

// om memory export PROJECT... zips each project's files that sync and their events, byte for
// byte at their paths, then README.md; it names a file with a secret's shape, which it leaves
// out, leaves out one that would stand otherwise in the zip, and writes nothing for a project
// it lacks or over a file that exists.
func TestMemoryExportZip(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.use("inference")
	inference := m.dir
	exp := m.new(memDoc(memExperiment, `project: "inference"`), "record")
	note := m.new(memDoc(memNote), "record")
	decided := m.new(memDoc(memConclusion), "propose")
	m.ok("", "mark", "archive", note, "--author", "alice", "--reason", "done")
	older := m.new(memDoc(memNote), "record")
	// Older releases allowed a global record to replace a project's. The ZIP must
	// still omit a record that would regain standing if exported by itself.
	memPut(t, m.store, "global", "records", "NOTE-20261201T000000.000000Z-0000000b", "kind: \"note\"\ntitle: \"Next.\"\nreplaces: \""+older+"\"\n")
	m.dir = filepath.Join(m.home, "train")
	m.repo(m.dir, "https://github.com/alice/train.git")
	train := m.new(memDoc(memNote, `project: "train"`), "record")
	m.ok("", "mark", "archive", train, "--author", "alice", "--reason", "done")
	m.dir = inference
	secret := "NOTE-20261201T000000.000000Z-0000000a"
	memPut(t, m.store, "inference", "records", secret, "kind: \"note\"\nproject: \"inference\"\ntitle: \"ghp_"+strings.Repeat("a1B2", 5)+"\"\n")
	stored := memStored(m.store)
	dir := t.TempDir()
	one, two, twice := filepath.Join(dir, "one.zip"), filepath.Join(dir, "two.zip"), filepath.Join(dir, "twice.zip")
	inferenceCounts := "- inference: 2 records, 1 conclusion, 1 event\n\n"
	for _, c := range []struct {
		to       string
		projects []string
		ids      []string
		out      string
		counts   string
	}{
		{one, []string{"inference"}, []string{exp, note, decided}, "exported 4 files of inference to " + one + "\n", inferenceCounts},
		{two, []string{"inference", "Train"}, []string{exp, note, decided, train}, "exported 6 files of inference, Train to " + two + "\n",
			"- inference: 2 records, 1 conclusion, 1 event\n- Train: 1 record, 0 conclusions, 1 event\n\n"},
		{twice, []string{"inference", "Inference"}, []string{exp, note, decided}, "exported 4 files of inference to " + twice + "\n", inferenceCounts},
	} {
		code, out, errs := m.run("", append(append([]string{"export"}, c.projects...), "--to", c.to)...)
		if code != 0 || out != c.out || errs != "om: left out "+filepath.Join(m.store, "inference", "records", secret+".md")+": it holds what looks like a secret\n" {
			t.Errorf("export %q: %d %q %q", c.projects, code, out, errs)
		}
		entries := memUnzip(t, c.to)
		readme := entries["README.md"]
		delete(entries, "README.md")
		if want := memOf(stored, c.ids...); !maps.Equal(entries, want) {
			t.Errorf("export %q holds %v, want %v", c.projects, slices.Sorted(maps.Keys(entries)), slices.Sorted(maps.Keys(want)))
		}
		if !strings.HasPrefix(readme, "# om memory export\n\nExported from Alice's Mac by om 0.0.0 on ") || !strings.Contains(readme, " UTC:\n\n"+c.counts) ||
			!strings.Contains(readme, "`om memory import FILE [PROJECT...]`") || strings.Contains(readme, "Training would not start") || strings.Contains(readme, "Batch 24") {
			t.Errorf("export %q's README.md:\n%s", c.projects, readme)
		}
	}
	before, _ := os.ReadFile(one)
	m.refused("no memory of project nope here", "", "export", "inference", "nope", "--to", filepath.Join(dir, "nope.zip"))
	m.refused(one+" already exists", "", "export", "inference", "--to", one)
	if after, _ := os.ReadFile(one); !bytes.Equal(after, before) {
		t.Errorf("a refused export changed %s", one)
	}
	if _, err := os.Stat(filepath.Join(dir, "nope.zip")); err == nil {
		t.Errorf("a refused export made its zip")
	}
	for _, args := range [][]string{{"export", "--to", "x"}, {"export", "inference", "--history"}, {"import"}, {"import", "f", "--to", "x"}} {
		if code, out, errs := m.run("", args...); code != 2 || out != "" || errs != memUsage {
			t.Errorf("om memory %q: %d %q %q", args, code, out, errs)
		}
	}
}

// om memory import takes the files of an export but the sharer's decisions, conclusions that
// do not hold there, also by a file the sharer forgot, any of the topic and scope of one of the
// person's, a newer om's and any that would change how one of the person's stands, byte for
// byte, and lists none of them in received; it writes no file again, none of an ID held
// elsewhere, none through a link and no stub; a project word takes that project; and an entry
// that is not a file of the store refuses the zip.
func TestMemoryImportZip(t *testing.T) {
	t.Parallel()
	a := memHome(t)
	a.use("inference")
	confirm := func(id string) { a.ok("", "mark", "confirm", id, "--author", "alice", "--reason", "checked") }
	exp := a.new(memDoc(memExperiment, `project: "inference"`), "record")
	note := a.new(memDoc(memNote), "record")
	a.ok("", "mark", "archive", note, "--author", "alice", "--reason", "done")
	decided := a.new(memDoc(memConclusion, `claim: "The sharer decided this."`), "propose")
	guess := a.new(memDoc(memConclusion, `topic: "asr-guess"`, `claim: "A guess."`, `basis: "inferred"`), "propose")
	same := a.new(memDoc(memConclusion, `topic: "asr-shared"`, `claim: "A confirmed view."`, `basis: "inferred"`), "propose")
	confirm(same)
	// Superseded by a decision; and by a decision, and by an event's by, each of which the sharer
	// then forgot, so that the export leaves them out.
	kept := a.new(memDoc(memConclusion, `topic: "asr-kept"`, `claim: "A kept guess."`, `basis: "inferred"`), "propose")
	confirm(kept)
	keeps := a.new(memDoc(memConclusion, `topic: "asr-kept"`, `claim: "The sharer kept it."`), "propose", "--supersede", kept, "--reason", "measured")
	old := a.new(memDoc(memConclusion, `topic: "asr-old"`, `claim: "An old guess."`, `basis: "inferred"`), "propose")
	confirm(old)
	settled := a.new(memDoc(memConclusion, `topic: "asr-old"`, `claim: "The sharer settled it."`), "propose", "--supersede", old, "--reason", "measured")
	first := a.new(memDoc(memConclusion, `topic: "asr-by"`, `claim: "A first view."`, `basis: "inferred"`), "propose")
	confirm(first)
	second := a.new(memDoc(memConclusion, `topic: "asr-by"`, `claim: "A second view."`, `basis: "inferred"`), "propose", "--dispute")
	confirm(second)
	a.ok("", "mark", "supersede", first, "--by", second, "--author", "alice", "--reason", "measured")
	for _, id := range []string{settled, second} {
		a.ok("", "forget", id, "--author", "alice", "--reason", "asked to")
	}
	// Two in dispute with each other; one archived.
	pair := a.new(memDoc(memConclusion, `topic: "asr-pair"`, `claim: "One view."`, `basis: "inferred"`), "propose")
	confirm(pair)
	other := a.new(memDoc(memConclusion, `topic: "asr-pair"`, `claim: "Another view."`, `basis: "inferred"`), "propose")
	confirm(other)
	gone := a.new(memDoc(memConclusion, `topic: "asr-gone"`, `claim: "A decision given up."`), "propose")
	a.ok("", "mark", "archive", gone, "--author", "alice", "--reason", "given up")
	// In dispute with a decision; a membership on no one's word, and one on the sharer's.
	disputed := a.new(memDoc(memConclusion, `topic: "asr-disputed"`, `claim: "A confirmed guess."`, `basis: "inferred"`), "propose")
	confirm(disputed)
	disputes := a.new(memDoc(memConclusion, `topic: "asr-disputed"`, `claim: "The sharer disagrees."`), "propose", "--dispute")
	member := "K-20261201T000000.000000Z-0000000e"
	memPut(t, a.store, "inference", "knowledge", member, "topic: \"group\"\nclaim: \"In group secret.\"\nbasis: \"experiment\"\nproject: \"inference\"\ngroups: [\"secret\"]\n")
	joined := "K-20261201T000000.000000Z-00000010"
	memPut(t, a.store, "inference", "knowledge", joined, "topic: \"group\"\nclaim: \"In group shared.\"\nbasis: \"user_stated\"\nproject: \"inference\"\nmachine: \"other\"\ngroups: [\"shared\"]\n")
	inference := a.dir
	a.dir = filepath.Join(a.home, "train")
	a.repo(a.dir, "https://github.com/alice/train.git")
	train := a.new(memDoc(memNote, `project: "train"`), "record")
	a.dir = inference
	later := "EXP-20261201T000000.000000Z-0000000b"
	memPut(t, a.store, "inference", "records", later, "kind: \"benchmark\"\nproject: \"inference\"\n")
	dir := t.TempDir()
	zipped, both := filepath.Join(dir, "inference.zip"), filepath.Join(dir, "both.zip")
	a.ok("", "export", "inference", "--to", zipped)
	entries := memUnzip(t, zipped)
	delete(entries, "README.md")
	if want := memOf(memStored(a.store), exp, note, decided, guess, same, pair, other, gone, kept, keeps, disputed, disputes, member, joined, later); !maps.Equal(entries, want) {
		t.Errorf("the export holds %v, want %v", slices.Sorted(maps.Keys(entries)), slices.Sorted(maps.Keys(want)))
	}
	a.ok("", "export", "inference", "train", "--to", both)
	taken := memOf(memStored(a.store), exp, note, guess, same, pair, other)
	printed := func(n, unwritten, left int, file string) string {
		out := fmt.Sprintf("imported %d files of inference; %d not written; %d left out (see README.md in %s)\n", n, unwritten, left, file)
		if file == zipped { // decided, keeps and disputes
			out += "Left out 3 of the sharer's decisions that still hold: list each for the person by its topic and claim, and ask which to keep (README.md in " + file + " says how).\n"
		}
		return out
	}

	// Into an empty store, from a temporary folder, which imports into the person's store.
	b := memHome(t)
	temporary, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(temporary)
	b.dir = temporary
	if got := b.ok("", "import", zipped); got != printed(10, 0, 12, zipped) {
		t.Errorf("import printed %q", got)
	}
	b.dir = filepath.Join(b.home, "inference")
	if got := memStored(b.store); !maps.Equal(got, taken) {
		t.Errorf("import wrote %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(taken)))
	}
	if _, err := os.Stat(filepath.Join(b.home, ".openmachine", "memory-received")); err == nil {
		t.Errorf("import kept what it wrote as received")
	}
	if brief := b.ok("", "brief", "--for", "project:inference"); strings.Contains(brief, "The sharer") || strings.Contains(brief, memDecided) {
		t.Errorf("brief after an import:\n%s", brief)
	}
	if got, all := memIDs(b.ok("", "query", "records")), memIDs(b.ok("", "query", "records", "--history")); !slices.Equal(got, []string{exp}) || !slices.Contains(all, note) {
		t.Errorf("records %q, with history %q: the experiment stands and the archived note stays archived", got, all)
	}
	if got := b.ok("", "import", zipped); got != printed(0, 10, 12, zipped) || !maps.Equal(memStored(b.store), taken) {
		t.Errorf("a second import printed %q", got)
	}

	// Exported back after she archived the sharer's experiment: her archive is left out.
	b.ok("", "mark", "archive", exp, "--author", "bella", "--reason", "done")
	back := filepath.Join(dir, "back.zip")
	b.ok("", "export", "inference", "--to", back)
	a.dir = temporary // still her store
	if code, out, _ := a.run("", "import", back); code != 0 || out != printed(0, 10, 1, back) {
		t.Errorf("an import back printed %d %q", code, out)
	}
	a.dir = inference
	if _, out, _ := a.run("", "query", "records"); !slices.Contains(memIDs(out), exp) {
		t.Errorf("an import archived the sharer's own experiment: %q", out)
	}

	// Into a store that holds a conclusion of the topic and scope of two the sharer has in dispute.
	h := memHome(t)
	hers := h.new(memDoc(memConclusion, `project: "inference"`, `topic: "asr-pair"`, `claim: "Her own view."`), "propose")
	if got := h.ok("", "import", zipped); got != printed(6, 0, 16, zipped) {
		t.Errorf("an import beside her conclusion printed %q", got)
	}
	if got := memLines(h.ok("", "query", "knowledge", "topic=asr-pair")); len(got) != 1 || got[0][0] != hers || got[0][1] != "current" {
		t.Errorf("her conclusion stands as %q", got)
	}

	// A stub: over a file she holds, and of an event, neither is written, nor the file the event
	// archives, which would then stand.
	expPath, notePath := "inference/records/"+exp+".md", "inference/records/"+note+".md"
	var archive string // the note's archive
	for path := range memOf(taken, note) {
		if path != notePath {
			archive = path
		}
	}
	a.ok("", "forget", strings.TrimSuffix(filepath.Base(archive), ".md"), "--author", "alice", "--reason", "asked to")
	a.ok("", "forget", note, "--author", "alice", "--reason", "asked to")
	stubs := memStored(a.store)
	over, event := filepath.Join(dir, "over.zip"), filepath.Join(dir, "event.zip")
	memZip(t, over, memEntry{name: expPath, text: taken[expPath]}, memEntry{name: notePath, text: stubs[notePath]})
	held := memStored(b.store)
	if got := b.ok("", "import", over); got != printed(0, 1, 0, over) || !maps.Equal(memStored(b.store), held) {
		t.Errorf("an import of a stub over her file printed %q", got)
	}
	memZip(t, event, memEntry{name: notePath, text: taken[notePath]}, memEntry{name: archive, text: stubs[archive]})
	g := memHome(t)
	if got := g.ok("", "import", event); got != "imported 0 files of inference; 0 not written; 2 left out (see README.md in "+event+")\n" || len(memStored(g.store)) != 0 {
		t.Errorf("an import of an event's stub printed %q", got)
	}

	// A file with a secret's shape is left out.
	secret := "NOTE-20261201T000000.000000Z-0000000f"
	secretZip := filepath.Join(dir, "secret.zip")
	memZip(t, secretZip, memEntry{name: expPath, text: taken[expPath]},
		memEntry{name: "inference/records/" + secret + ".md", text: "---\nid: \"" + secret + "\"\nkind: \"note\"\nproject: \"inference\"\ntitle: \"ghp_" + strings.Repeat("a1B2", 5) + "\"\n---\n"})
	if got := memHome(t).ok("", "import", secretZip); got != "imported 1 file of inference; 0 not written; 1 left out (see README.md in "+secretZip+")\n" {
		t.Errorf("an import of a secret printed %q", got)
	}

	// A file of an ID held at another path: not written. Here the sharer's confirmed conclusion,
	// and its confirm, are taken.
	c := memHome(t)
	memPut(t, c.store, "other", "records", exp, "kind: \"note\"\nproject: \"other\"\n")
	if got := c.ok("", "import", zipped); got != "conflict\t"+exp+"\tsame ID, different or unreadable content\n"+printed(9, 0, 13, zipped) {
		t.Errorf("an import over an ID held elsewhere printed %q", got)
	}
	if _, err := os.Stat(filepath.Join(c.store, filepath.FromSlash(expPath))); err == nil {
		t.Errorf("import wrote a second file of %s", exp)
	}

	// A link where a folder should be: nothing written through it. Windows needs a privilege to link.
	if runtime.GOOS != "windows" {
		d, elsewhere := memHome(t), t.TempDir()
		if err := os.MkdirAll(d.store, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(d.store, "inference")); err != nil {
			t.Fatal(err)
		}
		if got := d.ok("", "import", zipped); got != printed(0, 10, 12, zipped) {
			t.Errorf("an import through a link printed %q", got)
		}
		if names, _ := os.ReadDir(elsewhere); len(names) != 0 {
			t.Errorf("an import wrote through a link: %v", names)
		}
	}

	// A project word takes only that project; one the zip lacks, nothing.
	e := memHome(t)
	if got := e.ok("", "import", both, "Train"); got != "imported 1 file of Train; 0 not written; 0 left out (see README.md in "+both+")\n" || !maps.Equal(memStored(e.store), memOf(memStored(a.store), train)) {
		t.Errorf("an import of train printed %q, wrote %v", got, slices.Sorted(maps.Keys(memStored(e.store))))
	}
	e.refused("no memory of project nope in "+both, "", "import", both, "inference", "nope")

	// An entry that is not a file of the store refuses the zip, which writes nothing; so does a
	// zip of no project's file.
	f := memHome(t)
	linked := "NOTE-20261201T000000.000000Z-0000000d"
	for name, bad := range map[string]memEntry{
		"up":      {name: "../" + expPath, text: taken[expPath]},
		"big":     {name: "README.md", text: strings.Repeat("x", 2<<20)},
		"link":    {name: "inference/records/" + linked + ".md", text: "---\nid: \"" + linked + "\"\nkind: \"note\"\nproject: \"inference\"\n---\n", flag: tar.TypeSymlink},
		"unknown": {name: "notes.txt", text: "hello"},
		"twice":   {name: expPath, text: taken[expPath]},
	} {
		path := filepath.Join(dir, name+".zip")
		memZip(t, path, memEntry{name: expPath, text: taken[expPath]}, bad)
		f.refused(path+" is not an om memory export: "+bad.name, "", "import", path)
	}
	empty := filepath.Join(dir, "empty.zip")
	memZip(t, empty, memEntry{name: "README.md", text: "# om memory export\n"})
	f.refused("no memory of a project in "+empty, "", "import", empty)
	notZip := filepath.Join(dir, "not.zip")
	os.WriteFile(notZip, []byte("hello"), 0o600)
	f.refused("cannot read "+notZip+": zip: not a valid zip file", "", "import", notZip)
}

// Share through a real daemon's account view, then forward the original to a
// third home. Its source must travel without changing the bytes that match.
func TestMemorySharing(t *testing.T) {
	cloud, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_a", "exit 1")
	a := &mem{t: t, home: home, store: filepath.Join(home, ".openmachine", "memory"), dir: filepath.Join(home, "inference"), self: "om", now: time.Now}
	a.repo(a.dir, "https://example.org/inference.git")
	p := cloud.presence()
	lease := frame(p.renewal(), "r1", 60000, granted())
	lease["account"] = map[string]string{"provider": "github", "display_name": "Robin", "login": "public-handle", "email": "private@example.org"}
	lease["devices"] = []any{map[string]string{"device_id": "dev_a", "alias": "mac-1", "name": "Mac"}, map[string]any{"device_id": "dev_b", "team": map[string]string{"slug": "org"}}}
	p.write(lease)
	p.applied(t, "r1")
	waitFor(t, 5*time.Second, "personal device name", func() bool { return strings.Contains(a.ok("", "brief"), "this computer mac-1.") })
	first := a.new(memDoc(memNote, `project: "inference"`), "record")
	outsider := "NOTE-20261201T100000.000000Z-0000000f"
	memPut(t, a.store, "inference", "records", outsider, "kind: \"note\"\nproject: \"inference\"\ntitle: \"On a team\"\nom_tool: \"codex\"\nom_machine_id: \"dev_b\"\n")
	dir := t.TempDir()
	original, next, back := filepath.Join(dir, "original.zip"), filepath.Join(dir, "next.zip"), filepath.Join(dir, "back.zip")
	if out := a.ok("", "export", "inference", "--to", original); !strings.Contains(out, "Sharing as Robin") {
		t.Fatal(out)
	}
	a.ok("", "export", "inference", "--to", next, "--nickname", "Taylor")
	b := memHome(t)
	b.ok("", "import", original)
	if got := memIDs(b.ok("", "query", "records", "contributor=robin")); !slices.Equal(got, []string{first}) {
		t.Fatal(got)
	}
	if got := memIDs(b.ok("", "query", "records", "from=Robin")); len(got) != 2 {
		t.Fatal(got)
	}
	if got := b.ok("", "query", "records", "--text", "Robin"); got != "" {
		t.Fatal(got)
	}
	before := memStored(b.store)
	b.ok("", "import", next)
	if !maps.Equal(before, memStored(b.store)) || !strings.Contains(b.ok("", "get", first), "contributor: Robin") {
		t.Fatal("duplicate changed credit")
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	b.ok("", "export", "inference", "--to", back)
	if out := a.ok("", "import", back, "--preview"); !strings.Contains(out, "0 files to import; 2 already held") || strings.Contains(out, first) {
		t.Fatal(out)
	}
	// The original contributor survives an anonymous forward.
	other := memHome(t)
	other.ok("", "import", back)
	if other.stored(first, "contributor") != "Robin" {
		t.Fatal("original source lost on forwarding")
	}
	if out := a.ok("", "export", "inference", "--to", filepath.Join(dir, "again.zip")); !strings.Contains(out, "Sharing as Taylor") {
		t.Fatal(out)
	}
	v := memView(t, b, 110, 25)
	v.screen("2 in use")
	v.send("/contributor:Robin\r")
	v.screen("1 in use", "contributor", "Robin", "!On a team")
	v.send("\x1b/from:Robin\r")
	v.screen("2 in use", "On a team")
	v.quit()
	t.Run("personal sync", func(t *testing.T) { testMemorySourceSync(t, next, first) })
}

// A pick uses the bytes reviewed. A conflict also blocks the conclusion
// relying on those bytes, but leaves independent files available.
func TestMemoryImportPreview(t *testing.T) {
	t.Parallel()
	a, b := memHome(t), memHome(t)
	a.use("inference")
	exp := a.new(memDoc(memExperiment, `project: "inference"`), "record")
	k := a.new(memDoc(memConclusion, `basis: "experiment"`, `evidence: ["`+exp+`"]`), "propose")
	note := a.new(memDoc(memNote), "record")
	dir := t.TempDir()
	z, pick := filepath.Join(dir, "share.zip"), filepath.Join(dir, "selection")
	a.ok("", "export", "inference", "--to", z)
	before := b.files()
	preview := b.ok("", "import", z, "--preview")
	if !slices.Equal(before, b.files()) || !strings.Contains(preview, "3 files to import") || strings.Contains(preview, "Training would not start") {
		t.Fatal(preview)
	}
	var row string
	for _, line := range strings.Split(preview, "\n") {
		if strings.HasPrefix(line, note+"\t") {
			row = line
		}
	}
	if err := os.WriteFile(pick, []byte(note+"\twrong"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.refused("invalid or stale selection: copy the chosen rows from --preview", "", "import", z, "--pick", pick)
	if err := os.WriteFile(pick, []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	b.ok("", "import", z, "--pick", pick)
	if !maps.Equal(memStored(b.store), memOf(memStored(a.store), note)) {
		t.Fatal("selection widened")
	}
	memPut(t, b.store, "inference", "records", exp, "kind: \"experiment\"\nproject: \"inference\"\nstatus: \"failed\"\n")
	out := b.ok("", "import", z, "--preview")
	if !strings.Contains(out, "conflict\t"+exp) || !strings.Contains(out, "conflict\t"+k+"\tdepends on "+exp) || strings.Contains(out, note) {
		t.Fatal(out)
	}
	before = b.files()
	b.ok("", "import", z)
	if !slices.Equal(before, b.files()) {
		t.Fatal("wrote a conflicting record or conclusion")
	}
}

// A personal sync can deliver the attachment before or after the record.
// It must not add anything to ordinary recall or revive a forgotten source.
func testMemorySourceSync(t *testing.T, file, id string) {
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	n.converge("initial state", func() bool { return n.alike(a, b) })
	a.mem().ok("", "import", file)
	n.converge("record and its source", func() bool { return len(a.stored()) == 3 && n.alike(a, b) })
	if b.mem().stored(id, "contributor") != "Taylor" {
		t.Fatal("lost contributor")
	}
	b.mem().ok("", "forget", id, "--author", "test", "--reason", "requested")
	n.converge("forgotten text", func() bool { return n.alike(a, b) })
	if strings.Contains(a.mem().ok("", "get", id), "Taylor") {
		t.Fatal("forgotten record still has a contributor")
	}
	if out := a.mem().ok("", "import", file, "--preview"); !strings.Contains(out, "conflict\t"+id+"\tforgotten") {
		t.Fatal(out)
	}
}

func TestMemoryRedactedOriginal(t *testing.T) {
	t.Parallel()
	a, b, c := memHome(t), memHome(t), memHome(t)
	id := a.new(memDoc(memExperiment, `project: "inference"`), "record")
	z := filepath.Join(t.TempDir(), "original.zip")
	a.ok("", "export", "inference", "--to", z)
	b.new(memDoc(memExperiment, `project: "inference"`, `source_record: "`+id+`"`, `source_created: `+a.stored(id, "created"), `contributor: "Robin"`), "record")
	if out := b.ok("", "import", z); !strings.Contains(out, "conflict\t"+id+"\tlocal redacted copy") || !strings.Contains(out, "imported 0 files") {
		t.Fatal(out)
	}
	// A source_record declaration in a received zip cannot hide other files.
	other := filepath.Join(t.TempDir(), "other.zip")
	b.ok("", "export", "inference", "--to", other)
	c.ok("", "import", other)
	if out := c.ok("", "import", z); !strings.Contains(out, "imported 1 file") {
		t.Fatal(out)
	}
}

// Names travel with notes. Absolute paths and binding state stay on the
// originating machine, even for an archived project and a repeated import.
func TestMemoryProjectTransfer(t *testing.T) {
	t.Parallel()
	a, b := memHome(t), memHome(t)
	a.strict, b.strict = true, true
	key := strings.TrimSpace(a.ok("", "project", "create", "Paper notes", "."))
	id := a.new(memDoc(memNote), "record", "--for", "project:Paper notes")
	private := a.new(memDoc(memNote, `title: "PRIVATE_MARKER"`), "record", "--for", "none")
	a.ok("", "mark", "archive", id, "--author", "person", "--reason", "done")
	z := filepath.Join(a.home, "share.zip")
	a.ok("", "export", "Paper notes", "--to", z)
	for name, data := range memUnzip(t, z) {
		for _, bad := range []string{private, "PRIVATE_MARKER", a.home, ".projects.json", "--binding"} {
			if strings.Contains(name+data, bad) {
				t.Fatalf("%s contained %s", name, bad)
			}
		}
	}
	for range 2 {
		b.ok("", "import", z, "Paper notes")
	}
	if got := b.ok("", "query", "records", "project=Paper notes", "--history"); strings.Count(got, id) != 1 || !strings.Contains(got, "archived") {
		t.Fatal(got)
	}
	if p, _ := b.selection("here"); p != "" {
		t.Fatal("import linked local directory", p)
	}
	b.ok("", "project", "link", key, ".")
	if p, _ := b.selection("here"); p != key {
		t.Fatal("could not reuse imported key", p)
	}
}
