package daemon

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// in puts m in a repository of project p, made the first time.
func (m *mem) in(p string) {
	m.dir = filepath.Join(m.home, "src", p)
	if _, err := os.Stat(m.dir); err != nil {
		m.repo(m.dir, "https://github.com/alice/"+p+".git")
	}
}

// conclude writes a conclusion of topic in project p's repository, and returns what om printed.
func (m *mem) conclude(p, topic string) string {
	m.t.Helper()
	m.in(p)
	return m.ok(memDoc(memConclusion, `topic: "`+topic+`"`, `gpu: "none"`, `project: "`+p+`"`), "propose")
}

// memChange is the change a group command printed, as --undo takes it.
func memChange(out string) string {
	_, token, _ := strings.Cut(out, "--undo ")
	return strings.TrimSpace(token)
}

func (m *mem) initRepo(dir, origin string) {
	m.t.Helper()
	m.dir = filepath.Join(m.home, dir)
	memoryGit(m.t, m.home, "init", "-q", m.dir)
	memoryGit(m.t, m.dir, "-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", dir, "--allow-empty")
	if origin != "" {
		memoryGit(m.t, m.dir, "remote", "add", "origin", origin)
	}
}

// Check the question on the first save, before any group command.
func (m *mem) saveRepo(dir, origin string, ask ...string) string {
	m.t.Helper()
	m.initRepo(dir, origin)
	_, rev := m.selection("here")
	out := m.ok(memDoc(memConclusion, "gpu", `claim: "Decision for `+dir+`."`), "propose", "--for", "here", "--binding", rev)
	if strings.Count(out, "Ask once whether") != len(ask) {
		m.t.Fatalf("expected questions for %v, got %s", ask, out)
	}
	for _, name := range ask {
		if !strings.Contains(out, "Ask once whether "+strconv.Quote(name)) || !strings.Contains(out, "memory group alone ") {
			m.t.Fatal(out)
		}
	}
	return m.folderOf(strings.Fields(out)[0])
}

func TestMemoryRepositoryGroups(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	infra := m.saveRepo("ops", "git@github.com:North/atlas-infra.git")
	internal := m.saveRepo("team", "https://github.com/north/atlas-internal")
	if out := m.ok("", "groups"); !strings.Contains(out, "2 projects, 0 groups") {
		t.Fatal("two prefixes without a main repository", out)
	}
	// The base can arrive last. Asking changes neither the group nor the brief.
	main := m.saveRepo("app", "https://github.com/north/atlas.git", "atlas-infra", "atlas-internal")
	if out := m.ok("", "groups"); !strings.Contains(out, "3 projects, 0 groups") || m.ok("", "groups", "--history") != "" {
		t.Fatal(out)
	}
	checkMemoryBrief(t, m.ok("", "brief"), []string{main, "Decision for app."}, []string{infra, internal, "group atlas"})
	_, rev := m.selection("here")
	if out := m.ok(memDoc(memNote), "record", "--for", "here", "--binding", rev); strings.Contains(out, "Ask once") {
		t.Fatal("asked again", out)
	}
	m.ok("", "group", "atlas", main, infra, "--also")
	m.ok("", "group", "alone", internal)
	checkMemoryBrief(t, m.ok("", "brief"), []string{main, "group atlas, with " + infra, "Decision for app.", memFound, "Decision for ops."}, []string{internal, "Decision for team."})
	// A later sibling still needs a yes, even with an established group.
	web := m.saveRepo("web", "https://github.com/north/atlas-web", "atlas-web")
	checkMemoryBrief(t, m.ok("", "brief"), []string{web}, []string{main, "group atlas"})
	m.ok("", "group", "atlas", main, web, "--also")
	also := memChange(m.ok("", "group", "operations", "atlas-infra", "--also"))
	checkMemoryBrief(t, m.ok("", "brief", "--for", "project:"+infra), []string{"atlas, with", web, "operations"}, []string{internal})
	m.ok("", "group", "--undo", also)
	checkMemoryBrief(t, m.ok("", "brief", "--for", "project:"+internal), []string{"Decision for team."}, []string{"group atlas", main})
}

