package daemon

// A team's machines get each version from the team space, never from each other, and send
// the space a version Cloud asks for; a person's machine does both for a copy of a team's
// skill and a version it shares.

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// teamed makes the machine a device of the team lab, as a team's lease says.
func (n *skNet) teamed(m *skMachine) *skMachine {
	m.set(func() { m.team, m.account = true, "lab" })
	n.cloud.set(func() { n.cloud.machine(m.id).team = true })
	return m
}

// skTeam returns a team's account with one machine, dev_1, signed in and synced once: a
// skill added on it later is the team's.
func skTeam(t *testing.T) *skNet {
	t.Helper()
	n := &skNet{t: t, cloud: newStubCloud(t)}
	n.a = n.addTeam("dev_1")
	return n
}

// addTeam gives the team one more machine, signed in and synced once.
func (n *skNet) addTeam(id string) *skMachine {
	n.t.Helper()
	m := n.teamed(n.idle(id))
	m.start()
	n.until(id+" to sync with the team", func() bool { return m.exists(".openmachine/skills.lock") && m.lock().Team == "lab" })
	return m
}

// posts are a machine's requests to a team space route, in turn.
func (c *stubCloud) posts(device, route string) []scPost {
	c.mu.Lock()
	defer c.mu.Unlock()
	var posts []scPost
	for _, p := range c.machine(device).space {
		if p.route == route {
			posts = append(posts, p)
		}
	}
	return posts
}

// stored is the team space's tar of a version of name, nil while it has none.
func (c *stubCloud) stored(name, digest string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.space["personal/"+name+" "+digest]
}

// put makes the files of tar the account's version of name, stored in the team space,
// approved with no findings and wanted on the machines named, and returns its ID.
func (c *stubCloud) put(name string, tar []byte, machines ...string) string {
	c.t.Helper()
	_, digest, err := scExport(tar)
	if err != nil {
		c.t.Fatal(err)
	}
	c.do(func() {
		s := &scSkill{key: "personal/" + name, version: &digest, change: 1, versions: []string{digest}, records: map[string]*scVersion{}, proposed: map[string]string{},
			drop: map[string]string{}, source: json.RawMessage(`{"type":"team"}`), approved: map[string]any{"via": "web", "by": "bella-chai", "at": "2026-12-03T08:15:00Z", "flags": []skFinding{}}}
		c.skills[s.key], c.space[s.key+" "+digest] = s, tar
		c.aim(s, machines)
	})
	return digest
}

// script sets what the next requests to a team space route are answered with.
func (c *stubCloud) script(route string, statuses ...int) {
	c.set(func() { c.says[route] = statuses })
}

