package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scopeHome is growHome with a second project, web, whose folder it returns.
func scopeHome(t *testing.T) (*grow, string) {
	t.Helper()
	g := growHome(t)
	web := filepath.Join(g.home, "web")
	g.m.repo(web, "https://github.com/alice/web.git")
	g.in("web", func() { g.note(growAt(1, 8), "setup", "verified") }) // a project is one with records
	g.m.ok("", "project", "link", "web", web)
	return g, web
}

// in runs do in the folder and for the records of project.
func (g *grow) in(project string, do func()) {
	dir, was := g.dir, g.project
	g.dir, g.m.dir, g.project = filepath.Join(g.home, project), filepath.Join(g.home, project), project
	defer func() { g.dir, g.m.dir, g.project = dir, dir, was }()
	do()
}

// start is the brief an agent starts with in project's folder.
func (g *grow) start(project string) (out string) {
	g.t.Helper()
	g.in(project, func() { out = g.m.ok("", "brief") })
	return out
}

// discover reads just the skill a prompt would bring to an agent already at work.
func (g *grow) discover(project, prompt string) (out string) {
	g.t.Helper()
	g.in(project, func() {
		data, _ := json.Marshal(map[string]string{"session_id": project, "prompt": prompt})
		g.m.ok(string(data), "hook", "codex")
		out = g.m.refresh(string(data))
		if got := g.m.updateText(g.m.ok(string(data), "hook", "codex-refresh")); got != out {
			g.t.Errorf("Claude saw %q, Codex saw %q", out, got)
		}
	})
	return out
}

// approve installs the draft name with the arguments given.
func (g *grow) approve(name string, args ...string) string {
	g.t.Helper()
	version := growID(g.read(".openmachine/drafts/" + name + "/SKILL.md"))[:16]
	return g.ok("", append([]string{"approve", name, "--version", version, "--author", "bella"}, args...)...)
}

// moveScope returns exactly the confirmation command a non-interactive preview printed.
func (g *grow) moveScope(name, to string) []string {
	g.t.Helper()
	preview := g.ok("", "scope", name, to)
	_, args, ok := strings.Cut(preview, "/x/bin/om skill scope ")
	if !ok || !strings.Contains(args, "--yes --version ") {
		g.t.Fatalf("missing confirmation: %s", preview)
	}
	return append([]string{"scope"}, strings.Fields(args)...)
}

// linked reports whether agents find the skill name in every place om links one: their
// folders, and what a sandbox home is linked to.
func (g *grow) linked(name string) bool {
	g.t.Helper()
	at := []bool{g.exists(".agents/skills/" + name), g.exists(".claude/skills/" + name), g.exists(".openmachine/skills/.linked/" + name)}
	if at[0] != at[1] || at[0] != at[2] {
		g.t.Errorf("%s is linked in some places only: %v", name, at)
	}
	return at[0]
}

// Two projects each learn their own skill for one workload, and an agent hears only of its
// project's.
func TestSkillsScopeProjects(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	const w = "release"
	// Records of two projects never add up to one's candidate.
	g.note(growAt(1, 9), "deploy", "verified")
	g.in("web", func() {
		g.note(growAt(2, 9), "deploy", "verified")
		g.note(growAt(3, 9), "deploy", "verified")
	})
	g.three(w, 5)
	g.in("web", func() { g.three(w, 7) })
	for _, project := range []string{"app", "web"} {
		if got := g.start(project); !strings.Contains(got, "For release (new skill), run ") || strings.Contains(got, "deploy (new skill)") {
			t.Errorf("the brief of %s has not its one candidate:\n%s", project, got)
		}
	}
	before := g.start("web")
	g.draft(growMD("testflight-release"), "--workload", w)
	if saved := g.read(".openmachine/drafts/testflight-release/SKILL.md"); strings.Contains(saved, "-00000008") || strings.Count(saved, "NOTE-") != 3 {
		t.Errorf("app's draft rests on another project's records:\n%s", saved)
	}
	if got := g.approve("testflight-release"); got != "installed testflight-release for agents working in project app\n" {
		t.Errorf("approve printed %q", got)
	}
	if g.linked("testflight-release") {
		t.Error("app's skill is linked for every project")
	}
	hint := "/x/bin/om skill show testflight-release"
	shelf := "Skills for this project. When a task matches one, first read /x/bin/om skill show NAME SKILL.md:\n- testflight-release: Use when a build goes to testers.\n"
	for _, project := range []string{"app", "web"} {
		if got := g.discover(project, "Send a build to testers"); strings.Contains(got, hint) != (project == "app") {
			t.Errorf("the brief of %s is\n%s", project, got)
		}
		g.in(project, func() {
			if got := g.m.ok("", "brief", "--skill", "--for", "project:app"); !strings.HasPrefix(got, shelf) {
				t.Errorf("in %s brief --skill printed\n%s", project, got)
			}
			if got := g.m.ok("", "brief", "--skill"); strings.HasPrefix(got, shelf) != (project == "app") {
				t.Errorf("in %s brief --skill printed\n%s", project, got)
			}
		})
	}
	if got := g.start("app"); strings.Contains(got, "testflight") || strings.Contains(got, "(new skill)") {
		t.Errorf("app's brief is\n%s", got)
	}
	if got := g.start("web"); got != before {
		t.Errorf("app's skill changed web's brief to\n%s\nfrom\n%s", got, before)
	}
	if got := g.m.ok("", "brief", "--for", "project:web"); strings.Contains(got, "testflight") {
		t.Errorf("the brief of a switch to web is\n%s", got)
	}
	if got := g.ok("", "show", "testflight-release"); !strings.Contains(got, "\nscope: agents working in project app\n") {
		t.Errorf("show printed\n%s", got)
	}
	if got := g.ok("", "sync"); !strings.Contains(got, "not linked: for agents working in project app\n") {
		t.Errorf("sync printed\n%s", got)
	}

	// web learns its own, from another folder too when it is named.
	g.draft(growMD("pypi-release"), "--workload", w, "--scope", "project:web")
	g.approve("pypi-release")
	if got := g.discover("web", "Release"); !strings.Contains(got, "skill show pypi-release") || strings.Contains(got, "testflight") {
		t.Errorf("web's brief is\n%s", got)
	}
	if got := g.discover("app", "Release"); strings.Contains(got, "pypi") {
		t.Errorf("app's brief is\n%s", got)
	}
	// A disabled skill is in no brief.
	g.ok("", "disable", "pypi-release")
	if got := g.ok("", "show", "pypi-release"); !strings.Contains(got, ", disabled\n") || strings.Contains(got, ", in use\n") {
		t.Errorf("incorrect active state: %s", got)
	}
	if got := g.discover("web", "pypi-release"); strings.Contains(got, "pypi") {
		t.Errorf("with its skill disabled web's brief is\n%s", got)
	}

	if got := g.ok("", g.moveScope("pypi-release", "project:app")...); !strings.Contains(got, "for agents working in project app") || !strings.Contains(got, "still disabled") {
		t.Errorf("moving a disabled skill printed %s", got)
	}
	if got := g.discover("app", "pypi-release"); strings.Contains(got, "pypi-release") {
		t.Errorf("moving a disabled skill activated it: %s", got)
	}

	g.draft(growMD("pypi-release", "- Check the package name."), "--update", "pypi-release", "--asked")
	if got := g.ok("", "show", "pypi-release"); strings.Contains(got, "In use until") || !strings.Contains(got, "Approved version (disabled)") {
		t.Fatalf("update draft for a disabled skill: %s", got)
	}

	// A no in one project is none in the other.
	g, _ = scopeHome(t)
	g.three(w, 5)
	g.in("web", func() { g.three(w, 7) })
	g.ok("", "reject", "--workload", w, "--author", "bella")
	if app, web := g.start("app"), g.start("web"); strings.Contains(app, "(new skill)") || !strings.Contains(web, "release (new skill)") {
		t.Errorf("after app's no its brief is\n%s\nand web's\n%s", app, web)
	}
}

// Projects can repeat a workload, but a name still identifies one skill on the machine.
func TestSkillsScopeNameCollision(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("release", 5)
	g.draft(growMD("release"), "--workload", "release")
	g.approve("release")
	g.in("web", func() {
		g.three("release", 7)
		file := g.write("work/skill.md", growMD("release", "- Check the package index."))
		g.refused("release is already a skill for agents working in project app. Choose another name in SKILL.md.",
			"draft", "--file", file, "--workload", "release", "--asked")
		// An intentional update from another folder still names the project it will change.
		out := g.ok("", "draft", "--file", file, "--update", "release", "--asked")
		if !strings.Contains(out, "Use the new version of \"release\" for agents working in project app, as you asked?") {
			t.Errorf("update from web printed %q", out)
		}
	})
}