func TestMemoryLegacyGroupSuggestion(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	for i, p := range []string{"atlas", "atlas-infra"} {
		memPut(t, m.store, p, "knowledge", fmt.Sprintf("K-20260101T000000.000000Z-%08d", i),
			"topic: \"policy\"\nclaim: \"Old decision.\"\nbasis: \"user_stated\"\nproject: "+strconv.Quote(p)+"\n")
	}
	m.ok("", "group", "atlas", "atlas", "atlas-infra")
	// No checkout of the base has been linked on this machine yet.
	child := m.saveRepo("team", "https://github.com/north/atlas-internal", "atlas-internal")
	checkMemoryBrief(t, m.ok("", "brief"), []string{child}, []string{"Old decision.", "group atlas"})
	m.ok("", "group", "atlas", child, "--also")
	checkMemoryBrief(t, m.ok("", "brief"), []string{"group atlas", "Old decision."}, nil)
	m.initRepo("base", "https://github.com/north/atlas")
	m.ok("", "project", "link", "atlas", ".")
	m.saveRepo("other", "https://github.com/south/atlas-tools")
	m.saveRepo("same", "https://github.com/north/atlas-web", "atlas-web")
}

func TestMemoryLinkAfterSibling(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	memPut(t, m.store, "atlas", "knowledge", "K-20260101T000000.000000Z-00000001",
		"topic: \"policy\"\nclaim: \"Old decision.\"\nbasis: \"user_stated\"\nproject: \"atlas\"\n")
	m.saveRepo("ops", "https://github.com/team/atlas-infra")
	m.initRepo("base", "https://github.com/team/atlas")
	if out := m.ok("", "project", "link", "atlas", "."); !strings.Contains(out, `Ask once whether "atlas-infra"`) {
		t.Fatal(out)
	}
	checkMemoryBrief(t, m.ok("", "brief"), []string{"Old decision."}, []string{"Decision for ops."})
}

func TestMemoryRepositoryGroupBoundaries(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.strict = true
	main := m.saveRepo("main", "https://github.com/north/atlas.git")
	other := m.saveRepo("other", "https://github.com/south/atlas-api.git")
	m.saveRepo("host", "https://example.org/north/atlas-cloud.git")
	m.saveRepo("prefix", "https://github.com/north/atlasweb.git")
	m.saveRepo("nested", "https://github.com/other/north/atlas-internal.git")
	if out := m.ok("", "groups"); !strings.Contains(out, "5 projects, 0 groups") {
		t.Fatal(out)
	}
	// Never extend an unrelated group or an explicit opt-out.
	change := memChange(m.ok("", "group", "atlas", other))
	web := m.saveRepo("web", "git@github.com:north/atlas-web.git")
	checkMemoryBrief(t, m.ok("", "brief"), []string{web}, []string{main, "Decision for other."})
	m.ok("", "group", "--undo", change)
	alone := memChange(m.ok("", "group", "alone", main))
	m.saveRepo("tools", "https://github.com/north/atlas-tools")
	m.ok("", "group", "--undo", alone)
	// Conflicting histories for the same origin cannot nominate a base.
	m.saveRepo("replacement", "https://github.com/north/atlas")
	m.saveRepo("metrics", "https://github.com/north/atlas-metrics")
	if out := m.ok("", "groups"); !strings.Contains(out, "9 projects, 0 groups") {
		t.Fatal(out)
	}
}

