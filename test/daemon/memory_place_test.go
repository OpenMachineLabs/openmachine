package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// memCode is the code of a path or a name: the first 8 hex digits of its SHA-256.
func memCode(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// memRoot is the root of the file system that holds path: /, or on Windows its drive's, such as C:\.
func memRoot(path string) string { return filepath.VolumeName(path) + string(filepath.Separator) }

// folderOf is the top folder of the store that holds id.
func (m *mem) folderOf(id string) string {
	m.t.Helper()
	paths, _ := filepath.Glob(filepath.Join(m.store, "*", "*", id+".md"))
	if len(paths) != 1 {
		m.t.Fatalf("%s is in %v", id, paths)
	}
	return filepath.Base(filepath.Dir(filepath.Dir(paths[0])))
}

// worktree makes dir a worktree of the repository whose git folder is common.
func memWorktree(t *testing.T, common, dir string) {
	t.Helper()
	gitdir := filepath.Join(common, "worktrees", filepath.Base(dir))
	os.MkdirAll(gitdir, 0o700)
	os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0o600)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(gitdir, "gitdir"), []byte(filepath.Join(dir, ".git")+"\n"), 0600)
	os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600)
}

// selection returns a key for known projects and a revision for an eligible target.
func (m *mem) selection(target string) (string, string) {
	m.t.Helper()
	out := m.ok("", "brief", "--for", target)
	if strings.HasPrefix(out, "om memory: first save") {
		_, rev, ok := strings.Cut(out, "--binding ")
		if !ok {
			m.t.Fatalf("missing first save instructions: %s", out)
		}
		return "", strings.Fields(rev)[0]
	}
	if strings.HasPrefix(out, "om memory: no project selected.") {
		return "", ""
	}
	match := regexp.MustCompile(`project: "([^"]+)" and the same --for target with --binding ([a-f0-9]+)`).FindStringSubmatch(out)
	if match == nil {
		m.t.Fatalf("unexpected selection: %s", out)
	}
	return match[1], match[2]
}

const selectWork = "nothing saved. For work on this folder run om memory brief --for here first. Otherwise choose --for project:KEY or --for none for personal or unclear work"

func TestMemoryPlaceNames(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	root := filepath.Join(m.home, "notes", "研究")
	file := filepath.Join(root, "views", "page.md")
	os.MkdirAll(filepath.Dir(file), 0700)
	os.WriteFile(file, []byte("A document"), 0600)
	m.refused("use a project name and a persistent folder", "", "project", "create", "global", root)
	if got, _ := m.selection("path:" + file); got != "" {
		t.Fatal("invalid request linked a folder")
	}
	m.ok("", "project", "create", "研究", root)
	key, rev := m.selection("path:" + file)
	if !regexp.MustCompile(`^p-[a-f0-9]{16}$`).MatchString(key) || len(rev) != 16 || len(memStored(m.store)) != 0 {
		t.Fatal("empty project", key, rev)
	}
	m.dir = filepath.Dir(file)
	if k, r := m.selection("here"); k != key || r != rev {
		t.Fatal("lost descendant")
	}
	stale := "missing or stale folder selection; repeat the scoped brief and supply its project key and --binding"
	doc := memDoc(memNote, `project: "`+key+`"`)
	m.refused(stale, doc, "record", "--for", "here")
	m.refused(stale, memDoc(memNote), "record", "--for", "here", "--binding", rev)
	m.refused(selectWork, memDoc(memNote), "record")
	id := m.new(doc, "record", "--for", "here", "--binding", rev)
	if m.stored(id, "om_project_label") != `"研究"` || m.folderOf(id) != key || strings.Contains(m.ok("", "get", id), root) {
		t.Fatal("label, path or key", id)
	}
	if !strings.Contains(m.ok("", "brief", "--for", "project:研究"), id) || !strings.Contains(m.ok("", "brief"), id) {
		t.Fatal("wrong brief")
	}
	m.ok("", "project", "link", key, root)
	m.repo(root, "")
	if k, r := m.selection("here"); k != key || r != rev {
		t.Fatal("duplicate selection or git init broke binding")
	}
	second := filepath.Join(m.home, "second")
	m.repo(second, "https://example.org/other/name")
	m.ok("", "project", "link", key, second)
	if k, _ := m.selection("path:" + second); k != key {
		t.Fatal("lost second root")
	}
	m.ok("", "project", "unlink", key, root)
	m.refused(stale, doc, "record", "--for", "here", "--binding", rev)
	m.ok("", "project", "link", key, root)
	m.refused(stale, doc, "record", "--for", "here", "--binding", rev)
	m.ok("", "project", "unlink", key, second)
	m.ok("", "project", "create", "研究", second)
	if out := m.ok("", "groups"); strings.Count(out, "  研究") != 2 {
		t.Fatal(out)
	}
	if k, _ := m.selection("path:" + second); k == key || k == "" {
		t.Fatal("merged by label")
	}
	for _, args := range [][]string{{"brief", "--for", "project:研究"}, {"query", "records", "project=研究"}, {"export", "研究", "--to", filepath.Join(m.home, "out.zip")}} {
		m.refused(`ambiguous project "研究"; use its exact key from om memory groups`, "", args...)
	}
	if !strings.Contains(m.ok("", "brief", "--for", "project:"+key), id) {
		t.Fatal("lost original")
	}
}