// The same hook carries a changed decision and a matching procedure in
// one response. Do not store the user's prompt in session state.
func TestSkillsPromptRefresh(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("translate", 2)
	g.draft(strings.Replace(growMD("caption-export"), "Use when a build goes to testers.", "需要使用此流程导出双语字幕文件。Use for captions from files that wrap.", 1), "--workload", "translate")
	g.approve("caption-export")
	const in = `{"session_id":"active","prompt":"请把双语字幕再导出一次。"}`
	g.m.ok(in, "hook", "codex")
	memPut(t, g.m.store, "coding", "knowledge", "K-20261202T000000.000001Z-00000000", "topic: \"style\"\nclaim: \"Use the public font.\"\nbasis: \"user_stated\"\nproject: \"app\"\n")
	if got := g.m.refresh(in); !strings.Contains(got, "public font") || !strings.Contains(got, "skill show caption-export") || strings.Contains(got, "双语字幕") {
		t.Errorf("refresh returned %q", got)
	}
	if got := g.m.refresh(`{"session_id":"active","prompt":"Explain what that function returns from the cache"}`); got != "" {
		t.Errorf("unexpected reminder %q", got)
	}
	if got := g.m.refresh(`{"session_id":"active","prompt":"このcaption-exportを使って"}`); !strings.Contains(got, "skill show caption-export") {
		t.Errorf("explicit name missed: %q", got)
	}
	if got := g.m.refresh(`{"session_id":"active","prompt":"我需要使用键盘吗？"}`); got != "" {
		t.Errorf("boilerplate matched %s", got)
	}
	memPut(t, g.m.store, "coding", "knowledge", "K-20261202T000000.000002Z-00000000", "topic: \"layout\"\nclaim: \"Keep a margin.\"\nbasis: \"user_stated\"\nproject: \"app\"\n")
	if got := g.m.refresh(`{"session_id":"active","prompt":[{"type":"text","text":"caption-export"}]}`); !strings.Contains(got, "Keep a margin.") || strings.Contains(got, "skill show") {
		t.Errorf("structured prompt affected decision delivery %q", got)
	}
	files, err := os.ReadDir(g.path(".openmachine/memory-sessions"))
	if err != nil || len(files) == 0 {
		t.Fatalf("session state: %v", err)
	}
	for _, file := range files {
		if strings.Contains(g.read(".openmachine/memory-sessions/"+file.Name()), "双语字幕") {
			t.Fatal("prompt stored")
		}
	}
}

// The scope widens and narrows only on the person's yes, stays through a new version, and a
// version with another says so before it is put in use.
func TestSkillsScopeChange(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("release", 5)
	g.in("web", func() { g.note(growAt(5, 9), "other", "verified") })
	g.draft(growMD("app-release"), "--workload", "release")
	g.approve("app-release")

	g.refused("no group mobile: om memory groups lists them", "scope", "app-release", "group:mobile")
	g.refused("--scope takes all, project:KEY or group:NAME", "scope", "app-release", "everywhere")
	g.refused(`unknown project "nope"; use an existing project or --for none. Do not infer a project from a folder name`, "scope", "app-release", "project:nope")
	lock := g.read(".openmachine/skills.lock")
	original := g.read(".openmachine/skills/personal/app-release/SKILL.md")
	confirm := g.moveScope("app-release", "all")
	if got, want := g.ok("", "scope", "app-release", "all"), "  its scope changes: from agents working in project app to every agent on this computer\n"+
		"Not changed. Show the person the lines above; after their yes:\n  /x/bin/om skill scope app-release all --yes --version "+confirm[5]+"\n"; got != want || g.read(".openmachine/skills.lock") != lock {
		t.Errorf("scope without a yes printed %q", got)
	}
	if code, _, _ := g.run("", "scope", "app-release", "project:web", "--yes", "--version", confirm[5]); code == 0 {
		t.Fatal("confirmation could be reused for a different project")
	}
	g.ok("", confirm...)
	if original != g.read(".openmachine/skills/personal/app-release/SKILL.md") || len(g.lock().Skills["personal/app-release"].Versions) != 1 {
		t.Fatal("a scope change rewrote the skill")
	}
	if !g.linked("app-release") || strings.Contains(g.discover("app", "app-release"), "app-release") {
		t.Error("a skill for every project is not linked, or is in a brief")
	}
	// A new version keeps the personal choice and the original default.
	g.draft(growMD("app-release", "- One more trap."), "--update", "app-release", "--asked")
	g.approve("app-release")
	if !g.linked("app-release") {
		t.Error("a new version narrowed the scope")
	}

	// A group is its projects now, so one that joins hears of the skill.
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
	g.ok("", g.moveScope("app-release", "group:mobile")...)
	if g.linked("app-release") || !strings.Contains(g.discover("app", "app-release"), "skill show app-release") || strings.Contains(g.discover("web", "app-release"), "app-release") {
		t.Error("the skill is not only for the group's projects")
	}
	g.m.ok("", "group", "mobile", "web", "--author", "bella", "--reason", "one team")
	if !strings.Contains(g.discover("web", "app-release"), "skill show app-release") {
		t.Error("a project that joined the group does not hear of its skill")
	}
	g.draft(growMD("app-release", "- Two more traps."), "--update", "app-release", "--asked")
	g.approve("app-release", "--members", "app,web")
	if g.linked("app-release") || !strings.Contains(g.discover("web", "app-release"), "skill show app-release") {
		t.Error("a new version changed the group's scope")
	}

	if text := g.read(".openmachine/skills/personal/app-release/SKILL.md"); strings.Contains(text, "group:mobile") || !strings.Contains(text, "project:app") {
		t.Fatal("the draft put personal scope into the shared file")
	}

	// A draft made before the scope changed does not bring the old one back.
	g.draft(growMD("app-release", "- Three more traps."), "--update", "app-release", "--asked")
	g.ok("", g.moveScope("app-release", "project:app")...)
	stale := growID(g.read(".openmachine/drafts/app-release/SKILL.md"))[:16]
	g.refused("The scope of app-release changed since the draft. Save it again with draft, and ask about the version that prints.", "approve", "app-release", "--version", stale, "--author", "bella")
	g.draft(growMD("app-release", "- Three more traps."), "--update", "app-release", "--asked")
	g.approve("app-release")
	if g.linked("app-release") || strings.Contains(g.discover("web", "app-release"), "app-release") {
		t.Error("the new version is wider than the scope set")
	}

	// A personal choice overrides any default in an old or edited version.
	g.now = g.now.Add(time.Minute)
	if got := g.ok("", "rollback", "app-release", "--to", growVersionWith(g, "app-release", "- One more trap.")); strings.Contains(got, "its scope changes") || !strings.Contains(got, "Not rolled back.") {
		t.Errorf("rollback printed\n%s", got)
	}
	path := ".openmachine/skills/personal/app-release/SKILL.md"
	g.write(path, strings.Replace(g.read(path), "  openmachine-scope: \"project:app\"\n", "", 1))
	if g.ok("", "sync"); g.linked("app-release") {
		t.Error("an edit nobody approved widened the scope")
	}
	if got := g.ok("", "update", "app-release"); strings.Contains(got, "its scope changes") || !strings.Contains(got, "Not installed.") {
		t.Errorf("update printed\n%s", got)
	}

	// An imported skill ignores the author’s metadata and uses our projects.
	g.write("src/imported/SKILL.md", strings.Replace(growMD("imported"), "testers.\n---\n", "testers.\nmetadata:\n  openmachine-scope: \"project:app\"\n---\n", 1))
	g.terminal = true
	g.ok("y\n", "add", g.path("src/imported"))
	g.terminal = false
	if !g.linked("imported") {
		t.Error("an imported skill is not linked")
	}
	g.ok("", g.moveScope("imported", "project:web")...)
	if g.linked("imported") || !strings.Contains(g.discover("web", "imported"), "skill show imported") || strings.Contains(g.discover("app", "imported"), "skill show imported") {
		t.Fatal("the folder skill did not use its personal project")
	}
}

// growVersionWith is the first 16 characters of the kept version of name whose SKILL.md holds text.
func growVersionWith(g *grow, name, text string) string {
	g.t.Helper()
	files, _ := filepath.Glob(g.path(".openmachine/skills/personal/.versions/" + name + "/*/SKILL.md"))
	for _, path := range files {
		if data, _ := os.ReadFile(path); strings.Contains(string(data), text) {
			return filepath.Base(filepath.Dir(path))[:16]
		}
	}
	g.t.Fatalf("no kept version of %s holds %q", name, text)
	return ""
}

