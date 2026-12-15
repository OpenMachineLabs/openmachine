package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// sent is how many reports the machine has sent, answered or not.
func (m *skMachine) sent() int { return len(m.n.cloud.attempts(m.id)) }

// gaps are the times between the machine's reports from the one numbered from on. A command
// writes the lock more than once, and a report that caught it between two is left out: the
// machine reports the lock as the command left it at once, and what is retried is that one.
func (m *skMachine) gaps(from int) []time.Duration {
	m.n.cloud.mu.Lock()
	sent := m.n.cloud.machine(m.id).sent
	m.n.cloud.mu.Unlock()
	at := m.n.cloud.attempts(m.id)
	for from+1 < len(at) && !bytes.Equal(sent[from], sent[from+1]) {
		from++
	}
	at = at[from:]
	var gaps []time.Duration
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, at[i].Sub(at[i-1]))
	}
	return gaps
}

// TestSkillsReportsAreRetried is acceptance 10's reports with no answer.
func TestSkillsReportsAreRetried(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	v1 := a.added("pdf", "# PDF 1\n")
	n.settle()

	t.Run("a proposal made while Cloud is unreachable reaches it once it is", func(t *testing.T) {
		n.cloud.set(func() { n.cloud.refusing = true })
		from := a.sent()
		v2 := a.updated("pdf", "# PDF 2\n")
		n.until("four reports with no answer", func() bool { return len(a.gaps(from)) >= 3 })
		// Again after 30 seconds, then 60, doubling: here 50 milliseconds, then 100, then 200.
		if gaps := a.gaps(from); gaps[0] < 45*time.Millisecond || gaps[1] < 95*time.Millisecond || gaps[2] < 190*time.Millisecond {
			t.Fatalf("the report was sent again after %v", gaps)
		}
		if got := a.lock().Proposals; len(got) != 1 || got[0].Digest != v2 || a.pinned("pdf") != v2 {
			t.Fatalf("A's proposal while Cloud is unreachable: %+v", got)
		}
		n.cloud.set(func() { n.cloud.refusing = false })
		n.until("the proposal to reach the account", func() bool { return n.cloud.proposedBy("pdf", "dev_1") == v2 })
		n.settle()
		if len(a.lock().Proposals) != 0 || n.cloud.accountVersion("pdf") != v1 {
			t.Fatal("the answered proposal stays")
		}
		// Up to 15 minutes: here 400 milliseconds.
		n.cloud.set(func() { n.cloud.refusing = true })
		from = a.sent()
		a.ok("", "disable", "pdf")
		n.until("six reports with no answer", func() bool { return len(a.gaps(from)) >= 5 })
		if gaps := a.gaps(from); gaps[4] > 700*time.Millisecond || gaps[4] < 380*time.Millisecond {
			t.Fatalf("the report was sent again after %v", gaps)
		}
		n.cloud.set(func() { n.cloud.refusing = false })
		n.until("the report to be answered", func() bool { e := n.cloud.last("dev_1", "pdf"); return e != nil && e.Off })
		n.settle()
	})

	t.Run("and so is one answered 409, 429 or a 5xx", func(t *testing.T) {
		n.cloud.set(func() { n.cloud.statuses = []int{503, 429, 409} })
		from := a.sent()
		a.ok("", "enable", "pdf")
		n.until("the report to be answered", func() bool { e := n.cloud.last("dev_1", "pdf"); return e != nil && !e.Off && a.sent() >= from+4 })
		// Three refusals and the answer; with a report left out, two of the three are retries.
		if gaps := a.gaps(from); len(gaps) < 2 || gaps[0] < 45*time.Millisecond || gaps[1] < 95*time.Millisecond || len(gaps) > 2 && gaps[2] < 190*time.Millisecond {
			t.Fatalf("the report was sent again after %v", gaps)
		}
		n.settle()
	})

	t.Run("at once on the next connection's first lease", func(t *testing.T) {
		a.times.Retry, a.times.RetryMax = time.Minute, time.Minute
		a.start()
		n.settle()
		n.cloud.set(func() { n.cloud.statuses = []int{500} })
		from := a.sent()
		a.ok("", "disable", "pdf")
		n.until("the report", func() bool { return a.sent() == from+1 })
		n.quiet(150*time.Millisecond, func() { a.frame(false) }) // a renewal is not a connection's first lease
		a.frame(true)
		n.until("the report again", func() bool { e := n.cloud.last("dev_1", "pdf"); return e != nil && e.Off })
		a.times = skTimes
		a.start()
		n.settle()
	})

	t.Run("but not after a 404, which changes nothing", func(t *testing.T) {
		n.cloud.set(func() { n.cloud.statuses = []int{404} })
		from := a.sent()
		a.ok("", "enable", "pdf")
		lock := a.read(".openmachine/skills.lock")
		n.until("the report", func() bool { return a.sent() == from+1 })
		n.quiet(300*time.Millisecond, func() { a.frame(false) })
		if a.read(".openmachine/skills.lock") != lock || !a.linked("pdf") {
			t.Fatal("a 404 changed the lock")
		}
		// The next pass that reports tries again.
		n.cloud.do(func() {})
		n.settle()
		if e := n.cloud.last("dev_1", "pdf"); e == nil || e.Off {
			t.Fatalf("after the 404 the account was told %+v", e)
		}
	})

	t.Run("a pass that comes before the report is answered does not drop it", func(t *testing.T) {
		// The account's change is not this machine's: its own report has not changed, so only the
		// report that is owed asks for it.
		answered := func() bool { e := n.cloud.last("dev_1", "pdf"); return e != nil && !e.Off && !a.linked("pdf") }
		n.cloud.set(func() { n.cloud.statuses = []int{500} })
		from := a.sent()
		n.cloud.disable("pdf", true)
		a.frame(false)
		n.until("the report", func() bool { return a.sent() == from+1 })
		// Its retry comes with no lease, and the next connection's first lease sends it.
		a.set(func() { a.leased = false })
		time.Sleep(4 * skTimes.Retry)
		if a.sent() != from+1 || !a.linked("pdf") {
			t.Fatalf("a machine with no lease reported: %d reports, linked %v", a.sent()-from, a.linked("pdf"))
		}
		a.set(func() { a.leased = true })
		a.frame(true)
		n.until("the account's change to reach A at its first lease", answered)
		n.cloud.disable("pdf", false)
		n.settle()

		// A pass every 15 minutes, here every 20 milliseconds, comes before the retry, which stays.
		a.times.Retry, a.times.RetryMax, a.times.Local = 300*time.Millisecond, 300*time.Millisecond, 20*time.Millisecond
		from = a.sent()
		a.start()
		n.until("A's first report to be answered", func() bool { return a.sent() > from && a.linked("pdf") && a.idle() })
		n.cloud.set(func() { n.cloud.statuses = []int{500} })
		from = a.sent()
		n.cloud.disable("pdf", true)
		a.frame(false)
		n.until("the report", func() bool { return a.sent() == from+1 })
		n.until("the account's change to reach A at the retry", answered)
		if gaps := a.gaps(from); len(gaps) != 1 || gaps[0] < 280*time.Millisecond {
			t.Fatalf("the report was sent again after %v", gaps)
		}
		n.cloud.disable("pdf", false)
		a.frame(false)
		n.until("A to link pdf", func() bool { return a.linked("pdf") })
		a.times = skTimes
		a.start()
		n.settle()
	})
}

