package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

func skillView(s *sk) *viewTerm {
	s.t.Helper()
	v := startView(s.t, 118, 30, func(v *viewTerm) int {
		return daemon.Skills("/x/bin/om", s.home, s.dir, []string{"view"}, s.host(), v.slave, v.slave, &v.errs)
	})
	s.t.Cleanup(func() {
		if code := v.quit(); code != 0 || v.errs.Len() != 0 {
			s.t.Errorf("om skill view: exit %d, %q", code, v.errs.String())
		}
		if after, err := termSettings(v.slave); err != nil || *after != *v.before {
			s.t.Errorf("terminal settings not restored: %+v, %v", after, err)
		}
	})
	return v
}

// Each skill is listed once, even when its group and a member project have
// the same name. Searching and clearing a match keep the folder hierarchy.
func TestSkillsViewScopes(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("release", 4)
	g.three("testing", 7)
	g.m.ok("", "group", "app", "app", "web", "--author", "bella", "--reason", "one team")
	g.draft(growMD("publish"), "--workload", "release")
	g.approve("publish")
	g.ok("", g.moveScope("publish", "group:app")...)
	g.draft(growMD("verify"), "--workload", "testing")
	g.approve("verify")
	g.draft(growMD("verify", "- Only in the pending draft."), "--asked", "--update", "verify")
	g.install(g.skill("src/global-check"))
	lock := g.read(".openmachine/skills.lock")
	v := skillView(g.sk)
	v.screen("om  memory  skill", "~/.openmachine/skills", "3 in use · 4 in all · 1 project · 1 group", "◆ Groups", "▸ app", "▾ global", "● global-check", "!▸ web", "!● verify")
	v.send("g\r")
	v.screen("▾ Groups", "2 projects", "1 shared skill", "└─ web", "3 in use · 4 in all")
	v.send("j\rj")
	v.screen("▾ app", "● publish", "Groups › app", "● active", "Properties", "Memory", "!2 versions", "Workload", "release")
	v.send("/scope:group:")
	v.screen(`scope:"Groups › app"`, "1 skill matches")
	v.send("app\r")
	v.screen("1 in use", "● publish", "!● verify", "!global-check")
	v.send("\x1b")
	v.send("/name:verify\r")
	rows := v.screen("1 in use · 2 in all", "▾ app", "draft", "!publish", "!Only in the pending draft.")
	if strings.Count(strings.Join(rows, "\n"), "● verify") != 2 {
		t.Fatal("missing draft or approved version")
	}
	v.send("j")
	v.screen("● draft", "Only in the pending draft.", "Saved", "!Approved")
	v.send("\x1b[<0;7;1M\x1b[<0;7;1m")
	v.screen("~/.openmachine/memory", "!name:verify")
	v.send("/workload:release\r")
	v.screen("search “workload:release”", "A run of it")
	v.send("v")
	v.screen("search “name:verify”", "● draft", "Only in the pending draft.")
	v.send("\x1b")
	v.screen("▾ app", "▾ global", "● draft", "Only in the pending draft.")
	if lock != g.read(".openmachine/skills.lock") {
		t.Fatal("view changed the lock")
	}
}

func TestSkillsViewFiles(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	s.write(".local/state/openmachine-om/names.json", `{"device_id":"dev_1","name":"Studio Mac"}`)
	s.install(s.skill("src/build", "refs/path/steps.txt", "First step\n  Wrap it.\n", "image.png", "\x00\xff"))
	s.write(".openmachine/skills/personal/build/SKILL.md", "work in progress")
	// Links to the real home are still ours when the command starts with an alias.
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(s.home, home); err != nil {
		t.Fatal(err)
	}
	s.home = home
	v := skillView(s)
	v.screen("Properties", "Studio Mac", "3 files", "edited", "Use when testing build.", "!work in progress", "!conflict in")
	v.resize(80, 24)
	v.screen("p properties", "? help", "q quit", "!quit…")
	v.send("z")
	v.screen("← list", "!▾ global")
	v.send("\t")
	v.screen("▾ global", "enter read")
	v.send("\x1b[<0;4;3M")
	v.screen("▾ ● build", "▸ refs", "● image.png")
	v.send("p")
	v.screen("!Properties", "Use when testing build.")
	v.send("/[work")
	v.screen("[work▏", "!workload:")
	v.send("\x1b")
	v.send("/name:")
	v.screen("1 skill matches", `name:"build"`, "1 skill", "!3 files")
	v.send("\x1b/file:steps.txt\r")
	v.screen("1 in use", "▾ global", "▾ refs", "▾ path", "● steps.txt", "First step", "!image.png")
	v.send("\x1b")
	v.screen("▾ refs", "▾ path", "First step", "image.png")
	v.send("\x1b[D")
	v.screen("1 file", "steps.txt")
	v.send("g\x1b[B\x1b[Cj")
	v.screen("Binary file")
	s.ok("", "disable", "build")
	v.screen("0 in use · 1 in all", "● off")
}