func TestMemoryGroups(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	for _, item := range [][2]string{{"acme", "a"}, {"acme-cloud", "b"}, {"acme-cloud", "b2"}, {"acme-desktop", "c"}, {"kernel-opt", "tile"}} {
		if out := m.conclude(item[0], item[1]); strings.Count(out, "\n") != 1 {
			t.Errorf("unexpected group suggestion: %q", out)
		}
	}
	unrelated := m.ok("", "brief", "--for", "project:kernel-opt")
	// The person's yes: three memberships, of one change.
	out := m.ok("", "group", "acme", "acme", "acme-cloud", "acme-desktop")
	token := memChange(out)
	if out != "acme: no group -> acme\nacme-cloud: no group -> acme\nacme-desktop: no group -> acme\nChanged 3 projects (change "+token+"). To take it back: om memory group --undo "+token+"\n" {
		t.Errorf("the yes printed %q", out)
	}
	members := memLines(m.ok("", "query", "knowledge", "topic=group"))
	for _, line := range members {
		if m.stored(line[0], "group_change") != `"`+token+`"` || m.stored(line[0], "author") != `"test-tool"` {
			t.Errorf("%s: %v", line[0], line)
		}
	}
	if len(members) != 3 || members[0][4] != "acme is in group acme." {
		t.Errorf("the memberships: %v", members)
	}
	// Members are data. Neither the common context nor another project gets them.
	brief := m.ok("", "brief", "--for", "project:acme-desktop")
	cloud := memIDs(m.ok("", "query", "knowledge", "project=acme-cloud", "topic=b,b2"))
	want := slices.Concat([]string{cloud[1], cloud[0]}, memIDs(m.ok("", "query", "knowledge", "project=acme", "topic=a")))
	_, data, ok := strings.Cut(brief, memFound)
	if !ok || !strings.HasPrefix(brief, "om memory: project acme-desktop (group acme, with acme, acme-cloud).\n"+memDecided+"- c: ") || !slices.Equal(memIDs(data), want) {
		t.Fatal(brief)
	}
	if strings.Contains(m.ok("", "brief"), "acme") || m.ok("", "brief", "--for", "project:kernel-opt") != unrelated {
		t.Fatal("group leaked")
	}
	// A project's query lists the conclusions its groups share after its own, but not another
	// member's membership; a project in no group gets only its own.
	topics := "topic=a,b,b2,c,tile"
	shared := slices.Concat(memIDs(m.ok("", "query", "knowledge", "project=acme-desktop", "topic=c")), memIDs(m.ok("", "query", "knowledge", "project=acme", "topic=a")), cloud)
	if got := memIDs(m.ok("", "query", "knowledge", "project=acme-desktop", topics)); len(got) != 4 || !slices.Equal(got, shared) {
		t.Errorf("acme-desktop's conclusions: %v, want %v", got, shared)
	}
	if lines := memLines(m.ok("", "query", "knowledge", "project=acme-desktop", "topic=group")); len(lines) != 1 || lines[0][4] != "acme-desktop is in group acme." {
		t.Errorf("acme-desktop's memberships: %v", lines)
	}
	if got := memLines(m.ok("", "query", "knowledge", "project=kernel-opt", topics)); len(got) != 1 || !strings.HasPrefix(got[0][3], "tile ") {
		t.Errorf("kernel-opt's conclusions: %v", got)
	}
	m.conclude("acme-admin", "d")
	if out := m.ok("", "brief", "--for", "project:acme-admin"); strings.Contains(out, memFound) || strings.Contains(out, "group acme") {
		t.Fatal("joined by prefix", out)
	}
	m.conclude("no-project", "private")
	m.refused("no-project cannot join a group", "", "group", "acme", "kernel-opt", "no-project")
	memPut(t, m.store, "no-project", "knowledge", "K-20260101T000000.000000Z-0000000f", "topic: \"group\"\nclaim: \"Old\"\nproject: \"no-project\"\nbasis: \"user_stated\"\ngroups: [\"acme\"]\n")
	if out := m.ok("", "brief", "--for", "project:acme-desktop"); out != brief {
		t.Fatal("old no-project membership leaked", out)
	}
	m.refused("no-project cannot join a group", "", "group", "acme", "kernel-opt", "no-project")
	if out := m.ok("", "groups"); !strings.Contains(out, "no-project") {
		t.Fatal(out)
	}
	out = m.ok("", "group", "alone", "no-project")
	if strings.Contains(out, "--undo") {
		t.Fatal("offered to restore a prohibited membership", out)
	}
	_, tail, _ := strings.Cut(out, "(change ")
	token, _, _ = strings.Cut(tail, ")")
	m.refused("no-project cannot join a group", "", "group", "--undo", token)
	// Shared conclusions follow the project's own even when they name the asked scope, and
	// leave out what waits for a yes there and a member's other groups.
	m.ok("", "group", "ops", "acme-cloud", "kernel-opt", "--also")
	m.in("acme-cloud")
	m.ok(memDoc(memConclusion, `topic: "bw"`, `gpu: "none"`, `project: "acme-cloud"`, `workload: "w"`), "propose")
	m.ok(memDoc(memConclusion, `topic: "pend"`, `basis: "inferred"`, `gpu: "none"`, `project: "acme-cloud"`), "propose")
	if got := memLines(m.ok("", "query", "knowledge", "project=acme-desktop", "workload=w", "topic=bw,c")); len(got) != 2 || !strings.HasPrefix(got[0][3], "c ") || !strings.HasPrefix(got[1][3], "bw ") {
		t.Errorf("acme-desktop's conclusions for w: %v", got)
	}
	if out := m.ok("", "query", "knowledge", "project=acme-desktop", "standing=pending"); out != "" || len(memLines(m.ok("", "query", "knowledge", "project=acme-cloud", "standing=pending"))) != 1 {
		t.Errorf("pending conclusions shared: %q", out)
	}
	if m.ok("", "query", "knowledge", "project=acme-desktop", "topic=tile") != "" || m.ok("", "query", "knowledge", "project=acme-desktop,acme,acme-cloud", "topic=tile") != "" ||
		len(memLines(m.ok("", "query", "knowledge", "project=acme-cloud", "topic=tile"))) != 1 {
		t.Error("a member's other group leaked")
	}
}

