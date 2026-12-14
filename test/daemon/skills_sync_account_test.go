package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// revoked takes a device out of the account, as its revocation does: its rows go, and its
// ID from every target.
func (c *stubCloud) revoked(device string) {
	c.do(func() {
		delete(c.machines, device)
		delete(c.keys, device)
		for _, s := range c.skills {
			s.target = slices.DeleteFunc(s.target, func(d string) bool { return d == device })
			s.except = slices.DeleteFunc(s.except, func(d string) bool { return d == device })
			delete(s.proposed, device)
			delete(s.drop, device)
		}
	})
}

// answers are the results the account gave a machine's offers of name, in turn.
func (c *stubCloud) states(device, name string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var states []string
	for _, r := range c.machine(device).reports {
		if e := r.entry("personal/" + name); e != nil {
			states = append(states, e.State)
		}
	}
	return states
}

// recovered runs om skills recover on the machine as a person at a terminal who says yes to each.
func (m *skMachine) recovered() string {
	m.t.Helper()
	m.n.a.terminal = true
	defer func() { m.n.a.terminal = false }()
	return m.ok(strings.Repeat("y\n", 8), "recover")
}

// TestSkillsLifecycle is acceptance 11.
func TestSkillsLifecycle(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	pdf, notes := n.shared("pdf", "# PDF 1\n"), n.shared("notes", "# Notes\n")

	// Signing out keeps every skill linked; signing in again installs nothing again.
	b.set(func() { b.signedIn = false })
	b.frame(true)
	n.until("B to note that it is signed out", func() bool { l := b.lock(); return l.Account.Code != nil })
	if !b.has("pdf", pdf) || !b.has("notes", notes) {
		t.Fatal("signing out unlinked a skill")
	}
	exported, installed := len(a.exports()), b.entry("pdf").Versions[0].At
	b.set(func() { b.signedIn = true })
	b.frame(true)
	n.settle()
	if len(a.exports()) != exported || b.entry("pdf").Versions[0].At != installed || b.lock().Account.Code != nil || !b.has("pdf", pdf) {
		t.Fatal("signing in again installed a skill again")
	}

	// Under a new device ID the entries are offered and join, and a pinned version is offered again and answered review.
	b.editCopy("pdf", "# PDF 2, B's own\n")
	own := b.update("pdf")
	n.settle()
	if b.pinned("pdf") != own {
		t.Fatal("B has no own version")
	}
	n.cloud.revoked("dev_2")
	b = n.renamed(b, "dev_9")
	n.settle()
	if e := b.entry("notes"); e.Cloud == nil || e.Cloud.Device != "dev_9" || !b.has("notes", notes) || e.Pin != nil {
		t.Fatalf("notes under a new device ID:\n%s", b.read(".openmachine/skills.lock"))
	}
	e := b.entry("pdf")
	if e.Cloud == nil || e.Cloud.Device != "dev_9" || !b.has("pdf", own) || e.Pin == nil || e.Pin.Digest != own || e.Pin.Base == nil || *e.Pin.Base != pdf ||
		n.cloud.proposedBy("pdf", "dev_9") != own || n.cloud.accountVersion("pdf") != pdf {
		t.Fatalf("B's own version under a new device ID:\n%s", b.read(".openmachine/skills.lock"))
	}
	if b.lock().Account.Device != "dev_9" || len(a.exports()) != exported {
		t.Fatalf("B's account is %+v, and it fetched %v", b.lock().Account, a.exports()[exported:])
	}
	if states := n.cloud.states("dev_9", "pdf"); slices.Contains(states, "conflict") {
		t.Fatalf("an entry offered and confirmed was reported as %v", states)
	}

	// So is an own version entered by recover, after the lock was lost.
	b.halt()
	if err := os.Remove(b.path(".openmachine/skills.lock")); err != nil {
		t.Fatal(err)
	}
	b.start()
	n.quiet(150*time.Millisecond, func() { b.frame(true) }) // a lost lock with links left sends no report
	b.halt()
	b.recovered()
	if b.digest("pdf") != own || b.entry("pdf").Cloud != nil {
		t.Fatalf("recover entered:\n%s", b.read(".openmachine/skills.lock"))
	}
	n.cloud.revoked("dev_9")
	b = n.renamed(b, "dev_8")
	n.settle()
	if e := b.entry("pdf"); e.Cloud == nil || e.Cloud.Device != "dev_8" || e.Cloud.Refused != "" || !b.has("pdf", own) || e.Pin == nil || e.Pin.Digest != own ||
		n.cloud.proposedBy("pdf", "dev_8") != own || n.cloud.accountVersion("pdf") != pdf {
		t.Fatalf("an own version entered by recover:\n%s", b.read(".openmachine/skills.lock"))
	}
	// And a skill entered again at an account version joins the account's.
	if e := b.entry("notes"); e.Cloud == nil || e.Cloud.Device != "dev_8" || !b.has("notes", notes) || e.Pin != nil {
		t.Fatalf("notes entered by recover:\n%s", b.read(".openmachine/skills.lock"))
	}

	// Signed in to another person's account, the entries are offered there.
	n.cloud.do(func() {
		n.cloud.skills, n.cloud.machines = map[string]*scSkill{}, map[string]*scMachine{}
	})
	a.halt()
	b = n.renamed(b, "dev_7")
	n.settle()
	if s := n.cloud.skill("notes"); n.cloud.accountVersion("notes") != notes || !s.wanted("dev_7") || s.records[notes].Description != "Use when testing notes." {
		t.Fatalf("the other account's notes: %+v", s)
	}
	if n.cloud.accountVersion("pdf") != own || !b.has("pdf", own) || !b.has("notes", notes) || b.pinned("pdf") != "" {
		t.Fatalf("B in another person's account:\n%s", b.read(".openmachine/skills.lock"))
	}
}