// TestSkillsFromTheTeamSpace: a team's machine gets a version from the team space only, once
// it is stored there; what the space sends is checked as an export from a holder is.
func TestSkillsFromTheTeamSpace(t *testing.T) {
	t.Parallel()
	n := skTeam(t)
	a := n.a
	// B waits a minute before it asks the space again, unless the tag changes.
	b := n.teamed(n.idle("dev_2"))
	b.times.Retry, b.times.RetryMax = time.Minute, time.Minute
	b.start()
	n.cloud.script("skills/store", slices.Repeat([]int{503}, 1000)...)
	pdf := a.added("pdf", "# PDF\n")
	n.settle()
	n.cloud.target("pdf", "*")
	n.settle()

	if b.digest("pdf") != "" || b.exists(".openmachine/skills/personal/pdf") {
		t.Fatal("B installed pdf before the space had it")
	}
	b.says("pdf", "waiting: not in the team space yet")
	if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "waiting" || e.detail() != "null" {
		t.Fatalf("B reported pdf as %+v", e)
	}
	if out := b.ok("", "list"); strings.Contains(out, "team's machine") {
		t.Fatalf("list on a team's machine:\n%s", out)
	}
	asked := len(n.cloud.posts("dev_2", "skills/version"))
	if asked == 0 {
		t.Fatal("B did not ask the space")
	}
	// Frames of the same tag ask nothing again within B's waiting.
	for range 5 {
		b.frame(true)
		time.Sleep(20 * time.Millisecond)
	}
	n.settle()
	if got := len(n.cloud.posts("dev_2", "skills/version")); got != asked {
		t.Fatalf("B asked the space %d times more within its waiting", got-asked)
	}

	// A's store goes on its backoff; once it takes, the new tag has B ask again, and install.
	n.cloud.script("skills/store")
	n.until("A to store pdf", func() bool { return n.cloud.stored("pdf", pdf) != nil })
	n.settle()
	if !b.has("pdf", pdf) || b.read(".claude/skills/pdf/SKILL.md") != skMD("pdf", "# PDF\n") {
		t.Fatalf("B did not install pdf from the space:\n%s", b.tree())
	}
	if len(a.exports()) != 0 || len(b.exports()) != 0 {
		t.Fatalf("a team's machine dialed another: A exported %v, B %v", a.exports(), b.exports())
	}
	stores := n.cloud.posts("dev_1", "skills/store")
	for i := 1; i < len(stores); i++ {
		if gap := stores[i].at.Sub(stores[i-1].at); gap < a.times.Retry-10*time.Millisecond {
			t.Fatalf("A sent pdf again after %v, within its backoff", gap)
		}
	}
	if last := stores[len(stores)-1]; last.kind != "application/x-tar" || string(last.body) != a.ok("", "export", "pdf@"+pdf) {
		t.Fatalf("A sent %s of %d bytes, not what export prints", last.kind, len(last.body))
	}

	t.Run("a version the space sends wrong is failed, and asked for again a day later", func(t *testing.T) {
		a.write("src/notes/SKILL.md", skMD("notes", "# Notes\n"))
		a.write("src/notes/notes.txt", "Notes\n")
		a.install(a.path("src/notes"))
		notes := a.digest("notes")
		other := a.added("other", "# Other\n")
		n.settle()
		// The space gives other pdf's files, and notes a tar whose path makes its lines read as notes'.
		n.cloud.set(func() {
			n.cloud.space["personal/other "+other] = n.cloud.space["personal/pdf "+pdf]
			n.cloud.space["personal/notes "+notes] = a.forged("notes@" + notes)
		})
		n.cloud.target("other", "*")
		n.cloud.target("notes", "*")
		n.settle()
		for _, name := range []string{"other", "notes"} {
			if b.digest(name) != "" || b.exists(".openmachine/skills/personal/"+name) {
				t.Fatalf("B installed %s from a wrong tar", name)
			}
			b.says(name, "failed: the team space sent another version")
			if e := n.cloud.last("dev_2", name); e == nil || e.State != "failed" || !strings.Contains(e.detail(), `"code":"other"`) || !strings.Contains(e.detail(), `"holder":null`) {
				t.Fatalf("B reported %s as %+v", name, e)
			}
		}
		asked := len(n.cloud.posts("dev_2", "skills/version"))
		n.cloud.do(func() {})
		n.settle()
		if got := len(n.cloud.posts("dev_2", "skills/version")); got != asked {
			t.Fatalf("B asked the space %d times more within the day", got-asked)
		}
	})

	t.Run("a version the checks refuse reports their code", func(t *testing.T) {
		n.cloud.put("keys", skTar(t, false, skEntry{name: "keys/.env", text: "TOKEN=1\n"}, skEntry{name: "keys/SKILL.md", text: skMD("keys", "# Keys\n")}), "dev_2")
		n.settle()
		if b.exists(".openmachine/skills/personal/keys") {
			t.Fatal("B installed a version its checks refuse")
		}
		if e := n.cloud.last("dev_2", "keys"); e == nil || e.State != "failed" || !strings.Contains(e.detail(), `"code":"credential_file"`) {
			t.Fatalf("B reported keys as %+v", e)
		}
	})

	t.Run("a reply without a key's holders fetches nothing", func(t *testing.T) {
		// One key a reply gives holders: alpha, which the space has not stored, takes it.
		alpha := n.cloud.put("alpha", skTar(t, false, skEntry{name: "alpha/SKILL.md", text: skMD("alpha", "# Alpha\n")}), "dev_2")
		n.cloud.set(func() { delete(n.cloud.space, "personal/alpha "+alpha); n.cloud.cut = 1 })
		beta := n.cloud.put("beta", skTar(t, false, skEntry{name: "beta/SKILL.md", text: skMD("beta", "# Beta\n")}), "dev_2")
		n.settle()
		for _, p := range n.cloud.posts("dev_2", "skills/version") {
			if strings.Contains(string(p.body), beta) {
				t.Fatal("B asked for a version whose key had no holders")
			}
		}
		if b.digest("beta") != "" {
			t.Fatal("B installed beta")
		}
		n.cloud.do(func() { n.cloud.cut = 0 })
		n.settle()
		if !b.has("beta", beta) {
			t.Fatalf("B did not install beta once its reply had its holders:\n%s", b.tree())
		}
	})
}

