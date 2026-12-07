package daemon

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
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
	return m.ok(memDoc(memConclusion, `topic: "`+topic+`"`, `gpu: "none"`), "propose")
}

// memChange is the change a group command printed, as --undo takes it.
func memChange(out string) string {
	_, token, _ := strings.Cut(out, "--undo ")
	return strings.TrimSpace(token)
}

func TestMemoryGroups(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	ask := "In your final message, ask the person once whether to keep their memory together as group acme; later projects named acme-… then join it by themselves."
	if out := m.conclude("acme", "a"); strings.Count(out, "\n") != 1 {
		t.Errorf("the first project printed %q", out)
	}
	if out := m.conclude("acme-cloud", "b"); !strings.HasSuffix(out, "\nacme-cloud's name starts like acme. "+ask+" For yes: om memory group acme acme acme-cloud; for no: om memory group alone acme-cloud\n") {
		t.Errorf("the first write in acme-cloud printed %q", out)
	}
	if out := m.conclude("acme-cloud", "b2"); strings.Count(out, "\n") != 1 {
		t.Errorf("a second write printed %q", out)
	}
	m.conclude("kernel-opt", "tile")
	unrelated := m.ok("", "brief")
	same := func(after string) {
		t.Helper()
		m.in("kernel-opt")
		if out := m.ok("", "brief"); out != unrelated {
			t.Errorf("after %s kernel-opt's brief is\n%s\nwas\n%s", after, out, unrelated)
		}
	}
	out := m.conclude("acme-desktop", "c")
	if !strings.HasSuffix(out, "\nacme-desktop's name starts like acme and acme-cloud. "+ask+" For yes: om memory group acme acme acme-cloud acme-desktop; for no: om memory group alone acme-desktop\n") {
		t.Errorf("the first write in acme-desktop printed %q", out)
	}
	desktop := strings.Fields(out)[0]

	// The person's yes: three memberships, of one change.
	out = m.ok("", "group", "acme", "acme", "acme-cloud", "acme-desktop")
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
	same("the yes")

	// Desktop's brief names its group, and lists its own under the first head, then the group's
	// under the second, never a membership.
	m.in("acme-desktop")
	brief := m.ok("", "brief")
	var ids []string
	for _, line := range memLines(brief)[1:] {
		ids = append(ids, line[0])
	}
	cloud := memIDs(m.ok("", "query", "knowledge", "project=acme-cloud", "topic=b,b2"))
	want := slices.Concat(memIDs(memDecided), []string{desktop}, memIDs(memFound), []string{cloud[1], cloud[0]}, memIDs(m.ok("", "query", "knowledge", "project=acme", "topic=a")))
	if !strings.HasPrefix(brief, "om memory: project acme-desktop (group acme, with acme, acme-cloud), this computer mac-1.\n") ||
		strings.Contains(brief, "\tgroup ") || len(ids) != 8 || !slices.Equal(ids[:6], want) {
		t.Errorf("brief in acme-desktop printed\n%s\nwant %v", brief, want)
	}

	// A later project named after the group joins it; one named by its path, never.
	if out := m.conclude("acme-admin", "d"); !strings.HasSuffix(out, "\nacme-admin joined group acme by its name. If it does not belong there, on the person's word: om memory group alone acme-admin\n") {
		t.Errorf("the first write in acme-admin printed %q", out)
	}
	same("a join")
	local := filepath.Join(m.home, "acme-local")
	m.repo(local, "")
	m.dir = local
	if out := m.ok(memDoc(memNote), "record"); strings.Count(out, "\n") != 2 {
		t.Errorf("a project named by its path printed %q", out)
	}
	// A join that cannot be written leaves the write, and says why on stderr.
	if os.Getuid() != 0 {
		os.MkdirAll(filepath.Join(m.store, "acme-x"), 0o700)
		os.Mkdir(filepath.Join(m.store, "acme-x", "knowledge"), 0o500)
		m.in("acme-x")
		code, out, errs := m.run(memDoc(memNote), "record")
		if code != 0 || strings.Count(out, "\n") != 2 || !strings.HasPrefix(errs, "om: cannot write ") || strings.Count(errs, "\n") != 1 {
			t.Errorf("a join that fails: exit %d, %q, %q", code, out, errs)
		}
		os.Chmod(filepath.Join(m.store, "acme-x", "knowledge"), 0o700)
	}

	// No hint where the other project of the name is this place's older one.
	audit := filepath.Join(m.home, "fish-speech-audit")
	m.repo(audit, "https://github.com/o/fish-speech.git")
	memPut(t, m.store, "coding", "records", "NOTE-20260101T000000.000000Z-00000001", "kind: \"note\"\ntitle: \"Older.\"\nproject: \"fish-speech-audit\"\n")
	m.dir = audit
	if out := m.ok(memDoc(memNote), "record"); strings.Count(out, "\n") != 2 {
		t.Errorf("in fish-speech-audit a first write printed %q", out)
	}

	// Projects named alike, some in a group: ask to add this one and those in none. One the
	// person kept alone is never asked about again.
	for _, p := range []string{"shop-api", "shop-web", "shop-mobile", "shop-old"} {
		m.conclude(p, "x")
	}
	m.ok("", "group", "storefront", "shop-api", "shop-web")
	m.ok("", "group", "alone", "shop-old")
	same("more changes")
	if out := m.conclude("shop-cart", "x"); !strings.HasSuffix(out, "\nshop-cart's name starts like shop-api and shop-web, of group storefront. In your final message, ask the person once whether to add shop-cart and shop-mobile to group storefront. For yes: om memory group storefront shop-cart shop-mobile; for no: om memory group alone shop-cart\n") {
		t.Errorf("the first write in shop-cart printed %q", out)
	}
	// Nothing when the projects named alike are in two groups.
	m.ok("", "group", "mobile", "shop-mobile")
	if out := m.conclude("shop-new", "x"); strings.Count(out, "\n") != 1 {
		t.Errorf("beside two groups shop-new printed %q", out)
	}
	// Nor for projects named global-…: global is never a group.
	m.conclude("global-api", "x")
	if out := m.conclude("global-web", "x"); strings.Count(out, "\n") != 1 {
		t.Errorf("beside global-api, global-web printed %q", out)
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
		"global holds what holds in every project; it is never grouped":                                                     {"group", "x", "global"},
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

	// A member folder that cannot be written stops the change part way; the same command again finishes it.
	if os.Getuid() != 0 {
		for _, p := range []string{"p-one", "p-two", "p-three"} {
			m.new(memDoc(memNote, `project: "`+p+`"`), "record")
		}
		os.MkdirAll(filepath.Join(m.store, "p-two", "knowledge"), 0o500)
		code, out, errs := m.run("", "group", "trio", "p-one", "p-two", "p-three")
		token := memChange(errs)
		if code != 1 || out != "p-one: no group -> trio\n" || !strings.HasSuffix(errs, fmt.Sprintf(". 1 of 3 projects changed (change %s): run the same command again to finish, or om memory group --undo %s\n", token, token)) {
			t.Errorf("a change that fails part way: exit %d, %q, %q", code, out, errs)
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
		os.Chmod(closed, 0)
		m.refused(hides(closed, "notes"), "", "group", "blue", "notes")
		os.Chmod(closed, 0o700)
	}

	// A project whose membership may be damaged joins no group by its name.
	m.ok("", "group", "shop", "notes")
	memPut(t, m.store, "misc", "knowledge", "K-20260101T000000.000000Z-00000003", "topic: \"group\"\nproject: \"shop-cart\"\ngroups: [\n")
	if out := m.conclude("shop-cart", "x"); strings.Count(out, "\n") != 1 {
		t.Errorf("beside a damaged membership shop-cart's first write printed %q", out)
	}
	if out := m.conclude("shop-web", "x"); !strings.Contains(out, "\nshop-web joined group shop by its name.") {
		t.Errorf("shop-web's first write printed %q", out)
	}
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
	brief := m.ok("", "brief")
	var ids []string
	for _, line := range memLines(brief)[1:] {
		ids = append(ids, line[0])
	}
	if len(ids) < 5 || !slices.Equal(ids[3:5], []string{cloud, older}) {
		t.Errorf("brief in acme printed\n%s\nwant %s and %s after acme's own", brief, cloud, older)
	}
}