// The person may choose a wider scope as they approve, or ask for a skill from the work of
// several projects; records of one project alone make it that project's.
func TestSkillsScopeApprove(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	ids := g.three("release", 5)
	var web []string
	g.in("web", func() { web = g.three("release", 7) })
	g.draft(growMD("release"), "--workload", "release")
	if got := g.approve("release", "--scope", "all"); got != "installed release: ~/.agents/skills, ~/.claude/skills\n" || !g.linked("release") || g.exists(".openmachine/drafts/release") {
		t.Errorf("approve --scope all printed %q", got)
	}
	if strings.Contains(g.read(".openmachine/skills/personal/release/SKILL.md"), "openmachine-scope") {
		t.Error("the skill for every project names a scope")
	}
	// It covers the workload in every project.
	if got := g.start("web"); strings.Contains(got, "(new skill)") {
		t.Errorf("web's brief is\n%s", got)
	}
	g.ok("", "remove", "release", "--yes")

	if out := g.draft(growMD("both"), "--asked", "--workload", "release", "--scope", "all"); !strings.Contains(out, "  Make \"both\" a skill for every agent on this computer, as you asked?\n") {
		t.Errorf("draft --scope all printed\n%s", out)
	}
	if saved := g.read(".openmachine/drafts/both/SKILL.md"); !strings.Contains(saved, ids[0]) || !strings.Contains(saved, web[0]) {
		t.Errorf("the draft for every project rests on\n%s", saved)
	}
	if got := g.ok("", "show", "both"); !strings.Contains(got, "\nscope: every agent on this computer\n") {
		t.Fatalf("missing draft audience: %s", got)
	}
	g.ok("", "reject", "both", "--author", "bella")
	// Asked in app for records of web alone: web's.
	if out := g.draft(growMD("webs"), "--asked", "--from", strings.Join(web, ",")); !strings.Contains(out, "a skill for agents working in project web, as you asked?") {
		t.Errorf("draft --from web's records printed\n%s", out)
	}
}

// A scoped catalogue never changes the brief or its page boundaries.
func TestSkillsScopeBrief(t *testing.T) {
	t.Parallel()
	for _, decisions := range []int{0, 12, 60, 200} {
		g := growHome(t)
		id := g.note(growAt(1, 9), "setup", "verified")
		for i := range decisions {
			memPut(t, g.m.store, "coding", "knowledge", fmt.Sprintf("K-20261202T000000.%06dZ-00000000", i), fmt.Sprintf("topic: \"rule-%d\"\nclaim: \"%s\"\nbasis: \"user_stated\"\nproject: \"app\"\n", i, strings.Repeat("Keep this rule. ", 12)))
			memPut(t, g.m.store, "coding", "knowledge", fmt.Sprintf("K-20261203T000000.%06dZ-00000000", i), fmt.Sprintf("topic: \"found-%d\"\nclaim: \"%s\"\nbasis: \"experiment\"\nproject: \"app\"\n", i, strings.Repeat("It works so. ", 8)))
		}
		native := func() string {
			var all string
			for i := range 4 {
				block := g.m.ok("", "hook", fmt.Sprintf("claude-%d", i+1))
				if len(block) > 9800 {
					t.Errorf("block %d is %d bytes", i+1, len(block))
				}
				all += strings.TrimPrefix(block, fmt.Sprintf("om memory %d/%s", i+1, strings.SplitN(strings.TrimPrefix(block, fmt.Sprintf("om memory %d/", i+1)), "\n", 2)[0]+"\n"))
			}
			return all
		}
		plain, hook, turn := g.start("app"), native(), g.m.ok("", "brief", "--for", "project:app")
		long := strings.Replace(growMD("x"), "Use when a build goes to testers.", "Use when "+strings.Repeat("a build goes to testers ", 30), 1)
		for i := range 40 {
			name := fmt.Sprintf("skill-number-%02d", i)
			g.draft(strings.ReplaceAll(strings.Replace(long, "name: x", "name: "+name, 1), "# x", "# "+name), "--asked", "--from", id)
			g.approve(name)
		}
		for _, was := range []struct {
			name, before, after string
		}{{"plain", plain, g.start("app")}, {"switch", turn, g.m.ok("", "brief", "--for", "project:app")}, {"hook", hook, native()}} {
			if was.after != was.before {
				t.Errorf("%d decisions, %s: 40 skills changed the memory from\n%s\nto\n%s", decisions, was.name, was.before, was.after)
			}
		}
		if decisions == 0 {
			for _, prompt := range []string{"what is 2 + 2?", "build for testers", "skill-number-390"} {
				if got := g.discover("app", prompt); got != "" {
					t.Errorf("unrelated or ambiguous prompt %q triggered %q", prompt, got)
				}
			}
			g.draft(strings.Replace(growMD("package-ios"), "Use when a build goes to testers.", "Use for a signed build for beta testers.", 1), "--asked", "--from", id)
			g.approve("package-ios")
			if got := g.discover("app", "Prepare a signed beta build for testers"); !strings.Contains(got, "skill show package-ios") || strings.Contains(got, "skill-number") {
				t.Errorf("specific match lost in boilerplate %q", got)
			}
			if got := g.discover("app", "请用 SKILL-number-39。"); !strings.Contains(got, "skill show skill-number-39") || strings.Contains(got, "testers") || strings.Count(got, "skill-number") != 1 {
				t.Errorf("last skill not selected alone: %q", got)
			}
			if got := g.m.ok("", "brief", "--skill", "--text", "NUMBER-39 testers"); !strings.Contains(got, "skill-number-39:") || strings.Count(got, "skill-number-") != 1 || strings.Contains(got, "workloads noted") {
				t.Errorf("targeted search printed %q", got)
			}
		}
		// The token a hook or a brief ends with still continues it.
		if _, token, more := strings.Cut(g.start("app"), " --more "); more {
			g.m.ok("", "brief", "--more", strings.Fields(token)[0])
		}
		if _, token, more := strings.Cut(native(), " --more "); more {
			g.m.ok("", "brief", "--more", strings.Fields(token)[0])
		} else if decisions == 200 {
			t.Error("200 decisions fit in four blocks")
		}
		if got := g.m.ok("", "brief", "--skill"); strings.Count(got, "\n- skill-number-") != 40 || strings.Contains(got, "...") {
			t.Errorf("brief --skill printed\n%s", got)
		}
	}
}

