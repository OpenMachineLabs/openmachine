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

var memHeader = regexp.MustCompile(`^om memory: (?:nothing kept for )?(?:project (.+?)|no project)(?: \(groups? .*\))?(?:, this computer | on )`)

// project is the project brief names for the folder m is in, or "" for none.
func (m *mem) project() string {
	m.t.Helper()
	out := m.ok("", "brief")
	header := memHeader.FindStringSubmatch(out)
	if header == nil {
		m.t.Fatalf("in %s brief printed %q", m.dir, out)
	}
	return header[1]
}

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
	os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600)
}

func TestMemoryPlaceNames(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	home := m.home
	audit := filepath.Join(home, "x", "fish-speech-audit")
	m.repo(audit, "git@github.com:o/Fish-Speech.git")
	os.MkdirAll(filepath.Join(audit, "src", "deep"), 0o700)
	memWorktree(t, filepath.Join(audit, ".git"), filepath.Join(audit, ".claude", "worktrees", "w"))
	// A bare repository's worktree, and a submodule with its own remote.
	bare := filepath.Join(home, "proj.git")
	os.MkdirAll(bare, 0o700)
	os.WriteFile(filepath.Join(bare, "config"), []byte("[core]\n\tbare = true\n"), 0o600)
	memWorktree(t, bare, filepath.Join(home, "feature-x"))
	sub := filepath.Join(audit, "third_party", "Sub")
	os.MkdirAll(filepath.Join(audit, ".git", "modules", "Sub"), 0o700)
	os.WriteFile(filepath.Join(audit, ".git", "modules", "Sub", "config"), []byte("[remote \"origin\"]\n\turl = https://h/o/sublib.git\n"), 0o600)
	os.MkdirAll(sub, 0o700)
	os.WriteFile(filepath.Join(sub, ".git"), []byte("gitdir: ../../.git/modules/Sub\n"), 0o600)
	// A clone in a temporary folder, and a worktree there of a repository in the home.
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	m.repo(filepath.Join(tmp, "django"), "https://github.com/django/django.git")
	memWorktree(t, filepath.Join(audit, ".git"), filepath.Join(tmp, "w"))
	for _, dir := range []string{"Desktop", "Documents", "Downloads"} {
		os.MkdirAll(filepath.Join(home, dir), 0o700)
	}
	places := map[string]string{
		audit:                               "fish-speech",
		filepath.Join(audit, "src", "deep"): "fish-speech",
		filepath.Join(audit, ".claude", "worktrees", "w"): "fish-speech",
		filepath.Join(tmp, "w"):                           "fish-speech",
		filepath.Join(home, "feature-x"):                  "proj-" + memCode(bare),
		sub:                                               "sublib",
		filepath.Join(tmp, "django"):                      "django",
		home:                                              "",
		filepath.Join(home, "Desktop"):                    "",
		filepath.Join(home, "Documents"):                  "",
		filepath.Join(home, "Downloads"):                  "",
		memRoot(home):                                     "",
		filepath.Join(home, "Desktop", "sub"):             "sub-" + memCode(filepath.Join(home, "Desktop", "sub")),
	}
	os.MkdirAll(filepath.Join(home, "Desktop", "sub"), 0o700)
	// Each URL's last path segment, however the URL is written; none before the path.
	for i, url := range []string{
		"ssh://git@host:7999/P/repo.git", "https://gitlab.com/group/subgroup/repo.git", "https://dev.azure.com/o/p/_git/repo",
		"file:///srv/git/repo.git", "https://h/o/repo/", "https://h/o/Repo.GIT", "https://h/o/repo.git?ref=x#top", `"https://h/o/repo" ; a comment`,
		"https://user:tok@host", "https://user:tok@host/", "codecommit::r://MyRepo", "https://h/o/repo/..",
	} {
		dir := filepath.Join(home, "r", fmt.Sprintf("n%02d", i))
		m.repo(dir, url)
		places[dir] = "repo"
		if i >= 8 { // no name: the folder's, with its code
			places[dir] = filepath.Base(dir) + "-" + memCode(dir)
		}
	}
	// The remote's section as a person may write it, and git reads it: a tab inside, a comment after.
	commented := filepath.Join(home, "r", "commented")
	os.MkdirAll(filepath.Join(commented, ".git"), 0o700)
	os.WriteFile(filepath.Join(commented, ".git", "config"), []byte("[remote\t\"origin\"] # where it came from\n\turl = https://h/o/repo.git\n"), 0o600)
	os.WriteFile(filepath.Join(commented, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	places[commented] = "repo"
	for dir, want := range places {
		m.dir = dir
		if want != "" {
			m.new(memDoc(memConclusion, `project: "`+want+`"`, `topic: "`+memCode(dir)+`"`), "propose")
		}
		if got := m.project(); got != want {
			t.Errorf("in %s the project is %q, want %q", dir, got, want)
		}
	}
	// What an older om kept as the folder's name is read too, unless this om wrote it.
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000001", "kind: \"note\"\ntitle: \"Older.\"\nproject: \"fish-speech-audit\"\n")
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000002", "om_tool: \"codex\"\nom_version: \"0.4.0\"\nkind: \"note\"\ntitle: \"Newer.\"\nproject: \"fish-speech-audit\"\n")
	m.dir = filepath.Join(audit, ".claude", "worktrees", "w")
	if ids := memIDs(m.ok("", "query", "records", "project=fish-speech")); !slices.Equal(ids, []string{"NOTE-20260101T000000.000000Z-00000001"}) {
		t.Errorf("in the worktree query project=fish-speech found %v", ids)
	}
	if out := m.ok("", "brief"); !strings.Contains(out, "\tOlder.\n") || strings.Contains(out, "Newer.") {
		t.Errorf("brief printed %q", out)
	}
	// An explicit project may share the clone's folder name. Only old files
	// can use that name as an alias for the remote.
	current := m.new(memDoc(memConclusion), "propose")
	m.refused("project fish-speech-audit cannot replace work in fish-speech; save a separate item",
		memDoc(memConclusion, `project: "fish-speech-audit"`), "propose", "--supersede", current, "--reason", "r")
	if out := m.ok("", "query", "knowledge", "project=fish-speech-audit", "--history"); strings.Contains(out, current) {
		t.Errorf("the clone's name selected the remote's conclusion: %q", out)
	}
	// A credential in a remote is in no output or file.
	m.dir = filepath.Join(home, "r", "n08")
	out := m.ok(memDoc(memNote), "record") + m.ok("", "brief")
	filepath.WalkDir(filepath.Dir(m.store), func(path string, _ fs.DirEntry, err error) error {
		b, _ := os.ReadFile(path)
		if strings.Contains(path+string(b), "tok") {
			t.Errorf("%s holds the remote's credential", path)
		}
		return nil
	})
	if strings.Contains(out, "tok") {
		t.Errorf("om printed the remote's credential: %q", out)
	}
}

