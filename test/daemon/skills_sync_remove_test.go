package daemon

import (
	"os"
	"strings"
	"testing"
	"time"
)

// offers counts the reports of a machine, from the one numbered from on, that offer name.
func (c *stubCloud) offers(device, name string, from int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, r := range c.machine(device).reports[from:] {
		if e := r.entry("personal/" + name); e != nil && e.Offer != nil {
			count++
		}
	}
	return count
}

// answered is how many reports of a machine's the account answered.
func (c *stubCloud) answered(device string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.machine(device).reports)
}

// edit changes the machine's working copy of name in place.
func (m *skMachine) editCopy(name, body string) string {
	text := skMD(name, body)
	m.write(".openmachine/skills/personal/"+name+"/SKILL.md", text)
	return text
}

// TestSkillsStatusReachesTheLinks is acceptance 8's first sentence.
func TestSkillsStatusReachesTheLinks(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	version := n.shared("pdf", "# PDF\n")
	if !a.linked("pdf") || !b.has("pdf", version) || a.link(".openmachine/skills/.linked/pdf") == "" {
		t.Fatal("pdf is not linked on both machines")
	}

	n.cloud.disable("pdf", true)
	n.settle()
	for _, m := range []*skMachine{a, b} {
		if m.linked("pdf") || m.exists(".claude/skills/pdf") || m.exists(".openmachine/skills/.linked/pdf") || m.digest("pdf") != version {
			t.Fatalf("%s: a disabled skill stays linked, or is gone", m.id)
		}
		m.says("pdf", "pdf  off", "disabled in your account")
		// Offline too: a command's own reconciling keeps the links off.
		m.halt()
		m.ok("", "sync")
		if m.linked("pdf") {
			t.Fatalf("%s: om skill sync linked a skill the account disabled", m.id)
		}
		m.start()
	}
	n.cloud.disable("pdf", false)
	n.settle()
	if !a.linked("pdf") || !b.linked("pdf") || b.link(".openmachine/skills/.linked/pdf") == "" {
		t.Fatal("an enabled skill is not linked again")
	}

	// A key left out: its links, working copy and versions go.
	n.cloud.target("pdf", "dev_1")
	n.settle()
	if b.linked("pdf") || b.exists(".openmachine/skills/personal/pdf") || b.keeps("pdf", version) || b.lock().Skills["personal/pdf"] != nil || !a.has("pdf", version) {
		t.Fatalf("B after it was unticked:\n%s", b.tree())
	}
	// Removed in the Console.
	n.cloud.remove("pdf")
	n.settle()
	if a.linked("pdf") || a.exists(".openmachine/skills/personal/pdf") || a.lock().Skills["personal/pdf"] != nil {
		t.Fatalf("A after the skill was removed:\n%s", a.tree())
	}
}