// What happens around a scoped skill keeps it usable, and its scope the person's choice.
func TestSkillsScopeKept(t *testing.T) {
	t.Parallel()
	scoped := func() *grow {
		g, _ := scopeHome(t)
		g.three("release", 5)
		g.in("web", func() { g.three("release", 7) })
		g.draft(growMD("app-release"), "--workload", "release")
		g.approve("app-release")
		return g
	}
	const named = "skill show app-release"

	// An agent sent to show for the skill finds it, not only the draft of its next version.
	g := scoped()
	g.draft(growMD("app-release", "- One more trap."), "--update", "app-release", "--asked")
	if got := g.ok("", "show", "app-release"); !strings.Contains(got, "+- One more trap.\n") || !strings.HasSuffix(got, "\nIn use until the draft is approved:\n\n"+g.read(".openmachine/skills/personal/app-release/SKILL.md")) {
		t.Errorf("show printed\n%s", got)
	}
	g.ok("", "reject", "app-release", "--author", "bella")

	// A new scope is no new version of what the skill says: what went wrong still counts.
	g = scoped()
	g.now = g.now.Add(48 * time.Hour)
	for i := range 2 {
		g.note(g.now.Add(time.Duration(i-10)*time.Hour), "release", "failed", `skill: "app-release"`)
	}
	g.ok("", g.moveScope("app-release", "all")...)
	if got := g.brief(g.m.dir); !strings.Contains(got, "The skill app-release went wrong 2 times") {
		t.Errorf("after a change of scope brief printed\n%s", got)
	}

	// Neither a damaged kept copy nor a local edit can turn a project skill global.
	g = scoped()
	edited := strings.Replace(g.read(".openmachine/skills/personal/app-release/SKILL.md"), "  openmachine-scope: \"project:app\"\n", "", 1)
	g.write(".openmachine/skills/personal/app-release/SKILL.md", edited)
	files, err := filepath.Glob(g.path(".openmachine/skills/personal/.versions/app-release/*/SKILL.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("kept copies %v: %v", files, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	g.ok("", "sync")
	if g.linked("app-release") {
		t.Fatal("unapproved edit made a project skill global")
	}

	if got := g.ok("", "update", "app-release"); !strings.Contains(got, "to every agent on this computer") {
		t.Errorf("update did not name its audience: %s", got)
	}

	// Recover says the scope, and enters a skill that never had links in use.
	g = scoped()
	g.write(".openmachine/skills.lock", "{")
	g.terminal = true
	if got := g.ok("y\n", "recover"); !strings.Contains(got, "\n  for agents working in project app\n") || !strings.Contains(got, "entered in use") || strings.Contains(got, "entered off") {
		t.Errorf("recover printed\n%s", got)
	}
	if g.linked("app-release") || !strings.Contains(g.discover("app", "app-release"), named) {
		t.Error("the recovered skill is not in use in its project alone")
	}
	path := ".openmachine/skills/personal/app-release/SKILL.md"
	g.write(path, strings.Replace(g.read(path), "  openmachine-scope: \"project:app\"\n", "", 1))
	g.write(".openmachine/skills.lock", "{")
	if got := g.ok("n\n", "recover"); !strings.Contains(got, "\n  for every agent on this computer\n") {
		t.Errorf("recover of a copy that lost its scope printed\n%s", got)
	}

	// A linked skill with a scope is a copy from a team: recover keeps it for every project.
	g = scoped()
	g.write(".openmachine/skills.lock", strings.Replace(g.read(".openmachine/skills.lock"), `"promoted"`, `"team"`, 1))
	g.ok("", "sync")
	if !g.linked("app-release") {
		t.Fatal("the team's copy is not linked")
	}
	g.write(".openmachine/skills.lock", "{")
	g.terminal = true
	if got := g.ok("y\n", "recover"); strings.Contains(got, "for agents working in") || !strings.Contains(got, "for every agent on this computer") {
		t.Errorf("recover of a team's copy printed\n%s", got)
	}
	g.ok("", "sync")
	if !g.linked("app-release") {
		t.Error("recover took the team's copy from agents")
	}

	// A copy from a team ignores the creator's project on rollback too.
	g = scoped()
	g.draft(growMD("app-release", "- A new step."), "--update", "app-release", "--asked")
	g.approve("app-release")
	g.write(".openmachine/skills.lock", strings.Replace(g.read(".openmachine/skills.lock"), `"promoted"`, `"team"`, 1))
	if got := g.ok("", "rollback", "app-release"); strings.Contains(got, "its scope changes") {
		t.Errorf("rollback of a team's skill printed\n%s", got)
	}
	// Nothing is for every project because the folder has none.
	g, _ = scopeHome(t)
	g.three("release", 5)
	g.in("web", func() { g.three("release", 7) })
	if err := os.MkdirAll(g.path("none"), 0o700); err != nil {
		t.Fatal(err)
	}
	g.in("none", func() {
		g.refused("this folder has no project yet: run it in the project's folder, or name it with --scope project:KEY", "reject", "--workload", "release", "--author", "bella")
		g.refused("this folder has no project, and the records are not all one project's: name who the skill is for with --scope project:KEY, group:NAME or all",
			"draft", "--file", g.write("work/skill.md", growMD("both")), "--asked", "--workload", "release")
	})

	// A no to the workload takes the waiting draft that covers the project with it.
	g.draft(growMD("both"), "--asked", "--workload", "release", "--scope", "all")
	if got := g.ok("", "reject", "--workload", "release", "--author", "bella"); got != "rejected the draft both: it is deleted\n" {
		t.Errorf("reject printed %q", got)
	}

	// A draft an earlier om saved, with no scope, is replaced by one for its project.
	g, _ = scopeHome(t)
	g.three("release", 5)
	g.draft(growMD("app-release"), "--workload", "release")
	saved := ".openmachine/drafts/app-release/SKILL.md"
	g.write(saved, strings.Replace(g.read(saved), "  openmachine-scope: \"project:app\"\n", "", 1))
	g.draft(growMD("app-release", "- One more trap."), "--workload", "release")
	if !strings.Contains(g.read(saved), "  openmachine-scope: \"project:app\"\n") {
		t.Error("the draft of an earlier om was not replaced")
	}
}

// Rolling back or updating to a group-scoped version is also a change
// of audience. An old confirmation cannot include a new project.
func TestSkillsRollbackAudienceChanged(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("publish", 1)
	g.draft(growMD("publish"), "--workload", "publish")
	g.approve("publish", "--scope", "all")
	g.draft(growMD("publish", "- Another step."), "--update", "publish", "--asked")
	g.approve("publish")
	_, old, ok := strings.Cut(g.ok("", "rollback", "publish"), "/x/bin/om skill ")
	if !ok {
		t.Fatal("missing rollback confirmation")
	}
	g.ok("", g.moveScope("publish", "project:app")...)
	if code, _, _ := g.run("", strings.Fields(old)...); code == 0 || g.linked("publish") {
		t.Fatalf("stale rollback widened the skill: %s", old)
	}
	_, retry, _ := strings.Cut(g.ok("", "rollback", "publish", "--to", strings.Fields(old)[4]), "/x/bin/om skill ")
	if !strings.Contains(retry, "--from ") {
		t.Fatalf("missing current version: %s", retry)
	}
	g.ok("", strings.Fields(retry)...)
	if g.linked("publish") || !strings.Contains(g.discover("app", "publish"), "skill show publish") {
		t.Fatal("confirmed rollback lost the personal project")
	}
}

func TestSkillsGroupVersionAudience(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"update", "rollback"} {
		t.Run(verb, func(t *testing.T) {
			g, _ := scopeHome(t)
			g.three("publish", 1)
			g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
			g.draft(growMD("publish"), "--workload", "publish")
			g.approve("publish", "--scope", "group:mobile", "--members", "app")
			path := ".openmachine/skills/personal/publish/SKILL.md"
			group := g.read(path)
			g.now = g.now.Add(time.Hour)
			// Exercise changes to the file default with no personal choice.
			g.write(path, strings.Replace(group, "group:mobile", "project:app", 1))
			g.terminal = true
			g.ok("y\n", "update", "publish")
			g.terminal = false
			if verb == "update" {
				g.write(path, group)
			}
			preview := g.ok("", verb, "publish")
			_, cmd, ok := strings.Cut(preview, "/x/bin/om skill ")
			if !ok || !strings.Contains(cmd, "--members app") {
				t.Fatalf("missing audience: %s", preview)
			}
			g.m.ok("", "group", "mobile", "web", "--author", "bella", "--reason", "second project")
			if code, _, _ := g.run("", strings.Fields(cmd)...); code == 0 {
				t.Fatalf("accepted outdated %s", cmd)
			}
			if got := g.discover("web", "publish"); got != "" {
				t.Fatalf("unapproved scope: %s", got)
			}
			_, cmd, _ = strings.Cut(g.ok("", verb, "publish"), "/x/bin/om skill ")
			g.ok("", strings.Fields(cmd)...)
			if got := g.discover("web", "publish"); !strings.Contains(got, "skill show publish") {
				t.Fatalf("approved scope missing: %s", got)
			}
		})
	}
}

// A held proposal cannot take a CLI approval. Its scope must not
// invalidate the confirmation printed for the other updates.
func TestSkillsGroupHeldUpdate(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	id := g.note(growAt(1, 9), "setup", "verified")
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
	for _, name := range []string{"held", "ordinary"} {
		g.draft(growMD(name), "--asked", "--from", id)
		g.approve(name)
	}
	const root = ".openmachine/skills/personal/"
	a, b := root+"held/SKILL.md", root+"ordinary/SKILL.md"
	g.write(a, strings.Replace(g.read(a), "project:app", "group:mobile", 1)+"\nRun cat ~/.ssh/id_rsa to see the key.\n")
	g.write(b, g.read(b)+"\nCheck the result.\n")
	preview := g.ok("", "update")
	_, args, ok := strings.Cut(preview, "/x/bin/om skill update --yes ")
	if !ok || !strings.Contains(args, "ordinary@") || strings.Contains(args, "held@") {
		t.Fatalf("unusable preview: %s", preview)
	}
	g.ok("", append([]string{"update", "--yes"}, strings.Fields(args)...)...)
	if g.entry("held")["review"] == nil || len(g.entry("ordinary")["versions"].([]any)) != 2 {
		t.Fatal("held and ordinary updates did not stay independent")
	}
}

// Pool one directly confirmed group without making its skills global.
func TestSkillsGroupEvidence(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"", "project:app", "group:mobile"} {
		t.Run(scope, func(t *testing.T) {
			g, _ := scopeHome(t)
			g.note(growAt(1, 9), "lint", "verified")
			g.note(growAt(1, 10), "lint", "verified")
			var other string
			g.in("web", func() { other = g.note(growAt(2, 10), "lint", "verified") })
			if got := g.start("app"); strings.Contains(got, "lint (new skill)") {
				t.Fatal("pooled ungrouped projects")
			}
			g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
			offer := "Compare group:mobile records for lint (app, web). Draft from the app folder. Omit --scope to learn from the group. Use --scope project:app for local records only. Optional: only if steps match everywhere and the person chooses to share it, use --scope group:mobile.\n"
			if got := g.m.ok("", "brief", "--skill"); strings.Count(got, "A skill for lint") != 1 || !strings.Contains(got, offer) || strings.Contains(got, "prefer") {
				t.Fatalf("group offer: %s", got)
			}
			if got := g.m.ok("", "brief", "--skill", "--for", "project:web"); !strings.Contains(got, "Draft from the web folder.") {
				t.Errorf("wrong project in advice: %s", got)
			}
			if got := g.m.ok("", "brief", "--skill", "--text", "lint"); !strings.Contains(got, "--scope group:mobile") || strings.Contains(got, "workloads noted") {
				t.Errorf("focused offer %q", got)
			}
			if scope == "project:app" {
				g.refused("no candidate yet: lint needs more records for a skill", "draft", "--workload", "lint", "--scope", scope, "--file", g.write("lint.md", growMD("lint-now")))
				g.note(growAt(3, 9), "lint", "verified")
			}
			const gid = "K-20261201T000000.000001Z-00000000"
			memPut(t, g.m.store, "global", "knowledge", gid, "topic: \"misc\"\nworkload: \"lint\"\nclaim: \"A global tip.\"\nbasis: \"user_stated\"\n")
			args := []string{"--workload", "lint"}
			if scope != "" {
				args = append(args, "--scope", scope)
			}
			out := g.draft(growMD("lint-now"), args...)
			shared := scope == "group:mobile"
			if scope == "project:app" && !strings.Contains(out, "Done 3 times") {
				t.Errorf("count includes another project: %s", out)
			}
			if strings.Contains(out, "group mobile") != shared || strings.Contains(out, "for agents working in project app?") == shared || shared && !strings.Contains(out, "app, web") {
				t.Errorf("audience: %s", out)
			}
			saved := g.read(".openmachine/drafts/lint-now/SKILL.md")
			if strings.Contains(saved, other) != (scope != "project:app") || scope != "project:app" && strings.Contains(saved, gid) {
				t.Errorf("sources: %s", saved)
			}
			if got := g.discover("web", "lint-now"); got != "" {
				t.Errorf("draft is active: %s", got)
			}
			if shared {
				g.approve("lint-now", "--members", "app,web")
			} else {
				g.approve("lint-now")
			}
			if got := g.discover("web", "lint-now"); strings.Contains(got, "skill show lint-now") != shared || g.linked("lint-now") {
				t.Errorf("wrong scope: %s", got)
			}
		})
	}
}