// TestSkillsSentToTheTeamSpace: a machine sends the team space a version it is asked for,
// once, as export prints it, only from a copy it holds whole, before it fetches.
func TestSkillsSentToTheTeamSpace(t *testing.T) {
	t.Parallel()
	n := skTeam(t)
	a := n.a
	a.halt()
	// Long paths a tar names in a USTAR prefix and in a PAX record, and one not in ASCII.
	deep, wide := strings.Repeat("abcdefghi/", 19)+"notes.md", strings.Repeat("n", 197)+".md"
	dir := a.skill("src/pdf", deep, "deep\n", wide, "wide\n", "说明/笔记.md", "笔记\n")
	a.install(dir)
	pdf := a.digest("pdf")
	// Its copy edited before the send.
	notes := a.added("notes", "# Notes\n")
	a.editCopy("notes", "# Edited\n")
	a.start()
	n.settle()

	for name, digest := range map[string]string{"pdf": pdf, "notes": notes} {
		stored := n.cloud.stored(name, digest)
		if export := a.ok("", "export", name+"@"+digest); string(stored) != export || strings.Contains(export, "Edited") {
			t.Fatalf("the space holds %d bytes of %s, export prints %d", len(stored), name, len(export))
		}
	}
	sent := n.cloud.posts("dev_1", "skills/store")
	if len(sent) != 2 || sent[0].kind != "application/x-tar" || sent[1].kind != "application/x-tar" {
		t.Fatalf("A made %d stores, want one of each version", len(sent))
	}
	n.cloud.do(func() {})
	n.settle()
	if got := len(n.cloud.posts("dev_1", "skills/store")); got != 2 {
		t.Fatalf("A sent %d stores more after a new tag", got-2)
	}

	t.Run("a version not held whole is not sent", func(t *testing.T) {
		// Hold the first failure until the edit. Otherwise a retry can have
		// packed the intact version before the edit and arrive after it.
		edited := make(chan struct{})
		resume := sync.OnceFunc(func() { close(edited) })
		defer resume()
		a.set(func() {
			a.posted = func(route string) {
				if route == "skills/store" {
					<-edited
				}
			}
		})
		defer a.set(func() { a.posted = nil })
		n.cloud.script("skills/store", 503)
		broken := a.added("broken", "# Broken\n")
		tries := func() (count int) {
			for _, p := range n.cloud.posts("dev_1", "skills/store") {
				if _, digest, _ := scExport(p.body); digest == broken {
					count++
				}
			}
			return count
		}
		n.until("A to send the intact version", func() bool { return tries() == 1 })
		a.write(".openmachine/skills/personal/.versions/broken/"+strings.TrimPrefix(broken, "sha256:")+"/SKILL.md", skMD("broken", "# Damaged\n"))
		resume()
		time.Sleep(a.times.RetryMax)
		n.cloud.do(func() {})
		n.settle()
		if got := tries(); got != 1 || n.cloud.stored("broken", broken) != nil {
			t.Fatalf("A sent a version it does not hold whole %d times", got-1)
		}
	})

	t.Run("a staged version, before the pass's fetches", func(t *testing.T) {
		// A is no longer wanted for a version the space lacks: it keeps it staged, and sends it.
		n.cloud.script("skills/store", slices.Repeat([]int{503}, 1000)...)
		staged := a.added("staged", "# Staged\n")
		n.settle()
		n.cloud.target("staged", "dev_2")
		n.settle()
		if a.exists(".openmachine/skills/personal/staged") || !a.staged("staged", staged) {
			t.Fatalf("A did not keep staged:\n%s", a.tree())
		}
		// In one reply A is asked to send it and wanted for wide, which the space has.
		a.halt()
		wide := n.cloud.put("wide", skTar(t, false, skEntry{name: "wide/SKILL.md", text: skMD("wide", "# Wide\n")}), "dev_1")
		n.cloud.script("skills/store")
		from := len(n.cloud.posts("dev_1", "skills/store")) + len(n.cloud.posts("dev_1", "skills/version"))
		a.start()
		n.settle()
		if string(n.cloud.stored("staged", staged)) != a.ok("", "export", "staged@"+staged) || !a.has("wide", wide) {
			t.Fatalf("A did not send staged and install wide:\n%s", a.tree())
		}
		n.cloud.set(func() {
			var routes []string
			for _, p := range n.cloud.machine("dev_1").space[from:] {
				routes = append(routes, p.route)
			}
			if !slices.Equal(routes, []string{"skills/store", "skills/version"}) {
				t.Errorf("A's requests to the space in its pass: %v", routes)
			}
		})
	})

	t.Run("a store refused 400 is not sent again that day", func(t *testing.T) {
		n.cloud.script("skills/store", 400)
		refused := a.added("refused", "# Refused\n")
		n.settle()
		n.cloud.do(func() {})
		n.settle()
		var tries int
		for _, p := range n.cloud.posts("dev_1", "skills/store") {
			if _, digest, _ := scExport(p.body); digest == refused {
				tries++
			}
		}
		if tries != 1 || n.cloud.stored("refused", refused) != nil {
			t.Fatalf("A sent refused %d times", tries)
		}
	})
}

