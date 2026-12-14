package daemon

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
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

// memOf is the files of stored whose IDs are ids, or of events whose text holds kind.
func memOf(stored map[string]string, kind string, ids ...string) map[string]string {
	files := map[string]string{}
	for path, text := range stored {
		id := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".md")
		if slices.Contains(ids, id) || kind != "" && strings.Contains(path, "/events/") && strings.Contains(text, "type: \""+kind+"\"") {
			files[path] = text
		}
	}
	return files
}

// om memory export PROJECT... zips each project's files that sync and their events, byte for
// byte at their paths, then README.md; it names a file with a secret's shape, which it leaves
// out, and writes nothing for a project it lacks or over a file that exists.
func TestMemoryExportZip(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	inference := m.dir
	exp := m.new(memDoc(memExperiment), "record")
	note := m.new(memDoc(memNote), "record")
	decided := m.new(memDoc(memConclusion), "propose")
	m.ok("", "mark", "archive", note, "--author", "alice", "--reason", "done")
	m.new(memDoc(memNote), "record", "--global")
	m.dir = filepath.Join(m.home, "train")
	m.repo(m.dir, "https://github.com/alice/train.git")
	train := m.new(memDoc(memNote), "record")
	m.dir = inference
	secret := "NOTE-20261201T000000.000000Z-0000000a"
	memPut(t, m.store, "inference", "records", secret, "kind: \"note\"\nproject: \"inference\"\ntitle: \"ghp_"+strings.Repeat("a1B2", 5)+"\"\n")
	stored := memStored(m.store)
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one.zip"), filepath.Join(dir, "two.zip")
	for _, c := range []struct {
		to       string
		projects []string
		ids      []string
		out      string
		counts   string
	}{
		{one, []string{"inference"}, []string{exp, note, decided}, "exported 4 files of inference to " + one + "\n",
			"- inference: 2 records, 1 conclusion, 1 event\n\n"},
		{two, []string{"inference", "Train"}, []string{exp, note, decided, train}, "exported 5 files of inference, Train to " + two + "\n",
			"- inference: 2 records, 1 conclusion, 1 event\n- Train: 1 record, 0 conclusions, 0 events\n\n"},
	} {
		code, out, errs := m.run("", append(append([]string{"export"}, c.projects...), "--to", c.to)...)
		if code != 0 || out != c.out || errs != "om: left out inference/records/"+secret+".md: it holds what looks like a secret\n" {
			t.Errorf("export %q: %d %q %q", c.projects, code, out, errs)
		}
		entries := memUnzip(t, c.to)
		readme := entries["README.md"]
		delete(entries, "README.md")
		if want := memOf(stored, "archive", c.ids...); !maps.Equal(entries, want) {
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
// do not hold there, any of the topic and scope of one of the person's and a newer om's,
// byte for byte, and lists none of them in received; it writes no file again, none of an ID
// held elsewhere, none through a link and no stub; a project word takes that project; and an
// entry that is not a file of the store refuses the zip.
func TestMemoryImportZip(t *testing.T) {
	t.Parallel()
	a := memHome(t)
	exp := a.new(memDoc(memExperiment), "record")
	note := a.new(memDoc(memNote), "record")
	a.ok("", "mark", "archive", note, "--author", "alice", "--reason", "done")
	a.new(memDoc(memConclusion, `claim: "The sharer decided this."`), "propose")
	guess := a.new(memDoc(memConclusion, `topic: "asr-guess"`, `claim: "A guess."`, `basis: "inferred"`), "propose")
	old := a.new(memDoc(memConclusion, `topic: "asr-old"`, `claim: "An old guess."`, `basis: "inferred"`), "propose")
	a.ok("", "mark", "confirm", old, "--author", "alice", "--reason", "checked")
	a.new(memDoc(memConclusion, `topic: "asr-old"`, `claim: "The sharer settled it."`), "propose", "--supersede", old, "--reason", "measured")
	same := a.new(memDoc(memConclusion, `topic: "asr-shared"`, `claim: "The sharer's view."`, `basis: "inferred"`), "propose")
	a.ok("", "mark", "confirm", same, "--author", "alice", "--reason", "checked")
	inference := a.dir
	a.dir = filepath.Join(a.home, "train")
	a.repo(a.dir, "https://github.com/alice/train.git")
	train := a.new(memDoc(memNote), "record")
	a.dir = inference
	memPut(t, a.store, "inference", "records", "EXP-20261201T000000.000000Z-0000000b", "kind: \"benchmark\"\nproject: \"inference\"\n")
	dir := t.TempDir()
	zipped, both := filepath.Join(dir, "inference.zip"), filepath.Join(dir, "both.zip")
	a.ok("", "export", "inference", "--to", zipped)
	a.ok("", "export", "inference", "train", "--to", both)
	taken := memOf(memStored(a.store), "archive", exp, note, guess)

	// Into a store that holds a decision of the topic and scope of one the sharer confirmed,
	// from a temporary folder, which imports into the person's store.
	b := memHome(t)
	hers := b.new(memDoc(memConclusion, `topic: "asr-shared"`, `claim: "Her own view."`), "propose")
	want := memStored(b.store)
	maps.Copy(want, taken)
	temporary, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(temporary)
	b.dir = temporary
	if got := b.ok("", "import", zipped); got != "imported 4 files of inference; 0 not written; 7 left out (see README.md in "+zipped+")\n" {
		t.Errorf("import printed %q", got)
	}
	b.dir = filepath.Join(b.home, "inference")
	if got := memStored(b.store); !maps.Equal(got, want) {
		t.Errorf("import wrote %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	if _, err := os.Stat(filepath.Join(b.home, ".openmachine", "memory-received")); err == nil {
		t.Errorf("import kept what it wrote as received")
	}
	if brief := b.ok("", "brief"); strings.Contains(brief, "The sharer") || !strings.Contains(brief, "Her own view.") {
		t.Errorf("brief after an import:\n%s", brief)
	}
	if got := memLines(b.ok("", "query", "knowledge", "topic=asr-shared")); len(got) != 1 || got[0][0] != hers || got[0][1] != "current" {
		t.Errorf("her conclusion stands as %q", got)
	}
	if got, all := memIDs(b.ok("", "query", "records")), memIDs(b.ok("", "query", "records", "--history")); !slices.Equal(got, []string{exp}) || !slices.Contains(all, note) {
		t.Errorf("records %q, with history %q: the experiment stands and the archived note stays archived", got, all)
	}
	if got := b.ok("", "import", zipped); got != "imported 0 files of inference; 4 not written; 7 left out (see README.md in "+zipped+")\n" || !maps.Equal(memStored(b.store), want) {
		t.Errorf("a second import printed %q", got)
	}

	// A stub, where she holds the file: not written.
	expPath, notePath := slices.Collect(maps.Keys(memOf(taken, "", exp)))[0], slices.Collect(maps.Keys(memOf(taken, "", note)))[0]
	a.ok("", "forget", note, "--author", "alice", "--reason", "asked to")
	stub := filepath.Join(dir, "stub.zip")
	memZip(t, stub, memEntry{name: expPath, text: taken[expPath]}, memEntry{name: notePath, text: memStored(a.store)[notePath]})
	if got := b.ok("", "import", stub); got != "imported 0 files of inference; 1 not written; 0 left out (see README.md in "+stub+")\n" || !maps.Equal(memStored(b.store), want) {
		t.Errorf("an import of a stub printed %q", got)
	}

	// A file of an ID held at another path: not written. Here the sharer's confirmed conclusion,
	// and its confirm, are taken.
	c := memHome(t)
	memPut(t, c.store, "other", "records", exp, "kind: \"note\"\nproject: \"other\"\n")
	if got := c.ok("", "import", zipped); got != "imported 5 files of inference; 1 not written; 5 left out (see README.md in "+zipped+")\n" {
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
		if got := d.ok("", "import", zipped); got != "imported 0 files of inference; 6 not written; 5 left out (see README.md in "+zipped+")\n" {
			t.Errorf("an import through a link printed %q", got)
		}
		if names, _ := os.ReadDir(elsewhere); len(names) != 0 {
			t.Errorf("an import wrote through a link: %v", names)
		}
	}

	// A project word takes only that project; one the zip lacks, nothing.
	e := memHome(t)
	if got := e.ok("", "import", both, "Train"); got != "imported 1 file of Train; 0 not written; 0 left out (see README.md in "+both+")\n" || !maps.Equal(memStored(e.store), memOf(memStored(a.store), "", train)) {
		t.Errorf("an import of train printed %q, wrote %v", got, slices.Sorted(maps.Keys(memStored(e.store))))
	}
	e.refused("no memory of project nope in "+both, "", "import", both, "inference", "nope")

	// An entry that is not a file of the store refuses the zip, which writes nothing.
	f := memHome(t)
	for name, bad := range map[string]memEntry{
		"up":      {name: "../" + expPath, text: taken[expPath]},
		"big":     {name: "inference/records/NOTE-20261201T000000.000000Z-0000000c.md", text: strings.Repeat("x", 2<<20)},
		"link":    {name: "inference/records/NOTE-20261201T000000.000000Z-0000000d.md", text: "/etc/passwd", flag: tar.TypeSymlink},
		"unknown": {name: "notes.txt", text: "hello"},
		"twice":   {name: expPath, text: taken[expPath]},
	} {
		path := filepath.Join(dir, name+".zip")
		memZip(t, path, memEntry{name: expPath, text: taken[expPath]}, bad)
		f.refused(path+" is not an om memory export: "+bad.name, "", "import", path)
	}
	notZip := filepath.Join(dir, "not.zip")
	os.WriteFile(notZip, []byte("hello"), 0o600)
	f.refused("cannot read "+notZip+": zip: not a valid zip file", "", "import", notZip)
}