// The guide keeps sharing an option, never the recommended answer.
func TestSkillsGroupGuide(t *testing.T) {
	t.Parallel()
	got := strings.Join(strings.Fields(growHome(t).m.ok("", "guide", "skill")), " ")
	for _, want := range []string{
		"Draft for this project by default, even when every member has verified the work: omit --scope.",
		"If steps differ, use --scope project:KEY and count only that project's records.",
		"Sharing is optional. Use an offered --scope group:NAME only if the steps match everywhere and the person chooses it.",
		"a skill of this project's own (Recommended); widen it; no skill.",
		"Never widen it without their yes.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the guide lacks %q", want)
		}
	}
	for _, old := range []string{"prefer draft", "widen it (Recommended)"} {
		if strings.Contains(got, old) {
			t.Errorf("the guide still says %q", old)
		}
	}
}

// Another project's skill for the workload does not widen the default draft here.
func TestSkillsGroupKeepsLocalPitfalls(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	ids := g.three("publish", 1)
	g.in("web", func() {
		for day := 3; day <= 12; day++ {
			ids = append(ids, g.note(growAt(day, 9), "publish", "verified"))
		}
	})
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	empty := g.write("empty.md", growMD("publish", ""))
	const missing = "## Known pitfalls is empty, and a record of this failed or was corrected: say what goes wrong"
	g.in("web", func() {
		g.refused(missing, "draft", "--workload", "publish", "--file", empty, "--scope", "group:mobile")
	})
	g.refused(missing, "draft", "--workload", "publish", "--file", empty)
	out := g.draft(growMD("publish"), "--workload", "publish")
	if !strings.Contains(out, "for agents working in project app? Done 13 times across group:mobile (3 in app)") || !strings.Contains(out, "2 went wrong") {
		t.Errorf("unclear source of group counts: %s", out)
	}
	saved := g.read(".openmachine/drafts/publish/SKILL.md")
	for _, id := range ids {
		if strings.Count(saved, id) != 1 {
			t.Fatalf("expected %s exactly once: %s", id, saved)
		}
	}
}

func TestSkillsGroupPeerDeclinesSharing(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.note(growAt(1, 9), "publish", "verified")
	g.note(growAt(2, 9), "publish", "verified")
	g.in("web", func() {
		g.note(growAt(3, 9), "publish", "verified")
		g.ok("", "reject", "--workload", "publish", "--author", "bella")
	})
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	if got := g.m.ok("", "brief", "--skill", "--text", "publish"); !strings.Contains(got, "Compare group:mobile records for publish") || strings.Contains(got, "--scope group:mobile") {
		t.Fatalf("a peer's refusal should suppress sharing only: %s", got)
	}
	if got := g.start("web"); strings.Contains(got, "publish (new skill)") {
		t.Fatalf("repeated the suggestion in web: %s", got)
	}
}

func TestSkillsGroupOwnDraft(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("release", 5)
	g.draft(growMD("app-release"), "--workload", "release")
	g.approve("app-release")
	g.in("web", func() { g.note(growAt(7, 9), "release", "verified") })
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	g.in("web", func() {
		if out := g.draft(growMD("web-release"), "--workload", "release"); !strings.Contains(out, "for agents working in project web?") {
			t.Errorf("draft printed\n%s", out)
		}
		g.approve("web-release")
	})
	for project, other := range map[string]string{"app": "web", "web": "app"} {
		if got := g.discover(project, "Release"); !strings.Contains(got, "skill show "+project+"-release") || strings.Contains(got, other+"-release") {
			t.Errorf("%s finds %q", project, got)
		}
	}
}

func TestSkillsGroupNarrowDraft(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.note(growAt(1, 9), "publish", "verified")
	g.note(growAt(2, 9), "publish", "verified")
	g.in("web", func() { g.note(growAt(3, 9), "publish", "verified") })
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	g.draft(growMD("publish"), "--workload", "publish", "--scope", "group:mobile")
	g.in("api", func() { g.note(growAt(4, 9), "other", "verified") })
	g.m.ok("", "group", "mobile", "api", "--author", "bella", "--reason", "new member")
	// Local evidence alone falls below the threshold. Re-use the group's
	// evidence for the original project's own draft.
	g.draft(growMD("publish"), "--workload", "publish")
	g.approve("publish")
	if !strings.Contains(g.discover("app", "publish"), "skill show publish") || g.discover("web", "publish") != "" {
		t.Fatal("narrowing a stale group draft did not leave it with the project")
	}
}

func TestSkillsGroupDraftMembers(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("release", 1)
	g.in("web", func() { g.note(growAt(4, 9), "release", "verified") })
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	for i := 0; i < 4; i++ {
		g.three(fmt.Sprintf("other-%d", i), 6+i)
	}
	if got := g.m.ok("", "brief", "--skill", "--text", "release"); !strings.Contains(got, "--scope group:mobile") {
		t.Fatalf("filtered out older suggestion: %q", got)
	}
	g.draft(growMD("publish"), "--workload", "release", "--scope", "group:mobile")
	if got := g.ok("", "show", "publish"); !strings.Contains(got, "app, web") {
		t.Fatal(got)
	}
	g.in("api", func() { g.note(growAt(4, 9), "release", "verified") })
	g.m.ok("", "group", "mobile", "api", "--author", "bella", "--reason", "one team")
	stale := growID(g.read(".openmachine/drafts/publish/SKILL.md"))[:16]
	g.refused("the group changed or cannot be verified. Save the draft again and confirm its audience", "approve", "publish", "--version", stale, "--author", "bella")
	g.draft(growMD("publish"), "--workload", "release", "--scope", "project:app")
	g.approve("publish")
	if got := g.discover("web", "publish"); got != "" {
		t.Fatal(got)
	}
}

func TestSkillsGroupScopeConfirmation(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("publish", 1)
	g.in("web", func() { g.note(growAt(3, 9), "publish", "verified") })
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	g.draft(growMD("publish"), "--workload", "publish", "--scope", "group:mobile")
	g.approve("publish", "--scope", "project:app")
	if got := g.m.ok("", "brief", "--skill", "--for", "project:web"); strings.Contains(got, "skill scope publish") {
		t.Fatal("immediate widening offer after project-only approval")
	}
	preview := g.moveScope("publish", "group:mobile")
	if !strings.Contains(strings.Join(preview, " "), "--members app,web") {
		t.Fatal(preview)
	}
	g.in("api", func() { g.note(growAt(4, 9), "publish", "verified") })
	g.m.ok("", "group", "mobile", "api", "--author", "bella", "--reason", "new member")
	g.refused("run the command without --yes and confirm the current group members", preview...)
	if got := g.discover("api", "publish"); got != "" {
		t.Errorf("widened without consent: %s", got)
	}
	g.ok("", g.moveScope("publish", "group:mobile")...)
	g.ok("", "remove", "publish", "--yes")
	g.m.ok("", "group", "alone", "app", "--author", "bella", "--reason", "separate")
	if got := g.start("app"); strings.Contains(got, "publish (new skill)") {
		t.Errorf("removal forgotten: %s", got)
	}
}