// TestSkillsSyncOnlyOnAChange is acceptance 10's passes that send nothing.
func TestSkillsSyncOnlyOnAChange(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	// Leave room for a pass to finish between ticks, with two ticks in the quiet window.
	a.times.Local = 100 * time.Millisecond
	a.start()
	version := a.added("pdf", "# PDF\n")
	a.waitForReport("pdf", version)
	n.until("the offer to be answered", func() bool { return a.entry("pdf").Cloud != nil && a.idle() })

	// A renewal that leaves skills as it was, a reconnect and the 15-minute pass send nothing; a pass that
	// writes nothing starts no further pass.
	written, err := os.Stat(a.path(".openmachine/skills.lock"))
	if err != nil {
		t.Fatal(err)
	}
	n.quiet(250*time.Millisecond, func() {
		for range 3 {
			a.frame(false)
		}
		a.frame(true)
	})
	if now, _ := os.Stat(a.path(".openmachine/skills.lock")); !now.ModTime().Equal(written.ModTime()) {
		t.Fatal("a pass with nothing changed wrote the lock")
	}

	// A change to skills.lock sends one report.
	from := a.sent()
	a.ok("", "disable", "pdf")
	n.until("the disable report to be answered", func() bool {
		e := n.cloud.last(a.id, "pdf")
		return e != nil && e.Off && a.idle()
	})
	n.quiet(150*time.Millisecond, nil)
	if got := a.sent() - from; got != 1 {
		t.Fatalf("a change to skills.lock sent %d reports", got)
	}

	// The pass restores a link that was deleted, with nothing sent.
	a.ok("", "enable", "pdf")
	n.until("the enable report to be answered", func() bool {
		e := n.cloud.last(a.id, "pdf")
		return e != nil && !e.Off && a.idle()
	})
	n.quiet(150*time.Millisecond, func() {
		if err := os.Remove(a.path(".claude/skills/pdf")); err != nil {
			t.Fatal(err)
		}
		n.until("the link to be made again", func() bool { return a.linked("pdf") })
	})
}