// TestSkillsJoiningATeam: a machine that joins a team keeps the skills it had to itself;
// what is added there after is the team's.
func TestSkillsJoiningATeam(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	pdf := a.added("pdf", "# PDF\n")
	n.settle() // Let the first sync record this version before proposing a change to it.
	// Keep a background pass from rewriting the lock between preview and confirmation.
	a.halt()
	a.write("src/held/SKILL.md", skMD("held", skFinding1))
	held := a.version(a.ok("", "add", a.path("src/held")))
	a.ok("", "add", a.path("src/held"), "--yes", "--version", held)
	a.write("src/pdf/SKILL.md", skMD("pdf", skFinding1))
	pdf2 := a.version(a.ok("", "add", a.path("src/pdf")))
	a.ok("", "add", a.path("src/pdf"), "--yes", "--version", pdf2)
	a.start()
	n.settle()
	a.says("held", "waiting for review in the Console")
	a.says("pdf", "active", "waiting for review in the Console")
	// Moved into a team: the same home, a device of the team's account. What the person's
	// account had staged here, an import say, goes unreported.
	a.halt()
	orphan := strings.Repeat("a", 64)
	previous := ".openmachine/skills/personal/.staged/" + orphan + "/orphan/SKILL.md"
	a.write(previous, skMD("orphan", "# Orphan\n"))
	pdf2Digest, heldDigest := a.lock().Skills["personal/pdf"].Review.Digest, a.lock().Skills["personal/held"].Review.Digest
	n.cloud = newStubCloud(t)
	b := n.teamed(n.registered(a, "dev_9"))
	// Before the team's first pass marks them, the Console reads none of them either.
	times := b.times
	b.times.Poll, b.times.Local = time.Hour, time.Hour
	b.start()
	for _, read := range [][2]string{{"pdf", pdf}, {"pdf", pdf2Digest}, {"held", heldDigest}} {
		if answer := b.asked(read[0], read[1], "SKILL.md", ""); answer["code"] != "not_held" || answer["files"] != nil {
			t.Fatalf("B's answer to a read of %s before its first pass: %v", read, answer)
		}
	}
	if b.lock().Team != "" {
		t.Fatalf("B passed before the reads:\n%s", b.tree())
	}
	b.halt()
	b.times = times
	b.times.Day = 300 * time.Millisecond
	b.set(func() { b.account = "" })
	read := n.cloud.requests() // the answers to those reads
	b.start()
	b.frame(true)
	n.until("the pass without an account", b.idle)
	if n.cloud.requests() != read {
		t.Fatal("reported before the team was known")
	}
	b.set(func() { b.account = "lab" })
	b.frame(true)
	n.until("two of B's daily passes", func() bool { return n.cloud.answered("dev_9") >= 3 })
	if n.cloud.offers("dev_9", "pdf", 0) != 0 || b.lock().Team != "lab" || !b.has("pdf", pdf) {
		t.Fatalf("B after joining:\n%s", b.tree())
	}
	// Reporting must not depend on deleting personal files. A leftover can also become
	// visible after the first report, including on a machine upgraded after joining.
	if !b.exists(previous) {
		t.Error("joining deleted a fresh staged version")
	}
	b.write(previous, skMD("orphan", "# Orphan\n"))
	// An upload of a skill of the same name is not shown against the one here before.
	upload, result := b.imported(map[string]any{"kind": "upload"}, []byte("pdf.zip"), skZip(t, skEntry{name: "pdf/SKILL.md", text: skMD("pdf", "# Another PDF\n")}))
	found := n.cloud.found("dev_9", upload, "pdf")
	if result["state"] != "ready" || found == nil || found.Changes != nil {
		t.Fatalf("B's upload of pdf: %v", result)
	}
	// The Console reads what the team imported, but not against the version here before.
	if answer := b.asked("pdf", found.Digest, "SKILL.md", pdf); first(t, answer) != skMD("pdf", "# Another PDF\n") || answer["files"].([]any)[0].(map[string]any)["before"] != nil {
		t.Fatalf("B's answer to a read of the upload: %v", answer)
	}
	// None of their names or versions reaches the team, from the first report on.
	private := []string{"personal/pdf", "personal/held", pdf[len("sha256:"):], held, pdf2, orphan}
	n.cloud.set(func() {
		reports := n.cloud.machine("dev_9").reports
		if !slices.ContainsFunc(reports, func(r *scReport) bool { return slices.Contains(r.Staged, found.Digest) }) {
			t.Error("the team's own import was not reported staged")
		}
		for _, sent := range n.cloud.machine("dev_9").sent {
			for _, word := range private {
				if strings.Contains(string(sent), word) {
					t.Errorf("B reported %s to the team:\n%s", word, sent)
				}
			}
		}
	})
	// Nor their files, to the Console's read or to the team space, though a Cloud that learned
	// their versions before asks for them; nor a kept version no entry names.
	stray := "sha256:" + skID("644", "SKILL.md", skMD("stray", "# Stray\n"))
	b.write(".openmachine/skills/personal/.versions/stray/"+stray[len("sha256:"):]+"/SKILL.md", skMD("stray", "# Stray\n"))
	for _, read := range [][2]string{{"pdf", pdf}, {"pdf", pdf2Digest}, {"held", heldDigest}, {"stray", stray}} {
		if answer := b.asked(read[0], read[1], "SKILL.md", ""); answer["code"] != "not_held" || answer["files"] != nil {
			t.Fatalf("B's answer to a read of %s: %v", read, answer)
		}
	}
	n.cloud.set(func() {
		n.cloud.machine("dev_9").stale = []string{"personal/pdf " + pdf, "personal/pdf " + pdf2Digest, "personal/held " + heldDigest, "personal/stray " + stray}
	})
	b.says("pdf", "active", "not synced: here before this machine joined the team")
	// Nobody reviews what the team is never offered.
	if line := b.line("held"); !strings.Contains(line, "  not synced: here before this machine joined the team  ") || strings.Contains(line, "review") {
		t.Fatalf("B lists held as %q", line)
	}
	if line := b.line("pdf"); strings.Contains(line, "review") {
		t.Fatalf("B lists pdf as %q", line)
	}
	b.times.Day = 0
	b.start()

	// What is added after joining is the team's, with findings too.
	notes := b.added("notes", "# Notes\n")
	b.write("src/risky/SKILL.md", skMD("risky", skFinding1))
	risky := b.version(b.ok("", "add", b.path("src/risky")))
	if out := b.ok("", "add", b.path("src/risky"), "--yes", "--version", risky); !strings.HasSuffix(out,
		"Not installed: a skill with findings is installed only after it is reviewed in the Console,\nunder Knowledge › Review. --yes does not apply to it.\n") {
		t.Fatalf("add of a skill with findings on a team's machine printed:\n%s", out)
	}
	n.settle()
	var proposed string
	n.cloud.set(func() { proposed = n.cloud.skills["personal/risky"].proposed["dev_9"] })
	if n.cloud.accountVersion("notes") != notes || proposed == "" {
		t.Fatalf("the team was not offered what B added:\n%s", b.read(".openmachine/skills.lock"))
	}
	b.says("risky", "waiting for review in the Console")
	for _, p := range n.cloud.posts("dev_9", "skills/store") {
		if name, digest, _ := scExport(p.body); name == "pdf" || name == "held" || name == "stray" {
			t.Fatalf("B sent the team space %s@%s", name, digest)
		}
	}
	if n.cloud.stored("notes", notes) == nil {
		t.Fatalf("B did not send the team space notes:\n%s", b.tree())
	}
	n.cloud.set(func() { n.cloud.machine("dev_9").stale = nil })
	// A read of the team's own skill is answered, but for what a version only here before was.
	if answer := b.asked("notes", notes, "SKILL.md", ""); first(t, answer) != skMD("notes", "# Notes\n") {
		t.Fatalf("B's answer to a read of notes: %v", answer)
	}
	if answer := b.asked("notes", notes, "SKILL.md", pdf); first(t, answer) != skMD("notes", "# Notes\n") || answer["files"].([]any)[0].(map[string]any)["before"] != nil {
		t.Fatalf("B's answer to a read of notes against pdf: %v", answer)
	}
	// With its lock gone, B answers no read, not even of the team's skill.
	if err := os.Rename(b.path(".openmachine/skills.lock"), b.path(".openmachine/skills.lock.aside")); err != nil {
		t.Fatal(err)
	}
	answer := b.asked("notes", notes, "SKILL.md", "")
	if err := os.Rename(b.path(".openmachine/skills.lock.aside"), b.path(".openmachine/skills.lock")); err != nil {
		t.Fatal(err)
	}
	if answer["code"] != "not_held" || answer["files"] != nil {
		t.Fatalf("B's answer to a read with no lock: %v", answer)
	}
	// What .staged holds is the team's only when the team's entries name it or B staged it for
	// the team: not a version here before that its skill stopped naming, as a rollback to the
	// version in use drops one waiting for review, nor one the person's account left, even
	// when the reply says to keep them.
	b.halt()
	left := "sha256:" + skID("644", "SKILL.md", skMD("left", "# Left\n"))
	b.write(".openmachine/skills/personal/.staged/"+left[len("sha256:"):]+"/left/SKILL.md", skMD("left", "# Left\n"))
	b.ok("", "rollback", "pdf", "--yes", "--to", pdf[len("sha256:"):len("sha256:")+7])
	if e := b.lock().Skills["personal/pdf"]; e.Review != nil || e.Cloud == nil || e.Cloud.Refused != "joined_team" || !b.exists(".openmachine/skills/personal/.staged/"+pdf2Digest[len("sha256:"):]+"/pdf/SKILL.md") {
		t.Fatalf("B's pdf after the rollback:\n%s", b.tree())
	}
	n.cloud.set(func() {
		m := n.cloud.machine("dev_9")
		m.stale = []string{"personal/pdf " + pdf2Digest, "personal/left " + left, "personal/pdf " + found.Digest}
		m.keep = []string{pdf2Digest, left}
	})
	b.start()
	n.until("B's store of the upload", func() bool {
		return slices.ContainsFunc(n.cloud.posts("dev_9", "skills/store"), func(p scPost) bool {
			name, digest, _ := scExport(p.body)
			return name == "pdf" && digest == found.Digest
		})
	})
	n.settle()
	n.cloud.set(func() { n.cloud.machine("dev_9").stale = nil })
	if l := b.lock(); !slices.Contains(l.Keep, pdf2Digest) || !slices.Contains(l.Keep, left) {
		t.Fatalf("B's keep after the reply: %v", l.Keep)
	}
	for _, read := range [][2]string{{"pdf", pdf2Digest}, {"left", left}} {
		if answer := b.asked(read[0], read[1], "SKILL.md", ""); answer["code"] != "not_held" || answer["files"] != nil {
			t.Fatalf("B's answer to a read of %s after the rollback: %v", read, answer)
		}
	}
	// What B staged for the team's upload it still gives, from a daemon started since.
	if answer := b.asked("pdf", found.Digest, "SKILL.md", ""); first(t, answer) != skMD("pdf", "# Another PDF\n") || !slices.Contains(b.lock().Staged, found.Digest) {
		t.Fatalf("B's answer to a read of the upload after a restart: %v", answer)
	}
	n.cloud.set(func() {
		if m := n.cloud.machine("dev_9"); slices.Contains(m.last.Staged, pdf2Digest) || slices.Contains(m.last.Staged, left) || !slices.Contains(m.last.Staged, found.Digest) {
			t.Errorf("B's report after the rollback lists staged %v", m.last.Staged)
		}
	})
	for _, p := range n.cloud.posts("dev_9", "skills/store") {
		if name, digest, _ := scExport(p.body); name == "left" || name == "pdf" && digest != found.Digest {
			t.Fatalf("B sent the team space %s@%s", name, digest)
		}
	}
	n.cloud.set(func() { n.cloud.machine("dev_9").keep = nil })

	// The team's own pdf: a conflict on B, until the team removes it.
	c := n.addTeam("dev_8")
	c.added("pdf", "# The team's PDF\n")
	n.settle()
	n.cloud.target("pdf", "*")
	n.settle()
	if e := n.cloud.last("dev_9", "pdf"); e == nil || e.State != "conflict" || e.Digest != nil || e.Own || e.Off || !scNull(e.Detail) || len(e.Held) != 0 ||
		e.Review != nil || e.Found != nil || e.Newer != nil || e.Offer != nil || !b.has("pdf", pdf) {
		t.Fatalf("B reported pdf as %+v:\n%s", e, b.tree())
	}
	n.cloud.set(func() {
		m := n.cloud.machine("dev_9")
		if last := string(m.sent[len(m.sent)-1]); strings.Contains(last, "personal/held") || strings.Contains(last, pdf[len("sha256:"):]) ||
			strings.Contains(last, held) || strings.Contains(last, pdf2) {
			t.Errorf("B's report with the conflict:\n%s", last)
		}
	})
	n.cloud.remove("pdf")
	n.settle()
	b.says("pdf", "not synced: here before this machine joined the team")

	// remove asks the team to take the machine off a skill.
	b.added("gone", "# Gone\n")
	n.settle()
	b.ok("", "remove", "gone", "--yes")
	n.settle()
	if n.cloud.skill("gone").wanted("dev_9") {
		t.Fatal("remove on a team's machine left it wanted")
	}

	// Signed in again to its team as a new device, it offers what it offered before.
	b = n.teamed(n.registered(b, "dev_7"))
	b.start()
	n.settle()
	if !n.cloud.skill("notes").wanted("dev_7") || n.cloud.offers("dev_7", "pdf", 0) != 0 || !b.has("notes", notes) {
		t.Fatalf("B as a new device:\n%s", b.read(".openmachine/skills.lock"))
	}
	// A command that changes it makes it the team's too.
	pdf = b.added("pdf", "# PDF 2\n")
	n.settle()
	if n.cloud.offers("dev_7", "pdf", 0) == 0 || n.cloud.accountVersion("pdf") != pdf {
		t.Fatalf("B after pdf changed:\n%s", b.read(".openmachine/skills.lock"))
	}

	t.Run("a lock recover wrote is not marked", func(t *testing.T) {
		b.halt()
		b.write(".openmachine/skills.lock", "{")
		b.recovered()
		b.start()
		n.settle()
		if e := b.entry("pdf"); e.Cloud == nil || e.Cloud.Device != "dev_7" || b.lock().Team != "lab" {
			t.Fatalf("B after recover:\n%s", b.read(".openmachine/skills.lock"))
		}
	})

	t.Run("a lock that lost its team keeps the team's skills", func(t *testing.T) {
		// As an om that knows no team writes it, with a version staged for the team it synced with.
		b.halt()
		if !b.staged("pdf", found.Digest) {
			t.Fatalf("B no longer stages the upload:\n%s", b.tree())
		}
		var l map[string]any
		if err := json.Unmarshal([]byte(b.read(".openmachine/skills.lock")), &l); err != nil {
			t.Fatal(err)
		}
		delete(l, "team")
		l["staged"] = []string{found.Digest}
		raw, _ := json.Marshal(l)
		b.write(".openmachine/skills.lock", string(raw))
		b.start()
		n.settle()
		if e := b.entry("pdf"); e.Cloud == nil || e.Cloud.Device != "dev_7" || e.Cloud.Refused != "" || b.lock().Team != "lab" {
			t.Fatalf("B after its lock lost its team:\n%s", b.read(".openmachine/skills.lock"))
		}
		// What the lock says B staged for a team is not kept when the lease's team is not the lock's.
		if l := b.lock(); len(l.Staged) != 0 {
			t.Fatalf("B's staged for the team after the change: %v", l.Staged)
		}
	})

	t.Run("a person's lease clears the team", func(t *testing.T) {
		p := n.registered(b, "dev_6")
		p.start()
		n.settle()
		if p.lock().Team != "" {
			t.Fatalf("a person's machine:\n%s", p.read(".openmachine/skills.lock"))
		}
	})
}