func TestMemoryGroupChanges(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	if out := m.ok("", "groups"); out != "om memory groups: no projects yet.\n" {
		t.Errorf("groups of an empty store printed %q", out)
	}
	for _, p := range []string{"admin-api", "admin-web", "ui-kit", "acme", "acme-admin", "acme-cloud", "acme-desktop", "shop-api", "shop-mobile", "shop-web",
		"blog", "dotfiles", "fib-1c2d3e4f", "notes-site", "pixel-farm", "splitter", "starfall", "stats-bot", "todo-cli", "voice-app"} {
		m.new(memDoc(memNote, `project: "`+p+`"`), "record")
	}
	m.ok("", "group", "admin", "admin-api", "admin-web", "ui-kit")
	m.ok("", "group", "storefront", "shop-api", "shop-mobile", "shop-web")
	if out := m.ok("", "group", "storefront", "ui-kit", "--also"); !strings.HasPrefix(out, "ui-kit: admin -> admin+storefront\nChanged 1 project (change ") {
		t.Errorf("--also printed %q", out)
	}
	m.ok("", "group", "acme", "acme", "acme-admin", "acme-cloud", "acme-desktop")
	if out := m.ok("", "groups"); out != `om memory groups: 20 projects, 3 groups
acme:       acme acme-admin acme-cloud acme-desktop
admin:      admin-api admin-web ui-kit+
storefront: shop-api shop-mobile shop-web ui-kit+
no group:   blog dotfiles fib-1c2d3e4f notes-site pixel-farm splitter starfall
            stats-bot todo-cli voice-app
+ in more than one group
` {
		t.Errorf("groups printed\n%s", out)
	}
	out := m.ok("", "group", "alone", "dotfiles", "--reason", "kept apart")
	token := memChange(out)
	if out != "dotfiles: no group -> alone\nChanged 1 project (change "+token+"). To take it back: om memory group --undo "+token+"\n" {
		t.Errorf("alone printed %q", out)
	}
	if out := m.ok("", "group", "admin", "admin-api", "ADMIN-WEB"); out != "Nothing to change: each project is there already.\n" {
		t.Errorf("a change of nothing printed %q", out)
	}
	if out := m.ok("", "groups", "--history"); !strings.HasPrefix(out, token[:4]+"-"+token[4:6]+"-"+token[6:8]+" test-tool "+token+": kept apart\n  dotfiles: no group -> alone\n") {
		t.Errorf("--history printed\n%s", out)
	}

	// What a change refuses, writing nothing.
	membership := memIDs(m.ok("", "query", "knowledge", "topic=group", "project=acme"))[0]
	for want, args := range map[string][]string{
		"acme-desktp is not a project here (did you mean acme-desktop?); om memory groups lists them":                       {"group", "acme", "acme-desktp"},
		"a group name is 1 to 32 of a-z, 0-9 and -, not starting with -: Acme Co is not one":                                {"group", "Acme Co", "blog"},
		"alone cannot name a group. To take projects out of their groups: om memory group alone PROJECT...":                 {"group", "Alone", "blog"},
		"group ac-me is close to the group acme: use that name, or run again with --new-name ac-me":                         {"group", "ac-me", "blog"},
		"--new-name holds a control character; a value is one line of plain text":                                           {"group", "x", "blog", "--new-name", "x\x01"},
		"no group change 20990101T000000.000000Z-00000000: om memory groups --history lists them":                           {"group", "--undo", "20990101T000000.000000Z-00000000"},
		membership + " says which groups acme is in; change it with om memory group GROUP|alone acme, on the person's word": {"mark", "archive", membership, "--author", "a", "--reason", "r"},
	} {
		m.refused(want, "", args...)
	}
	m.refused("topic group is kept by om memory group: on the person's word, run om memory group GROUP PROJECT...", memDoc(memConclusion, `topic: "group"`), "propose")
	m.ok("", "group", "ac-me", "blog", "--new-name", "ac-me")
	for range 8 { // close to two groups: the first by name, every time
		m.refused("group a-cme is close to the group ac-me: use that name, or run again with --new-name a-cme", "", "group", "a-cme", "blog")
	}
	for _, args := range [][]string{{"group", "x"}, {"group", "alone", "blog", "--also"}, {"group", "--undo", token, "blog"}, {"group", "--undo", token, "--also"}, {"groups", "x"}, {"groups", "--also"}} {
		if code, _, errs := m.run("", args...); code != 2 || !strings.HasPrefix(errs, "usage: ") {
			t.Errorf("om memory %q: exit %d, %q", args, code, errs)
		}
	}

	// Each change taken back gives the groups before it, and taking that back the groups after.
	state := func() []string {
		var claims []string
		for _, line := range memLines(m.ok("", "query", "knowledge", "topic=group")) {
			claims = append(claims, line[4])
		}
		slices.Sort(claims)
		return claims
	}
	projects := []string{"blog", "notes-site", "pixel-farm", "splitter", "starfall", "stats-bot"}
	r := rand.New(rand.NewPCG(3, 4))
	for i := range 60 {
		args := []string{"group", []string{"red", "green", "blue", "alone"}[r.IntN(4)]}
		for _, p := range projects {
			if r.IntN(3) == 0 {
				args = append(args, p)
			}
		}
		if len(args) == 2 {
			args = append(args, projects[r.IntN(len(projects))])
		}
		if args[1] != "alone" && r.IntN(2) == 0 {
			args = append(args, "--also")
		}
		before := state()
		out := m.ok("", args...)
		if strings.HasPrefix(out, "Nothing to change") {
			continue
		}
		after := state()
		undone := m.ok("", "group", "--undo", memChange(out))
		if got := state(); !slices.Equal(got, before) {
			t.Fatalf("change %d %q, taken back, left %v; before it %v", i, args, got, before)
		}
		m.ok("", "group", "--undo", memChange(undone))
		if got := state(); !slices.Equal(got, after) {
			t.Fatalf("change %d %q, taken back twice, left %v; after it %v", i, args, got, after)
		}
	}

	// A member folder that cannot be written stops the change part way; the same command again
	// finishes it. Windows keeps a folder writable whatever its mode.
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		for _, p := range []string{"p-one", "p-two", "p-three"} {
			m.new(memDoc(memNote, `project: "`+p+`"`), "record")
		}
		os.MkdirAll(filepath.Join(m.store, "p-two", "knowledge"), 0o500)
		code, out, errs := m.run("", "group", "trio", "p-one", "p-two", "p-three")
		token := memChange(errs)
		if code != 1 || out != "p-one: no group -> trio\n" || !strings.HasSuffix(errs, fmt.Sprintf(". 1 of 3 projects changed (change %s): run the same command again to finish, or om memory group --undo %s\n", token, token)) {
			t.Errorf("a change that fails part way: exit %d, %q, %q", code, out, errs)
		}
		// Cleanup cannot be undone if it would put no-project back in a group.
		memPut(t, m.store, "no-project", "knowledge", "K-20260101T000000.000000Z-0000000f",
			"topic: \"group\"\nproject: \"no-project\"\nbasis: \"user_stated\"\ngroups: [\"red\"]\n")
		code, _, errs = m.run("", "group", "alone", "no-project", "p-two")
		if code != 1 || !strings.Contains(errs, "1 of 2 projects changed") || strings.Contains(errs, "--undo") {
			t.Errorf("partial cleanup: exit %d, %q", code, errs)
		}
		os.Chmod(filepath.Join(m.store, "p-two", "knowledge"), 0o700)
		if out := m.ok("", "group", "trio", "p-one", "p-two", "p-three"); !strings.HasPrefix(out, "p-two: no group -> trio\np-three: no group -> trio\nChanged 2 projects") {
			t.Errorf("the same command again printed %q", out)
		}
	}

	// Two live memberships, as two computers may write: the newest counts, and the next change supersedes both.
	membershipOf := func(id, groups string) {
		memPut(t, m.store, "todo-cli", "knowledge", id, "topic: \"group\"\nclaim: \"todo-cli is in a group.\"\nbasis: \"user_stated\"\nproject: \"todo-cli\"\ngroups: "+groups+"\n")
	}
	membershipOf("K-20260101T000000.000000Z-00000001", `["red"]`)
	membershipOf("K-20260102T000000.000000Z-00000002", `["green"]`)
	for _, line := range strings.Split(m.ok("", "groups"), "\n") {
		if strings.HasPrefix(line, "green:") != strings.Contains(line, " todo-cli") {
			t.Errorf("with two memberships groups printed %q", line)
		}
	}
	if out := m.ok("", "group", "blue", "todo-cli"); !strings.HasPrefix(out, "todo-cli: green -> blue\n") {
		t.Errorf("the next change printed %q", out)
	}
	if lines := memLines(m.ok("", "query", "knowledge", "topic=group", "project=todo-cli")); len(lines) != 1 || lines[0][4] != "todo-cli is in group blue." {
		t.Errorf("after the next change: %v", lines)
	}

	// A membership with no project, as an older om accepts one, is a change of history like any other.
	memPut(t, m.store, "coding", "knowledge", "K-20991231T000000.000000Z-00000003",
		"topic: \"group\"\nclaim: \"In a group.\"\nbasis: \"user_stated\"\nauthor: \"a\"\ngroups: [\"red\"]\ngroup_change: \"20991231T000000.000000Z-00000003\"\nreason: \"r\"\n")
	if out := m.ok("", "groups", "--history"); !strings.HasPrefix(out, "2099-12-31 a 20991231T000000.000000Z-00000003: r\n  : no group -> red\n") {
		t.Errorf("--history with a membership of no project printed\n%s", out)
	}
}

