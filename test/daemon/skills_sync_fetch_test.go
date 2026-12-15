package daemon

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// shared gives the account a skill A added, wanted on every machine, and returns its version.
func (n *skNet) shared(name, body string) string {
	n.t.Helper()
	version := n.a.added(name, body)
	n.a.waitForReport(name, version)
	n.settle()
	n.cloud.target(name, "*")
	n.settle()
	return version
}

// TestSkillsFetchChecksTheVersion is acceptance 2.
func TestSkillsFetchChecksTheVersion(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, c := n.a, n.add("dev_3")
	version := n.shared("pdf", "# PDF\n")
	other := a.added("other", "# Other\n")
	if !c.has("pdf", version) {
		t.Fatal("C did not install pdf")
	}

	// A gives another skill's files for it: B asks the next holder, C.
	a.set(func() { a.mode, a.wrong = "wrong", "other@"+other })
	b := n.add("dev_2")
	n.settle()
	if !b.has("pdf", version) {
		t.Fatalf("B did not install pdf from the next holder:\n%s", b.read(".openmachine/skills.lock"))
	}
	if got := a.exports(); !slices.Equal(got, []string{"pdf@" + version, "pdf@" + version}) {
		t.Fatalf("A was asked for %v", got)
	}
	if got := c.exports(); !slices.Equal(got, []string{"pdf@" + version}) {
		t.Fatalf("C was asked for %v", got)
	}

	// With A its only holder, a version A sends wrong is not installed, and A is not asked again on the next pass.
	n.cloud.target("other", "dev_1", "dev_2")
	a.set(func() { a.wrong = "pdf@" + version })
	n.settle()
	if b.digest("other") != "" || b.linked("other") {
		t.Fatal("B installed files whose ID is not the version's")
	}
	b.says("other", "failed: mac-1 sent something else.")
	if e := n.cloud.last("dev_2", "other"); e == nil || e.State != "failed" || !strings.Contains(e.detail(), `"code":"wrong_version"`) || !strings.Contains(e.detail(), `"holder":"dev_1"`) {
		t.Fatalf("B reported other as %+v", e)
	}
	asked := len(a.exports())
	n.cloud.disable("pdf", true) // any change: one more pass on each machine
	n.settle()
	a.set(func() { a.mode = "" })
	n.cloud.disable("pdf", false)
	n.settle()
	if len(a.exports()) != asked || b.digest("other") != "" {
		t.Fatalf("B asked A again within the day: %v", a.exports()[asked:])
	}
}

// forged is a tar of one file, the version's SKILL.md, whose path carries the line the
// version's ID has for its notes.txt: its lines hash to the ID asked for, though it holds
// other files than the version does.
func (m *skMachine) forged(spec string) []byte {
	name, digest, _ := strings.Cut(spec, "@")
	dir := ".openmachine/skills/personal/.versions/" + name + "/" + strings.TrimPrefix(digest, "sha256:") + "/"
	notes, skill := sha256.Sum256([]byte(m.read(dir+"notes.txt"))), []byte(m.read(dir+"SKILL.md"))
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name + "/SKILL.md\n644 " + hex.EncodeToString(notes[:]) + " notes.txt", Mode: 0o644, Size: int64(len(skill))})
	w.Write(skill)
	w.Close()
	return out.Bytes()
}

// TestSkillsFetchRefusesAForgedTar is acceptance 2's wrong ID for a tar whose paths would
// make its lines read as the version's: the next holder is tried.
func TestSkillsFetchRefusesAForgedTar(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, c := n.a, n.add("dev_3")
	a.write("src/pdf/SKILL.md", skMD("pdf", "# PDF\n"))
	a.write("src/pdf/notes.txt", "Notes\n")
	a.install(a.path("src/pdf"))
	version := a.digest("pdf")
	n.settle()
	n.cloud.target("pdf", "*")
	n.settle()
	if !c.has("pdf", version) {
		t.Fatal("C did not install pdf")
	}
	a.set(func() { a.mode = "forged" })
	b := n.add("dev_2")
	n.settle()
	if !b.has("pdf", version) || !slices.Contains(a.exports(), "pdf@"+version) || !slices.Equal(c.exports(), []string{"pdf@" + version}) {
		t.Fatalf("B did not install pdf from C after A's forged tar; C exported %v:\n%s", c.exports(), b.read(".openmachine/skills.lock"))
	}
	if b.read(".openmachine/skills/personal/pdf/notes.txt") != "Notes\n" {
		t.Fatalf("B's pdf:\n%s", b.tree())
	}
}