func TestMemoryProjectBoundaries(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	outer := m.dir
	m.ok("", "project", "create", "Outside", outer)
	key, _ := m.selection("here")
	nested := filepath.Join(outer, "nested")
	os.Mkdir(nested, 0700)
	m.ok("", "project", "create", "Inner", nested)
	inner, _ := m.selection("path:" + nested)
	if inner == "" || inner == key {
		t.Fatal("deepest root not selected")
	}
	mod := filepath.Join(nested, "mod")
	m.repo(mod, "https://example.com/other/inference.git")
	other := filepath.Join(m.home, "different", "inference")
	m.repo(other, "https://github.com/alice/inference.git")
	work := filepath.Join(m.home, "work")
	memWorktree(t, filepath.Join(outer, ".git"), work)
	for link, dir := range map[string]string{filepath.Join(m.home, "to-inner"): nested, filepath.Join(nested, "to-other"): other} {
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{mod: "", other: "", work: key, filepath.Join(m.home, "to-inner"): inner, filepath.Join(nested, "to-other"): ""} {
		if k, _ := m.selection("path:" + dir); k != want {
			t.Errorf("in %s got %q want %q", dir, k, want)
		}
	}
	// A sibling worktree shares the repository, not its local subfolder bindings.
	mirror := filepath.Join(work, "nested")
	if err := os.Mkdir(mirror, 0700); err != nil {
		t.Fatal(err)
	}
	m.refused("nested project in the main checkout; select the project explicitly", "", "brief", "--for", "path:"+mirror)
	m.ok("", "project", "link", inner, mirror)
	if k, _ := m.selection("path:" + mirror); k != inner {
		t.Fatal("ignored a local worktree binding")
	}
	if err := os.Rename(nested, nested+"-old"); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(nested, 0700)
	m.refused("project folder moved; check its association", "", "brief", "--for", "path:"+nested+"-old")
	m.refused("project folder changed; link it again in Memory", "", "brief", "--for", "path:"+nested)
	// A temp clone is isolated. A real linked worktree can reuse the main root.
	temp, _ := filepath.EvalSymlinks(t.TempDir())
	m.dir = filepath.Join(temp, "clone")
	m.repo(m.dir, "https://github.com/alice/inference.git")
	m.refused("target and launch folder must use the same Memory store", "", "brief", "--for", "path:"+outer)
	m.dir = filepath.Join(temp, "registered")
	memWorktree(t, filepath.Join(outer, ".git"), m.dir)
	if k, _ := m.selection("here"); k != key {
		t.Fatal("registered worktree lost the project")
	}
	data, _ := os.ReadFile(filepath.Join(m.dir, ".git"))
	m.dir = filepath.Join(temp, "copied")
	os.Mkdir(m.dir, 0700)
	os.WriteFile(filepath.Join(m.dir, ".git"), data, 0600)
	m.refused("target and launch folder must use the same Memory store", "", "brief", "--for", "path:"+outer)
}

func TestMemoryProjectSelection(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	m.known("inference", "elsewhere")
	task := func(changes ...string) string {
		return memDoc(`kind: "task"
author: "codex"
title: "Pilot"`, changes...)
	}
	// An unavailable folder cannot establish a fresh selection.
	dir := m.dir
	m.dir = filepath.Join(dir, "missing")
	m.refused("cannot resolve the working folder", "", "brief", "--for", "here")
	m.refused("cannot resolve the working folder", task(), "record", "--for", "here")
	m.dir = dir
	// A known repository basename no longer chooses the subject.
	if k, _ := m.selection("here"); k != "" {
		t.Fatal(k)
	}
	m.refused(selectWork, task(), "record")
	if got := m.folderOf(m.new(task(), "record", "--for", "none")); got != "no-project" {
		t.Fatal(got)
	}
	first := m.new(task(), "record", "--for", "project:inference")
	m.refused("project inference already exists; link the existing project or choose a distinct name", "", "project", "create", "Inference", ".")
	if k, _ := m.selection("here"); k != "" {
		t.Fatal("a label shadowed an existing key", k)
	}
	k := m.new(memDoc(memConclusion, "gpu"), "propose", "--for", "task:"+first)
	if got := m.ok("", "brief", "--for", "task:"+first); !strings.Contains(got, "Batch 24") {
		t.Fatal(got)
	}
	m.dir = m.home
	next := m.new(task(`replaces: "`+first+`"`), "record")
	updated := m.new(memDoc(memConclusion, "gpu"), "propose", "--supersede", k, "--reason", "new measurements")
	for _, id := range []string{next, updated} {
		if m.folderOf(id) != "inference" || m.stored(id, "project") != `"inference"` {
			t.Fatalf("%s lost scope", id)
		}
	}
	m.refused("select a current, non-global task", task(), "record", "--for", "task:"+first)
	m.refused("project no-project cannot replace work in inference; save a separate item", task(`replaces: "`+next+`"`), "record", "--for", "none")
	m.refused("target and project disagree", task(`project: "elsewhere"`), "record", "--for", "task:"+next)
	m.refused("a global item cannot replace project work", task(`replaces: "`+next+`"`), "record", "--global")
	if got := m.folderOf(m.new(memDoc(memConclusion, "gpu", `topic: "pilot"`), "propose")); got != "no-project" {
		t.Fatal(got)
	}
	if !strings.Contains(m.ok("", "query", "records", "project=inference"), next) {
		t.Fatal("refused write hid its predecessor")
	}
}

func TestMemoryNoProject(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	claude := filepath.Join(m.home, "Library", "Application Support", "Claude")
	scratch := filepath.Join(claude, "scratch-workspaces", "a", "b", "scratch-2026-12-04-befd2a")
	notes := filepath.Join(claude, "side-session-notes", "local_e6918aa1", "stage2")
	none := []string{m.home, filepath.Join(m.home, "Desktop"), filepath.Join(m.home, "Documents"), filepath.Join(m.home, "Downloads"), scratch, notes, memRoot(m.home)}
	for _, dir := range none[1:6] {
		os.MkdirAll(dir, 0o700)
	}
	m.dir = filepath.Join(m.home, "inference")
	m.new(memDoc(memNote, `project: "inference"`), "record")
	m.new(memDoc(memNote, `project: "alpha"`), "record")
	// An empty field still needs an explicit selection in a checkout.
	m.refused(selectWork, memDoc(memConclusion, `project: ""`), "propose")
	if got := m.stored(m.new(memDoc(memConclusion, `project: ""`), "propose", "--for", "none"), "project"); got != `"no-project"` {
		t.Errorf(`project "" was written %s`, got)
	}
	for _, dir := range none {
		m.dir = dir
		if id := m.new(memDoc(memNote), "record"); m.folderOf(id) != "no-project" || m.stored(id, "project") != `"no-project"` {
			t.Errorf("in %s the default was not no-project", dir)
		}
		m.refused("--global keeps it for every project, but the document names project alpha. Remove one and run again", memDoc(memNote, `project: "alpha"`), "record", "--global")
		if code, _, errs := m.run(memDoc(memNote), "record", "--global", "--english", "x"); code != 2 || !strings.HasPrefix(errs, "usage: ") {
			t.Errorf("--global --english: exit %d, %q", code, errs)
		}
		id := m.new(memDoc(memNote), "record", "--global")
		if m.folderOf(id) != "global" || m.stored(id, "project") != "" {
			t.Errorf("in %s --global wrote %s in %s", dir, m.stored(id, "project"), m.folderOf(id))
		}
		if got, _ := m.selection("here"); got != "" {
			t.Errorf("in %s the project is %q", dir, got)
		}
	}
	// What a no-project place lists is what names no project.
	m.dir = m.home
	if ids := memIDs(m.ok("", "query", "records", "project=")); len(ids) != len(none) {
		t.Errorf("project= found %v", ids)
	}
	// Work of no project names no-project from any folder: no brief lists it, and one of no
	// project counts it. It joins the folder an older om kept every project's facts in, and they
	// still hold in every project. No group takes it by its name, nor asks to.
	legacy := "K-20260101T000000.000000Z-00000001"
	memPut(t, m.store, "no-project", "knowledge", legacy, "topic: \"t\"\nclaim: \"Older.\"\nbasis: \"user_stated\"\n")
	m.ok("", "group", "no-project", "alpha")
	m.dir = filepath.Join(m.home, "inference")
	out := m.ok(memDoc(memNote, `project: "no-project"`), "record")
	id := strings.Fields(out)[0]
	if got := m.folderOf(id); got != "no-project" || strings.Contains(out, "group") {
		t.Errorf("no-project was written in %s and printed %q", got, out)
	}
	if out := m.ok("", "brief"); strings.Contains(out, id) || !strings.Contains(out, "Older.") {
		t.Errorf("a project's brief printed %q", out)
	}
	if out := m.conclude("no-sql", "x"); strings.Contains(out, "no-project") {
		t.Errorf("no-sql's first write printed %q", out)
	}
	m.dir = m.home
	if out := m.ok("", "brief"); strings.Contains(out, id) || !strings.Contains(out, fmt.Sprintf("\n%d conclusions and notes of no project, unlisted (om memory query knowledge project=no-project --text WORDS, or query records, when your task may rely on one)\n", len(none)+2)) {
		t.Errorf("a brief of no project printed %q", out)
	}
}

func TestMemoryFolders(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	legacy := func(home *mem, key string) string {
		b, _ := json.Marshal(key)
		memPut(t, home.store, "old", "knowledge", "K-20260101T000000.000000Z-"+memCode(key), "topic: \"kept\"\nclaim: \"Old\"\nbasis: \"user_stated\"\nproject: "+string(b)+"\n")
		return home.new(memDoc(memNote, "project: "+string(b)), "record")
	}
	// A folder an older om made, founded by another project, is not chosen for a project of its name.
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000001", "kind: \"note\"\ntitle: \"Older.\"\nproject: \"alpha\"\n")
	for name, want := range map[string]string{"coding": "coding-" + memCode("coding"), "研究": "p-" + memCode("研究"), "Global": "global-" + memCode("Global"), "alpha": "alpha", "inference": "inference"} {
		if got := m.folderOf(legacy(m, name)); got != want {
			t.Errorf("project %q was written in %s, want %s", name, got, want)
		}
	}
	// --domain is accepted with any value, and changes nothing.
	if got := m.folderOf(m.new(memDoc(memNote), "record", "--domain", "_team", "--for", "project:inference")); got != "inference" {
		t.Errorf("--domain _team wrote in %s", got)
	}
	// Each record reads its whole store. Keep names that can claim the same folder
	// together, but don't reread unrelated names on every write. Check the folders
	// across all stores below.
	initial := regexp.MustCompile(`[a-z0-9]`)
	homes := map[string]*mem{"": m}
	written := map[string]string{}
	r := rand.New(rand.NewPCG(1, 2))
	parts := []string{"研究", "データ", "🚀", " ", "-", "_", ".", "Data", "data", "ML", "x", "Notes", "2026", strings.Repeat("long", 20)}
	for range 1000 {
		var name strings.Builder
		for range 1 + r.IntN(4) {
			name.WriteString(parts[r.IntN(len(parts))])
		}
		if v := strings.TrimSpace(name.String()); v != "" && v != "none" {
			project := strings.ToLower(v)
			key := initial.FindString(project)
			if homes[key] == nil {
				homes[key] = memHome(t)
				homes[key].strict = true
			}
			id := legacy(homes[key], v)
			written[id] = project
		}
	}
	folders := map[string]string{} // each folder's project, in lower case
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	var paths []string
	for _, home := range homes {
		found, err := filepath.Glob(filepath.Join(home.store, "*", "records", "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, found...)
	}
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		project := ""
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "project: "); ok {
				if err := json.Unmarshal([]byte(v), &project); err != nil {
					t.Fatal(err)
				}
			}
		}
		folder, project := filepath.Base(filepath.Dir(filepath.Dir(path))), strings.ToLower(project)
		id := strings.TrimSuffix(filepath.Base(path), ".md")
		if want, ok := written[id]; ok && project != want {
			t.Errorf("%s holds project %q, want %q", id, project, want)
		}
		delete(written, id)
		if !valid.MatchString(folder) || folder == "global" && project != "" {
			t.Errorf("project %s was written in %s", project, folder)
		}
		if was, ok := folders[folder]; ok && was != project {
			t.Errorf("%s holds projects %s and %s", folder, was, project)
		}
		folders[folder] = project
	}
	if len(written) != 0 {
		t.Errorf("%d project records missing", len(written))
	}
	if len(folders) < 100 {
		t.Errorf("only %d folders", len(folders))
	}
}