// TestSkillsResultGoesAtOnce: a report that carries an import's result does not wait for the
// time between reports, here an hour; any other does.
func TestSkillsResultGoesAtOnce(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	a.halt()
	a.times.Between = time.Hour
	// The job is there when the machine starts, so its first report, which waits for none before it, gets it.
	id := n.cloud.ask("dev_1", map[string]any{"kind": "upload"}, []byte("SKILL.md"), []byte(skMD("single", "# One file\n")))
	a.start()
	a.frame(false)
	n.until("the import's result", func() bool { return n.cloud.result("dev_1", id) != nil })
	from := a.sent()
	a.added("pdf", "# PDF\n")
	time.Sleep(time.Second)
	if got := a.sent() - from; got != 0 {
		t.Fatalf("%d reports within a second of the result, with an hour between reports", got)
	}
}

// TestSkillsLockChangeIsReportedWithinFifteenSeconds runs a sync at the daemon's own times.
func TestSkillsLockChangeIsReportedWithinFifteenSeconds(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("waits for the daemon's 10-second look at skills.lock")
	}
	n := skNetwork(t)
	a := n.a
	a.times = daemon.SkillsTimes{}
	a.start()
	a.frame(true)
	// Let the first pass finish before editing the lock, so the next poll sees the change.
	n.until("the first pass to finish", func() bool { return a.sent() == 1 && a.idle() })
	start := time.Now()
	a.added("pdf", "# PDF\n")
	n.until("the account to have pdf", func() bool { return n.cloud.last("dev_1", "pdf") != nil })
	if took := time.Since(start); took > 15*time.Second {
		t.Fatalf("the change was reported after %v", took)
	}
	// And a second report no sooner than 6 seconds after the first.
	if at := n.cloud.attempts("dev_1"); len(at) != 2 || at[1].Sub(at[0]) < 6*time.Second {
		t.Fatalf("reports at %v", at)
	}
}