func TestMemoryNoRemote(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	voicebench := filepath.Join(m.home, "voicebench")
	m.repo(voicebench, "")
	m.dir = voicebench
	project := "voicebench-" + memCode(voicebench)
	note := m.new(memDoc(memNote, `project: "`+project+`"`), "record")
	if got := m.project(); got != project {
		t.Errorf("without a remote the project is %q, want %q", got, project)
	}
	// An older om's note of the folder's name is read; this om's is another project's.
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000001", "kind: \"note\"\ntitle: \"Older.\"\nproject: \"voicebench\"\n")
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000002", "om_version: \"0.4.0\"\nkind: \"note\"\ntitle: \"Newer.\"\nproject: \"voicebench\"\n")
	if got := m.stored(note, "project"); got != `"`+project+`"` {
		t.Errorf("a note was written in %s", got)
	}
	want := []string{note, "NOTE-20260101T000000.000000Z-00000001"}
	if ids := memIDs(m.ok("", "query", "records", "project="+project)); !slices.Equal(ids, want) {
		t.Errorf("project=%s found %v, want %v", project, ids, want)
	}
	// Once it has a remote, it is the remote's project, and the note kept before is still its own.
	m.repo(voicebench, "https://github.com/alice/voicebench.git")
	if got := m.project(); got != "voicebench" {
		t.Errorf("with a remote the project is %q", got)
	}
	// Now this om's notes of voicebench are this project's too.
	if ids := memIDs(m.ok("", "query", "records", "project=voicebench")); len(ids) != 3 {
		t.Errorf("with a remote project=voicebench found %v", ids)
	}

	// Two folders of one name outside git are two projects, each in a folder of its own; a
	// link to one is the same place.
	skyrim, fallout := filepath.Join(m.home, "Games", "Skyrim", "Data"), filepath.Join(m.home, "Games", "Fallout 4", "Data")
	os.MkdirAll(skyrim, 0o700)
	os.MkdirAll(fallout, 0o700)
	link := filepath.Join(m.home, "skyrim-data")
	os.Symlink(skyrim, link)
	m.dir = skyrim
	first := m.new(memDoc(memNote, `project: "Data-`+memCode(skyrim)+`"`, `title: "Skyrim's"`), "record")
	m.dir = fallout
	second := m.new(memDoc(memNote, `project: "Data-`+memCode(fallout)+`"`, `title: "Fallout's"`), "record")
	if m.folderOf(first) != "data" || m.folderOf(second) != "data-"+memCode(fallout) {
		t.Errorf("the two Data projects are in %s and %s", m.folderOf(first), m.folderOf(second))
	}
	for dir, own := range map[string]string{skyrim: "Skyrim's", fallout: "Fallout's", link: "Skyrim's"} {
		m.dir = dir
		out := m.ok("", "brief")
		if !strings.Contains(out, "\t"+own+"\n") || strings.Count(out, "\tnote\t") != 1 {
			t.Errorf("in %s brief printed %q", dir, out)
		}
	}
	m.dir = link
	if got := m.project(); got != "Data-"+memCode(skyrim) {
		t.Errorf("through a link the project is %q", got)
	}
}