func TestMemoryLinksAndScope(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.use("inference")
	// A baseline, and a note that is replaced, an older om kept in coding/.
	base := m.new(memDoc(memExperiment, `project: "inference"`), "record")
	note := m.new(memDoc(memNote), "record")
	os.MkdirAll(filepath.Join(m.store, "coding", "records"), 0o700)
	for _, id := range []string{base, note} {
		os.Rename(filepath.Join(m.store, "inference", "records", id+".md"), filepath.Join(m.store, "coding", "records", id+".md"))
	}
	m.new(memDoc(memExperiment, `value: 0.191`, `status: "adopted"`, `baseline: "`+base+`"`), "record")
	m.new(memDoc(memNote, `replaces: "`+note+`"`), "record")
	m.refused("replaces "+base+" is not a note", memDoc(memNote, `replaces: "`+base+`"`), "record")

	// Historical spellings stay separate even after a checkout is renamed.
	audit := filepath.Join(m.home, "fish-speech-audit")
	m.repo(audit, "https://github.com/o/fish-speech.git")
	m.dir = audit
	old := "K-20260101T000000.000000Z-00000001"
	memPut(t, m.store, "coding", "knowledge", old, "topic: \"asr-batch-size\"\nclaim: \"Batch 16.\"\nbasis: \"user_stated\"\nproject: \"fish-speech-audit\"\ngpu: \""+memGPU+"\"\n")
	m.refused(memStands(old), memDoc(memConclusion), "propose", "--for", "project:fish-speech-audit")
	k := m.new(memDoc(memConclusion), "propose", "--supersede", old, "--reason", "measured again")
	// A conclusion cannot be superseded into a different project.
	other := "K-20260101T000000.000000Z-00000002"
	memPut(t, m.store, "coding", "knowledge", other, "topic: \"other\"\nclaim: \"Other.\"\nbasis: \"user_stated\"\nproject: \"dungeon\"\ngpu: \""+memGPU+"\"\n")
	m.refused("project inference cannot replace work in dungeon; save a separate item",
		memDoc(memConclusion, `topic: "other"`, `project: "inference"`), "propose", "--supersede", other, "--reason", "r")
	if got := memLines(m.ok("", "query", "knowledge", "id="+old+","+k, "--history")); len(got) != 2 {
		t.Errorf("after the supersede: %v", got)
	}
	// A machine or a GPU as an older om spelled it is the scope of the one this om writes.
	older := "K-20260101T000000.000000Z-00000003"
	memPut(t, m.store, "coding", "knowledge", older, "topic: \"tile-size\"\nclaim: \"Tile 64.\"\nbasis: \"user_stated\"\nproject: \"fish-speech\"\nmachine: \"GPU-A.om\"\ngpu: \"NVIDIA GeForce RTX 5090, 32607 MiB\"\n")
	same := memDoc(memConclusion, `topic: "tile-size"`, `machine: "gpu-a"`)
	m.refused(memStands(older), same, "propose", "--for", "project:fish-speech")
	m.new(same, "propose", "--supersede", older, "--reason", "measured again")
}