// TestSkillsDailyPass is acceptance 10's day's pass: here a day is 400 milliseconds.
func TestSkillsDailyPass(t *testing.T) {
	// Not parallel: it times requests, which other tests' load delays.
	n := skNetwork(t)
	a := n.a
	a.times.Day = 400 * time.Millisecond
	a.now = time.Now()
	a.start()
	a.added("pdf", "# PDF\n")
	n.settle()
	// With nothing changed, it reports once a day and makes no other request.
	from, requests := a.sent(), n.cloud.requests()
	n.until("three daily reports", func() bool { return a.sent() >= from+3 })
	if gaps := a.gaps(from); gaps[0] < 350*time.Millisecond || gaps[1] < 350*time.Millisecond || n.cloud.requests()-requests != a.sent()-from {
		t.Fatalf("daily reports came after %v, among %d requests", gaps, n.cloud.requests()-requests)
	}
	// Without a current lease at its minute, the pass runs at the next lease frame.
	a.set(func() { a.leased = false })
	time.Sleep(100 * time.Millisecond)
	n.quiet(600*time.Millisecond, nil)
	from = a.sent()
	a.set(func() { a.leased = true })
	a.frame(false)
	n.until("the day's report at the next lease frame", func() bool { return a.sent() > from })

	// A day's report with no answer is sent again on the backoff, not at each renewal.
	n.settle()
	n.cloud.set(func() { n.cloud.refusing = true })
	from = a.sent()
	n.until("the day's report with no answer", func() bool { return a.sent() > from })
	from = a.sent()
	for end := time.Now().Add(600 * time.Millisecond); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		a.frame(false)
	}
	// After 50, 100 and 200 milliseconds, and the next day's.
	if got := a.sent() - from; got > 6 {
		t.Fatalf("%d reports in 600 milliseconds of renewals while the day's report had no answer", got)
	}
}

// TestSkillsOffline is a machine set offline, whose Code connection stays: the account's change
// that a frame brings then reaches it once it is online again, and a renewal sends nothing
// meanwhile; a command run offline is reported then too.
func TestSkillsOffline(t *testing.T) {
	t.Parallel()
	t.Run("the account's change reaches it once online", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		version := a.added("pdf", "# PDF\n")
		n.settle()
		a.set(func() { a.offline = true })
		n.cloud.disable("pdf", true)
		n.quiet(150*time.Millisecond, func() {
			for range 3 {
				a.frame(false)
			}
		})
		if !a.has("pdf", version) {
			t.Fatal("a machine offline acted on the account's change")
		}
		a.set(func() { a.offline = false })
		a.frame(false)
		n.until("the account's change to reach A once it is online", func() bool { return !a.linked("pdf") })
	})

	t.Run("a pass before the next renewal reports what was owed", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		a.added("pdf", "# PDF\n")
		n.settle()
		a.times.Local = 30 * time.Millisecond // a pass that never settles
		a.start()
		a.frame(true)
		time.Sleep(200 * time.Millisecond)
		a.set(func() { a.offline = true })
		n.cloud.disable("pdf", true)
		a.frame(false)
		time.Sleep(100 * time.Millisecond) // the frame's pass, with no lease
		a.set(func() { a.offline = false })
		time.Sleep(100 * time.Millisecond) // the 15-minute pass, here every 30 milliseconds, with one
		a.frame(false)
		n.until("the account's change to reach A once it is online", func() bool { return !a.linked("pdf") })
	})

	t.Run("a command run offline is reported once online", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		a.added("pdf", "# PDF\n")
		n.settle()
		a.set(func() { a.offline = true })
		from := a.sent()
		a.ok("", "disable", "pdf")
		time.Sleep(100 * time.Millisecond) // the poll's pass, with no lease
		a.set(func() { a.offline = false })
		a.frame(false)
		n.until("A to report the command run offline", func() bool { return a.sent() > from })
	})
}