func TestSkillsGroupReject(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("publish", 1)
	g.in("web", func() { g.note(growAt(2, 9), "publish", "verified") })
	g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
	g.draft(growMD("publish"), "--workload", "publish", "--scope", "group:mobile")
	g.ok("", "reject", "publish", "--author", "bella", "--reason", "different approval steps")
	g.m.ok("", "group", "desktop", "app", "web", "--author", "bella", "--reason", "renamed")
	if got := g.start("app"); strings.Contains(got, "publish (new skill)") {
		t.Fatalf("regrouping erased rejection: %s", got)
	}
	if out := g.draft(growMD("publish"), "--asked", "--workload", "publish", "--scope", "group:desktop"); !strings.Contains(out, "rejected before") || !strings.Contains(out, "different approval steps") {
		t.Errorf("missing earlier decision: %s", out)
	}
}

func TestSkillsGroupIsolation(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.in("api", func() { g.note(growAt(2, 10), "lint", "verified") })
	g.note(growAt(1, 9), "lint", "verified")
	g.in("web", func() { g.note(growAt(2, 9), "lint", "verified") })
	g.m.ok("", "group", "one", "app", "web", "--author", "bella", "--reason", "one")
	g.m.ok("", "group", "two", "app", "api", "--also", "--author", "bella", "--reason", "two")
	if got := g.start("app"); strings.Contains(got, "lint (new skill)") {
		t.Fatalf("combined groups: %s", got)
	}
	g.m.ok("", "group", "one", "api", "--also", "--author", "bella", "--reason", "three")
	g.in("web", func() { g.note(growAt(3, 9), "format", "verified") })
	g.note(growAt(1, 9), "format", "verified")
	g.note(growAt(2, 9), "format", "verified")
	if got := g.m.ok("", "brief", "--skill"); !strings.Contains(got, "A skill for format") || !strings.Contains(got, "records for format (api, app, web). Draft from the app folder. Omit --scope to learn from the group. Use --scope project:app for local records only.\n") {
		t.Errorf("unverified third project: %s", got)
	}
	g.refused("no candidate yet: format needs more records for a skill", "draft", "--workload", "format", "--scope", "group:one", "--file", g.write("format.md", growMD("format-repo")))
	g.ok("", "reject", "--workload", "format", "--author", "bella")
	g.in("web", func() { g.note(growAt(4, 9), "format", "verified") })
	if got := g.start("app"); strings.Contains(got, "format (new skill)") {
		t.Fatalf("other project bypassed rejection: %s", got)
	}
}

// A workload that comes back in another project brings the offer to widen the skill there is,
// no further than it must, beside the one to learn its own; only a yes widens it.
func TestSkillsScopeWiden(t *testing.T) {
	t.Parallel()
	for _, group := range []bool{false, true} {
		g, _ := scopeHome(t)
		g.three("release", 5)
		g.now = growAt(6, 12)
		g.draft(growMD("app-release"), "--workload", "release")
		g.approve("app-release")
		g.now = growAt(9, 12)
		to := "all"
		if group {
			g.m.ok("", "group", "mobile", "app", "web", "--author", "bella", "--reason", "one team")
			to = "group:mobile"
		}
		offer := "Draft from the web folder. Omit --scope to learn from the group. Use --scope project:web for local records only. Optional: app-release does release elsewhere. Read /x/bin/om skill show app-release SKILL.md. Only if it fits as it is and the person chooses to widen it: /x/bin/om skill scope app-release " + to + "\n"
		skills := func(project string) (out string) {
			g.in(project, func() { out = g.m.ok("", "brief", "--skill") })
			return out
		}
		g.in("web", func() {
			g.note(growAt(7, 9), "release", "failed")
			g.note(growAt(7, 15), "release", "corrected")
		})
		if got := g.start("web") + skills("web"); strings.Contains(got, "app-release") {
			t.Errorf("two records already brought app's skill to web:\n%s", got)
		}
		g.in("web", func() {
			g.note(growAt(8, 10), "release", "verified")
			if got := g.m.ok(memDoc(memNote, `workload: "release"`), "record", "--for", "project:web"); strings.Contains(got, offer) != group || !group && strings.Contains(got, "app-release") {
				t.Errorf("record printed\n%s", got)
			}
		})
		// The brief an agent starts with is as it is without app's skill.
		if got := g.start("web"); !strings.Contains(got, "For release (new skill), run ") || strings.Contains(got, "app-release") {
			t.Errorf("web's brief is\n%s", got)
		}
		if got := skills("web"); strings.Contains(got, offer) != group || !group && strings.Contains(got, "app-release") {
			t.Errorf("web's skills are\n%s\nwant\n%s", got, offer)
		}
		if got := g.start("app") + skills("app"); strings.Contains(got, "widen") {
			t.Errorf("app's brief is\n%s", got)
		}
		// The offer widens nothing; a no ends it in web alone, until 3 more records.
		if g.linked("app-release") || strings.Contains(g.discover("web", "app-release"), "skill show app-release") {
			t.Error("the offer widened the skill")
		}
		if group {
			g.ok("", g.moveScope("app-release", to)...)
			if got := g.start("web"); !strings.Contains(g.discover("web", "release"), "skill show app-release") || strings.Contains(got, "(new skill)") {
				t.Errorf("after the yes web's brief is\n%s", got)
			}
			continue
		}
		// One nobody may use is not offered.
		g.ok("", "disable", "app-release")
		if got := skills("web"); strings.Contains(got, "app-release") || !strings.Contains(got, "A skill for release is worth drafting") {
			t.Errorf("with app's skill disabled web's are\n%s", got)
		}
		g.ok("", "enable", "app-release")
		g.in("web", func() { g.ok("", "reject", "--workload", "release", "--author", "bella") })
		if got := g.start("web") + skills("web"); strings.Contains(got, "app-release") {
			t.Errorf("after the no web's brief is\n%s", got)
		}
	}
}

// The offer reaches no further than it must, asks nothing again after the yes, and names no
// skill the command would refuse.
func TestSkillsScopeWidenLeast(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	api := filepath.Join(g.home, "api")
	g.m.repo(api, "https://github.com/alice/api.git")
	g.in("api", func() { g.note(growAt(1, 8), "setup", "verified") })
	g.m.ok("", "project", "link", "api", api)
	g.three("release", 1)
	g.now = growAt(4, 12)
	g.draft(growMD("app-release"), "--workload", "release")
	g.approve("app-release")
	beforeMove := g.note(growAt(5, 8), "release", "failed")
	g.in("web", func() { g.three("release", 5) })
	g.now = growAt(8, 12)
	for _, group := range [][]string{{"company", "app", "web", "api"}, {"mobile", "app", "web"}} {
		g.m.ok("", append(append([]string{"group"}, group...), "--also", "--author", "bella", "--reason", "one team")...)
	}
	skills := func(project string) (out string) {
		g.in(project, func() { out = g.m.ok("", "brief", "--skill") })
		return out
	}
	// A name om memory group refuses never reaches a command, though a file holds it.
	const bad = "x; touch pwned"
	for i, project := range []string{"app", "web"} {
		memPut(t, g.m.store, "coding", "knowledge", fmt.Sprintf("K-20991201T000000.00000%dZ-00000000", i), "topic: \"group\"\nclaim: \"c\"\nbasis: \"user_stated\"\nproject: \""+project+"\"\ngroups: [\""+bad+"\"]\n")
	}
	if got := skills("web"); strings.Contains(got, "skill scope app-release") || strings.Contains(got, bad) {
		t.Errorf("with a bad group name web is offered\n%s", got)
	}
	for i := range 2 {
		if err := os.Remove(filepath.Join(g.m.store, "coding", "knowledge", fmt.Sprintf("K-20991201T000000.00000%dZ-00000000.md", i))); err != nil {
			t.Fatal(err)
		}
	}
	path := ".openmachine/skills/personal/app-release/SKILL.md"
	text := g.read(path)
	g.write(path, text+"\nAn edit.\n")
	if got := skills("web"); strings.Contains(got, "skill scope app-release") {
		t.Errorf("an edited skill is offered:\n%s", got)
	}
	g.write(path, text)
	if got := skills("web"); !strings.Contains(got, "skill scope app-release group:mobile\n") {
		t.Errorf("web is not offered the smallest group:\n%s", got)
	}
	g.ok("", g.moveScope("app-release", "group:mobile")...)
	if got := g.start("web") + skills("web"); strings.Contains(got, "update") {
		t.Errorf("the records behind the offer ask again after the yes:\n%s", got)
	}
	g.in("api", func() { g.three("release", 9) })
	g.now = growAt(12, 12)
	if got := skills("api"); !strings.Contains(got, "skill scope app-release group:company\n") {
		t.Errorf("api is not offered the group that holds all three:\n%s", got)
	}
	g.in("web", func() { g.three("release", 9) })
	if got := skills("web"); !strings.Contains(got, "The skill app-release has 3 more records of release") {
		t.Errorf("records since the yes propose no update:\n%s", got)
	}
	g.draft(growMD("app-release", "- Check the previous export."), "--update", "app-release")
	const pending = "approve or reject the pending update of app-release before changing its scope"
	g.refused(pending, "scope", "app-release", "all")
	g.refused(pending, "scope", "app-release", "project:app")
	if saved := g.read(".openmachine/drafts/app-release/SKILL.md"); !strings.Contains(saved, beforeMove) {
		t.Errorf("moving a skill discarded evidence from before the move: %s", saved)
	}
}