// An empty .git folder, as a sandbox leaves one to mount, is no repository: the place is found
// above it, as git finds it.
func TestMemoryEmptyGit(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	// Two folders in a temporary root under an empty .git: each keeps its own store, and reads
	// nothing of the other's.
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	os.Mkdir(filepath.Join(tmp, ".git"), 0o700)
	cases := []string{filepath.Join(tmp, "case-1"), filepath.Join(tmp, "case-2")}
	var notes []string
	for _, dir := range cases {
		os.Mkdir(dir, 0o700)
		m.dir = dir
		notes = append(notes, m.new(memDoc(memNote), "record"))
		if got, _ := m.selection("here"); got != "" {
			t.Fatal("scratch project", got)
		}
	}
	for i, dir := range cases {
		m.dir = dir
		if out := m.ok("", "query", "records"); !strings.Contains(out, notes[i]) || strings.Contains(out, notes[1-i]) {
			t.Errorf("in %s brief printed\n%s", dir, out)
		}
	}
	var stores []string
	places, _ := filepath.Glob(filepath.Join(m.home, ".openmachine", "scratch", "*", ".place"))
	for _, name := range places {
		b, _ := os.ReadFile(name)
		var place struct{ Path string }
		json.Unmarshal(b, &place)
		stores = append(stores, place.Path)
	}
	if slices.Sort(stores); !slices.Equal(stores, cases) {
		t.Errorf("the temporary stores are of %v, want %v", stores, cases)
	}
	// In a repository, an empty .git folder below its top is passed too.
	acme := filepath.Join(m.home, "src", "acme")
	m.repo(acme, "https://github.com/alice/acme.git")
	m.dir = filepath.Join(acme, "vendor", "lib")
	os.MkdirAll(filepath.Join(acme, "vendor", ".git"), 0o700)
	os.MkdirAll(m.dir, 0o700)
	m.new(memDoc(memNote, `project: "acme"`), "record")
	m.ok("", "project", "link", "acme", acme)
	if got, _ := m.selection("here"); got != "acme" {
		t.Errorf("under an empty .git in acme the project is %q", got)
	}
}

// A write in a temporary folder that names a file of the person's store says where that file
// is kept, and how to write it there.
func TestMemoryTemporaryNamesKept(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	base := m.new(memDoc(memExperiment), "record", "--for", "none")
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	m.dir = filepath.Join(tmp, "omrec")
	os.Mkdir(m.dir, 0o700)
	run := func(baseline string) string {
		return memDoc(memExperiment, `change: "Batch 32"`, `value: 0.2`, `status: "adopted"`, `baseline: "`+baseline+`"`)
	}
	m.refused(base+" is in ~/.openmachine/memory, which om does not use in a temporary folder: run this write in the task's folder, giving --file the document's full path", run(base), "record")
	none := "EXP-20260101T000000.000000Z-00000000"
	m.refused(none+" does not exist", run(none), "record")
	m.dir = filepath.Join(m.home, "inference")
	m.new(run(base), "record", "--for", "none")
}

func TestMemoryTemporary(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	fact := m.new(memDoc(memConclusion, `gpu: "none"`, `machine: "mac-1"`), "propose", "--global")
	m.new(memDoc(memNote, `project: "inference"`), "record")
	files := func() []string {
		var names []string
		filepath.WalkDir(m.store, func(path string, _ fs.DirEntry, err error) error { names = append(names, path); return nil })
		return names
	}
	person := files()
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	scratch := filepath.Join(m.home, ".openmachine", "scratch")
	// Entries a new one leaves: one with no .place, a name of other than 16 hex digits, another
	// root's, and a live folder's.
	gone, _ := json.Marshal(filepath.Join(tmp, "gone"))
	for name, place := range map[string]string{
		"0123456789abcdef": "",
		"notes":            `{"path":` + string(gone) + `,"dev":1,"ino":1,"root_dev":1}`,
		"fedcba9876543210": `{"path":` + string(gone) + `,"dev":1,"ino":1,"root_dev":4294967295}`,
	} {
		os.MkdirAll(filepath.Join(scratch, name), 0o700)
		if place != "" {
			os.WriteFile(filepath.Join(scratch, name, ".place"), []byte(place), 0o600)
		}
	}
	live := filepath.Join(tmp, "live")
	m.repo(live, "")
	m.dir = live
	m.new(memDoc(memNote), "record")

	// A refused write makes no store: here a note that only the lines om adds take over 1 MiB.
	refused := filepath.Join(tmp, "refused")
	m.repo(refused, "")
	m.dir = refused
	near := memDoc(memNote)
	m.refused("the input is not a document: it is over 1 MiB", near+strings.Repeat("x", 1<<20-len(near)), "record")
	// A folder in a temporary root keeps its own store, and reads nothing of the person's.
	first := filepath.Join(tmp, "case-1")
	m.repo(first, "")
	m.dir = first
	note := m.new(memDoc(memNote, `title: "This case's"`), "record")
	if after := files(); !slices.Equal(after, person) {
		t.Errorf("a temporary folder's write changed the person's store: %v", after)
	}
	if out := m.ok("", "query", "records"); !strings.Contains(out, note) || strings.Contains(m.ok("", "brief"), "Batch 24") || strings.Contains(m.ok("", "query", "knowledge"), fact) {
		t.Fatal("scratch crossed stores", out)
	}
	entries, _ := os.ReadDir(scratch)
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.Name())
	}
	if len(keys) != 5 {
		t.Fatalf("scratch holds %v", keys)
	}
	key := ""
	for _, k := range keys {
		b, _ := os.ReadFile(filepath.Join(scratch, k, ".place"))
		var place struct {
			Path     string
			Dev, Ino uint64
			RootDev  uint64 `json:"root_dev"`
		}
		if json.Unmarshal(b, &place) == nil && place.Path == first {
			key = k
		}
	}
	if key == "" {
		t.Fatalf("no .place names %s", first)
	}
	// The folder made again is another: it reads empty, and the next new entry removes the old one.
	// It is held open so that the new folder cannot have its inode; Windows removes no folder held
	// open, and gives a new one another file ID.
	var held *os.File
	if runtime.GOOS != "windows" {
		held, _ = os.Open(first)
	}
	os.RemoveAll(first)
	m.repo(first, "")
	held.Close()
	if out := m.ok("", "query", "records"); out != "" {
		t.Errorf("in the folder made again brief printed %q", out)
	}
	m.new(memDoc(memNote), "record")
	if _, err := os.Stat(filepath.Join(scratch, key)); err == nil {
		t.Errorf("the entry of the folder removed is still there")
	}
	// A folder removed and not made again: the next new entry removes its memory too.
	second := filepath.Join(tmp, "case-2")
	m.repo(second, "")
	m.dir = second
	m.new(memDoc(memNote), "record")
	before, _ := os.ReadDir(scratch)
	os.RemoveAll(second)
	third := filepath.Join(tmp, "case-3")
	m.repo(third, "")
	m.dir = third
	m.new(memDoc(memNote), "record")
	if after, _ := os.ReadDir(scratch); len(after) != len(before) {
		t.Errorf("after case-2 was removed and case-3 written, scratch went from %d to %d entries", len(before), len(after))
	}
	for _, k := range keys {
		if _, err := os.Stat(filepath.Join(scratch, k)); err != nil && k != key {
			t.Errorf("%s was removed", k)
		}
	}

	// A store that cannot be made, as under a link to nothing, is said once, not tried again.
	other := memHome(t)
	os.MkdirAll(filepath.Join(other.home, ".openmachine"), 0o700)
	os.Symlink(filepath.Join(other.home, "gone"), filepath.Join(other.home, ".openmachine", "scratch"))
	other.dir = filepath.Join(tmp, "case-4")
	other.repo(other.dir, "")
	done := make(chan string, 1)
	go func() { _, _, errs := other.run(memDoc(memNote), "record"); done <- errs }()
	select {
	case errs := <-done:
		exists := ": file exists."
		if runtime.GOOS == "windows" {
			exists = ": Cannot create a file when that file already exists. If"
		}
		if !strings.HasPrefix(errs, "om: cannot write "+filepath.Join(other.home, ".openmachine", "scratch")+string(filepath.Separator)) || !strings.Contains(errs, exists) {
			t.Errorf("a write under a scratch link to nothing printed %q", errs)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a write under a scratch link to nothing did not end")
	}

	// view reads the person's store.
	master, slave := terminalPair(t)
	setSize(master, 100, 20)
	var mu sync.Mutex
	var screen strings.Builder
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := master.Read(b)
			mu.Lock()
			screen.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	exit := make(chan int, 1)
	go func() {
		exit <- daemon.Memory(m.self, m.home, m.dir, []string{"view"}, m.now, slave, slave, io.Discard)
	}()
	waitFor(t, 10*time.Second, "the person's store in view", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(screen.String(), "inference")
	})
	master.WriteString("q")
	select {
	case <-exit:
	case <-time.After(10 * time.Second):
		t.Fatal("view did not end on q")
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(screen.String(), "case-1") {
		t.Errorf("view showed the temporary store")
	}
}