// TestSkillsCrossingACommand is acceptance 10's reply that crosses a local command, and the
// command that does not wait for a fetch.
func TestSkillsCrossingACommand(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	v1 := n.shared("pdf", "# PDF 1\n")
	if !b.has("pdf", v1) {
		t.Fatal("B has no pdf")
	}

	// B disables pdf after its report was sent and before the reply, which installs a version, is acted on.
	v2 := a.updated("pdf", "# PDF 2\n")
	a.waitForReport("pdf", v2)
	n.settle()
	crossed := false
	b.set(func() {
		b.posted = func(route string) {
			if route == "skills" && !crossed && n.cloud.accountVersion("pdf") == v2 {
				crossed = true
				b.ok("", "disable", "pdf")
			}
		}
	})
	n.cloud.install("pdf", v2)
	n.settle()
	if e := b.entry("pdf"); !crossed || !e.Off || b.linked("pdf") || b.digest("pdf") != v2 {
		t.Fatalf("B after a reply crossed its command (crossed %v):\n%s", crossed, b.read(".openmachine/skills.lock"))
	}
	b.set(func() { b.posted = nil })

	// A command run while the daemon fetches does not wait for it.
	notes := a.added("notes", "# Notes\n")
	a.waitForReport("notes", notes)
	n.settle()
	gate := make(chan struct{})
	a.set(func() { a.gate = gate })
	n.cloud.target("notes", "*")
	b.frame(false)
	n.until("B to ask A for notes", func() bool { return slices.Contains(a.exports(), "notes@"+notes) })
	done := make(chan string, 1)
	go func() {
		b.ok("", "list")
		b.ok("", "enable", "pdf")
		b.added("local", "# Local\n")
		done <- b.digest("local")
	}()
	select {
	case local := <-done:
		if local == "" || !b.linked("local") || !b.linked("pdf") || b.digest("notes") != "" {
			t.Fatalf("B's commands during a fetch:\n%s", b.read(".openmachine/skills.lock"))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a command waited for the daemon's fetch")
	}
	close(gate)
	a.set(func() { a.gate = nil })
	n.settle()
	if !b.has("notes", notes) || !b.linked("local") || b.entry("pdf").Off {
		t.Fatalf("B after the fetch:\n%s", b.read(".openmachine/skills.lock"))
	}

	// A command that crosses each of a pass's three reports is reported too, the last one by the next pass.
	n.settle()
	crossing := []string{"enable", "disable", "enable"}
	b.set(func() {
		b.posted = func(route string) {
			if route == "skills" && len(crossing) > 0 {
				b.ok("", crossing[0], "pdf")
				b.set(func() { crossing = crossing[1:] })
			}
		}
	})
	b.ok("", "disable", "pdf")
	n.until("three reports crossed by a command", func() bool {
		var left int
		b.set(func() { left = len(crossing) })
		return left == 0
	})
	b.set(func() { b.posted = nil })
	n.until("the last command's report", func() bool { e := n.cloud.last("dev_2", "pdf"); return e != nil && !e.Off })
}

// TestSkillsWaitOnBackoff is acceptance 10's holder that does not answer, the holder whose
// export exits 3, and what a cut reply left.
func TestSkillsWaitOnBackoff(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	version := n.shared("pdf", "# PDF\n")

	t.Run("a holder Online that does not answer", func(t *testing.T) {
		a.set(func() { a.mode = "silent" })
		b := n.add("dev_2")
		b.frame(true)
		n.until("B to wait for A", func() bool { e := n.cloud.last("dev_2", "pdf"); return e != nil && e.State == "waiting" })
		b.says("pdf", "waiting for mac-1")
		time.Sleep(150 * time.Millisecond)
		from := b.sent()
		a.set(func() { a.mode = "" })
		// No frame, and no change: the backoff alone.
		n.until("B to install pdf once A answers", func() bool { return b.has("pdf", version) })
		n.settle()
		if e := n.cloud.last("dev_2", "pdf"); e == nil || e.State != "installed" || b.sent() == from {
			t.Fatalf("B reported pdf as %+v", e)
		}
		b.halt()
		n.mu.Lock()
		n.machines = n.machines[:1]
		n.mu.Unlock()
		n.cloud.do(func() { delete(n.cloud.machines, "dev_2") })
	})

	t.Run("a holder whose export exits 3 is asked again on the next pass", func(t *testing.T) {
		// A's daemon is stopped and its kept version moved away: its export holds no copy.
		a.halt()
		kept, away := a.path(".openmachine/skills/personal/.versions/pdf"), a.path("away")
		if err := os.Rename(kept, away); err != nil {
			t.Fatal(err)
		}
		b := n.add("dev_2")
		b.frame(true)
		n.until("B to ask A", func() bool { return len(a.exports()) >= 2 })
		if b.digest("pdf") != "" {
			t.Fatal("B installed a version A does not hold")
		}
		if err := os.Rename(away, kept); err != nil {
			t.Fatal(err)
		}
		n.until("B to install pdf once A holds it", func() bool { return b.has("pdf", version) })
		a.start()
		n.settle()
	})

	t.Run("what a cut reply left arrives without a new trigger", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		versions := map[string]string{}
		for i := range 6 {
			name := fmt.Sprintf("skill-%d", i)
			versions[name] = a.added(name, fmt.Sprintf("# %d\n", i))
		}
		n.settle()
		n.cloud.set(func() {
			n.cloud.cut = 1
			for name := range versions {
				n.cloud.skills["personal/"+name].all = true
			}
			n.cloud.changed()
		})
		b := n.add("dev_2")
		b.frame(true)
		n.until("every skill to arrive on B", func() bool {
			for name, version := range versions {
				if !b.has(name, version) {
					return false
				}
			}
			return true
		})
	})
}