// TestSkillsAPersonAndTheTeamSpace: on a person's machine a copy of a team's skill comes from
// the team space, any other skill from holders; a version they share is sent, and kept for it.
func TestSkillsAPersonAndTheTeamSpace(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	pdf := a.added("pdf", "# PDF\n")
	n.settle()
	// pdf is a copy of the team's: its version comes from the space.
	export := a.ok("", "export", "pdf@"+pdf)
	n.cloud.set(func() {
		s := n.cloud.skills["personal/pdf"]
		s.copy, s.source = true, json.RawMessage(`{"type":"team"}`)
		n.cloud.space["personal/pdf "+pdf] = []byte(export)
	})
	b := n.add("dev_2")
	n.cloud.target("pdf", "*")
	n.settle()
	if !b.has("pdf", pdf) || len(a.exports()) != 0 || len(n.cloud.posts("dev_2", "skills/version")) != 1 {
		t.Fatalf("B did not get pdf from the space: A exported %v", a.exports())
	}
	b.says("pdf", "from your team")
	notes := a.added("notes", "# Notes\n")
	n.settle()
	n.cloud.target("notes", "*")
	n.settle()
	if !b.has("notes", notes) || !slices.Equal(a.exports(), []string{"notes@" + notes}) || len(n.cloud.posts("dev_2", "skills/version")) != 1 {
		t.Fatalf("B did not get notes from A: A exported %v", a.exports())
	}
	if len(n.cloud.posts("dev_1", "skills/store"))+len(n.cloud.posts("dev_2", "skills/store")) != 0 {
		t.Fatal("a person's machine sent the space a version it was not asked for")
	}

	t.Run("a shared version is sent once, kept past the ten last used", func(t *testing.T) {
		shared := a.digest("notes")
		n.cloud.target("notes", "dev_1")
		n.settle()
		n.cloud.script("skills/store", slices.Repeat([]int{503}, 1000)...)
		n.cloud.do(func() { n.cloud.shares["personal/notes"] = shared })
		n.settle()
		for i := range 11 {
			a.write("src/notes/SKILL.md", skMD("notes", strings.Repeat("#", i+2)+" Notes\n"))
			a.ok("", "update", "notes", "--yes", "--version", a.version(a.ok("", "update", "notes")))
		}
		n.settle()
		// The account moves on: only its keep holds the shared version now.
		n.cloud.install("notes", a.digest("notes"))
		n.settle()
		if !a.keeps("notes", shared) || !slices.Contains(a.lock().Keep, shared) {
			t.Fatalf("A did not keep the shared version:\n%s", a.tree())
		}
		export := a.ok("", "export", "notes@"+shared)
		n.cloud.script("skills/store")
		n.until("A to send the shared version", func() bool { return n.cloud.stored("notes", shared) != nil })
		n.settle()
		sent := len(n.cloud.posts("dev_1", "skills/store"))
		n.cloud.do(func() {})
		n.settle()
		if string(n.cloud.stored("notes", shared)) != export || len(n.cloud.posts("dev_1", "skills/store")) != sent {
			t.Fatal("A did not send what export prints, once")
		}
	})
}