// Four independent clients finish the same task at once. Only the first
// replacement may hide its predecessor. A fresh promotion never hides it.
func TestMemoryConcurrentReplacements(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	first := m.new(memDoc(memNote, `project: "no-project"`), "record")
	next := memDoc(memNote, `replaces: "`+first+`"`)
	start := make(chan struct{})
	results := make(chan int, 4)
	for range 4 {
		go func() {
			<-start
			code, _, why := m.run(next, "record")
			if code != 0 && !strings.HasPrefix(why, "om: replaces "+first+" is replaced") {
				t.Errorf("unexpected refusal: %s", why)
			}
			results <- code
		}()
	}
	close(start)
	winners := 0
	for range 4 {
		if <-results == 0 {
			winners++
		}
	}
	ids := memIDs(m.ok("", "query", "records"))
	if winners != 1 || len(ids) != 1 || ids[0] == first {
		t.Fatalf("%d replacements, standing %v", winners, ids)
	}
	m.new(memDoc(memNote, `project: "inference"`), "record")
	m.refused("project inference cannot replace work in no-project; save a separate item", memDoc(memNote, `project: "inference"`, `replaces: "`+ids[0]+`"`), "record")
	if !slices.Equal(memIDs(m.ok("", "query", "records", "project=no-project")), ids) {
		t.Fatal("original hidden")
	}
}

func TestMemoryUncertainPredecessor(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	old := m.new(memDoc(memNote, `project: "alpha"`), "record")
	next := memDoc(memNote, `replaces: "`+old+`"`)
	// Two copies disagree about which project owns the same ID.
	memPut(t, m.store, "beta", "records", old, "kind: \"note\"\nproject: \"beta\"\n")
	ambiguous := old + " has more than one file. Resolve the duplicate before writing"
	m.refused(ambiguous, next, "record")
	m.refused(ambiguous, "", "forget", old, "--author", "owner", "--reason", "test")

	// An inaccessible archive must not turn an inactive conclusion back into a live one.
	m = memHome(t)
	k := m.new(memDoc(memConclusion, `project: "alpha"`), "propose")
	event := m.new("", "mark", "archive", k, "--author", "owner", "--reason", "old")
	dir := filepath.Join(m.store, "alpha", "events")
	args := []string{"propose", "--supersede", k, "--reason", "changed"}
	unreadable := "cannot verify " + k + " while part of the memory store is unreadable"
	if os.Geteuid() != 0 {
		reopen := memShut(t, dir)
		m.refused(unreadable, memDoc(memConclusion), args...)
		reopen()
	}
	m.refused(k+" is archived; only a standing conclusion can be superseded", memDoc(memConclusion), args...)
	path := filepath.Join(dir, event+".md")
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".missing", path); err != nil {
		t.Fatal(err)
	}
	m.refused(unreadable, memDoc(memConclusion), args...)
}

func TestMemoryDistinctProjectKeys(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	a := m.new(memDoc(memConclusion, `project: "İcra"`), "propose")
	b := m.new(memDoc(memConclusion, `project: "icra"`), "propose")
	m.refused(b+" is not of the topic and scope of "+a+", so it cannot supersede it. A conclusion of a narrower scope stands beside it; archive one that no longer holds", "", "mark", "supersede", a, "--by", b, "--author", "owner", "--reason", "test")
	if got := memIDs(m.ok("", "query", "knowledge", "project=icra")); !slices.Equal(got, []string{b}) {
		t.Fatal(got)
	}
}

func TestMemoryConcurrentFirstDecision(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	start := make(chan struct{})
	results := make(chan int, 8)
	for range 8 {
		go func() {
			<-start
			code, _, _ := m.run(memDoc(memConclusion, "gpu"), "propose", "--global")
			results <- code
		}()
	}
	close(start)
	winners := 0
	for range 8 {
		if <-results == 0 {
			winners++
		}
	}
	if got := memIDs(m.ok("", "query", "knowledge", "--history")); winners != 1 || len(got) != 1 {
		t.Fatalf("%d writes, %v", winners, got)
	}
}