// TestSkillsSignedOut is acceptance 10's change made while signed out, with 12's sentences
// for it.
func TestSkillsSignedOut(t *testing.T) {
	t.Parallel()
	t.Run("a change made while signed out is reported at the first lease after signing in", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		pdf := a.added("pdf", "# PDF\n")
		n.settle()
		a.set(func() { a.signedIn = false })
		n.cloud.do(func() {})
		a.frame(true)
		n.until("A to note that it is signed out", func() bool {
			l := a.lock()
			return l.Account != nil && l.Account.Code != nil && *l.Account.Code == "signed_out"
		})
		a.says("pdf", "active", "not synced: this machine is signed out")
		var notes string
		n.quiet(150*time.Millisecond, func() { notes = a.added("notes", "# Notes\n") })
		if !a.has("pdf", pdf) || !a.has("notes", notes) {
			t.Fatal("signing out unlinked a skill")
		}
		a.set(func() { a.signedIn = true })
		a.frame(true)
		n.until("the account to have notes", func() bool { return n.cloud.last("dev_1", "notes") != nil })
		n.settle()
		if n.cloud.accountVersion("notes") != notes || a.lock().Account.Code != nil || strings.Contains(a.line("pdf"), "not synced") {
			t.Fatalf("A after signing in again:\n%s", a.read(".openmachine/skills.lock"))
		}
	})

	t.Run("a skill removed while signed out stays off that machine after signing in", func(t *testing.T) {
		n := skNetwork(t)
		a, b := n.a, n.add("dev_2")
		version := n.shared("pdf", "# PDF\n")
		if !b.has("pdf", version) {
			t.Fatal("B has no pdf")
		}
		b.set(func() { b.signedIn = false })
		b.frame(true)
		n.until("B to note that it is signed out", func() bool {
			l := b.lock()
			return l.Account != nil && l.Account.Code != nil && *l.Account.Code == "signed_out"
		})
		b.ok("", "remove", "pdf", "--yes")
		if got := b.lock().Proposals; len(got) != 1 || got[0].Kind != "remove" {
			t.Fatalf("remove while signed out left the proposals %+v", got)
		}
		b.set(func() { b.signedIn = true })
		b.frame(true)
		n.settle()
		if s := n.cloud.skill("pdf"); b.lock().Skills["personal/pdf"] != nil || b.linked("pdf") || s.wanted("dev_2") || !a.has("pdf", version) {
			t.Fatalf("B after signing in again:\n%s", b.tree())
		}
	})

	t.Run("Cloud not reached keeps the skills as they are", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		pdf := a.added("pdf", "# PDF\n")
		n.settle()
		a.set(func() { a.posts = func(string) error { return errors.New("no route to host") } })
		a.ok("", "disable", "pdf")
		a.ok("", "enable", "pdf")
		time.Sleep(100 * time.Millisecond)
		if !a.has("pdf", pdf) {
			t.Fatal("a skill came off while Cloud is not reached")
		}
	})
}

