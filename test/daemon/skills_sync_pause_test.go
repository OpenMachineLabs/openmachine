package daemon

import (
	"slices"
	"testing"
)

// TestSkillsFindingsFoundElsewherePause is acceptance 9: findings found on B that the
// approval lacks.
func TestSkillsFindingsFoundElsewherePause(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	v1 := n.shared("pdf", "# PDF 1\n")
	if !b.has("pdf", v1) {
		t.Fatal("B has no pdf")
	}
	// A version with a finding becomes the account's, approved as if nothing had been found in it.
	b.halt()
	v2 := a.updated("pdf", skFinding1)
	n.settle()
	n.cloud.install("pdf", v2)
	n.settle()
	if !a.has("pdf", v2) {
		t.Fatal("A did not install the version")
	}
	a.halt() // so that B's report is what pauses it
	n.cloud.do(func() { n.cloud.skills["personal/pdf"].approved["flags"] = []skFinding{} })

	b.start()
	n.settle()
	e := b.entry("pdf")
	if b.digest("pdf") != v1 || !b.staged("pdf", v2) || e.Found == nil || e.Found.Digest != v2 || len(e.Found.Flags) != 1 || e.Found.Flags[0].Rule != "pipe-to-shell" {
		t.Fatalf("B, whose checks find what the approval lacks:\n%s", b.tree())
	}
	var found bool
	n.cloud.set(func() {
		for _, r := range n.cloud.machine("dev_2").reports {
			if e := r.entry("personal/pdf"); e != nil && e.Found != nil && e.Found.Flags != nil {
				found = e.State == "review" && e.Found.Digest == v2 && len(*e.Found.Flags) == 1 && e.Found.Version != nil
			}
		}
	})
	if s := n.cloud.skill("pdf"); !found || len(s.paused) != 1 {
		t.Fatalf("B reported no found findings, or the account is not paused: %+v", s.paused)
	}
	// Paused: the links come off B, and off A once it is told.
	if b.linked("pdf") || !b.exists(".openmachine/skills/personal/pdf/SKILL.md") {
		t.Fatal("a paused skill stays linked on B")
	}
	b.says("pdf", "pdf  off", "paused until you review it in the Console", "its new version waits for review in the Console")
	a.start()
	n.settle()
	if a.linked("pdf") || a.digest("pdf") != v2 {
		t.Fatal("a paused skill stays linked on A")
	}
	// Not fetched again on the next pass.
	if got := a.exports(); !slices.Equal(got, []string{"pdf@" + v1, "pdf@" + v2}) {
		t.Fatalf("B fetched %v", got)
	}

	// Keep using: B installs it at the renewal that follows, from what it staged, and A links it again.
	n.cloud.keepUsing("pdf")
	n.settle()
	if e := b.entry("pdf"); !b.has("pdf", v2) || e.Found != nil || e.Approved == nil || len(e.Approved.Flags) != 1 {
		t.Fatalf("B after the findings were approved:\n%s", b.tree())
	}
	if !a.linked("pdf") || len(a.exports()) != 2 {
		t.Fatalf("A after the findings were approved: linked %v, exported %v", a.linked("pdf"), a.exports())
	}
}

// TestSkillsOnADeactivatedMachine is acceptance 9's deactivated machine.
func TestSkillsOnADeactivatedMachine(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	pdf, notes, paused := n.shared("pdf", "# PDF\n"), n.shared("notes", "# Notes\n"), n.shared("paused", "# Paused\n")
	if !b.has("pdf", pdf) || !b.has("notes", notes) || !b.has("paused", paused) {
		t.Fatal("B has no skills")
	}
	n.cloud.do(func() { n.cloud.machine("dev_2").deactivated = true })
	n.settle()
	if !b.linked("pdf") || !b.linked("notes") || b.lock().Account == nil || b.lock().Account.Active {
		t.Fatalf("a deactivated machine's skills:\n%s", b.read(".openmachine/skills.lock"))
	}
	b.says("pdf", "active", "this machine is deactivated")

	extra := a.added("extra", "# Extra\n")
	n.settle()
	n.cloud.target("extra", "*")
	n.cloud.disable("pdf", true)
	n.cloud.do(func() { n.cloud.skills["personal/paused"].paused = []skFinding{{Rule: "script", Path: "run.sh"}} })
	n.cloud.remove("notes")
	n.settle()
	// A disabled, a paused and a removed skill come off; nothing is fetched, installed or deleted.
	for _, name := range []string{"pdf", "notes", "paused"} {
		if b.linked(name) || !b.exists(".openmachine/skills/personal/"+name+"/SKILL.md") || b.digest(name) == "" {
			t.Errorf("%s on a deactivated machine: linked %v\n%s", name, b.linked(name), b.tree())
		}
	}
	if b.lock().Skills["personal/extra"] != nil || len(a.exports()) != 3 {
		t.Fatalf("a deactivated machine fetched or installed: %v", a.exports())
	}
	if e := b.entry("notes"); e.Cloud == nil || e.Cloud.Status != "disabled" || !b.keeps("notes", notes) {
		t.Fatalf("the removed skill on a deactivated machine: %+v", e.Cloud)
	}

	// Activated again, it follows the account.
	n.cloud.do(func() { n.cloud.machine("dev_2").deactivated = false })
	n.settle()
	if !b.has("extra", extra) || b.lock().Skills["personal/notes"] != nil || b.exists(".openmachine/skills/personal/notes") || b.linked("pdf") || !b.lock().Account.Active {
		t.Fatalf("B after it was activated again:\n%s", b.tree())
	}
}