// TestSkillsRefusedOffers is acceptance 12's refusals, as list says them.
func TestSkillsRefusedOffers(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	pdf := a.added("pdf", "# PDF\n")
	n.settle()

	t.Run("skill_limit", func(t *testing.T) {
		n.cloud.set(func() { n.cloud.limit = 1 })
		notes := a.added("notes", "# Notes\n")
		n.settle()
		if e := a.entry("notes"); !a.has("notes", notes) || e.Cloud == nil || e.Cloud.Refused != "skill_limit" || e.Cloud.Device != "" {
			t.Fatalf("A's refused skill:\n%s", a.read(".openmachine/skills.lock"))
		}
		a.says("notes", "active", "here only: your account has 100 skills")
		// Offered again only in the day's pass.
		from := n.cloud.answered("dev_1")
		n.cloud.set(func() { n.cloud.limit = 100 })
		n.cloud.do(func() {})
		n.settle()
		if n.cloud.offers("dev_1", "notes", from) != 0 {
			t.Fatal("a refused offer was sent again before the day's pass")
		}
		a.times.Day = 300 * time.Millisecond
		a.start()
		n.until("the day's pass to offer notes again", func() bool { return a.entry("notes").Cloud.Device == "dev_1" })
		a.times.Day = 0
		a.start()
		n.settle()
		if n.cloud.accountVersion("notes") != notes || strings.Contains(a.line("notes"), "here only") {
			t.Fatalf("after the day's pass list says %q", a.line("notes"))
		}
	})

	t.Run("skill_name_taken", func(t *testing.T) {
		// B has a pdf of its own, from another source; the account's is not wanted there.
		b := n.idle("dev_2")
		own := b.added("pdf", "# B's own PDF\n")
		b.start()
		n.settle()
		e := b.entry("pdf")
		if !b.has("pdf", own) || e.Cloud == nil || e.Cloud.Refused != "skill_name_taken" || n.cloud.accountVersion("pdf") != pdf {
			t.Fatalf("B's refused skill:\n%s", b.read(".openmachine/skills.lock"))
		}
		b.says("pdf", "active", "here only: your account has another skill named pdf")
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "installed" {
			t.Fatalf("B reported its pdf as %+v", e)
		}

		// Wanted there, the account's skill is a conflict with it, and replaces nothing.
		n.cloud.target("pdf", "*")
		n.settle()
		if !b.has("pdf", own) || b.read(".claude/skills/pdf/SKILL.md") != skMD("pdf", "# B's own PDF\n") || len(a.exports()) != 0 {
			t.Fatalf("the account's pdf replaced B's own:\n%s", b.read(".openmachine/skills.lock"))
		}
		b.says("pdf", "conflict: a skill named pdf from a folder on this machine is already here; remove it first")
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "conflict" || e.detail() != "null" {
			t.Fatalf("B reported its pdf as %+v", e)
		}
		// A's, offered and confirmed, was never one.
		if states := n.cloud.states("dev_1", "pdf"); slices.Contains(states, "conflict") {
			t.Fatalf("A reported pdf as %v", states)
		}
		// Removed there, the account's arrives.
		b.ok("", "remove", "pdf", "--yes")
		n.settle()
		if !b.has("pdf", pdf) {
			t.Fatalf("B after it removed its own pdf:\n%s", b.read(".openmachine/skills.lock"))
		}
	})
}