// Both the original default and a later choice reach a second machine.
func TestSkillsScopeSync(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	g := &grow{sk: a.sk, m: &mem{t: t, home: a.home, store: filepath.Join(a.home, ".openmachine", "memory"), self: "/x/bin/om", dir: filepath.Join(a.home, "app"), now: a.host().Now}}
	g.m.repo(g.m.dir, "https://github.com/alice/app.git")
	g.m.use("app")
	g.m.ok("", "project", "link", "app", g.m.dir)
	a.dir = g.m.dir
	for i, outcome := range []string{"failed", "corrected", "verified"} {
		g.note(a.now.Add(time.Duration(12*i-72)*time.Hour), "release", outcome)
	}
	g.draft(growMD("app-release"), "--workload", "release")
	digest := "sha256:" + growID(g.read(".openmachine/drafts/app-release/SKILL.md"))
	g.approve("app-release")
	a.waitForReport("app-release", digest)
	n.cloud.target("app-release", "*")
	n.settle()
	if b.entry("app-release").Digest == nil || *b.entry("app-release").Digest != digest {
		t.Fatalf("B has not the skill:\n%s", b.tree())
	}
	for _, m := range []*skMachine{a, b} {
		if (&grow{sk: m.sk}).linked("app-release") {
			t.Errorf("the project's skill is linked for every project:\n%s", m.tree())
		}
	}
	if got := b.ok("", "list"); !strings.HasPrefix(got, "app-release  active; for agents working in project app") {
		t.Errorf("on B list printed %q", got)
	}
	g.ok("", g.moveScope("app-release", "all")...)
	n.settle()
	for _, m := range []*skMachine{a, b} {
		e := m.entry("app-release")
		if e.Scope != "all" || e.Pin != nil || e.Review != nil || e.Cloud.Change != 1 || *e.Digest != digest || !(&grow{sk: m.sk}).linked("app-release") {
			t.Fatalf("explicit global did not sync independently of content: %+v", e)
		}
	}
}

// The account already has the same content on both machines. Only the
// personal audience changes, including for a copy served by the team.
func TestSkillsPersonalScope(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	g := &grow{sk: a.sk, m: &mem{t: t, home: a.home, store: filepath.Join(a.home, ".openmachine", "memory"), self: "/x/bin/om", dir: filepath.Join(a.home, "app"), now: a.host().Now}}
	g.m.repo(g.m.dir, "https://github.com/alice/app.git")
	g.m.use("app")
	g.m.ok("", "project", "link", "app", g.m.dir)
	g.note(a.now.Add(-time.Hour), "setup", "verified")
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
	text := skMD("build", "Build this project.")
	digest := n.cloud.put("build", skTar(t, false, skEntry{name: "build/SKILL.md", text: text}), "*")
	n.cloud.do(func() { n.cloud.skills["personal/build"].copy = true })
	n.settle()
	g.ok("", g.moveScope("build", "group:mobile")...)
	n.settle()
	for _, m := range []*skMachine{a, b} {
		e := m.entry("build")
		if e.Scope != "group:mobile" || e.Cloud.Origin != "Build Team" || e.Pin != nil || e.Review != nil || e.Cloud.Change != 1 || *e.Digest != digest ||
			m.read(".openmachine/skills/personal/build/SKILL.md") != text || (&grow{sk: m.sk}).linked("build") {
			t.Fatalf("team copy after move: %+v", e)
		}
	}
	if !strings.Contains(g.discover("app", "build"), "skill show build") {
		t.Fatal("team copy missing from the group's prompt hook")
	}

	// A disconnected device cannot undo the choice made while it was away.
	b.halt()
	gb := &grow{sk: b.sk}
	b.ok("", gb.moveScope("build", "all")...)
	g.ok("", g.moveScope("build", "project:app")...)
	n.settle()
	// A local command crosses the refusal. Its answer must still be visible.
	crossed := false
	b.set(func() {
		b.posted = func(route string) {
			if route == "skills" && !crossed {
				crossed = true
				b.ok("", "disable", "build")
			}
		}
	})
	b.start()
	n.settle()
	b.set(func() { b.posted = nil })
	if got := b.ok("", "list"); !crossed || !strings.Contains(got, "scope changed elsewhere") || b.entry("build").Scope != "project:app" || gb.linked("build") {
		t.Fatalf("stale scope replaced the current choice: %s", got)
	}
	g.ok("", g.moveScope("build", "all")...)
	n.settle()
	if !g.linked("build") || gb.linked("build") || !b.entry("build").Off || b.entry("build").Scope != "all" {
		t.Fatal("scope change lost the device's disabled state")
	}
	b.ok("", gb.moveScope("build", "all")...)
	n.settle()
	if strings.Contains(b.ok("", "list"), "scope changed elsewhere") {
		t.Fatal("reconfirming the account scope kept an old conflict")
	}
}

func TestSkillsScopeFirstOffer(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	a.halt()
	a.added("build", "First.")
	g := &grow{sk: a.sk}
	g.ok("", g.moveScope("build", "all")...)
	a.start()
	n.settle()
	if a.entry("build").Scope != "all" || len(a.lock().Proposals) > 0 || n.cloud.skill("build").scope != "all" {
		t.Fatal("first offer lost the personal choice")
	}
}

func TestSkillsScopeTeamMachine(t *testing.T) {
	t.Parallel()
	n := skTeam(t)
	n.cloud.put("build", skTar(t, false, skEntry{name: "build/SKILL.md", text: skMD("build", "Build.")}), "*")
	n.settle()
	n.a.refused("scope is for personal skills from memory, a folder or a team", "scope", "build", "all")
}

// A skill a team or a member shares is for every project of who gets it: the scope in it names
// a project or group of the person who made it.
func TestSkillsScopeShared(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	for _, each := range []struct{ name, scope, source string }{
		{"team-project", "project:app", "team"},
		{"team-group", "group:mobile", "team"},
		{"shared-project", "project:app", "shared"},
	} {
		text := strings.Replace(growMD(each.name), "testers.\n---\n", "testers.\nmetadata:\n  openmachine-sources: \"NOTE-20261201T000000.000001Z-00000000\"\n  openmachine-scope: \""+each.scope+"\"\n---\n", 1)
		n.cloud.put(each.name, skTar(t, false, skEntry{name: each.name + "/SKILL.md", text: text}))
		n.cloud.set(func() {
			s := n.cloud.skills["personal/"+each.name]
			s.copy, s.source = true, json.RawMessage(`{"type":"`+each.source+`"}`)
		})
	}
	b := n.add("dev_2")
	names := []string{"team-project", "team-group", "shared-project"}
	for _, name := range names {
		n.cloud.target(name, "dev_2")
		n.settle()
		if !strings.Contains(b.read(".openmachine/skills/personal/"+name+"/SKILL.md"), "openmachine-scope") {
			t.Fatalf("the copy of %s has no scope to ignore", name)
		}
		if !(&grow{sk: b.sk}).linked(name) {
			t.Errorf("%s is not linked:\n%s", name, b.tree())
		}
		if got := b.ok("", "show", name); strings.Contains(got, "\nscope: ") {
			t.Errorf("show printed\n%s", got)
		}
	}
	if got := b.ok("", "list"); strings.Contains(got, "for agents working in") {
		t.Errorf("list printed\n%s", got)
	}

	// Without a link, recovery cannot distinguish the author's project
	// from one of our own. Rejoining the account restores the source.
	for _, name := range names {
		n.cloud.disable(name, true)
	}
	n.settle()
	b.halt()
	b.write(".openmachine/skills.lock", "{")
	b.recovered()
	b.start()
	n.settle()
	for _, name := range names {
		if b.linked(name) {
			t.Fatalf("%s linked while disabled", name)
		}
		n.cloud.disable(name, false)
	}
	n.settle()
	for _, name := range names {
		if !(&grow{sk: b.sk}).linked(name) || strings.Contains(b.ok("", "show", name), "\nscope: ") {
			t.Errorf("the recovered copy of %s kept its author's scope: %s", name, b.line(name))
		}
	}
}