// TestSkillsEditedCopiesAreKept is acceptance 8's edited copies.
func TestSkillsEditedCopiesAreKept(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	v1 := n.shared("pdf", "# PDF 1\n")

	t.Run("never replaced when the account version changes", func(t *testing.T) {
		edit := a.editCopy("pdf", "# PDF 1, edited on A\n")
		b.editCopy("pdf", "# PDF 2\n")
		v2 := b.update("pdf")
		n.settle()
		n.cloud.install("pdf", v2)
		n.settle()
		if a.digest("pdf") != v1 || a.read(".openmachine/skills/personal/pdf/SKILL.md") != edit || !a.linked("pdf") {
			t.Fatalf("A's edited copy was replaced:\n%s", a.tree())
		}
		a.says("pdf", "edited")
		if e := n.cloud.last("dev_1", "pdf"); e == nil || e.State != "edited" {
			t.Fatalf("A reported pdf as %+v", e)
		}
		if len(b.exports()) != 0 {
			t.Fatalf("A fetched %v for an edited copy", b.exports())
		}

		// rollback --to the version in use restores it, and the next pass installs the account's version.
		// The command leaves the lock's bytes as they were: the pass is the one that reconciles every 15 minutes.
		a.times.Local = 30 * time.Millisecond
		a.start()
		a.ok("", "rollback", "pdf", "--yes", "--to", short(v1))
		// The lock names the version before its working copy is in place.
		n.until("A to install the account's version", func() bool {
			return a.has("pdf", v2) && a.read(".openmachine/skills/personal/pdf/SKILL.md") == skMD("pdf", "# PDF 2\n")
		})
		a.times.Local = time.Hour
		a.start()
		n.settle()

		// update keeps the edit as A's own version, proposed, and the next pass leaves it.
		edit = a.editCopy("pdf", "# PDF 2, edited on A\n")
		b.editCopy("pdf", "# PDF 3\n")
		v3 := b.update("pdf")
		n.settle()
		n.cloud.install("pdf", v3)
		n.settle()
		if a.digest("pdf") != v2 || a.read(".openmachine/skills/personal/pdf/SKILL.md") != edit {
			t.Fatal("A's edited copy was replaced")
		}
		own := a.update("pdf")
		n.settle()
		if pin := a.entry("pdf").Pin; !a.has("pdf", own) || pin == nil || pin.Digest != own || n.cloud.proposedBy("pdf", "dev_1") != own || !b.has("pdf", v3) {
			t.Fatalf("A after it kept its edit:\n%s", a.read(".openmachine/skills.lock"))
		}
		n.cloud.disable("pdf", true)
		n.settle()
		n.cloud.disable("pdf", false)
		n.settle()
		if !a.has("pdf", own) || a.read(".openmachine/skills/personal/pdf/SKILL.md") != edit {
			t.Fatal("a later pass did not leave A's own version")
		}

		// Undo the edit and rollback over an edited copy keep the edit.
		edit = a.editCopy("pdf", "# PDF 2, edited on A twice\n")
		a.refused("pdf was edited here. Keep the edit with /x/bin/om skill update pdf, or drop it with /x/bin/om skill rollback pdf --to "+short(own)[:7]+".",
			"rollback", "pdf", "--yes", "--to", short(v1))
		n.cloud.undo("pdf", "dev_1")
		n.settle()
		if a.read(".openmachine/skills/personal/pdf/SKILL.md") != edit || a.pinned("pdf") != "" || !a.linked("pdf") {
			t.Fatalf("A's edit after Undo the edit:\n%s", a.tree())
		}
		a.says("pdf", "edited")
	})

	t.Run("unlinked and kept when the account leaves the key out", func(t *testing.T) {
		n := skNetwork(t)
		a, b := n.a, n.add("dev_2")
		v1 := n.shared("pdf", "# PDF 1\n")
		edit := b.editCopy("pdf", "# PDF 1, edited on B\n")
		n.cloud.target("pdf", "dev_1")
		n.settle()
		e := b.entry("pdf")
		if b.linked("pdf") || !e.Off || e.Cloud == nil || !e.Cloud.Removed || b.read(".openmachine/skills/personal/pdf/SKILL.md") != edit || b.digest("pdf") != v1 {
			t.Fatalf("B's edited copy after it was unticked:\n%s", b.tree())
		}
		b.says("pdf", "off", "edited, not in your account")
		// Not offered again, whatever passes.
		from := n.cloud.answered("dev_2")
		n.cloud.disable("pdf", true)
		n.settle()
		n.cloud.disable("pdf", false)
		b.start()
		n.settle()
		if e := n.cloud.last("dev_2", "pdf"); n.cloud.offers("dev_2", "pdf", from) != 0 || e == nil || e.State != "edited" || !e.Off {
			t.Fatalf("B offered a copy that is not in the account, or reported it as %+v", e)
		}

		// The Console wants it there again: it is offered, and joins, since its version is the account's.
		n.cloud.target("pdf", "*")
		n.settle()
		if e := b.entry("pdf"); e.Off || e.Cloud == nil || e.Cloud.Device != "dev_2" || !b.linked("pdf") || b.read(".openmachine/skills/personal/pdf/SKILL.md") != edit {
			t.Fatalf("B's edited copy after the Console wanted it there again:\n%s", b.tree())
		}

		// Removed from the account, then enabled on B: offered, and the account has it again.
		n.cloud.remove("pdf")
		n.settle()
		if e := b.entry("pdf"); !e.Off || e.Cloud == nil || !e.Cloud.Removed || a.lock().Skills["personal/pdf"] != nil {
			t.Fatalf("after the skill was removed:\n%s", b.tree())
		}
		b.ok("", "enable", "pdf")
		n.settle()
		if e := b.entry("pdf"); e.Off || e.Cloud == nil || e.Cloud.Device != "dev_2" || !b.linked("pdf") || n.cloud.accountVersion("pdf") != v1 {
			t.Fatalf("B after enable:\n%s", b.tree())
		}
	})

	t.Run("refused when the account has another skill of its name: off, in conflict", func(t *testing.T) {
		n := skNetwork(t)
		a, b := n.a, n.add("dev_2")
		n.shared("pdf", "# PDF 1\n")
		edit := b.editCopy("pdf", "# PDF 1, edited on B\n")
		n.cloud.remove("pdf")
		n.settle()
		if e := b.entry("pdf"); !e.Off || e.Cloud == nil || !e.Cloud.Removed {
			t.Fatalf("B's edited copy:\n%s", b.tree())
		}
		// Another skill of that name, from A, wanted on B too.
		other := a.added("pdf", "# Another PDF\n")
		n.settle()
		n.cloud.target("pdf", "*")
		n.settle()
		e := b.entry("pdf")
		if !e.Off || b.linked("pdf") || e.Cloud == nil || e.Cloud.Refused != "skill_name_taken" || b.read(".openmachine/skills/personal/pdf/SKILL.md") != edit || b.digest("pdf") == other {
			t.Fatalf("B's edited copy after the account's other pdf was wanted there:\n%s", b.tree())
		}
		b.says("pdf", "conflict: a skill named pdf from a folder on another machine is already here; remove it first")
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "conflict" || e.detail() != "null" {
			t.Fatalf("B reported pdf as %+v", e)
		}
		// Removed there, the account's skill arrives.
		b.ok("", "remove", "pdf", "--yes")
		n.settle()
		if !b.has("pdf", other) {
			t.Fatalf("B after it removed its copy:\n%s", b.tree())
		}
	})
}