func TestMemoryProjectSelection(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true // no automatic --new-name, even for an explicit project
	repo := m.dir
	work := filepath.Join(m.home, "runs", "pilot-20261217")
	os.MkdirAll(work, 0o700)
	task := func(changes ...string) string {
		return memDoc(`kind: "task"
author: "codex"
title: "Pilot"`, changes...)
	}
	for _, dir := range []string{repo, work} {
		m.dir = dir
		if got := m.project(); got != "" {
			t.Errorf("brief in a new folder named project %q", got)
		}
		if got := m.folderOf(m.new(task(), "record")); got != "no-project" {
			t.Errorf("a new folder wrote in %s", got)
		}
	}
	m.dir = repo
	m.refused(`project "inference" is new here. This place has no project; this store also names no-project. Use no-project or an existing project. Add --new-name inference only if the person asked to create it`, task(`project: "inference"`), "record")
	first := m.new(task(`project: "inference"`), "record", "--new-name", "inference")
	k := m.new(memDoc(memConclusion, `gpu: "none"`), "propose")
	if m.project() != "inference" || m.folderOf(k) != "inference" {
		t.Fatal("a known repository lost its project")
	}
	m.dir = work
	next := m.new(task(`replaces: "`+first+`"`), "record")
	updated := m.new(memDoc(memConclusion, `gpu: "none"`), "propose", "--supersede", k, "--reason", "new measurements")
	for _, id := range []string{next, updated} {
		if m.folderOf(id) != "inference" || m.stored(id, "project") != `"inference"` {
			t.Errorf("%s lost the previous project's scope", id)
		}
	}
	m.refused("project no-project cannot replace work in inference; save a separate item", task(`replaces: "`+next+`"`, `project: "no-project"`), "record")
	m.refused("a global item cannot replace project work", task(`replaces: "`+next+`"`), "record", "--global")
	m.refused("replaces "+first+" is replaced; choose a standing record", task(`replaces: "`+first+`"`), "record")
	if !strings.Contains(m.ok("", "query", "records", "project=inference"), next) {
		t.Fatal("refused write hid its predecessor")
	}
	if got := m.folderOf(m.new(memDoc(memConclusion, `gpu: "none"`, `topic: "pilot"`), "propose")); got != "no-project" {
		t.Errorf("an unrelated conclusion went into %s", got)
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
	// A project's write fills in an empty project.
	if got := m.stored(m.new(memDoc(memConclusion, `project: ""`), "propose"), "project"); got != `"inference"` {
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
		if got := m.project(); got != "" {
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
	if out := m.ok("", "brief"); strings.Contains(out, id) || !strings.Contains(out, legacy) || strings.Contains(out, "of no project") {
		t.Errorf("a project's brief printed %q", out)
	}
	if out := m.conclude("no-sql", "x"); strings.Contains(out, "no-project") {
		t.Errorf("no-sql's first write printed %q", out)
	}
	m.dir = m.home
	if out := m.ok("", "brief"); strings.Contains(out, id) || !strings.Contains(out, fmt.Sprintf("\n%d conclusions and notes of no project, unlisted (om memory query knowledge project=no-project --text WORDS, or query records, when your task may rely on one)\n", len(none)+1)) {
		t.Errorf("a brief of no project printed %q", out)
	}
}

func TestMemoryEnglish(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	research := filepath.Join(m.home, "Desktop", "研究")
	os.MkdirAll(research, 0o700)
	m.dir = research
	code := memCode(research)
	if out := m.ok("", "brief"); out != "om memory: nothing kept for no project on mac-1.\n"+memLast {
		t.Errorf("before an English name brief printed %q", out)
	}
	if got := m.folderOf(m.new(memDoc(memNote), "record")); got != "no-project" {
		t.Errorf("an unnamed folder wrote in %s", got)
	}
	for _, name := range []string{"Research", "研究", "-", "field_notes"} {
		m.refused("--english takes English words, such as field-notes", memDoc(memNote), "record", "--english", name)
	}
	id := m.new(memDoc(memNote), "record", "--english", "research notes")
	project := "research-notes-" + code
	if m.stored(id, "project") != `"`+project+`"` || m.folderOf(id) != "research-notes" {
		t.Errorf("--english research notes wrote %s in %s", m.stored(id, "project"), m.folderOf(id))
	}
	// From then on it is the project's name: the next write needs no flag, and a later one is ignored.
	for _, args := range [][]string{nil, {"--english", "study"}} {
		if got := m.stored(m.new(memDoc(memNote), append([]string{"record"}, args...)...), "project"); got != `"`+project+`"` {
			t.Errorf("record %v wrote %s", args, got)
		}
	}
	if got := m.project(); got != project {
		t.Errorf("after an English name the project is %q", got)
	}
	// In a known repository --english is ignored.
	m.dir = filepath.Join(m.home, "inference")
	m.new(memDoc(memNote, `project: "inference"`), "record")
	if got := m.stored(m.new(memDoc(memNote), "record", "--english", "study"), "project"); got != `"inference"` {
		t.Errorf("--english in a named place wrote %s", got)
	}
	// Clones of a remote with no Latin name agree on its English name.
	one, two := filepath.Join(m.home, "a", "clone"), filepath.Join(m.home, "b", "clone")
	m.repo(one, "https://h/o/研究.git")
	m.repo(two, "https://h/o/研究.git")
	m.dir = one
	m.new(memDoc(memNote), "record", "--english", "research")
	m.dir = two
	if got := m.stored(m.new(memDoc(memNote), "record"), "project"); got != `"research-`+memCode("研究")+`"` {
		t.Errorf("the second clone wrote %s", got)
	}
}

func TestMemoryFolders(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	// A folder an older om made, founded by another project, is not chosen for a project of its name.
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000001", "kind: \"note\"\ntitle: \"Older.\"\nproject: \"alpha\"\n")
	for name, want := range map[string]string{"coding": "coding-" + memCode("coding"), "研究": "p-" + memCode("研究"), "Global": "global-" + memCode("Global"), "alpha": "alpha", "inference": "inference"} {
		if got := m.folderOf(m.new(memDoc(memNote, `project: "`+name+`"`), "record")); got != want {
			t.Errorf("project %q was written in %s, want %s", name, got, want)
		}
	}
	// --domain is accepted with any value, and changes nothing.
	if got := m.folderOf(m.new(memDoc(memNote), "record", "--domain", "_team")); got != "inference" {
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
			}
			b, _ := json.Marshal(v)
			id := homes[key].new(memDoc(memNote, `project: `+string(b)), "record")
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
	m.refused(memStands(old), memDoc(memConclusion, `project: "fish-speech-audit"`), "propose")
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
	m.refused(memStands(older), same, "propose")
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
		project := filepath.Base(dir) + "-" + memCode(dir)
		notes = append(notes, m.new(memDoc(memNote, `project: "`+project+`"`), "record"))
		if got, want := m.project(), project; got != want {
			t.Errorf("in %s the project is %q, want %q", dir, got, want)
		}
	}
	for i, dir := range cases {
		m.dir = dir
		if out := m.ok("", "brief"); !strings.Contains(out, notes[i]) || strings.Contains(out, notes[1-i]) {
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
	if got := m.project(); got != "acme" {
		t.Errorf("under an empty .git in acme the project is %q", got)
	}
}

// A write in a temporary folder that names a file of the person's store says where that file
// is kept, and how to write it there.
func TestMemoryTemporaryNamesKept(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	base := m.new(memDoc(memExperiment), "record")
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
	m.new(run(base), "record")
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
	note := m.new(memDoc(memNote, `project: "case-1-`+memCode(first)+`"`, `title: "This case's"`), "record")
	if after := files(); !slices.Equal(after, person) {
		t.Errorf("a temporary folder's write changed the person's store: %v", after)
	}
	want := "om memory: project case-1-" + memCode(first) + ", this computer mac-1.\n" + memFound + m.ok("", "query", "records", "id="+note) + memLast
	if out := m.ok("", "brief"); out != want || strings.Contains(out, fact) {
		t.Errorf("in a temporary folder brief printed\n%s\nwant\n%s", out, want)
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
	if out := m.ok("", "brief"); out != "om memory: nothing kept for no project on mac-1.\n"+memLast {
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