func TestSkillsViewTeamSource(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	n.cloud.put("build", skTar(t, false, skEntry{name: "build/SKILL.md", text: skMD("build", "Build.")}), "*")
	n.cloud.do(func() { n.cloud.skills["personal/build"].copy = true })
	n.settle()
	skillView(n.a.sk).screen("Source", "Build Team", "!your team")
}

// An account counter and the locally retained versions answer different
// questions. A local update doesn't borrow the account's number.
func TestSkillsViewVersions(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	first := n.shared("pdf", "# PDF 1\n")
	v := skillView(a.sk)
	v.screen("#1", "Initial version", short(first)[:7])
	next := a.updated("pdf", "# PDF 2\n")
	n.settle()
	v.screen("own version", "2 versions", short(next)[:7], "current", "!#1", "!#2")
	n.cloud.install("pdf", next)
	n.settle()
	v.screen("#2", "1 change", "2 versions", "!own version")
	// A rollback while reading Memory must be visible even to a copy on the first keystroke back.
	v.send("v")
	v.screen("~/.openmachine/memory")
	n.cloud.install("pdf", first)
	n.settle()
	v.send("vc")
	if got := v.copied(1); !strings.Contains(got, "PDF 1") {
		t.Fatalf("copied the wrong version after switching back: %q", got)
	}
	v.screen("#3", "2 changes", "2 versions", "PDF 1", "!PDF 2")
	v.send("/version:#3\r")
	v.screen("1 in use", "PDF 1", "search “version:#3”")
	v.send("\x1b/version:" + short(first)[:7] + "\r")
	v.screen("1 in use", "PDF 1", "!search “version:#3”")
}

// Unverified files are never shown or put back, even if the lock still
// names the skill. A version awaiting review stays separate from active ones.
func TestSkillsViewUnavailable(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	id := s.install(s.skill("src/build"))
	s.install(s.skill("src/tools", "run.sh", "echo done\n"))
	root := ".openmachine/skills/personal/"
	s.write(root+"build/SKILL.md", "edited")
	s.write(root+".versions/build/"+strings.TrimPrefix(*s.lock().Skills["personal/build"].Digest, "sha256:")+"/SKILL.md", "damaged")
	s.write(root+"other/SKILL.md", skMD("other", "not installed"))
	v := skillView(s)
	v.screen("● waiting", "does not sync", "!Approved", "0 in use · 3 in all")
	v.send("/name:build\r")
	v.screen("Unknown scope", "● unavailable", id[:7], "!damaged", "!edited")
	v.send("\x1b/name:other\r")
	v.screen("● not entered", "skill recover", "!not installed")
	if s.read(root+"build/SKILL.md") != "edited" {
		t.Fatal("the working copy changed")
	}
}

func TestSkillsViewReadOnly(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	g.three("release", 5)
	g.draft(growMD("release"), "--workload", "release")
	g.now = g.now.Add(15 * 24 * time.Hour)
	g.refused("view needs a terminal; use /x/bin/om skill list and /x/bin/om skill show NAME", "view")
	v := skillView(g.sk)
	v.screen("No skills yet", "!● release")
	if !g.exists(".openmachine/drafts/release/SKILL.md") || g.exists(".openmachine/drafts/rejected.json") {
		t.Fatal("view expired the draft")
	}
}