// The first explicit creation works offline. Repeated delivery cannot create
// another key, even if the first note has not yet been written.
func TestMemoryProjectCreation(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	root := filepath.Join(m.home, "papers")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"No Project", "global", "red,blue", "../folder", "a\nb"} {
		m.refused("use a project name and a persistent folder", "", "project", "create", name, root)
	}
	results := make(chan string, 4)
	for range 4 {
		go func() {
			code, out, errs := m.run("", "project", "create", "New work", root)
			if code != 0 || errs != "" {
				t.Errorf("create: %d %s", code, errs)
			}
			results <- strings.TrimSpace(out)
		}()
	}
	key := <-results
	for range 3 {
		if other := <-results; other != key {
			t.Fatalf("two keys: %q %q", key, other)
		}
	}
	m.refused("folder already belongs to another project", "", "project", "create", "Other", root)
	m.refused("project "+key+" has no notes to group yet", "", "group", "demo", key)
	m.refused("om_project_label is set by om; remove it", memDoc(memNote, `om_project_label: "other"`), "record", "--for", "project:"+key)
	m.refused("choose a persistent project folder", "", "project", "create", "test", m.home)
	if upper := strings.ToUpper(m.home); upper != m.home {
		if _, err := os.Stat(upper); err == nil {
			m.refused("choose a persistent project folder", "", "project", "create", "test", upper)
		}
	}
	p := filepath.Join(m.store, ".projects.json")
	if err := os.WriteFile(p, []byte("not JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	m.refused("cannot read local Memory project folders", memDoc(memNote), "record", "--for", "here")
}

func TestMemoryProjectPhysicalPath(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	nested := filepath.Join(m.home, "other", "child")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nested, filepath.Join(m.dir, "linked")); err != nil {
		t.Fatal(err)
	}
	m.ok("", "project", "create", "First", ".")
	second := strings.TrimSpace(m.ok("", "project", "create", "Second", "linked/.."))
	if k, _ := m.selection("path:" + filepath.Dir(nested)); k != second {
		t.Fatal("ignored physical parent", k)
	}
	if k, _ := m.selection("path:linked/.."); k != second {
		t.Fatal("cross-project read", k)
	}
	// A stale link must not unlink a different folder of the same project.
	m.ok("", "project", "link", second, nested)
	m.refused("project and folder do not match; unlink the recorded physical path", "", "project", "unlink", second, "linked")
	if err := os.Rename(nested, nested+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(nested), nested); err != nil {
		t.Fatal(err)
	}
	m.ok("", "project", "unlink", second, nested)
	if k, _ := m.selection("path:" + filepath.Dir(nested)); k != second {
		t.Fatal("unlinked the destination")
	}
}

// The user just works in a stable folder. Only an actual, valid outcome
// should establish the project. A personal detour leaves the binding alone.
func TestMemoryAutomaticProject(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	book := filepath.Join(m.home, "Documents", "星海")
	file := filepath.Join(book, "Chapters", "one.md")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	m.dir = book
	target := "path:" + file
	m.refused(selectWork, memDoc(memConclusion, "gpu"), "propose")
	key, rev := m.selection(target)
	if key != "" || rev == "" {
		t.Fatal("expected an uncommitted folder", key, rev)
	}
	if code, _, _ := m.run(memDoc(memNote, `machine: "unknown"`), "record", "--for", target, "--binding", rev); code == 0 {
		t.Fatal("invalid record accepted")
	}
	if _, err := os.Stat(m.store); !os.IsNotExist(err) {
		t.Fatal("an empty project was created", err)
	}
	id := m.new(memDoc(memNote), "record", "--for", target, "--binding", rev)
	key, rev = m.selection("here")
	if key == "" || m.folderOf(id) != key || m.stored(id, "om_project_label") != `"星海"` {
		t.Fatal("first note did not establish the book", key)
	}
	m.dir = filepath.Dir(file)
	if child, r := m.selection("here"); child != key || r != rev {
		t.Fatal("split the book at a chapter")
	}
	personal := m.new(memDoc(memNote), "record", "--for", "none")
	if m.folderOf(personal) != "no-project" || strings.Contains(m.ok("", "brief", "--for", "here"), personal) {
		t.Fatal("personal detour in project")
	}
	m.ok("", "project", "unlink", key, book)
	if k, r := m.selection(target); k != "" || r != "" {
		t.Fatal("undid an explicit unlink")
	}
	m.ok("", "project", "link", key, book)
	if k, _ := m.selection(target); k != key {
		t.Fatal("could not restore the link")
	}
	for _, rel := range []string{"Documents/Codex/2026-12-19/test-chat", "Library/Application Support/Claude/scratch-workspaces/tmp", ".codex/worktrees/tmp", "Downloads", "Desktop", "Documents"} {
		m.dir = filepath.Join(m.home, rel)
		if err := os.MkdirAll(m.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if k, r := m.selection("here"); k != "" || r != "" {
			t.Fatal("automatic project in", rel)
		}
	}
}

func TestMemoryAutomaticSiblings(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	root := filepath.Join(m.home, "Clients")
	for _, name := range []string{"", "Alpha", "Beta"} {
		m.dir = filepath.Join(root, name)
		if err := os.Mkdir(m.dir, 0700); err != nil {
			t.Fatal(err)
		}
		k, rev := m.selection("here")
		if k != "" {
			t.Fatal("inherited a project in", name, k)
		}
		m.new(memDoc(memConclusion, "gpu", `claim: "Only for `+name+`."`), "propose", "--for", "here", "--binding", rev)
	}
	checkMemoryBrief(t, m.ok("", "hook", "start"), []string{"Only for Beta."}, []string{"Only for Alpha."})
	m.dir = filepath.Join(root, "Alpha")
	checkMemoryBrief(t, m.ok("", "brief"), []string{"Only for Alpha."}, []string{"Only for Beta."})
	key, _ := m.selection("here")
	m.ok("", "project", "link", key, ".")
	m.dir = filepath.Join(m.dir, "Reports")
	if err := os.Mkdir(m.dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkMemoryBrief(t, m.ok("", "brief"), []string{"Only for Alpha."}, []string{"Only for Beta."})
}

func memoryGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// An old short name cannot distinguish two owners. After one confirmation
// an ordinary startup includes all project and general decisions.
func TestMemoryFolderBrief(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	m.initRepo("atlas", "https://github.com/team/atlas.git")
	for i := range 20 {
		for n, key := range []string{"atlas", "global", "unrelated"} {
			id := fmt.Sprintf("K-20260101T00000%d.%06dZ-00000000", n, i)
			front := fmt.Sprintf("topic: \"rule-%02d\"\nclaim: \"%s %s.\"\nbasis: \"user_stated\"\n", i, key, strings.Repeat("x", 140))
			if key != "global" {
				front += fmt.Sprintf("project: %q\n", key)
			}
			memPut(t, m.store, key, "knowledge", id, front)
		}
	}
	original := m.dir
	m.initRepo("other/atlas", "https://github.com/other/atlas.git")
	for _, out := range []string{m.ok("", "brief"), m.ok("", "hook", "start")} {
		checkMemoryBrief(t, out, []string{`Ask whether "other/atlas"`, "project link atlas", ": global "}, []string{": atlas ", "unrelated"})
	}
	other := m.dir
	_, rev := m.selection("here")
	m.refused("an older project has this name; identify the project before saving", memDoc(memNote), "record", "--for", "here", "--binding", rev)
	m.dir = original
	m.ok("", "project", "link", "atlas", ".")
	before := m.tree()
	for _, out := range []string{m.ok("", "brief"), m.ok("", "hook", "start")} {
		if strings.Count(out, ": atlas ") != 20 || strings.Count(out, ": global ") != 20 || strings.Contains(out, "unrelated") {
			t.Fatal(out)
		}
	}
	if fmt.Sprint(before) != fmt.Sprint(m.tree()) {
		t.Fatal("reading changed the store")
	}
	// The first save keeps the old history. Opening a subdirectory finds it too.
	key, rev := m.selection("here")
	id := m.new(memDoc(memNote, `project: "atlas"`), "record", "--for", "here", "--binding", rev)
	if key != "atlas" || m.folderOf(id) != key {
		t.Fatal("split existing history", key)
	}
	m.dir = filepath.Join(m.dir, "src")
	if err := os.Mkdir(m.dir, 0700); err != nil {
		t.Fatal(err)
	}
	checkMemoryBrief(t, m.ok("", "brief"), []string{"project atlas.", id, "common context"}, []string{"unrelated"})
	// Once the owner is known, the other repository can start independently.
	m.dir = other
	checkMemoryBrief(t, m.ok("", "brief"), nil, []string{"project link atlas", ": atlas "})
	_, rev = m.selection("here")
	if m.folderOf(m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)) == "atlas" {
		t.Fatal("the other owner claimed the old project")
	}
}

func TestMemoryPublishLocalProject(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	m, peer := a.mem(), b.mem()
	m.strict, peer.strict = true, true
	m.initRepo("draft", "")
	_, rev := m.selection("here")
	id := m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)
	key := m.folderOf(id)
	memoryGit(t, m.dir, "remote", "add", "origin", "https://github.com/team/atlas.git")
	memoryGit(t, m.dir, "tag", "local-root")
	memoryGit(t, m.dir, "checkout", "-q", "--orphan", "replacement")
	memoryGit(t, m.dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "unrelated", "--allow-empty")
	m.refused("repository changed; check its Memory association", "", "brief", "--for", "here")
	memoryGit(t, m.dir, "checkout", "-q", "local-root")
	before := m.tree()
	checkMemoryBrief(t, m.ok("", "brief"), []string{key, id}, nil)
	got, updated := m.selection("here")
	if got != key || updated == rev || fmt.Sprint(before) != fmt.Sprint(m.tree()) {
		t.Fatal("publishing changed the project, reused the old selection or wrote during a read")
	}
	m.refused("missing or stale folder selection; repeat the scoped brief and supply its project key and --binding",
		memDoc(memNote), "record", "--for", "here", "--binding", rev)
	next := m.new(memDoc(memNote), "record", "--for", "here", "--binding", updated)
	if m.folderOf(next) != key {
		t.Fatal("split local history")
	}
	memoryGit(t, m.home, "clone", "-q", m.dir, "copy")
	memoryGit(t, filepath.Join(m.home, "copy"), "remote", "set-url", "origin", "git@github.com:team/atlas.git")
	if copyKey, _ := m.selection("path:" + filepath.Join(m.home, "copy")); copyKey != key {
		t.Fatal("a verified clone lost the published project")
	}
	z := filepath.Join(m.home, "draft.zip")
	m.ok("", "export", key, "--to", z)
	for path, content := range memUnzip(t, z) {
		if strings.Contains(path, "SRC-") || strings.Contains(content, "repository:") {
			t.Fatal("exported a private repository association")
		}
	}
	n.converge("published local project", func() bool { return n.alike(a, b) })
	for path, text := range b.stored() {
		if strings.Contains(text, m.home) || strings.Contains(text, "github.com") || strings.Contains(text, "team/") {
			t.Fatal("synced checkout details", path)
		}
	}
	peer.dir = filepath.Join(peer.home, "atlas")
	memoryGit(t, peer.home, "clone", "-q", m.dir, peer.dir)
	memoryGit(t, peer.dir, "remote", "set-url", "origin", "git@github.com:other/atlas.git")
	checkMemoryBrief(t, peer.ok("", "brief"), nil, []string{key, id, next})
	memoryGit(t, peer.dir, "remote", "set-url", "origin", "git@github.com:team/atlas.git")
	checkMemoryBrief(t, peer.ok("", "brief"), []string{key, next, id}, nil)
	_, revision := peer.selection("here")
	if peer.folderOf(peer.new(memDoc(memNote), "record", "--for", "here", "--binding", revision)) != key {
		t.Fatal("a second machine split the published project")
	}
	memoryGit(t, m.dir, "remote", "set-url", "origin", "https://github.com/other/atlas.git")
	m.refused("repository changed; check its Memory association", "", "brief", "--for", "here")
}