// TestSkillsATeamReviewsWhatItsMachineAdds: Cloud answers a team's device's new skill with
// review and no version, one with no findings too; the machine keeps it installed and in use.
func TestSkillsATeamReviewsWhatItsMachineAdds(t *testing.T) {
	t.Parallel()
	n := skTeam(t)
	a := n.a
	n.cloud.set(func() { n.cloud.admin = false })
	notes := a.added("notes", "# Notes\n")
	n.settle()
	var proposed string
	n.cloud.set(func() { proposed = n.cloud.skills["personal/notes"].proposed["dev_1"] })
	if proposed != notes || n.cloud.accountVersion("notes") != "" || !a.has("notes", notes) {
		t.Fatalf("A after the team took notes for review:\n%s", a.read(".openmachine/skills.lock"))
	}
	if e := n.cloud.last("dev_1", "notes"); e == nil || e.State != "installed" {
		t.Fatalf("A reported notes as %+v", e)
	}
	a.says("notes", "notes  active  version "+strings.TrimPrefix(notes, "sha256:")[:7]+"  from a folder on this machine  approved on this machine ")

	// The admin approves it: it stays, and the space asks for it.
	n.cloud.install("notes", notes)
	n.settle()
	if n.cloud.stored("notes", notes) == nil || !a.has("notes", notes) {
		t.Fatalf("A after the team approved notes:\n%s", a.tree())
	}
}