// A membership a later om wrote, or changed, is one this om cannot tell: a change of its project
// is refused while it is the project's newest, as any write naming it, and writes nothing.
func TestMemoryGroupLaterOm(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	for _, p := range []string{"acme", "other", "blog", "dotfiles", "notes"} {
		m.new(memDoc(memNote, `project: "`+p+`"`), "record")
	}
	of := func(p string) string { // a query warns of the later om's files
		_, out, _ := m.run("", "query", "knowledge", "topic=group", "project="+p)
		return memIDs(out)[0]
	}
	retract := func(id, target string) {
		memPut(t, m.store, m.folderOf(target), "events", id, "type: \"retract\"\ntarget: \""+target+"\"\n")
	}
	later := func(id string) string {
		return id + " is from a later om, or was changed by one; this om writes nothing about it. The person can update Open Machine: " + memHow()
	}

	// A later om's event names acme's membership.
	undoRed := memChange(m.ok("", "group", "red", "acme", "other"))
	red := of("acme")
	retract("EV-20990101T000000.000000Z-00000001", red)
	for _, args := range [][]string{{"group", "blue", "acme", "--also"}, {"group", "blue", "acme"}, {"group", "alone", "acme"}, {"group", "blue", "other", "acme"}} {
		m.refused(later(red), "", args...)
	}

	// A later om wrote notes's newest membership.
	m.ok("", "group", "red", "notes")
	newest := "K-20990101T000000.000000Z-00000002"
	memPut(t, m.store, m.folderOf(of("notes")), "knowledge", newest, "topic: \"group\"\nclaim: \"notes is in group blue.\"\nbasis: \"agreed\"\nproject: \"notes\"\ngroups: [\"blue\"]\n")
	m.refused(later(newest), "", "group", "green", "notes")

	// Taking back a change that archived blog's first membership, changed since by a later om.
	first := memChange(m.ok("", "group", "green", "blog"))
	green := of("blog")
	undone := memChange(m.ok("", "group", "--undo", first))
	retract("EV-20990101T000000.000000Z-00000003", green)
	m.refused(later(green), "", "group", "--undo", undone)

	// An older membership a later om changed, under a newer live one, changes nothing.
	m.ok("", "group", "red", "dotfiles")
	old := of("dotfiles")
	m.ok("", "group", "blue", "dotfiles")
	retract("EV-20990101T000000.000000Z-00000004", old)
	if out := m.ok("", "group", "green", "dotfiles", "--also"); !strings.HasPrefix(out, "dotfiles: blue -> blue+green\n") {
		t.Errorf("a change over an older membership a later om changed printed %q", out)
	}

	// Taking back the change of acme and other leaves acme as it is.
	if out := m.ok("", "group", "--undo", undoRed); !strings.HasPrefix(out, "acme: changed since: left as it is\nother: red -> no group\nChanged 1 project") {
		t.Errorf("taking back the change of acme and other printed %q", out)
	}
}