const unverifiedRepo = "cannot verify this repository yet. Save in the original checkout with full history or use --for project:KEY"

func TestMemoryFirstCommitAfterSave(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	m, peer := a.mem(), b.mem()
	m.strict, peer.strict = true, true
	const origin = "https://github.com/team/atlas.git"
	m.dir = filepath.Join(m.home, "empty")
	memoryGit(t, m.home, "init", "-q", m.dir)
	memoryGit(t, m.dir, "remote", "add", "origin", origin)
	_, rev := m.selection("here")
	first := m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)
	memoryGit(t, m.dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "first", "--allow-empty")
	n.converge("before the original checkout saves again", func() bool { return n.alike(a, b) })
	peer.dir = filepath.Join(peer.home, "copy")
	memoryGit(t, peer.home, "clone", "-q", m.dir, peer.dir)
	memoryGit(t, peer.dir, "remote", "set-url", "origin", origin)
	_, pending := peer.selection("here")
	peer.refused(unverifiedRepo, memDoc(memNote), "record", "--for", "here", "--binding", pending)
	_, rev = m.selection("here")
	next := m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)
	n.converge("first commit", func() bool { return n.alike(a, b) })
	checkMemoryBrief(t, peer.ok("", "brief"), []string{next, first}, nil)
	_, rev = peer.selection("here")
	if peer.folderOf(peer.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)) != m.folderOf(first) {
		t.Fatal("split project after first commit")
	}
}

func TestMemoryShallowCheckout(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	const origin = "https://github.com/team/atlas.git"
	key := m.saveRepo("main", origin)
	source := m.dir
	m.dir = filepath.Join(m.home, "shallow")
	memoryGit(t, m.home, "clone", "-q", "--no-local", "--depth=1", source, m.dir)
	memoryGit(t, m.dir, "remote", "set-url", "origin", origin)
	_, rev := m.selection("here")
	m.refused(unverifiedRepo, memDoc(memNote), "record", "--for", "here", "--binding", rev)
	memoryGit(t, m.dir, "fetch", "-q", "--unshallow", source)
	checkMemoryBrief(t, m.ok("", "brief"), []string{key, "Decision for main."}, nil)
}