// TestSkillsAnUpdatesBaseFromTheTeamSpace: an update import on a team's machine shows its
// changes against the team's version, which the machine gets from the team space when it
// does not hold it, never from another machine.
func TestSkillsAnUpdatesBaseFromTheTeamSpace(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.teamed(n.a)
	v, origin := n.hosted()
	n.until("A to sync with the team", func() bool { return a.exists(".openmachine/skills.lock") && a.lock().Team == "lab" })
	const repo = "git.example.com/team/skills.git"
	v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs 3\n"))
	first := n.cloud.put("docs", skTar(t, false, skEntry{name: "docs/SKILL.md", text: skMD("docs", "# Docs 1\n")}), "dev_1")
	n.settle()
	if !a.has("docs", first) {
		t.Fatalf("A did not install docs:\n%s", a.tree())
	}
	// A keeps its edited copy when the team's version moves on, so it does not hold that version.
	a.write(".openmachine/skills/personal/docs/SKILL.md", skMD("docs", "# Docs, edited\n"))
	second := skTar(t, false, skEntry{name: "docs/SKILL.md", text: skMD("docs", "# Docs 2\n")})
	_, base, err := scExport(second)
	if err != nil {
		t.Fatal(err)
	}
	n.cloud.do(func() {
		s := n.cloud.skills["personal/docs"]
		s.version, s.versions, s.change = &base, append(s.versions, base), s.change+1
		n.cloud.space["personal/docs "+base] = second
	})
	n.settle()
	asked := func() int {
		count := 0
		for _, p := range n.cloud.posts("dev_1", "skills/version") {
			if strings.Contains(string(p.body), base) {
				count++
			}
		}
		return count
	}
	if asked() != 0 || a.digest("docs") != first {
		t.Fatalf("A before the import: asked the space %d times\n%s", asked(), a.read(".openmachine/skills.lock"))
	}

	id, result := a.imported(map[string]any{"kind": "update", "key": "personal/docs",
		"source": map[string]any{"type": "git", "url": origin + "/git/" + repo, "ref": "main", "commit": nil, "path": "skills/docs"}})
	found := n.cloud.found("dev_1", id, "docs")
	if result["state"] != "ready" || found == nil || found.Changes == nil || found.Changes.Base == nil || *found.Changes.Base != base ||
		!slices.Equal(found.Changes.Changed, []string{"SKILL.md"}) {
		t.Fatalf("the update's result: %v", result)
	}
	if asked() != 1 || len(a.exports()) != 0 {
		t.Fatalf("A asked the space for the base %d times, and exported %v", asked(), a.exports())
	}
}