// TestSkillsLocksThatRefuseWrites is acceptance 12's locks and folders a pass leaves alone.
func TestSkillsLocksThatRefuseWrites(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	pdf := n.shared("pdf", "# PDF\n")

	t.Run("a lock that cannot be read sends no report", func(t *testing.T) {
		b.halt()
		lock := b.read(".openmachine/skills.lock")
		b.write(".openmachine/skills.lock", "{damaged")
		b.start()
		n.quiet(150*time.Millisecond, func() { b.frame(true) })
		if b.read(".openmachine/skills.lock") != "{damaged" || !b.linked("pdf") {
			t.Fatal("a pass wrote over a lock it cannot read")
		}
		b.halt()
		b.write(".openmachine/skills.lock", lock)
		b.start()
		n.settle()
	})

	t.Run("a key the reply returns for a folder not entered is not installed", func(t *testing.T) {
		c := n.idle("dev_3")
		c.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# Someone's folder\n"))
		c.start()
		n.settle()
		if c.lock().Skills["personal/pdf"] != nil || c.read(".openmachine/skills/personal/pdf/SKILL.md") != skMD("pdf", "# Someone's folder\n") || c.linked("pdf") {
			t.Fatalf("a folder not entered was replaced:\n%s", c.tree())
		}
		if _, out, _ := c.run("", "list"); !strings.Contains(out, "not entered") {
			t.Fatalf("list printed:\n%s", out)
		}
		c.halt()
		n.cloud.revoked("dev_3")
		n.mu.Lock()
		n.machines = n.machines[:2]
		n.mu.Unlock()
	})

	t.Run("with the lock and the store gone, the skills another machine holds come back", func(t *testing.T) {
		b.halt()
		if err := os.RemoveAll(b.path(".openmachine")); err != nil {
			t.Fatal(err)
		}
		exported := len(a.exports())
		b.start()
		n.settle()
		if !b.has("pdf", pdf) || len(a.exports()) != exported+1 || b.read(".claude/skills/pdf/SKILL.md") != skMD("pdf", "# PDF\n") {
			t.Fatalf("B after its lock and store were lost:\n%s", b.tree())
		}
	})

	t.Run("add of a folder holding a waiting entry's version installs as that entry", func(t *testing.T) {
		notes := n.shared("notes", "# Notes\n")
		if !b.has("notes", notes) {
			t.Fatal("B has no notes")
		}
		a.set(func() { a.down = true })
		n.cloud.set(func() { n.cloud.machine("dev_1").offline = true })
		b.set(func() { b.down = true })
		n.cloud.set(func() { n.cloud.machine("dev_2").offline = true })
		c := n.add("dev_3")
		n.settle()
		if c.digest("notes") != "" || !strings.Contains(c.line("notes"), "waiting for") {
			t.Fatalf("C lists notes as %q", c.line("notes"))
		}
		c.write("src/notes/SKILL.md", skMD("notes", "# Notes\n"))
		c.install(c.path("src/notes"))
		n.settle()
		if e := c.entry("notes"); !c.has("notes", notes) || e.Cloud == nil || e.Cloud.Device != "dev_3" || e.Pin != nil || e.Source["path"] != "" || e.Cloud.Waiting != "" {
			t.Fatalf("C after add of the waiting version:\n%s", c.read(".openmachine/skills.lock"))
		}
		if e := n.cloud.last("dev_3", "notes"); e == nil || e.State != "installed" || e.Offer != nil {
			t.Fatalf("C reported notes as %+v", e)
		}
	})
}