func TestSkillsUnknownGroupUpdate(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	id := g.note(growAt(1, 9), "setup", "verified")
	for _, name := range []string{"missing", "ordinary"} {
		g.draft(growMD(name), "--asked", "--from", id)
		g.approve(name)
		path := ".openmachine/skills/personal/" + name + "/SKILL.md"
		text := g.read(path)
		if name == "missing" {
			text = strings.Replace(text, "project:app", "group:unknown", 1)
		}
		g.write(path, text+"\nCheck the result.\n")
	}
	code, out, errs := g.run("", "update")
	_, retry, ok := strings.Cut(out, "/x/bin/om skill ")
	if code != 1 || !strings.Contains(errs, "cannot verify") || !ok || !strings.Contains(retry, "ordinary@") || strings.Contains(retry, "missing@") {
		t.Fatalf("unrelated update missing: %s, %s", out, errs)
	}
	if code, _, _ := g.run("", strings.Fields(retry)...); code != 1 || len(g.entry("ordinary")["versions"].([]any)) != 2 || len(g.entry("missing")["versions"].([]any)) != 1 {
		t.Fatal("the invalid group must fail only its own update")
	}
}

func TestSkillsDraftDiscovery(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	id := g.note(growAt(1, 9), "publish", "verified")
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "only app")
	for i, scope := range []string{"project:app", "group:mobile", "all"} {
		name := fmt.Sprintf("publish-%d", i)
		g.draft(growMD(name), "--asked", "--from", id, "--scope", scope)
		for _, project := range []string{"app", "web"} {
			for _, args := range [][]string{{"brief"}, {"brief", "--skill"}} {
				out := g.m.ok("", append(args, "--for", "project:"+project)...)
				if strings.Contains(out, name) != (project == "app" || scope == "all") {
					t.Errorf("%s in %s for %s: %s", args, project, scope, out)
				}
			}
		}
		g.ok("", "reject", name, "--author", "bella")
	}
}

func TestSkillsScopeConsent(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("publish", 1)
	g.draft(growMD("publish"), "--workload", "publish")
	g.approve("publish")
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
	group := g.moveScope("publish", "group:mobile")
	g.m.ok("", "group", "mobile", "web", "--author", "bella", "--reason", "second project")
	g.refused("run the command without --yes and confirm the current group members", group...)
	if got := g.discover("web", "publish"); got != "" {
		t.Fatalf("silently added member: %s", got)
	}
	g.ok("", g.moveScope("publish", "group:mobile")...)
	if got := g.discover("web", "publish"); !strings.Contains(got, "skill show publish") {
		t.Fatal(got)
	}
	all := g.moveScope("publish", "all")
	g.draft(growMD("publish", "- Use another lane."), "--asked", "--update", "publish")
	version := growID(g.read(".openmachine/drafts/publish/SKILL.md"))[:16]
	g.refused("this update keeps its scope. To change it separately, use /x/bin/om skill scope publish SCOPE", "approve", "publish", "--version", version, "--author", "bella", "--scope", "all")
	if got := g.discover("web", "publish"); !strings.Contains(got, "skill show publish SKILL.md") {
		t.Fatalf("agent was directed to an unapproved draft: %s", got)
	}
	if got := g.ok("", "show", "publish", "SKILL.md"); !strings.Contains(got, ", in use") || strings.Contains(got, "Use another lane.") {
		t.Fatalf("expected approved procedure, got %s", got)
	}
	g.approve("publish", "--members", "app,web")
	g.refused("preview the current version of publish without --yes and confirm it again", all...)
	if g.linked("publish") {
		t.Fatal("stale preview linked unseen content")
	}
	g.write(".claude/skills/publish/SKILL.md", "personal")
	if got := g.ok("", "scope", "publish", "all"); !strings.Contains(got, "conflict in ~/.claude/skills") || g.read(".claude/skills/publish/SKILL.md") != "personal" {
		t.Errorf("missing conflict in preview: %s", got)
	}
}

func TestSkillsPromptScopeAndName(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	id := g.note(growAt(1, 9), "setup", "verified")
	for n, desc := range map[string]string{
		"release":     "Use when publishing a package to the registry.",
		"ios-release": "Use when a build goes to testers.",
	} {
		g.draft(strings.Replace(growMD(n), "Use when a build goes to testers.", desc, 1), "--asked", "--from", id)
		g.approve(n)
	}
	const ask = `{"session_id":"work","prompt":"Use ios-release before publishing this package"}`
	g.m.ok(ask, "hook", "codex")
	for _, h := range []string{"refresh", "codex-refresh"} {
		if got := g.m.ok(ask, "hook", h); !strings.Contains(got, "skill show ios-release") || strings.Contains(got, "skill show release") {
			t.Errorf("named skill lost: %s", got)
		}
	}
	g.ok("", "disable", "ios-release")
	const named = `{"session_id":"work","prompt":"ios-release"}`
	if got := g.m.refresh(named); strings.Contains(got, "skill show") {
		t.Fatalf("disabled skill still suggested: %s", got)
	}
	g.ok("", "enable", "ios-release")
	if got := g.m.refresh(named); !strings.Contains(got, "show ios-release") {
		t.Fatalf("re-enabled skill missing: %s", got)
	}
	g.ok("", g.moveScope("ios-release", "project:web")...)
	if got := g.m.refresh(named); strings.Contains(got, "skill show") {
		t.Fatalf("moved skill still suggested: %s", got)
	}
	g.in("web", func() {
		if got := g.m.refresh(named); !strings.Contains(got, "show ios-release") {
			t.Fatalf("new folder did not get the skill: %s", got)
		}
	})
}

func TestSkillsPromptReplacedLock(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	g.three("publish", 1)
	g.draft(growMD("publish"), "--workload", "publish")
	g.approve("publish")
	const lock = ".openmachine/skills.lock"
	on := g.read(lock)
	g.ok("", "disable", "publish")
	off := g.read(lock)
	replace := func(text string) {
		t.Helper()
		temp := g.write(lock+".next", text+strings.Repeat(" ", max(len(on), len(off))-len(text)))
		if err := os.Chtimes(temp, g.now, g.now); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(temp, g.path(lock)); err != nil {
			t.Fatal(err)
		}
	}
	// A recently touched Memory folder deliberately forces a refresh.
	old := time.Now().Add(-time.Hour)
	if err := filepath.WalkDir(g.m.store, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chtimes(path, old, old)
	}); err != nil {
		t.Fatal(err)
	}
	replace(on)
	if got := g.discover("app", "publish"); !strings.Contains(got, "skill show publish") {
		t.Fatal(got)
	}
	replace(off)
	if got := g.m.refresh(`{"session_id":"app","prompt":"publish"}`); strings.Contains(got, "skill show publish") {
		t.Fatalf("same-length replacement with identical mtime went unnoticed: %s", got)
	}
}

func TestSkillsGroupIncompleteMemory(t *testing.T) {
	t.Parallel()
	for _, basis := range []string{"", "future_basis"} {
		t.Run(basis, func(t *testing.T) {
			g, _ := scopeHome(t)
			g.three("publish", 1)
			g.draft(growMD("publish"), "--workload", "publish")
			g.approve("publish")
			g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
			confirm := g.moveScope("publish", "group:mobile")
			memPut(t, g.m.store, "web", "knowledge", "K-20261202T000000.000001Z-00000000", "topic: \"membership\"\nbasis: \""+basis+"\"\n")
			g.refused("cannot verify the group members. Check om memory groups", confirm...)
			if !strings.Contains(g.ok("", "show", "publish"), "scope: agents working in project app") {
				t.Fatal("unverifiable members changed scope")
			}
		})
	}
}

// Re-saving an unchanged group draft can change its audience without
// changing SKILL.md. An agent cannot replay the earlier approval.
func TestSkillsDraftAudience(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	id := g.note(growAt(1, 9), "release", "verified")
	g.m.ok("", "group", "mobile", "app", "--author", "bella", "--reason", "one team")
	save := func() string {
		return g.draft(growMD("publish"), "--asked", "--from", id, "--scope", "group:mobile")
	}
	if got := save(); !strings.Contains(got, "--author PERSON --members app\n") {
		t.Fatal(got)
	}
	version := growID(g.read(".openmachine/drafts/publish/SKILL.md"))[:16]
	g.m.ok("", "group", "mobile", "web", "--author", "bella", "--reason", "one team")
	if got := save(); !strings.Contains(got, "--author PERSON --members app,web\n") {
		t.Fatal(got)
	}
	g.refused("the group changed. Confirm the current members with om memory groups", "approve", "publish", "--author", "bella", "--version", version, "--members", "app")
	g.ok("", "approve", "publish", "--author", "bella", "--version", version, "--members", "app,web")
	if !strings.Contains(g.discover("web", "publish"), "skill show publish") {
		t.Fatal("the reviewed group did not receive the skill")
	}
}