// TestSkillsSignedRequestsAreLimited is acceptance 10's 12 signed requests in any 60
// seconds: here in any 1.2 seconds.
func TestSkillsSignedRequestsAreLimited(t *testing.T) {
	// Not parallel: it times requests, which other tests' load delays.
	n := skNetwork(t)
	a := n.a
	a.times.Minute = 1200 * time.Millisecond
	a.start()
	version := a.added("pdf", "# PDF\n")
	n.until("the account to have pdf", func() bool { return n.cloud.last("dev_1", "pdf") != nil })
	var ids []string
	for range 20 {
		ids = append(ids, a.opens("pdf", version, "SKILL.md", ""))
	}
	// Reports go on meanwhile, and wait behind file answers.
	for i := range 5 {
		a.ok("", []string{"disable", "enable"}[i%2], "pdf")
		time.Sleep(30 * time.Millisecond)
	}
	n.until("every read to be answered", func() bool {
		return !slices.ContainsFunc(ids, func(id string) bool { return n.cloud.answer(id) == nil })
	})
	n.until("the last report", func() bool { e := n.cloud.last("dev_1", "pdf"); return e != nil && e.Off })
	var times []time.Time
	n.cloud.set(func() { times = slices.Clone(n.cloud.times) })
	if len(times) < 22 {
		t.Fatalf("%d signed requests, want a report, 20 answers and a report", len(times))
	}
	for i := range times {
		if j := i + 12; j < len(times) && times[j].Sub(times[i]) < a.times.Minute-50*time.Millisecond {
			t.Fatalf("13 signed requests within %v", times[j].Sub(times[i]))
		}
	}

	t.Run("the team space's requests count with the reports", func(t *testing.T) {
		n := skTeam(t)
		a, b := n.a, n.addTeam("dev_2")
		a.halt()
		names := map[string]string{}
		for i := range 12 {
			name := fmt.Sprintf("skill-%d", i)
			names[name] = a.added(name, fmt.Sprintf("# %d\n", i))
		}
		b.halt()
		since := time.Now()
		for _, m := range []*skMachine{a, b} {
			m.times.Minute = 1200 * time.Millisecond
			m.start()
		}
		n.until("the space to hold each", func() bool {
			return !slices.ContainsFunc(slices.Collect(maps.Keys(names)), func(name string) bool { return n.cloud.stored(name, names[name]) == nil })
		})
		n.cloud.do(func() {
			for _, s := range n.cloud.skills {
				s.all = true
			}
		})
		n.settle()
		for name, version := range names {
			if !b.has(name, version) {
				t.Fatalf("B did not install %s", name)
			}
		}
		for _, m := range []*skMachine{a, b} {
			var times []time.Time
			n.cloud.set(func() {
				times = slices.Clone(n.cloud.machine(m.id).at)
				for _, p := range n.cloud.machine(m.id).space {
					times = append(times, p.at)
				}
			})
			times = slices.DeleteFunc(times, func(at time.Time) bool { return at.Before(since) })
			slices.SortFunc(times, time.Time.Compare)
			if len(times) < 12 {
				t.Fatalf("%s made %d reports and requests to the space", m.id, len(times))
			}
			for i := range times {
				if j := i + 10; j < len(times) && times[j].Sub(times[i]) < m.times.Minute-50*time.Millisecond {
					t.Fatalf("%s made 11 reports and requests to the space within %v", m.id, times[j].Sub(times[i]))
				}
			}
		}
	})
}

// TestSkillsOverAHundred is acceptance 10's 101st entry.
func TestSkillsOverAHundred(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	a.halt()
	for i := range 101 {
		a.added(fmt.Sprintf("skill-%03d", i), fmt.Sprintf("# %d\n", i))
	}
	a.start()
	n.settle()
	var reported int
	n.cloud.set(func() { reported = len(n.cloud.machine("dev_1").last.Skills) })
	if reported != 100 || n.cloud.last("dev_1", "skill-100") != nil || n.cloud.last("dev_1", "skill-099") == nil {
		t.Fatalf("A reported %d entries", reported)
	}
	a.says("skill-100", "active", "not synced: over 100 skills on this machine")
	if strings.Contains(a.line("skill-099"), "not synced") || !a.linked("skill-100") {
		t.Fatalf("list says %q", a.line("skill-099"))
	}
}