// TestSkillsRecoveredEntriesJoin is acceptance 12's entries recover enters again.
func TestSkillsRecoveredEntriesJoin(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	v := a.server()
	const repo, link = "github.com/example/skills", "https://github.com/example/skills/tree/main/skills/docs"
	v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs\n"))
	a.install(link)
	docs := a.digest("docs")
	n.settle()
	n.cloud.target("docs", "*")
	// One whose folder has findings, approved in the Console.
	a.write("src/risky/SKILL.md", skMD("risky", skFinding1))
	a.ok("", "add", a.path("src/risky"))
	n.settle()
	risky := a.entry("risky").Review.Digest
	a.says("risky", "waiting for review in the Console")
	n.cloud.install("risky", risky)
	n.settle()
	if !b.has("docs", docs) || !a.has("risky", risky) {
		t.Fatal("the machines have no docs, or no risky")
	}

	lose := func(m *skMachine) {
		t.Helper()
		m.halt()
		if err := os.Remove(m.path(".openmachine/skills.lock")); err != nil {
			t.Fatal(err)
		}
		m.recovered()
	}
	for _, m := range []*skMachine{a, b} {
		lose(m)
		if m.digest("docs") != docs || m.entry("docs").Cloud != nil {
			t.Fatalf("recover on %s entered:\n%s", m.id, m.read(".openmachine/skills.lock"))
		}
	}
	// A folder with findings is entered held for review. The account, which has no such skill, takes it to review.
	if e := a.entry("risky"); e.Digest != nil || e.Review == nil || e.Review.Digest != risky {
		t.Fatalf("recover entered risky as:\n%s", a.read(".openmachine/skills.lock"))
	}
	n.cloud.remove("risky")
	exported := len(a.exports()) + len(b.exports())
	a.start()
	b.start()
	n.settle()
	// After recover, a skill entered again at an account version joins the account's and takes its git source.
	e := b.entry("docs")
	if e.Cloud == nil || e.Cloud.Device != "dev_2" || e.Cloud.Refused != "" || !b.has("docs", docs) || e.Source["type"] != "git" ||
		e.Source["url"] != "https://github.com/example/skills" || e.Source["path"] != "skills/docs" || len(a.exports())+len(b.exports()) != exported {
		t.Fatalf("B's docs after recover:\n%s", b.read(".openmachine/skills.lock"))
	}
	waits := func() {
		t.Helper()
		if e := a.entry("risky"); e.Cloud == nil || e.Cloud.Device != "dev_1" || e.Cloud.Refused != "" || e.Digest != nil || e.Review == nil || e.Review.Digest != risky ||
			n.cloud.proposedBy("risky", "dev_1") != risky || n.cloud.accountVersion("risky") != "" || !a.linked("risky") {
			t.Fatalf("A's risky after recover:\n%s", a.read(".openmachine/skills.lock"))
		}
	}
	waits()
	// Still waiting for its first review and entered again by recover, it is the same skill to the account.
	lose(a)
	a.start()
	n.settle()
	waits()
	n.cloud.install("risky", risky)
	n.settle()
	if !a.has("risky", risky) || a.entry("risky").Review != nil {
		t.Fatalf("risky after Install:\n%s", a.read(".openmachine/skills.lock"))
	}
}
