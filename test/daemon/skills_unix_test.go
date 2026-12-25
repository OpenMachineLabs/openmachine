//go:build !windows

package daemon

import (
	"archive/tar"
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// skWord is a path of the test's home as om prints it in a command: as it is.
func skWord(path string) string { return path }

// skReadFile is os.ReadFile.
func skReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

// program writes the shell script name.sh in the home, and returns the program that runs it
// with the arguments it is given: the script.
func (s *sk) program(name, script string) string { return s.write(name+".sh", script) }

// executable gives the file name of the folder dir in the home its exec bit.
func (s *sk) executable(dir, name string) {
	s.t.Helper()
	if err := os.Chmod(s.path(dir+"/"+name), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

// A version made before names Windows cannot store were refused still loads and exports:
// only a new version is refused.
func TestSkillsUnstorableVersionLoads(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	md := skMD("pdf", "# PDF\n")
	id := skID("644", "SKILL.md", md, "644", "a:b.md", "x\n")
	s.write(".openmachine/skills/personal/.versions/pdf/"+id+"/SKILL.md", md)
	s.write(".openmachine/skills/personal/.versions/pdf/"+id+"/a:b.md", "x\n")
	s.account(`{"device":"dev_1","active":true,"code":null}`)
	code, out, errs := s.run("", "export", "pdf@sha256:"+id)
	var names []string
	for r := tar.NewReader(bytes.NewReader([]byte(out))); ; {
		h, err := r.Next()
		if err != nil {
			if err != io.EOF {
				t.Error(err)
			}
			break
		}
		names = append(names, h.Name)
	}
	if code != 0 || errs != "" || !slices.Equal(names, []string{"pdf/SKILL.md", "pdf/a:b.md"}) {
		t.Errorf("export of a version holding a:b.md: exit %d, %q, files %q", code, errs, names)
	}
}

// A link that cannot be written is reported after the commit: the skill is installed, the
// command exits 1, and sync makes the link once it can.
func TestSkillsLinkNotWritten(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	s := skHome(t)
	dir := s.skill("src/pdf")
	version := s.version(s.ok("", "add", dir))
	if err := os.MkdirAll(s.path(".agents/skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.path(".agents/skills"), 0o555); err != nil {
		t.Fatal(err)
	}
	code, out, errs := s.run("", "add", dir, "--yes", "--version", version)
	if code != 1 || !strings.HasSuffix(out, "installed pdf: ~/.claude/skills\n") || errs != "om: cannot link ~/.agents/skills/pdf: permission denied. /x/bin/om skills sync makes it once it can.\n" {
		t.Fatalf("add: exit %d\n%s%s", code, out, errs)
	}
	e := s.lock().Skills["personal/pdf"]
	if e.Digest == nil || !slices.Equal(e.Links, []string{"~/.claude/skills/pdf"}) || s.read(".claude/skills/pdf/SKILL.md") == "" {
		t.Fatalf("the skill is not installed:\n%s", s.read(".openmachine/skills.lock"))
	}
	if code, out, errs := s.run("", "sync"); code != 1 || out != "pdf\n  ~/.agents/skills  failed: permission denied\n  ~/.claude/skills  linked\n" || !strings.HasPrefix(errs, "om: cannot link ~/.agents/skills/pdf: ") {
		t.Errorf("sync: exit %d\n%s%s", code, out, errs)
	}
	if err := os.Chmod(s.path(".agents/skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := s.ok("", "sync"); out != "pdf\n  ~/.agents/skills  linked\n  ~/.claude/skills  linked\n" {
		t.Errorf("sync printed:\n%s", out)
	}
}

// Narrowing a global skill must report a stale sandbox link until sync removes it.
func TestSkillsScopeSandboxLink(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	g := growHome(t)
	g.three("release", 5)
	g.draft(growMD("release"), "--workload", "release")
	g.approve("release", "--scope", "all")
	const dir = ".openmachine/skills/.linked"
	if err := os.Chmod(g.path(dir), 0o555); err != nil {
		t.Fatal(err)
	}
	narrow := []string{"scope", "release", "project:app", "--yes"}
	// Even a retry with the same scope must report the link it could not remove.
	for _, args := range [][]string{narrow, narrow, {"sync"}} {
		code, out, errs := g.run("", args...)
		if code != 1 || !strings.Contains(errs, "~/"+dir+"/release") || !strings.Contains(errs, "skills sync") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errs)
		}
		if !g.exists(dir+"/release/SKILL.md") || g.exists(".agents/skills/release") || g.exists(".claude/skills/release") {
			t.Fatal("expected only the stale sandbox link")
		}
	}
	if err := os.Chmod(g.path(dir), 0o111); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := g.run("", "sync"); code != 1 || !strings.Contains(errs, "~/"+dir+"/release") {
		t.Errorf("sync with an unreadable link folder: exit %d, %q", code, errs)
	}
	if err := os.Chmod(g.path(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	g.ok("", "sync")
	if g.linked("release") || !strings.Contains(g.start("app"), "Skills for this project: release.") {
		t.Fatal("sync did not finish narrowing the skill to app")
	}
}

// A link that cannot be deleted leaves the skill in the lock, and nothing is said to be
// removed.
func TestSkillsRemoveLinkNotDeleted(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	s := skHome(t)
	s.install(s.skill("src/pdf"))
	before := s.read(".openmachine/skills.lock")
	if err := os.Chmod(s.path(".claude/skills"), 0o555); err != nil {
		t.Fatal(err)
	}
	code, out, errs := s.run("", "remove", "pdf", "--yes")
	if code != 1 || strings.Contains(out, "removed") || errs != "om: Its link ~/.claude/skills/pdf cannot be deleted: permission denied.\n" {
		t.Errorf("remove: exit %d\n%s%s", code, out, errs)
	}
	if s.read(".openmachine/skills.lock") != before || !s.exists(".openmachine/skills/personal/pdf/SKILL.md") {
		t.Errorf("a remove that failed changed the lock:\n%s", s.read(".openmachine/skills.lock"))
	}
	if err := os.Chmod(s.path(".claude/skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := s.ok("", "sync"); out != "pdf\n  ~/.agents/skills  linked\n  ~/.claude/skills  linked\n" {
		t.Errorf("sync printed:\n%s", out)
	}
	if out := s.ok("", "remove", "pdf", "--yes"); !strings.HasSuffix(out, "removed pdf from this machine\n") || len(s.links()) != 0 {
		t.Errorf("remove printed:\n%s", out)
	}
}

// Where the store cannot be written, as in an agent's sandbox or a Read only session, every
// writing command says so and writes nothing; reading still works.
func TestSkillsStoreNotWritable(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	s := skHome(t)
	source := s.skill("src/pdf")
	version := s.install(source)
	s.write("src/pdf/more.md", "more\n")
	before, links := s.read(".openmachine/skills.lock"), s.links()
	want := "cannot write ~/.openmachine/skills here: run this command outside the sandbox"
	closed := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if err := os.Chmod(s.path(name), 0o500); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			for _, name := range names {
				os.Chmod(s.path(name), 0o700)
			}
		})
		for _, args := range slices.Concat(skWriters, [][]string{{"recover"}}) {
			if args[0] == "add" {
				args = []string{"add", source, "--yes", "--version", strings.Repeat("0", 16)}
			}
			if out := s.refused(want, args...); out != "" {
				t.Errorf("%v printed:\n%s", args, out)
			}
		}
		if s.read(".openmachine/skills.lock") != before || !maps.Equal(s.links(), links) || s.exists(".openmachine/skills/personal/pdf/more.md") {
			t.Errorf("with %v closed something changed", names)
		}
		if out := s.ok("", "list"); !strings.HasPrefix(out, "pdf  active  version "+version[:7]) {
			t.Errorf("list printed:\n%s", out)
		}
		if out := s.ok("", "show", "pdf"); !strings.HasPrefix(out, "pdf version "+version+", in use\n") {
			t.Errorf("show printed:\n%s", out)
		}
		for _, name := range names {
			if err := os.Chmod(s.path(name), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	closed(".openmachine/skills/personal")
	closed(".openmachine/skills")
	closed(".openmachine")
	// recover that cannot write what it enters leaves the damaged lock where it was, for
	// recover to be run again: here a skill with findings it cannot stage.
	s.skill(".openmachine/skills/personal/tools", "run.sh", "#!/bin/sh\necho hi\n")
	if err := os.Mkdir(s.path(".openmachine/skills/personal/.staged"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(s.path(".openmachine/skills/personal/.staged"), 0o700) })
	s.write(".openmachine/skills.lock", "{damaged")
	s.terminal = true
	if code, _, errs := s.run("y\ny\n", "recover"); code != 1 || errs != "om: "+want+"\n" || s.read(".openmachine/skills.lock") != "{damaged" {
		t.Errorf("recover that cannot write: exit %d, %q, and the lock holds %q", code, errs, s.read(".openmachine/skills.lock"))
	}
	if aside, _ := filepath.Glob(s.path(".openmachine/skills.lock.damaged-*")); len(aside) != 0 {
		t.Errorf("recover that wrote nothing kept %v aside", aside)
	}
	// With no store yet, and none to make.
	s2 := skHome(t)
	if err := os.Mkdir(s2.path(".openmachine"), 0o500); err != nil {
		t.Fatal(err)
	}
	s2.refused(want, "add", s2.skill("src/pdf"))
	if s2.exists(".openmachine/skills") || s2.exists(".agents") {
		t.Error("a store that cannot be written was written")
	}
}

// On a Mac with no developer tools /usr/bin/git only offers to install them, so no git runs.
func TestSkillsWithoutGit(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	s.git = s.write("bin/git.sh", "#!/bin/sh\necho ran >> \"$HOME/git-ran\"\nexit 1\n")
	s.xcodeSelect = s.write("bin/xcode-select.sh", "#!/bin/sh\necho \"xcode-select: error: unable to get active developer directory\" >&2\nexit 2\n")
	for _, link := range []string{"example/skills", "https://github.com/example/skills/tree/main/skills/pdf", "git@git.example.com:team/skills.git"} {
		if out := s.refused("Git is not installed on this Mac: run xcode-select --install.", "add", link); out != "" {
			t.Errorf("add %s printed:\n%s", link, out)
		}
	}
	if s.exists("git-ran") {
		t.Fatal("git ran without the developer tools")
	}
	// What needs no Git is still added.
	if out := s.ok("", "add", s.skill("src/pdf")); !strings.HasPrefix(out, "pdf from a folder on this machine\n") {
		t.Errorf("add of a folder printed:\n%s", out)
	}
	// With the tools there, Git runs.
	s.xcodeSelect = s.write("bin/xcode-select.sh", "#!/bin/sh\necho /Library/Developer/CommandLineTools\n")
	if code, _, errs := s.run("", "add", "example/skills"); code != 1 || !strings.HasPrefix(errs, "om: Could not fetch example/skills: ") || !s.exists("git-ran") {
		t.Errorf("add with the developer tools: exit %d\n%s", code, errs)
	}
}

// recover enters a folder's own files as a new version, which refuses a name Windows cannot
// store; a folder that holds a version kept before such names were refused is still entered.
func TestSkillsRecoverUnstorable(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	store := ".openmachine/skills/personal/"
	md := skMD("pdf", "# PDF\n")
	s.write(store+"pdf/SKILL.md", md)
	s.write(store+"pdf/a:b.md", "x\n")
	docx := skMD("docx", "# DOCX\n")
	id := skID("644", "SKILL.md", docx, "644", "a:b.md", "x\n")
	for _, dir := range []string{store + ".versions/docx/" + id, store + "docx"} {
		s.write(dir+"/SKILL.md", docx)
		s.write(dir+"/a:b.md", "x\n")
	}
	out := s.ok("", "recover")
	if !strings.Contains(out, "pdf: a:b.md cannot be a file name on every machine; rename it. It is left as it is.\n") || !strings.Contains(out, "docx from a folder on this machine\n") {
		t.Errorf("recover printed:\n%s", out)
	}
}