func TestMemoryCheckoutRelocation(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"rename", "reclone"} {
		t.Run(op, func(t *testing.T) {
			m := memHome(t)
			m.strict = true
			key := m.saveRepo("app", "https://github.com/team/atlas.git")
			_, old := m.selection("here")
			moved := m.dir + "-moved"
			if err := os.Rename(m.dir, moved); err != nil {
				t.Fatal(err)
			}
			if op == "rename" {
				m.dir = moved
			} else {
				memoryGit(t, m.home, "clone", "-q", moved, m.dir)
				memoryGit(t, m.dir, "remote", "set-url", "origin", "git@github.com:other/atlas.git")
				m.refused("repository changed; check its Memory association", "", "brief", "--for", "here")
				memoryGit(t, m.dir, "remote", "set-url", "origin", "git@github.com:team/atlas.git")
			}
			checkMemoryBrief(t, m.ok("", "brief"), []string{key, "Decision for app."}, nil)
			m.refused("missing or stale folder selection; repeat the scoped brief and supply its project key and --binding",
				memDoc(memNote), "record", "--for", "here", "--binding", old)
			_, rev := m.selection("here")
			if m.folderOf(m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)) != key {
				t.Fatal("lost the project")
			}
			m.ok("", "project", "unlink", key, ".")
			if k, r := m.selection("here"); k != "" || r != "" {
				t.Fatal("undid an explicit unlink")
			}
		})
	}
}

func TestMemoryAutomaticLegacy(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	const old = "K-20260101T000000.000000Z-00000001"
	memPut(t, m.store, "widget", "knowledge", old, "topic: \"design\"\nclaim: \"Keep this choice.\"\nbasis: \"user_stated\"\nproject: \"widget\"\n")
	m.initRepo("checkout", "https://example.org/team/widget.git")
	k, r := m.selection("here")
	if k != "" || r == "" || strings.Contains(m.ok("", "brief", "--for", "here"), "Keep this choice.") {
		t.Fatal("a name alone selected old context")
	}
	m.refused("an older project has this name; identify the project before saving", memDoc(memNote), "record", "--for", "here", "--binding", r)
	note := memDoc(memNote, `project: "widget"`)
	m.refused("target and project disagree", note, "record", "--for", "here", "--binding", r)
	m.ok("", "project", "link", "widget", ".")
	_, r = m.selection("here")
	id := m.new(note, "record", "--for", "here", "--binding", r)
	if m.folderOf(id) != "widget" || !strings.Contains(m.ok("", "brief"), "Keep this choice.") {
		t.Fatal("lost the old project")
	}
	for _, team := range []string{"team", "other"} {
		dir := filepath.Join(m.home, team)
		memoryGit(t, m.home, "clone", "-q", filepath.Join(m.home, "checkout"), dir)
		memoryGit(t, dir, "remote", "set-url", "origin", "git@example.org:"+team+"/widget.git")
		m.dir = dir
		k, r = m.selection("here")
		if team == "team" {
			if k != "widget" {
				t.Fatal("another clone lost the legacy key")
			}
		} else {
			if k != "" {
				t.Fatal("fork inherited old history")
			}
			m.refused("target and project disagree", note, "record", "--for", "here", "--binding", r)
		}
	}
}

func TestMemoryAutomaticClones(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	m := a.mem()
	m.strict = true
	main := filepath.Join(m.home, "main-checkout")
	memoryGit(t, m.home, "init", "-q", main)
	memoryGit(t, main, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "first", "--allow-empty")
	memoryGit(t, main, "remote", "add", "origin", "https://example.org/team/widget.git")
	m.dir = main
	_, r := m.selection("here")
	if r == "" {
		t.Fatal("no first save for repo")
	}
	id := m.new(memDoc(memConclusion, "gpu"), "propose", "--for", "here", "--binding", r)
	key := m.folderOf(id)
	if m.stored(id, "om_project_label") != `"widget"` {
		t.Fatal("wrong name", key)
	}
	n.converge("automatic project after personal sync", func() bool { return len(a.stored()) == 1 && n.alike(a, b) })
	checkClone := func(peer *mem) {
		peer.strict = true
		peer.dir = filepath.Join(peer.home, "second")
		memoryGit(t, peer.home, "clone", "-q", main, peer.dir)
		memoryGit(t, peer.dir, "remote", "set-url", "origin", "https://example.org/team/widget.git")
	}
	peer := b.mem()
	checkClone(peer)
	if k, _ := peer.selection("here"); k != key || !strings.Contains(peer.ok("", "brief"), "Batch 24") {
		t.Fatal("did not reuse personally synced project", k, key)
	}
	_, revision := m.selection("here")
	m.new(memDoc(memNote), "record", "--for", "here", "--binding", revision)
	z := filepath.Join(m.home, "widget.zip")
	m.ok("", "export", key, "--to", z)
	for path, text := range memUnzip(t, z) {
		if strings.Contains(text, m.home) || strings.Contains(text, "example.org") || strings.Contains(path+text, ".projects.json") {
			t.Fatal("exported a local association", path)
		}
	}
	imported := memHome(t)
	checkClone(imported)
	imported.ok("", "import", z)
	imported.refused("cannot confirm this repository's project; select it explicitly", "", "brief", "--for", "here")
	for _, tc := range []struct {
		folder, url string
		same        bool
	}{
		{"copy", "git@example.org:team/widget.git", true},
		{"other", "https://example.org/other/widget.git", false},
		{"new", "https://example.org/team/widget.git", false},
	} {
		m.dir = filepath.Join(m.home, tc.folder)
		if tc.folder == "new" {
			memoryGit(t, m.home, "init", "-q", m.dir)
			memoryGit(t, m.dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "different", "--allow-empty")
			memoryGit(t, m.dir, "remote", "add", "origin", tc.url)
		} else {
			memoryGit(t, m.home, "clone", "-q", main, m.dir)
			memoryGit(t, m.dir, "remote", "set-url", "origin", tc.url)
		}
		k, rev := m.selection("here")
		if (k == key) != tc.same || strings.Contains(m.ok("", "brief", "--for", "here"), "Batch 24") != tc.same {
			t.Fatalf("%s selected %s", tc.folder, k)
		}
		note := m.new(memDoc(memNote), "record", "--for", "here", "--binding", rev)
		if (m.folderOf(note) == key) != tc.same || m.folderOf(note) == "no-project" {
			t.Fatalf("misfiled %s", tc.folder)
		}
	}
	m.dir = main
	memoryGit(t, main, "remote", "set-url", "origin", "https://example.org/other/widget.git")
	if code, _, _ := m.run("", "brief", "--for", "here"); code == 0 {
		t.Fatal("changed origin reused auto link")
	}
}

func TestMemoryAutomaticFirstWriters(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	// The Memory store already exists, but this is a new project.
	m.new(memDoc(memNote), "record", "--for", "none")
	m.dir = filepath.Join(m.home, "Articles")
	if err := os.Mkdir(m.dir, 0700); err != nil {
		t.Fatal(err)
	}
	_, rev := m.selection("here")
	out := make(chan string, 4)
	for range 4 {
		go func() {
			code, reply, err := m.run(memDoc(memNote), "record", "--for", "here", "--binding", rev)
			if code != 0 {
				t.Errorf("concurrent save: %s", err)
			}
			out <- reply
		}()
	}
	for range 4 {
		<-out
	}
	key, _ := m.selection("here")
	if key == "" || len(memIDs(m.ok("", "query", "records", "project="+key))) != 4 {
		t.Fatal("concurrent saves split the project")
	}
}