// TestSkillsRemoveOnAMachine is acceptance 8's remove.
func TestSkillsRemoveOnAMachine(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	version := a.added("pdf", "# PDF\n")
	n.settle()

	// remove, then add before the next report: the skill stays on that machine.
	a.halt()
	a.ok("", "remove", "pdf", "--yes")
	if got := a.lock().Proposals; len(got) != 1 || got[0].Kind != "remove" {
		t.Fatalf("remove left the proposals %+v", got)
	}
	a.install(a.path("src/pdf"))
	if got := a.lock().Proposals; len(got) != 0 {
		t.Fatalf("add left the proposals %+v", got)
	}
	a.start()
	n.settle()
	if s := n.cloud.skill("pdf"); !a.has("pdf", version) || !s.wanted("dev_1") {
		t.Fatalf("A after remove, then add:\n%s", a.tree())
	}

	// remove on the last machine leaves the skill in the account.
	a.ok("", "remove", "pdf", "--yes")
	n.settle()
	if s := n.cloud.skill("pdf"); s.wanted("dev_1") || n.cloud.accountVersion("pdf") != version {
		t.Fatalf("the account after the last machine removed pdf: %+v", s)
	}
	if a.lock().Skills["personal/pdf"] != nil || a.linked("pdf") || len(a.lock().Proposals) != 0 {
		t.Fatalf("A after remove:\n%s", a.tree())
	}
	// It is not installed again by a later pass.
	n.cloud.disable("pdf", true)
	n.settle()
	if a.lock().Skills["personal/pdf"] != nil {
		t.Fatal("a removed skill came back")
	}
}

// TestSkillsStayStagedWhenUnticked is acceptance 8's "with every machine unticked it stays
// staged", and Undo that fetches the account version when the machine has none.
func TestSkillsStayStagedWhenUnticked(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	v1 := a.added("pdf", "# PDF 1\n")
	n.settle()
	n.cloud.target("pdf", "")
	n.settle()
	if a.linked("pdf") || a.lock().Skills["personal/pdf"] != nil || !a.staged("pdf", v1) {
		t.Fatalf("A with every machine unticked:\n%s", a.tree())
	}
	// A command's prune keeps what the account says to keep.
	stale := a.now
	a.now = a.now.AddDate(1, 0, 0)
	a.ok("", "sync")
	a.now = stale
	if !a.staged("pdf", v1) {
		t.Fatal("a command pruned the version the account says to keep")
	}

	// Ticked again, it installs from what A kept staged; B follows, from A.
	n.cloud.target("pdf", "*")
	b := n.add("dev_2")
	n.settle()
	if !a.has("pdf", v1) || !b.has("pdf", v1) {
		t.Fatalf("after it was ticked again A has %q, B has %q", a.digest("pdf"), b.digest("pdf"))
	}

	// Undo fetches the account version when A has none: A's own version is all it keeps.
	a.editCopy("pdf", "# PDF 2\n")
	v2 := a.update("pdf")
	n.settle()
	a.halt()
	for _, held := range []string{".versions/pdf/" + strings.TrimPrefix(v1, "sha256:"), ".staged/" + strings.TrimPrefix(v1, "sha256:")} {
		if err := os.RemoveAll(a.path(".openmachine/skills/personal/" + held)); err != nil {
			t.Fatal(err)
		}
	}
	a.start()
	n.settle()
	// A pinned entry fetches nothing.
	if a.pinned("pdf") != v2 || len(b.exports()) != 0 {
		t.Fatalf("A, pinned, fetched %v", b.exports())
	}
	n.cloud.undo("pdf", "dev_1")
	n.settle()
	if !a.has("pdf", v1) || a.pinned("pdf") != "" || len(b.exports()) != 1 || !a.keeps("pdf", v2) {
		t.Fatalf("A after Undo the edit, without the account's version: %v\n%s", b.exports(), a.tree())
	}
}