// TestSkillsWaitForAHolder is acceptance 3.
func TestSkillsWaitForAHolder(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	version := n.shared("pdf", "# PDF\n")

	t.Run("a holder offline is waited for, and its presence installs", func(t *testing.T) {
		a.set(func() { a.down = true })
		n.cloud.set(func() { n.cloud.machine("dev_1").offline = true })
		// B tries again only after a minute: what it installs on A's presence it reports at once.
		b := n.idle("dev_2")
		b.times.Retry, b.times.RetryMax = time.Minute, time.Minute
		b.start()
		n.settle()
		if b.digest("pdf") != "" {
			t.Fatal("B installed pdf with its holder offline")
		}
		b.says("pdf", "waiting for mac-1")
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "waiting" || e.detail() != `"dev_1"` {
			t.Fatalf("B reported pdf as %+v", e)
		}
		a.set(func() { a.down = false })
		n.cloud.set(func() { n.cloud.machine("dev_1").offline = false })
		b.presence("dev_3") // of a machine it does not wait for: nothing
		b.presence("dev_1")
		n.until("B to install pdf on A's presence", func() bool { return b.has("pdf", version) })
		n.until("the account to learn that B installed it", func() bool { e := n.cloud.last("dev_2", "pdf"); return e != nil && e.State == "installed" })
		b.times = skTimes
		b.start()

		t.Run("with two holders and one off, the other is used", func(t *testing.T) {
			a.set(func() { a.down = true })
			n.cloud.set(func() { n.cloud.machine("dev_1").offline = true })
			c := n.add("dev_3")
			n.settle()
			if !c.has("pdf", version) || !slices.Contains(b.exports(), "pdf@"+version) {
				t.Fatalf("C did not install pdf from B: B exported %v", b.exports())
			}
			a.set(func() { a.down = false })
			n.cloud.set(func() { n.cloud.machine("dev_1").offline = false })
		})
	})

	t.Run("a holder Connections does not let it reach", func(t *testing.T) {
		n := skNetwork(t)
		n.shared("pdf", "# PDF\n")
		b := n.idle("dev_2")
		b.cut["dev_1"] = true
		b.start()
		n.settle()
		if b.digest("pdf") != "" {
			t.Fatal("B installed pdf from a machine it cannot reach")
		}
		b.says("pdf", "waiting: Connections does not let this machine reach one that has it.")
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "waiting" || e.detail() != `"connections"` {
			t.Fatalf("B reported pdf as %+v", e)
		}
		if len(n.a.exports()) != 0 {
			t.Fatal("B dialed a machine its lease does not list")
		}
	})

	t.Run("a store deleted with the lock kept is failed, then fetched again", func(t *testing.T) {
		b := n.machines[1]
		if !b.has("pdf", version) {
			t.Fatal("B has no pdf")
		}
		a.halt()
		if err := os.RemoveAll(a.path(".openmachine/skills")); err != nil {
			t.Fatal(err)
		}
		a.says("pdf", "failed: its files are gone")
		a.start()
		n.settle()
		if !a.has("pdf", version) || !slices.Contains(b.exports(), "pdf@"+version) {
			t.Fatalf("A did not fetch pdf again from B:\n%s", a.read(".openmachine/skills.lock"))
		}
		var states []string
		n.cloud.set(func() {
			for _, r := range n.cloud.machine("dev_1").reports {
				if e := r.entry("personal/pdf"); e != nil {
					states = append(states, e.State)
				}
			}
		})
		if !slices.Contains(states, "failed") || states[len(states)-1] != "installed" {
			t.Fatalf("A reported pdf as %v, want failed and then installed", states)
		}
	})
}

// TestSkillsHoldersAnswer is acceptance 4.
func TestSkillsHoldersAnswer(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	version := n.shared("pdf", "# PDF\n")

	t.Run("a holder in Read only exports", func(t *testing.T) {
		// A's daemon is stopped, so that only the export touches its store, which it cannot write.
		a.halt()
		a.set(func() { a.mode = "read-only" })
		before := a.read(".openmachine/skills.lock")
		b := n.add("dev_2")
		n.settle()
		if !b.has("pdf", version) {
			t.Fatalf("B did not install pdf:\n%s", b.read(".openmachine/skills.lock"))
		}
		var access string
		for _, r := range a.records() {
			if r.Type == "connect" {
				access = r.Access
			}
		}
		if access != "read_only" || a.read(".openmachine/skills.lock") != before {
			t.Fatalf("A's connect was %q, and its lock changed: %v", access, a.read(".openmachine/skills.lock") != before)
		}
		a.start()
		n.settle()
	})

	t.Run("and a staged version too", func(t *testing.T) {
		// A, the only machine with it, is no longer wanted: it keeps the version staged, and serves it.
		b := n.machines[1]
		staged := a.added("notes", "# Notes\n")
		a.waitForReport("notes", staged)
		n.settle()
		b.halt()
		n.cloud.target("notes", "dev_2")
		n.settle()
		if a.exists(".openmachine/skills/personal/notes") || a.linked("notes") || !a.staged("notes", staged) {
			t.Fatalf("A did not keep notes staged:\n%s", a.tree())
		}
		if keep := a.lock().Keep; !slices.Equal(keep, []string{staged}) {
			t.Fatalf("A's lock keeps %v", keep)
		}
		b.start()
		n.settle()
		if !b.has("notes", staged) || !slices.Contains(a.exports(), "notes@"+staged) {
			t.Fatalf("B did not install notes from A's staged version; A exported %v", a.exports())
		}
	})

	for mode, want := range map[string][2]string{
		"old":     {"holder_old", "failed: Open Machine on mac-1 can't share skills yet."},
		"blocked": {"holder_blocked", "failed: A rule on mac-1 stopped it."},
	} {
		t.Run("a holder that answers as "+mode, func(t *testing.T) {
			n := skNetwork(t)
			n.shared("pdf", "# PDF\n")
			n.a.set(func() { n.a.mode = mode })
			b := n.add("dev_2")
			n.settle()
			if b.digest("pdf") != "" {
				t.Fatal("B installed pdf")
			}
			b.says("pdf", want[1])
			if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "failed" || !strings.Contains(e.detail(), `"code":"`+want[0]+`"`) {
				t.Fatalf("B reported pdf as %+v", e)
			}
		})
	}
}