func TestMemoryGroupSkipped(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	for _, p := range []string{"acme", "blog", "notes"} {
		m.new(memDoc(memNote, `project: "`+p+`"`), "record")
	}
	hides := func(path, p string) string {
		return path + " cannot be read by this om and may hold the groups of " + p + ": this om changes them only once it can read it"
	}

	// acme's membership is damaged, so this om cannot tell acme's groups: no change of them.
	m.ok("", "group", "red", "acme")
	_, out, _ := m.run("", "query", "knowledge", "topic=group", "project=acme")
	red := memIDs(out)[0]
	folder := m.folderOf(red)
	memPut(t, m.store, folder, "knowledge", red, "topic: \"group\"\nclaim: \"acme is in group red.\"\nbasis: \"user_stated\"\nproject: \"acme\"\ngroups: [\"red\"\n")
	damaged := filepath.Join(m.store, folder, "knowledge", red+".md")
	if _, _, errs := m.run("", "query", "knowledge", "topic=group"); !strings.HasPrefix(errs, "om: skipped "+damaged+": ") {
		t.Fatalf("the damaged membership: %q", errs)
	}
	for _, args := range [][]string{{"group", "blue", "acme", "--also"}, {"group", "blue", "acme"}, {"group", "alone", "acme"}, {"group", "blue", "blog", "acme"}} {
		m.refused(hides(damaged, "acme"), "", args...)
	}

	// A damaged file that names another project, or another topic, changes nothing.
	memPut(t, m.store, folder, "knowledge", "K-20260101T000000.000000Z-00000001", "topic: \"tile\"\nclaim: \"Tile 64.\nbasis: \"user_stated\"\nproject: \"blog\"\n")
	change := memChange(m.ok("", "group", "blue", "blog"))

	// One whose topic is cut short, and gives no project, may hold any project's membership.
	unread := filepath.Join(m.store, "misc", "knowledge", "K-20260101T000000.000000Z-00000002.md")
	memPut(t, m.store, "misc", "knowledge", "K-20260101T000000.000000Z-00000002", "topic: \"gro\n")
	m.refused(hides(unread, "notes"), "", "group", "blue", "notes")
	m.refused(hides(unread, "blog"), "", "group", "--undo", change)
	os.Remove(unread)

	// So may a knowledge folder this om cannot list.
	if os.Getuid() != 0 {
		closed := filepath.Join(m.store, "misc", "knowledge")
		reopen := memShut(t, closed)
		m.refused(hides(closed, "notes"), "", "group", "blue", "notes")
		reopen()
	}

	// A project whose membership may be damaged joins no group by its name.
	m.ok("", "group", "shop", "notes")
	memPut(t, m.store, "misc", "knowledge", "K-20260101T000000.000000Z-00000003", "topic: \"group\"\nproject: \"shop-cart\"\ngroups: [\n")
	if out := m.conclude("shop-cart", "x"); strings.Count(out, "\n") != 1 {
		t.Errorf("beside a damaged membership shop-cart's first write printed %q", out)
	}
	if out := m.conclude("shop-web", "x"); strings.Count(out, "\n") != 1 {
		t.Errorf("shop-web's first write printed %q", out)
	}

	// A second file in another project must not let a group change retire both.
	m = memHome(t)
	id := "K-20260101T000000.000000Z-00000003"
	for _, p := range []string{"alpha", "beta"} {
		memPut(t, m.store, p, "knowledge", id, "topic: \"group\"\nproject: \""+p+"\"\nbasis: \"user_stated\"\ngroups: [\"red\"]\n")
	}
	m.refused(id+" has more than one file. Resolve the duplicate before writing", "", "group", "alone", "alpha")
}

// A group's member counts in brief whatever the case its files spell it in, as a query finds it.
func TestMemoryGroupMemberCase(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.conclude("acme", "a")
	cloud := strings.Fields(m.conclude("acme-cloud", "b"))[0]
	older := "K-20260101T000000.000000Z-00000001"
	memPut(t, m.store, "coding", "knowledge", older, "topic: \"c\"\nclaim: \"Older.\"\nbasis: \"user_stated\"\nproject: \"Acme-Cloud\"\n")
	m.ok("", "group", "acme", "acme", "acme-cloud")
	m.in("acme")
	brief := m.ok("", "brief", "--for", "project:acme")
	var ids []string
	for _, line := range memLines(brief)[1:] {
		ids = append(ids, line[0])
	}
	if len(ids) < 5 || !slices.Equal(ids[3:5], []string{cloud, older}) {
		t.Errorf("brief in acme printed\n%s\nwant %s and %s after acme's own", brief, cloud, older)
	}
}