// TestSkillsSendRule is the one rule a report goes by, where the account and the machine
// cross: what was answered is all it keeps, so news is never lost and nothing is sent again
// that was answered.
func TestSkillsSendRule(t *testing.T) {
	// Not parallel: it times requests, which other tests' load delays.
	t.Run("a cut report answered 404 is not sent again with nothing changed", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		n.cloud.set(func() { n.cloud.statuses = slices.Repeat([]int{404}, 1000) })
		// Five entries held for review: a report carries the findings of four, so it is cut.
		for i := range 5 {
			name := fmt.Sprintf("risky-%d", i)
			a.write("src/"+name+"/SKILL.md", skMD(name, skFinding1))
			a.ok("", "add", a.path("src/"+name))
		}
		time.Sleep(300 * time.Millisecond)
		n.quiet(500*time.Millisecond, nil)
	})

	t.Run("signing in again on the same connection reports", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		a.added("pdf", "# PDF\n")
		n.settle()
		a.set(func() { a.signedIn = false })
		a.frame(true)
		n.until("A to note that it is signed out", func() bool {
			l := a.lock()
			return l.Account != nil && l.Account.Code != nil && *l.Account.Code == "signed_out"
		})
		time.Sleep(100 * time.Millisecond) // a pass with nothing changed
		from := a.sent()
		a.set(func() { a.signedIn = true })
		a.frame(false) // a renewal, with the tag unchanged
		n.until("A to report once signed in", func() bool { return a.sent() > from })
	})

	t.Run("the account's change made while skills.lock cannot be read arrives", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		a.added("pdf", "# PDF\n")
		n.settle()
		saved := a.read(".openmachine/skills.lock")
		a.write(".openmachine/skills.lock", "not a lock")
		time.Sleep(100 * time.Millisecond) // the poll's pass, which cannot read it
		n.cloud.disable("pdf", true)
		a.frame(false)
		time.Sleep(100 * time.Millisecond) // the frame's pass, which cannot read it either
		a.write(".openmachine/skills.lock", saved)
		n.until("the account's change to reach A", func() bool { return !a.linked("pdf") })
	})

	t.Run("a holder that comes online while a report waits for its retry gives the version", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		version := n.shared("pdf", "# PDF\n")
		b := n.idle("dev_2")
		b.times.Retry, b.times.RetryMax = 3*time.Second, 3*time.Second
		a.set(func() { a.down = true })
		b.start()
		b.frame(true)
		n.until("B to wait for A", func() bool { e := n.cloud.last("dev_2", "pdf"); return e != nil && e.State == "waiting" })
		n.until("B to be idle", func() bool { return b.idle() })
		from := b.sent()
		n.cloud.set(func() { n.cloud.statuses = []int{500} })
		n.cloud.do(func() {})
		b.frame(false)
		n.until("B's report with no answer", func() bool { return b.sent() > from })
		a.set(func() { a.down = false })
		start := time.Now()
		b.presence("dev_1")
		n.until("B to install pdf", func() bool { return b.has("pdf", version) })
		if took := time.Since(start); took > time.Second {
			t.Fatalf("B installed pdf %v after A came online: it waited for the report's retry", took)
		}
	})

	t.Run("a report's retry does not wait as long as a holder's", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		n.shared("pdf", "# PDF\n")
		b := n.idle("dev_2")
		a.set(func() { a.down = true })
		b.start()
		b.frame(true)
		n.until("B to wait for A", func() bool { e := n.cloud.last("dev_2", "pdf"); return e != nil && e.State == "waiting" })
		time.Sleep(1500 * time.Millisecond) // the wait's backoff grows to its 400 milliseconds
		n.cloud.set(func() { n.cloud.statuses = []int{500} })
		from := b.sent()
		b.added("notes", "# Notes\n")
		n.until("B's report and its retry", func() bool { return b.sent() >= from+2 })
		// Again after 30 seconds: here 50 milliseconds, not the wait's 400.
		if at := n.cloud.attempts("dev_2"); at[from+1].Sub(at[from]) > 300*time.Millisecond {
			t.Fatalf("the report was sent again after %v", at[from+1].Sub(at[from]))
		}
	})
}
