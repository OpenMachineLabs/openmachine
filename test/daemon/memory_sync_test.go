package daemon

// Memory across machines: the machines of skills_sync_test.go, each with its memory sync
// started, reporting to the stub Cloud's memory route, which answers with the account's other
// machines whose memory and sync are on.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// memTimes are a memory sync's waits, shortened as skTimes are.
var memTimes = daemon.SkillsTimes{Between: time.Millisecond, Poll: 20 * time.Millisecond, Local: time.Hour, Retry: 50 * time.Millisecond,
	RetryMax: 400 * time.Millisecond, Minute: 40 * time.Millisecond, Export: 10 * time.Second}

var memHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// scMemory is what the memory route knows of a device.
type scMemory struct {
	at      []time.Time    // when each report came, answered or not
	reports []*scMemReport // each report it took
	want    map[string]any // the Console's change, until a report echoes it
	keep    bool           // the change stays in replies once echoed
	down    bool           // its reports get a 503
	blocked []string       // the names its replies say Connections keep it from
}

// An scMemReport is a device's memory report.
type scMemReport struct {
	Memory  string            `json:"memory"`
	Sync    bool              `json:"sync"`
	Removed bool              `json:"removed"`
	Digest  string            `json:"digest"`
	Pulled  map[string]string `json:"pulled"`
	Failed  map[string]string `json:"failed"`
	Applied *string           `json:"applied"`
}

// scMemoryCheck reads a memory report as the route does, refusing what it refuses.
func scMemoryCheck(raw []byte) (*scMemReport, error) {
	f, err := scFields(raw, []string{"v", "memory", "sync", "removed", "digest", "pulled", "failed", "applied"})
	if err != nil {
		return nil, err
	}
	var r scMemReport
	if string(f["v"]) != "1" || json.Unmarshal(raw, &r) != nil || !slices.Contains([]string{"on", "off", "none"}, r.Memory) || !memHex.MatchString(r.Digest) ||
		r.Pulled == nil || r.Failed == nil || len(r.Pulled) > 20 || len(r.Failed) > 20 {
		return nil, fmt.Errorf("not a memory report: %s", raw)
	}
	for device, digest := range r.Pulled {
		if !scDevice.MatchString(device) || !memHex.MatchString(digest) {
			return nil, fmt.Errorf("not a digest pulled: %s", raw)
		}
	}
	for device, code := range r.Failed {
		if !scDevice.MatchString(device) || !slices.Contains([]string{"blocked", "old", "unreachable", "other"}, code) {
			return nil, fmt.Errorf("not a failure: %s", raw)
		}
	}
	return &r, nil
}

// memoryReport takes a device's memory report and answers it, with the tag read before it. Its
// peers are the account's other machines whose last report has memory and sync on, in the
// order of their IDs; a report that changes what they see sets a new tag, and no frame says so.
func (c *stubCloud) memoryReport(w http.ResponseWriter, device string, m *scMachine, body []byte) {
	if c.refusing {
		panic(http.ErrAbortHandler)
	}
	if len(c.statuses) > 0 {
		status := c.statuses[0]
		if c.statuses = c.statuses[1:]; status != 0 {
			c.refuse(w, status, map[int]string{404: "not_found", 409: "memory_changed", 429: "rate_limited"}[status])
			return
		}
	}
	if m.memory.down {
		c.refuse(w, 503, "unavailable")
		return
	}
	r, err := scMemoryCheck(body)
	if err != nil {
		c.t.Errorf("a report the route refuses: %v", err)
		c.refuse(w, 400, "invalid_fields")
		return
	}
	tag := c.memTag
	shown := func(r *scMemReport) string { return fmt.Sprint(r.Memory, r.Sync, r.Digest) }
	if last := m.memory.last(); last == nil || shown(last) != shown(r) {
		c.memChanged()
	}
	m.memory.reports = append(m.memory.reports, r)
	if want := m.memory.want; want != nil && r.Applied != nil && *r.Applied == want["id"] && !m.memory.keep {
		m.memory.want = nil
	}
	peers := []map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(c.machines)) {
		if o := c.machines[id]; id != device && !o.team && o.memory.last() != nil && o.memory.last().Memory == "on" && o.memory.last().Sync {
			peers = append(peers, map[string]string{"device": id, "digest": o.memory.last().Digest})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"v": 1, "tag": tag, "peers": peers, "blocked": m.memory.blocked, "want": m.memory.want})
}

func (m *scMemory) last() *scMemReport {
	if len(m.reports) == 0 {
		return nil
	}
	return m.reports[len(m.reports)-1]
}

// memChanged sets a new memory tag, under c.mu.
func (c *stubCloud) memChanged() {
	c.memTags++
	c.memTag = fmt.Sprintf("memory-%d", c.memTags)
}

// memoryTag is the account's memory tag, as a lease or renewed frame carries it.
func (c *stubCloud) memoryTag() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.memTag
}

// memReports are the memory reports of a device the route took, and memLast its last one,
// an empty one before any.
func (c *stubCloud) memReports(device string) []*scMemReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.machine(device).memory.reports)
}

func (c *stubCloud) memLast(device string) scMemReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.machine(device).memory.last(); r != nil {
		return *r
	}
	return scMemReport{}
}

// memAt are when each memory report of a device came, answered or not.
func (c *stubCloud) memAt(device string) []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.machine(device).memory.at)
}

// want has the Console change the device's memory: the next replies ask it to.
func (c *stubCloud) want(device string, change map[string]any) {
	c.set(func() {
		c.machine(device).memory.want = change
		c.memChanged()
	})
}

// memCounted counts what is written through it.
type memCounted struct {
	io.Writer
	n int64
}

func (w *memCounted) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.n += int64(n)
	return n, err
}

// memNet gives the test an account of machines ids, each with memory and sync on and its
// memory sync started; n.a is the first.
func memNet(t *testing.T, ids ...string) *skNet {
	t.Helper()
	n := &skNet{t: t, cloud: newStubCloud(t)}
	for _, id := range ids {
		n.memMachine(id, memTimes)
	}
	n.a = n.machines[0]
	return n
}

// One checkout must be enough to get the other repositories' findings
// on the first read, before writing anything on the second machine.
func TestMemorySyncRepositoryGroup(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	src, dst := a.mem(), b.mem()
	src.strict, dst.strict = true, true
	dst.ok("", "sync", "off")
	// Drop the test account's unrelated fixture to start without any links.
	links := filepath.Join(dst.store, ".projects.json")
	if err := os.Remove(links); err != nil {
		t.Fatal(err)
	}
	main := src.saveRepo("atlas", "https://github.com/team/atlas.git")
	infra := src.saveRepo("atlas-infra", "https://github.com/team/atlas-infra.git", "atlas-infra")
	internal := src.saveRepo("atlas-internal", "git@github.com:Team/atlas-internal.git", "atlas-internal")
	src.saveRepo("unrelated", "https://github.com/other/atlas-ui.git")
	src.ok("", "group", "atlas", main, infra, internal, "--also")
	dst.dir = filepath.Join(dst.home, "only-checkout")
	memoryGit(t, dst.home, "clone", "-q", filepath.Join(src.home, "atlas-infra"), dst.dir)
	memoryGit(t, dst.dir, "remote", "set-url", "origin", "git@github.com:team/atlas-infra.git")
	dst.ok("", "sync", "on")
	n.converge("project group", func() bool { return n.alike(a, b) })
	checkMemoryBrief(t, dst.ok("", "brief"),
		[]string{infra, "group atlas, with " + main + ", " + internal, "Decision for atlas-infra.", memFound, "Decision for atlas-internal.", "Decision for atlas."},
		[]string{"unrelated"})
	if _, err := os.Stat(links); !os.IsNotExist(err) {
		t.Fatal("a synced group created checkout links")
	}
	if out := dst.ok("", "groups"); !strings.Contains(out, "4 projects, 1 group\n") || dst.ok("", "groups", "--history") == "" {
		t.Fatal("confirmed membership did not sync", out)
	}
	for path, text := range b.stored() {
		if strings.Contains(text, src.home) || strings.Contains(text, "github.com") || strings.Contains(text, "team/") {
			t.Fatal("synced local checkout details in", path)
		}
	}
	zip := filepath.Join(src.home, "atlas.zip")
	src.ok("", "export", main, infra, internal, "--to", zip)
	for path, text := range memUnzip(t, zip) {
		if strings.Contains(path, "SRC-") || strings.Contains(text, "namespace:") {
			t.Fatal("shared a private project source", path)
		}
	}
	dst.ok("", "sync", "off", "--remove")
	if len(b.stored()) != 0 || strings.Contains(dst.ok("", "brief", "--for", "here"), "group atlas") {
		t.Fatal("removed sync files left a group behind")
	}
	dst.ok("", "sync", "on")
	n.converge("receive the group again", func() bool { return n.alike(a, b) })
	undo := memChange(dst.ok("", "group", "alone", infra))
	n.converge("manual opt-out", func() bool { return n.alike(a, b) })
	checkMemoryBrief(t, src.ok("", "brief", "--for", "project:"+main), []string{internal}, []string{infra})
	src.ok("", "group", "--undo", undo)
	n.converge("undo opt-out", func() bool { return n.alike(a, b) })
	checkMemoryBrief(t, dst.ok("", "brief"), []string{main, internal}, nil)
}

// memMachine gives the account one more machine, with memory and sync on and syncing memory
// at the times given.
func (n *skNet) memMachine(id string, times daemon.SkillsTimes) *skMachine {
	n.t.Helper()
	m := n.idle(id)
	m.times = times
	m.mem().ok("", "setup")
	m.mem().ok("", "sync", "on")
	m.startMemory()
	return m
}

// startMemory starts the machine's memory sync, as a daemon that starts does, and gives it a
// connection's first lease.
func (m *skMachine) startMemory() {
	m.haltMemory()
	ctx, cancel := context.WithCancel(context.Background())
	s := daemon.NewMemorySync(m.home, m.id, m, m.times)
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	m.set(func() { m.memory, m.memStop = s, func() { cancel(); <-done } })
	m.frame(true)
}

// haltMemory stops the machine's memory sync, as a daemon that stops.
func (m *skMachine) haltMemory() {
	m.n.mu.Lock()
	stop := m.memStop
	m.memory, m.memStop = nil, nil
	m.n.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// mem is the machine's store as om memory runs on it, in its folder work: a repository whose
// project is app.
func (m *skMachine) mem() *mem {
	s := &mem{t: m.t, home: m.home, store: m.path(".openmachine/memory"), self: memOM, dir: m.path("work"), now: m.host().Now}
	if !m.exists("work/.git/HEAD") {
		s.repo(s.dir, "https://github.com/alice/app.git")
	}
	s.use("app")
	return s
}

// stored are the files of the machine's store, as on the disk, by path in the store, with /.
func (m *skMachine) stored() map[string]string { return memStored(m.path(".openmachine/memory")) }

// memStored is each file of the store under root, by its path there, with its text.
func memStored(root string) map[string]string {
	files := map[string]string{}
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && !strings.HasPrefix(d.Name(), ".") {
			b, _ := os.ReadFile(path)
			rel, _ := filepath.Rel(root, path)
			files[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return files
}

// switched is the machine's switch, as om memory sync wrote it.
func (m *skMachine) switched() map[string]any {
	var s map[string]any
	json.Unmarshal([]byte(m.read(".openmachine/memory-sync.json")), &s)
	return s
}

// memExports are when each om memory export run on the machine began.
func (m *skMachine) memExports() []time.Time {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	var at []time.Time
	for i, command := range m.ran {
		if command == "om memory export" {
			at = append(at, m.ranAt[i])
		}
	}
	return at
}

// converge renews every machine's lease, as Cloud does every 20 seconds, until holds holds,
// then settles.
func (n *skNet) converge(what string, holds func() bool) {
	n.t.Helper()
	n.until(what, func() bool {
		n.mu.Lock()
		machines := slices.Clone(n.machines)
		n.mu.Unlock()
		for _, m := range machines {
			m.frame(false)
		}
		return holds()
	})
	n.settle()
}

// alike reports whether the machines hold the same files, and reported the same digest.
func (n *skNet) alike(machines ...*skMachine) bool {
	want, digest := machines[0].stored(), n.cloud.memLast(machines[0].id).Digest
	for _, m := range machines[1:] {
		if !maps.Equal(m.stored(), want) || n.cloud.memLast(m.id).Digest != digest {
			return false
		}
	}
	return digest != ""
}

// memEntry is one entry of a tar a forged export prints.
type memEntry struct {
	name, text string
	flag       byte
}

// memTar is a tar of entries, as om memory export writes one.
func memTar(t *testing.T, entries ...memEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Typeflag: cmpOr(e.flag, tar.TypeReg), Name: e.name, Mode: 0o644, Size: int64(len(e.text))}
		if e.flag == tar.TypeSymlink {
			h.Linkname, h.Size = e.text, 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			io.WriteString(w, e.text)
		}
	}
	w.Close()
	return b.Bytes()
}

func cmpOr(flag, or byte) byte {
	if flag == 0 {
		return or
	}
	return flag
}

// memNoteID is a note's ID of the instant at and the hex number n.
func memNoteID(at time.Time, n int) string {
	return fmt.Sprintf("NOTE-%s-%08x", at.UTC().Format("20060102T150405.000000Z"), n)
}

// memNoteText is a note's file of the ID id, each change as memDoc makes it.
func memNoteText(id string, changes ...string) string {
	return memDoc("id: \""+id+"\"\n"+memNote+"\nproject: \"app\"", changes...)
}

// A file written on one machine reaches the others byte for byte, each copying it once from a
// machine that has it; a peer whose digest matches is never asked, and each export it ran is
// recorded with memory.
func TestMemorySyncCopies(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2", "dev_3")
	a, b, c := n.machines[0], n.machines[1], n.machines[2]
	n.converge("every machine reported", func() bool { return n.alike(a, b, c) })
	if len(a.memExports())+len(b.memExports())+len(c.memExports()) != 0 {
		t.Fatalf("machines with equal digests ran an export: %v", a.ran)
	}
	a.mem().new(memDoc(memNote), "record")
	n.converge("the file on every machine", func() bool { return len(a.stored()) == 1 && n.alike(a, b, c) })
	if got := len(a.memExports()); got != 2 {
		t.Errorf("A ran %d exports, want one for B and one for C", got)
	}
	ran := len(a.memExports()) + len(b.memExports()) + len(c.memExports())
	for range 3 {
		n.settle()
	}
	if got := len(a.memExports()) + len(b.memExports()) + len(c.memExports()); got != ran {
		t.Errorf("%d exports ran after the copies, want none", got-ran)
	}
	var exports []daemon.Record
	for _, r := range a.records() {
		if r.Type == "start" && r.Memory == "export" {
			exports = append(exports, r)
		}
	}
	if len(exports) != 2 {
		t.Errorf("the exports' starts: %+v", a.records())
	}
	for _, r := range a.records() {
		if r.Type == "connect" && r.App != "Memory" {
			t.Errorf("a connection of app %q", r.App)
		}
	}
}

// A stub reaches every machine that syncs; it never takes back its text, and a stub that is
// not the one forget would write here is left. A file that differs on two machines, neither a
// stub, stays as each has it, and is asked for once.
func TestMemorySyncForgets(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2", "dev_3")
	a, b, c := n.machines[0], n.machines[1], n.machines[2]
	id := a.mem().new(memDoc(memNote), "record")
	n.converge("the file on every machine", func() bool { return len(c.stored()) == 1 && n.alike(a, b, c) })
	path := slices.Collect(maps.Keys(a.stored()))[0]
	text := a.stored()[path]
	c.mem().ok("", "sync", "off")
	n.converge("C off", func() bool { return !n.cloud.memLast("dev_3").Sync })
	if code, _, errs := b.mem().run("", "forget", id, "--author", "bella", "--reason", "asked to"); code != 0 {
		t.Fatalf("forget: %s", errs)
	}
	stub := b.stored()[path]
	n.converge("the stub on A", func() bool { return n.alike(a, b) && a.stored()[path] == stub })
	if !strings.Contains(stub, "om_forgotten_reason: ") || strings.Contains(stub, "The body.") || c.stored()[path] != text {
		t.Fatalf("B's stub %q, C's file %q", stub, c.stored()[path])
	}
	if slices.ContainsFunc(n.cloud.memReports("dev_1"), func(r *scMemReport) bool { return r.Failed["dev_2"] != "" }) {
		t.Errorf("A's copy of the stub from B failed")
	}
	c.mem().ok("", "sync", "on")
	n.converge("C took the stub", func() bool { return n.alike(a, b, c) })
	if a.stored()[path] != stub || c.stored()[path] != stub {
		t.Errorf("A holds %q and C %q, want the stub", a.stored()[path], c.stored()[path])
	}

	// Stubs of two more files, one with another key changed and one with a body, as a forged
	// export prints them, are left.
	other := []string{a.mem().new(memDoc(memNote, `title: "Second"`), "record"), a.mem().new(memDoc(memNote, `title: "Third"`), "record")}
	files := len(a.stored())
	n.converge("two more files on every machine", func() bool { return len(c.stored()) == files && n.alike(a, b, c) })
	forged := func(id string) (string, string) {
		for path, text := range a.stored() {
			if strings.Contains(path, id) {
				// The stub forget writes, made in a copy of the store.
				copied := memHome(t)
				memPut(t, copied.store, "app", "records", id, strings.TrimPrefix(strings.TrimSuffix(text, "---\n"+strings.SplitN(text, "\n---\n", 2)[1]), "---\nid: \""+id+"\"\n"))
				copied.ok("", "forget", id, "--author", "bella", "--reason", "asked to")
				b, _ := os.ReadFile(filepath.Join(copied.store, "app", "records", id+".md"))
				return path, string(b)
			}
		}
		t.Fatalf("no file %s", id)
		return "", ""
	}
	changed, stubbed := forged(other[0])
	bodied, withBody := forged(other[1])
	d := n.memMachine("dev_4", memTimes)
	d.set(func() {
		d.mode = "forged"
		d.tar = memTar(t, memEntry{name: changed, text: regexp.MustCompile(`created: "[^"]*"`).ReplaceAllString(stubbed, `created: "2026-01-01T00:00:00.000000Z"`)},
			memEntry{name: bodied, text: withBody + "The text again.\n"})
	})
	before := a.stored()
	d.mem().new(memDoc(memNote, `title: "D's own"`), "record")
	n.converge("A asked D", func() bool { return n.cloud.memLast("dev_1").Pulled["dev_4"] == n.cloud.memLast("dev_4").Digest })
	if !maps.Equal(a.stored(), before) {
		t.Errorf("a forged stub was written: %v", a.stored())
	}

	// A file that differs on two machines.
	x := memNet(t, "dev_1", "dev_2")
	xa, xb := x.machines[0], x.machines[1]
	x.converge("both reported", func() bool { return x.alike(xa, xb) })
	xa.haltMemory()
	xb.haltMemory()
	y := memNoteID(time.Now(), 1)
	xa.write(".openmachine/memory/app/records/"+y+".md", memNoteText(y, `title: "On A"`))
	xb.write(".openmachine/memory/app/records/"+y+".md", memNoteText(y, `title: "On B"`))
	onA, onB := xa.stored(), xb.stored()
	xa.startMemory()
	xb.startMemory()
	x.converge("each pulled from the other", func() bool {
		ra, rb := x.cloud.memLast("dev_1"), x.cloud.memLast("dev_2")
		return ra.Digest != rb.Digest && ra.Pulled["dev_2"] == rb.Digest && rb.Pulled["dev_1"] == ra.Digest
	})
	asked := []int{len(xa.memExports()), len(xb.memExports())}
	for range 3 {
		x.cloud.set(x.cloud.memChanged)
		x.settle()
	}
	if !maps.Equal(xa.stored(), onA) || !maps.Equal(xb.stored(), onB) || !slices.Equal([]int{len(xa.memExports()), len(xb.memExports())}, asked) {
		t.Errorf("a file that differs: A %v, B %v, exports %d and %d after %v", xa.stored(), xb.stored(), len(xa.memExports()), len(xb.memExports()), asked)
	}
}

// An export that holds what load would skip fails the pull, which writes nothing; a path that
// exists, or is under a folder that is a link, is left, and nothing is written outside the
// store; a temporary file a killed write left does not block its file; a write that fails is
// not remembered as pulled. A .more that brings nothing new fails as other.
func TestMemorySyncRefuses(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_4")
	a, d := n.machines[0], n.machines[1]
	n.converge("both reported", func() bool { return n.alike(a, d) })
	d.set(func() { d.mode = "forged" })
	held := a.mem().new(memDoc(memNote, `title: "A's own"`), "record")
	heldPath := "app/records/" + held + ".md"
	outside := t.TempDir()
	// served has D serve tar, after a write that changes its digest, and waits for A to ask.
	served := func(what string, tar []byte) scMemReport {
		t.Helper()
		asked := len(d.memExports())
		d.set(func() { d.tar = tar })
		d.mem().new(memDoc(memNote, `title: "`+what+`"`), "record")
		n.converge(what, func() bool { return len(d.memExports()) > asked })
		return n.cloud.memLast("dev_1")
	}
	base := time.Now().Add(-time.Hour)
	id := func(n int) string { return memNoteID(base, n) }
	good := memEntry{name: "app/records/" + id(1) + ".md", text: memNoteText(id(1))}
	for _, c := range []struct {
		name    string
		entries []memEntry
	}{
		{"a link", []memEntry{good, {name: "app/records/" + id(2) + ".md", text: "/etc/hosts", flag: tar.TypeSymlink}}},
		{"a folder", []memEntry{good, {name: "app/records/", flag: tar.TypeDir}}},
		{"1 MiB and one byte", []memEntry{good, {name: "app/records/" + id(3) + ".md", text: memNoteText(id(3), "padding: \""+strings.Repeat("x", 1<<20)+"\"")[:1<<20+1]}}},
		{"a name not its ID", []memEntry{good, {name: "app/records/" + id(4) + ".md", text: memNoteText(id(5))}}},
		{"a path outside the folders", []memEntry{good, {name: "app/notes/" + id(6) + ".md", text: memNoteText(id(6))}}},
		{"a path outside the store", []memEntry{good, {name: "../" + id(7) + ".md", text: memNoteText(id(7))}}},
		{"a file of the wrong folder", []memEntry{good, {name: "app/knowledge/" + id(8) + ".md", text: memNoteText(id(8))}}},
		{"an entry after .more", []memEntry{{name: ".more"}, good}},
		{"a .more with something in it", []memEntry{good, {name: ".more", text: "x"}}},
		{"a .more that brings nothing new", []memEntry{{name: ".more"}}},
	} {
		before := a.stored()
		if r := served(c.name, memTar(t, c.entries...)); r.Failed["dev_4"] != "other" || r.Pulled["dev_4"] == n.cloud.memLast("dev_4").Digest {
			t.Errorf("%s: A reported %+v", c.name, r)
		}
		if !maps.Equal(a.stored(), before) {
			t.Errorf("%s: A wrote %v", c.name, a.stored())
		}
	}

	// What is left: a path that exists, and one under a folder that is a link.
	if err := os.Symlink(outside, a.path(".openmachine/memory/linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.path(".openmachine/memory/app/knowledge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.path(".openmachine/memory/app/knowledge")); err != nil || os.Symlink(outside, a.path(".openmachine/memory/app/knowledge")) != nil {
		t.Fatal(err)
	}
	before := a.stored()
	r := served("what is left", memTar(t, memEntry{name: heldPath, text: memNoteText(held, `title: "Not A's"`)},
		memEntry{name: "linked/records/" + id(9) + ".md", text: memNoteText(id(9))},
		memEntry{name: "app/knowledge/K-" + strings.TrimPrefix(id(10), "NOTE-") + ".md", text: "---\nid: \"K-" + strings.TrimPrefix(id(10), "NOTE-") + "\"\ntopic: \"t\"\nclaim: \"c\"\nbasis: \"user_stated\"\nauthor: \"a\"\n---\n"}))
	if len(r.Failed) != 0 || r.Pulled["dev_4"] != n.cloud.memLast("dev_4").Digest || !maps.Equal(a.stored(), before) {
		t.Errorf("what is left: A reported %+v and holds %v", r, a.stored())
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("written outside the store: %v", entries)
	}

	// A temporary file of a killed write.
	temporary := a.write(".openmachine/memory/app/records/."+id(11)+".tmp", "half")
	served("a temporary file", memTar(t, memEntry{name: "app/records/" + id(11) + ".md", text: memNoteText(id(11))}))
	if a.stored()["app/records/"+id(11)+".md"] != memNoteText(id(11)) || a.exists(strings.TrimPrefix(temporary, a.home+string(filepath.Separator))) {
		t.Errorf("after a temporary file: %v", a.stored())
	}

	// A write that fails: Windows keeps a folder writable whatever its mode.
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		os.Chmod(a.path(".openmachine/memory/app/records"), 0o500)
		r := served("a write that fails", memTar(t, memEntry{name: "app/records/" + id(12) + ".md", text: memNoteText(id(12))}))
		os.Chmod(a.path(".openmachine/memory/app/records"), 0o700)
		if r.Failed["dev_4"] != "other" || r.Pulled["dev_4"] == n.cloud.memLast("dev_4").Digest {
			t.Errorf("a write that fails: A reported %+v", r)
		}
	}
}

// A file with a token's shape, a link, a file in a linked folder, and one whose name no ustar
// header holds, written into a store by hand, are in neither its manifest nor another
// machine's store.
func TestMemorySyncSkipsHandWritten(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	kept := a.mem().new(memDoc(memNote, `project: "app"`), "record")
	at := time.Now().Add(-time.Hour)
	token := "gh" + "p_" + strings.Repeat("a1", 18)
	a.write(".openmachine/memory/app/records/"+memNoteID(at, 1)+".md", memNoteText(memNoteID(at, 1), `title: "Set `+token+`"`))
	a.write(".openmachine/memory/app/records/"+memNoteID(at, 2)+".md", memNoteText(memNoteID(at, 2))+token+"\n")
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, "note.md"), []byte(memNoteText(memNoteID(at, 3))), 0o600)
	os.Symlink(filepath.Join(elsewhere, "note.md"), a.path(".openmachine/memory/app/records/"+memNoteID(at, 3)+".md"))
	os.MkdirAll(filepath.Join(elsewhere, "records"), 0o700)
	os.WriteFile(filepath.Join(elsewhere, "records", memNoteID(at, 4)+".md"), []byte(memNoteText(memNoteID(at, 4))), 0o600)
	os.Symlink(elsewhere, a.path(".openmachine/memory/linked"))
	long := strings.Repeat("X", 65) + strings.TrimPrefix(memNoteID(at, 5), "NOTE")
	a.write(".openmachine/memory/app/records/"+long+".md", memNoteText(long))
	if os.Getuid() != 0 { // a project before A's own that it cannot look at hides no other
		shut := a.path(".openmachine/memory/aaa")
		os.MkdirAll(filepath.Join(shut, "records"), 0o700)
		os.Chmod(shut, 0o600)
		t.Cleanup(func() { os.Chmod(shut, 0o700) })
	}
	n.converge("A's own record on B", func() bool { return n.cloud.memLast("dev_2").Digest == n.cloud.memLast("dev_1").Digest })
	if _, ok := b.stored()["app/records/"+kept+".md"]; !ok {
		t.Fatalf("B holds %v", b.stored())
	}
	own := b.mem().new(memDoc(memNote, `title: "B's own"`), "record")
	n.converge("A asked B", func() bool { return len(b.memExports()) == 1 })
	b.n.mu.Lock()
	manifest := string(b.manifests[0])
	b.n.mu.Unlock()
	if lines := strings.Split(strings.TrimSuffix(manifest, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "app/records/"+kept+".md\t") {
		t.Errorf("A's manifest is %q", manifest)
	}
	if got, want := slices.Sorted(maps.Keys(b.stored())), []string{"app/records/" + kept + ".md", "app/records/" + own + ".md"}; !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("B holds %v", got)
	}
}

// A file load skipped as a second one of its ID syncs once the first is gone.
func TestMemorySyncSecondOfAnID(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	n.converge("both reported", func() bool { return n.alike(a, b) })
	id := memNoteID(time.Now().Add(-time.Hour), 1)
	a.write(".openmachine/memory/app/records/"+id+".md", memNoteText(id))
	a.write(".openmachine/memory/zed/records/"+id+".md", memNoteText(id))
	n.converge("the first on B", func() bool { _, ok := b.stored()["app/records/"+id+".md"]; return ok })
	os.Remove(a.path(".openmachine/memory/app/records/" + id + ".md"))
	b.mem().new(memDoc(memNote, `title: "B's own"`), "record")
	n.until("the second in A's manifest", func() bool {
		a.frame(false)
		b.frame(false)
		b.n.mu.Lock()
		defer b.n.mu.Unlock()
		return len(b.manifests) > 0 && strings.Contains(string(b.manifests[len(b.manifests)-1]), "zed/records/"+id+".md\t")
	})
}

// A lease of another account that comes while a copy is under way stops it before it writes.
func TestMemorySyncAccountDuringCopy(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	n.converge("both reported", func() bool { return n.alike(a, b) })
	gate := make(chan struct{})
	a.set(func() { a.gate = gate })
	note := a.mem().new(memDoc(memNote), "record")
	n.until("B asked A", func() bool { a.frame(false); b.frame(false); return len(a.memExports()) > 0 })
	b.set(func() { b.account = "carol" })
	a.set(func() { a.gate = nil })
	close(gate)
	n.converge("B off", func() bool { return b.switched()["on"] == false })
	if _, ok := b.stored()["app/records/"+note+".md"]; ok {
		t.Error("B copied under another account's lease")
	}
}

// A store over 64 MiB arrives in more than one export, each within 64 MiB; an entry one export
// brought that was left is not asked for again in that pass.
func TestMemorySyncLargeStore(t *testing.T) {
	t.Parallel()
	times := memTimes
	times.Export = 2 * time.Minute // 64 MiB at a time, on a busy runner
	n := &skNet{t: t, cloud: newStubCloud(t)}
	a, b := n.memMachine("dev_1", times), n.memMachine("dev_2", times)
	n.a = a
	n.converge("both reported", func() bool { return n.alike(a, b) })
	a.haltMemory()
	b.haltMemory()
	at := time.Now().Add(-time.Hour)
	// Fill each file to 1 MiB. Keep a large JSON field in one copied note
	// without making every listing decode 70 large front matter values.
	padding := strings.Repeat("x", 1<<20)
	note := func(id string) string {
		text := memNoteText(id)
		if id == memNoteID(at, 1) {
			text = memNoteText(id, `padding: "`+padding[:len(padding)-400]+`"`)
		}
		return text + padding[len(text):]
	}
	const count = 70
	for i := range count {
		id := memNoteID(at, i)
		a.write(".openmachine/memory/app/records/"+id+".md", note(id))
	}
	// B holds the first ID in another folder, so the file A sends at that path is left.
	left := memNoteID(at, 0)
	b.write(".openmachine/memory/other/records/"+left+".md", memNoteText(left))
	a.startMemory()
	b.startMemory()
	// 70 MiB take longer than converge waits while other tests run: count names, not bytes.
	copied := func() (files int) {
		entries, _ := os.ReadDir(b.path(".openmachine/memory/app/records"))
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), ".") {
				files++
			}
		}
		return files
	}
	for deadline := time.Now().Add(3 * time.Minute); copied() < count-1; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("B holds %d of A's %d files after 3 minutes", copied(), count-1)
		}
		a.frame(false)
		b.frame(false)
	}
	n.settle()
	stored := b.stored()
	if got := len(stored); got != count {
		t.Fatalf("B holds %d files", got)
	}
	a.n.mu.Lock()
	manifests, printed := slices.Clone(a.manifests), slices.Clone(a.printed)
	a.n.mu.Unlock()
	if len(printed) < 2 {
		t.Fatalf("%d exports", len(printed))
	}
	for _, size := range printed {
		if size > 64<<20 {
			t.Errorf("an export printed %d bytes", size)
		}
	}
	if !strings.Contains(string(manifests[1]), "app/records/"+left+".md\t") {
		t.Errorf("the second manifest lacks the entry left: %q", manifests[1])
	}
	if _, ok := stored["app/records/"+left+".md"]; ok {
		t.Errorf("the entry left was written")
	}
	if stored["other/records/"+left+".md"] != memNoteText(left) {
		t.Errorf("B's own note was changed")
	}
	for i := 1; i < count; i++ {
		id := memNoteID(at, i)
		if got := stored["app/records/"+id+".md"]; len(got) != 1<<20 || got != note(id) {
			t.Errorf("B did not receive %s intact", id)
		}
	}
}

// om memory sync off --remove deletes exactly the files received, during a pull too, and
// within 10 seconds; stopped part way, it is off, and a second run removes the rest. Turned on
// again, the machine gets them all back.
func TestMemorySyncRemove(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	b.mem().new(memDoc(memNote, `title: "B's own"`), "record")
	own := b.stored()
	a.mem().new(memDoc(memNote, `title: "A's"`, `project: "app"`), "record")
	n.converge("both files on both", func() bool { return len(b.stored()) == 2 && n.alike(a, b) })
	all := a.stored()
	if got := b.mem().ok("", "sync", "off", "--remove"); got != "off\nremoved 1\n" {
		t.Errorf("off --remove printed %q", got)
	}
	if !maps.Equal(b.stored(), own) || !maps.Equal(a.stored(), all) || b.read(".openmachine/memory-received") != "" || b.switched()["removed"] != true {
		t.Errorf("after off --remove B holds %v, A %v, switch %v", b.stored(), a.stored(), b.switched())
	}
	start := time.Now()
	b.mem().ok("", "sync", "on")
	n.converge("all back on B", func() bool { return maps.Equal(b.stored(), all) })
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("all came back in %v", took)
	}

	// During a pull.
	gate := make(chan struct{})
	a.set(func() { a.gate = gate })
	asked := len(a.memExports())
	a.mem().new(memDoc(memNote, `title: "A's second"`), "record")
	n.converge("B asks A", func() bool { return len(a.memExports()) > asked })
	start = time.Now()
	if got := b.mem().ok("", "sync", "off", "--remove"); got != "off\nremoved 1\n" || time.Since(start) > 10*time.Second {
		t.Errorf("off --remove during a pull printed %q in %v", got, time.Since(start))
	}
	a.set(func() { a.gate = nil })
	close(gate)
	n.settle()
	if !maps.Equal(b.stored(), own) {
		t.Errorf("after off --remove during a pull B holds %v", b.stored())
	}

	// Stopped part way.
	b.mem().ok("", "sync", "on")
	n.converge("all back on B", func() bool { return maps.Equal(b.stored(), a.stored()) })
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		folder := b.path(".openmachine/memory/app/records")
		// A file or a folder it cannot look at, or a file it cannot delete: modes Windows does not keep.
		for _, c := range []struct {
			path string
			mode os.FileMode
		}{{folder, 0o600}, {filepath.Dir(folder), 0o600}, {folder, 0o500}} {
			os.Chmod(c.path, c.mode)
			code, out, errs := b.mem().run("", "sync", "off", "--remove")
			os.Chmod(c.path, 0o700)
			if code != 1 || out != "" || !strings.HasPrefix(errs, "om: cannot write "+folder) || !strings.HasSuffix(errs, ": permission denied\n") {
				t.Errorf("a removal stopped part way at %s of mode %o: %d %q %q", c.path, c.mode, code, out, errs)
			}
		}
		if got := b.mem().ok("", "sync"); got != "off\n" {
			t.Errorf("after a removal stopped part way, sync is %q", got)
		}
		if got := b.mem().ok("", "sync", "off", "--remove"); got != "off\nremoved 2\n" || !maps.Equal(b.stored(), own) {
			t.Errorf("a second run printed %q and left %v", got, b.stored())
		}
		os.Chmod(filepath.Dir(folder), 0o600)
		code, out, errs := b.mem().run("", "sync", "off", "--remove")
		os.Chmod(filepath.Dir(folder), 0o700)
		if code != 0 || out != "off\nremoved 0\n" || b.switched()["removed"] != true {
			t.Errorf("with nothing to remove: %d %q %q", code, out, errs)
		}
	}
}

// om memory sync's outputs, and om memory export's: in a temporary folder too, both use the
// person's store; the export answers only while sync is on, to a manifest of at most 16 MiB
// whose every line is a path and a hash.
func TestMemorySyncCommand(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	for _, c := range []struct {
		args        []string
		out         string
		on, removed bool
	}{
		{[]string{"sync"}, "off\n", false, false}, {[]string{"sync", "on"}, "on\n", true, false}, {[]string{"sync"}, "on\n", true, false},
		{[]string{"sync", "off"}, "off\n", false, false}, {[]string{"sync", "off", "--remove"}, "off\nremoved 0\n", false, true},
		{[]string{"sync", "off"}, "off\n", false, true}, {[]string{"sync", "on"}, "on\n", true, false},
		{[]string{"sync", "--remove", "off"}, "off\nremoved 0\n", false, true},
	} {
		if got := m.ok("", c.args...); got != c.out {
			t.Errorf("om memory %q printed %q, want %q", c.args, got, c.out)
		}
		data, _ := os.ReadFile(filepath.Join(m.home, ".openmachine", "memory-sync.json"))
		if want := fmt.Sprintf(`{"v":1,"on":%t,"account":"","removed":%t}`+"\n", c.on, c.removed); len(c.args) > 1 && string(data) != want {
			t.Errorf("om memory %q wrote %q, want %q", c.args, data, want)
		}
	}
	for _, args := range [][]string{{"sync", "maybe"}, {"sync", "on", "--remove"}, {"sync", "on", "off"}, {"sync", "--remove"}, {"sync", "off", "--status"},
		{"export", "--to", "x"}, {"export", "--remove"}} {
		if code, out, errs := m.run("", args...); code != 2 || out != "" || !strings.HasPrefix(errs, "usage: om memory brief") {
			t.Errorf("om memory %q: %d %q %q", args, code, out, errs)
		}
	}
	// A temporary folder: sync and export use the person's store.
	temporary, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(temporary)
	m.dir = temporary
	id := m.new(memDoc(memNote), "record") // into the folder's own store
	m.ok("", "sync", "on")
	m.dir = filepath.Join(m.home, "inference")
	if got := m.ok("", "sync"); got != "on\n" {
		t.Errorf("sync on in a temporary folder left %q", got)
	}
	own := m.new(memDoc(memNote, `project: "inference"`), "record")
	export := func(dir, manifest string) (int, string, string) {
		var out, errs bytes.Buffer
		code := daemon.Memory("/x/bin/om", m.home, dir, []string{"export"}, m.now, strings.NewReader(manifest), &out, &errs)
		return code, out.String(), errs.String()
	}
	names := func(tarred string) (names []string) {
		r := tar.NewReader(strings.NewReader(tarred))
		for {
			h, err := r.Next()
			if err != nil {
				return names
			}
			if h.Format != tar.FormatUSTAR || h.Mode != 0o644 || h.Uid != 0 || h.Uname != "" || !h.ModTime.Equal(time.Unix(0, 0)) {
				t.Errorf("an entry %+v", h)
			}
			names = append(names, h.Name)
		}
	}
	code, out, errs := export(temporary, "")
	if code != 0 || errs != "" || !slices.Equal(names(out), []string{"inference/records/" + own + ".md"}) || strings.Contains(out, id) {
		t.Errorf("export in a temporary folder: %d %q %q", code, names(out), errs)
	}
	data, _ := os.ReadFile(filepath.Join(m.store, "inference", "records", own+".md"))
	hash := sha256.Sum256(data)
	line := "inference/records/" + own + ".md\t" + hex.EncodeToString(hash[:]) + "\n"
	if code, out, _ := export(m.dir, line); code != 0 || len(names(out)) != 0 {
		t.Errorf("an export to a machine that holds it all: %d %q", code, names(out))
	}
	if code, out, _ := export(m.dir, "inference/records/"+own+".md\t"+strings.Repeat("0", 64)+"\n"); code != 0 || len(names(out)) != 0 {
		t.Errorf("a file whose path the asker holds, not a stub, was sent: %d %q", code, names(out))
	}
	for name, manifest := range map[string]string{
		"a line with no hash":       "inference/records/" + own + ".md\n",
		"no newline at the end":     strings.TrimSuffix(line, "\n"),
		"a path outside":            "../x.md\t" + strings.Repeat("0", 64) + "\n",
		"a hash in capitals":        "inference/records/" + own + ".md\t" + strings.Repeat("A", 64) + "\n",
		"a blank line":              line + "\n",
		"over 16 MiB":               strings.Repeat(line, 16<<20/len(line)+1),
		"a line of a path and tabs": "inference/records/" + own + ".md\t\t" + strings.Repeat("0", 64) + "\n",
	} {
		if code, out, errs := export(m.dir, manifest); code != 1 || out != "" || errs != "" {
			t.Errorf("%s: %d %q %q", name, code, out, errs)
		}
	}
	m.ok("", "sync", "off")
	if code, out, errs := export(m.dir, ""); code != 1 || out != "" || errs != "" {
		t.Errorf("export with sync off: %d %q %q", code, out, errs)
	}
	// A write that fails: Windows keeps a folder writable whatever its mode.
	if os.Getuid() != 0 && runtime.GOOS != "windows" {
		os.Chmod(filepath.Join(m.home, ".openmachine"), 0o500)
		code, out, errs := m.run("", "sync", "on")
		os.Chmod(filepath.Join(m.home, ".openmachine"), 0o700)
		if code != 1 || out != "" || errs != "om: cannot write "+filepath.Join(m.home, ".openmachine", "memory-sync.json")+": permission denied\n" {
			t.Errorf("a write that fails: %d %q %q", code, out, errs)
		}
		if got := m.ok("", "sync"); got != "off\n" {
			t.Errorf("after a write that fails, sync is %q", got)
		}
	}
}

// A switch turned on under one account turns off, written so, at the first lease of another
// or of a team's, before any report; turned on on a team's machine, it stays off; an off
// while the daemon fills in the account stays off.
func TestMemorySyncAccount(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	b := n.machines[1]
	n.converge("B's account filled in", func() bool { return b.switched()["account"] == "bella" })
	if s := b.switched(); s["v"] != 1.0 || s["on"] != true || s["removed"] != false || len(s) != 4 {
		t.Errorf("the switch is %v", s)
	}
	// The machines Connections keep it from, as Console names them, kept for its account and printed.
	n.cloud.set(func() {
		n.cloud.machine("dev_2").memory.blocked = []string{"Alice's Mac", "two\nlines", "gpu-a"}
		n.cloud.memChanged()
	})
	n.converge("B's blocked machines", func() bool { return b.mem().ok("", "sync") == "on\nblocked Alice's Mac\nblocked gpu-a\n" })
	reported := len(n.cloud.memReports("dev_2"))
	b.set(func() { b.account = "carol" })
	b.frame(true)
	n.converge("B off", func() bool { return b.switched()["on"] == false })
	if s, got := b.switched(), b.mem().ok("", "sync"); s["blocked"] != nil || got != "off\n" {
		t.Errorf("off in another account: the switch is %v, sync prints %q", s, got)
	}
	for _, r := range n.cloud.memReports("dev_2")[reported:] {
		if r.Sync {
			t.Errorf("a report under another account with sync on: %+v", r)
		}
	}
	b.mem().ok("", "sync", "on")
	n.converge("B's account filled in again", func() bool { return b.switched()["account"] == "carol" && n.cloud.memLast("dev_2").Sync })

	// A team's.
	reported = len(n.cloud.memAt("dev_2"))
	b.set(func() { b.team, b.tagless = true, true })
	n.cloud.set(func() { n.cloud.machine("dev_2").team = true })
	b.frame(true)
	n.converge("B off in a team", func() bool { return b.switched()["on"] == false })
	b.mem().ok("", "sync", "on")
	n.converge("B off again", func() bool { return b.switched()["on"] == false })
	if got := len(n.cloud.memAt("dev_2")); got != reported {
		t.Errorf("a team's machine reported %d times", got-reported)
	}

	// An off while the daemon waits to fill in the account.
	b.set(func() { b.team, b.tagless = false, false })
	n.cloud.set(func() { n.cloud.machine("dev_2").team = false })
	unlock := lockMemory(t, b.path(".openmachine/memory"))
	b.write(".openmachine/memory-sync.json", `{"v":1,"on":true,"account":"","removed":false}`+"\n")
	time.Sleep(10 * b.times.Poll)
	b.write(".openmachine/memory-sync.json", `{"v":1,"on":false,"account":"","removed":false}`+"\n")
	unlock()
	for range 3 {
		n.settle()
	}
	if s := b.switched(); s["on"] != false || s["account"] != "" {
		t.Errorf("an off while the daemon filled in the account: %v", s)
	}
}

// Sync follows the file an agent reads, including a nonblank Codex override.
func TestMemorySyncAgentStatus(t *testing.T) {
	t.Parallel()
	n := &skNet{t: t, cloud: newStubCloud(t)}
	m := n.idle("dev_1")
	n.a, m.times = m, memTimes
	if err := os.Remove(m.path(".claude")); err != nil {
		t.Fatal(err)
	}
	m.startMemory()
	want := func(state string) {
		t.Helper()
		n.converge("memory "+state, func() bool { return n.cloud.memLast(m.id).Memory == state })
	}
	want("none")
	m.write(".codex/AGENTS.md", memLine+"\n")
	want("on")
	m.write(".codex/AGENTS.override.md", "Project instructions.\n")
	want("off")
	m.write(".codex/AGENTS.override.md", " \n")
	want("on")
}

// A machine whose memory is off neither copies nor is a peer; on again, it catches up.
func TestMemorySyncMemoryOff(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	a.mem().ok("", "setup", "--remove")
	n.converge("A's memory off", func() bool { return n.cloud.memLast("dev_1").Memory == "off" })
	a.mem().new(memDoc(memNote, `title: "A's"`), "record")
	b.mem().new(memDoc(memNote, `title: "B's"`), "record")
	for range 3 {
		n.settle()
	}
	if len(a.stored()) != 1 || len(b.stored()) != 1 || len(a.memExports())+len(b.memExports()) != 0 {
		t.Errorf("with A's memory off: A %v, B %v", a.stored(), b.stored())
	}
	a.mem().ok("", "setup")
	n.converge("both caught up", func() bool { return len(a.stored()) == 2 && n.alike(a, b) })
}

// A change the Console asks for is applied once per id, memory before sync, and echoed whether
// or not it worked; setup names the om Linux installs. A Mac ignores it.
func TestMemorySyncWant(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	b := n.machines[1]
	n.converge("both reported", func() bool { return n.alike(n.a, b) })
	applied := func(id string) func() bool {
		return func() bool { r := n.cloud.memLast("dev_2"); return r.Applied != nil && *r.Applied == id }
	}
	if runtime.GOOS != "linux" {
		n.cloud.want("dev_2", map[string]any{"id": "w1", "sync": false, "memory": false})
		for range 3 {
			n.settle()
		}
		if r := n.cloud.memLast("dev_2"); r.Applied != nil || !r.Sync || r.Memory != "on" {
			t.Errorf("a Mac applied a change: %+v", r)
		}
		return
	}
	om := filepath.Join(b.home, ".local", "bin", "om")
	if os.Getuid() == 0 {
		om = "/usr/local/bin/om"
	}
	n.cloud.want("dev_2", map[string]any{"id": "w1", "memory": false})
	n.converge("w1", applied("w1"))
	if r := n.cloud.memLast("dev_2"); r.Memory != "off" || !r.Sync {
		t.Errorf("after w1: %+v", r)
	}
	n.cloud.want("dev_2", map[string]any{"id": "w2", "memory": true, "sync": false, "remove": true})
	n.converge("w2", applied("w2"))
	if r := n.cloud.memLast("dev_2"); r.Memory != "on" || r.Sync || !r.Removed {
		t.Errorf("after w2: %+v", r)
	}
	want := strings.Replace(memClaude, memWord, om, 1) + "\n"
	if line := b.read(".claude/CLAUDE.md"); line != want {
		t.Errorf("setup wrote %q, want %q", line, want)
	}
	n.cloud.want("dev_2", map[string]any{"id": "w3", "sync": true})
	n.converge("w3", applied("w3"))
	if r := n.cloud.memLast("dev_2"); !r.Sync || r.Removed {
		t.Errorf("after w3: %+v", r)
	}
	// Once per id: turned on by hand after w4, it stays on while w4 stays in the replies.
	n.cloud.set(func() { n.cloud.machine("dev_2").memory.keep = true })
	n.cloud.want("dev_2", map[string]any{"id": "w4", "sync": false})
	n.converge("w4", func() bool { return applied("w4")() && !n.cloud.memLast("dev_2").Sync })
	b.mem().ok("", "sync", "on")
	n.converge("on by hand", func() bool { return n.cloud.memLast("dev_2").Sync })
	for range 3 {
		n.cloud.set(n.cloud.memChanged)
		n.settle()
	}
	if !n.cloud.memLast("dev_2").Sync {
		t.Errorf("w4 was applied again")
	}
	// A setup that fails is echoed too.
	if os.Getuid() != 0 {
		os.Chmod(b.path(".claude"), 0o500)
		defer os.Chmod(b.path(".claude"), 0o700)
		n.cloud.want("dev_2", map[string]any{"id": "w5", "memory": false})
		n.converge("w5", applied("w5"))
		if r := n.cloud.memLast("dev_2"); r.Memory != "on" {
			t.Errorf("after a setup that failed: %+v", r)
		}
	}
}

// Applied acknowledges an attempt. The report must describe what actually changed.
func TestMemorySyncPartialChange(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("Console changes require Linux and permission failures require an unprivileged user")
	}
	apply := func(m *skMachine, change map[string]any) scMemReport {
		m.n.cloud.want(m.id, change)
		var first *scMemReport
		m.n.converge("change acknowledged", func() bool {
			for _, r := range m.n.cloud.memReports(m.id) {
				if r.Applied != nil && *r.Applied == change["id"] {
					first = r
					return true
				}
			}
			return false
		})
		return *first
	}
	t.Run("setup", func(t *testing.T) {
		logs := logged(t)
		const claude, copilot = ".claude/CLAUDE.md", ".copilot/copilot-instructions.md"
		prepare := func(m *mem) string {
			m.put(copilot, "keep me\n")
			m.all("on", nil)
			m.ok("", "sync", "on")
			if err := os.Chmod(filepath.Join(m.home, claude), 0o400); err != nil {
				t.Fatal(err)
			}
			return "om: cannot write " + filepath.Join(m.home, claude) + ": permission denied"
		}
		cli := memSetup(t, "Claude Code")
		want := prepare(cli)
		code, rows, errs := cli.setup("--remove")
		if code != 1 || errs != want+"\n" || rows["Claude Code"] != "on "+claude || rows["GitHub Copilot"] != "off "+copilot {
			t.Fatalf("setup --remove: %d %q %v", code, errs, rows)
		}
		if got := cli.ok("", "sync", "off"); got != "off\n" {
			t.Fatalf("sync off: %q", got)
		}

		n := &skNet{t: t, cloud: newStubCloud(t)}
		b := n.idle("dev_1")
		b.times = memTimes
		m := b.mem()
		want = "native: memory: om memory setup --remove: " + prepare(m)
		b.startMemory()
		n.converge("initial report", func() bool { r := n.cloud.memLast(b.id); return r.Sync && r.Memory == "on" })
		n.cloud.set(func() { n.cloud.machine(b.id).memory.keep = true })
		r := apply(b, map[string]any{"id": "w1", "memory": false, "sync": false})
		if r.Memory != "on" || r.Sync || b.switched()["on"] != false || !strings.Contains(logs.String(), want) {
			t.Fatalf("partial setup: %+v, %s", r, logs.String())
		}
		for _, home := range []*mem{cli, m} {
			if home.get(claude) != memClaude+"\n" || home.mode(claude) != 0o400 ||
				home.get(copilot) != "keep me\n" || home.mode(copilot) != 0o644 || home.ok("", "sync") != "off\n" {
				t.Fatalf("unexpected files or switch in %s: %q %q", home.home, home.get(claude), home.get(copilot))
			}
		}
		m.ok("", "sync", "on")
		n.converge("manual change", func() bool { return n.cloud.memLast(b.id).Sync })
		n.cloud.set(n.cloud.memChanged)
		n.settle()
		if b.switched()["on"] != true || strings.Count(logs.String(), b.path(claude)) != 1 {
			t.Fatalf("repeated w1: %v, %s", b.switched(), logs.String())
		}
		if r := apply(b, map[string]any{"id": "w2", "sync": false}); r.Sync || r.Memory != "on" {
			t.Fatalf("new change: %+v", r)
		}
	})
	t.Run("cleanup", func(t *testing.T) {
		logs := logged(t)
		n := memNet(t, "dev_1", "dev_2")
		b := n.machines[1]
		b.mem().new(memDoc(memNote, `title: "local"`), "record")
		own := b.stored()
		id := n.a.mem().new(memDoc(memNote, `title: "peer"`, `project: "app"`), "record")
		n.converge("received", func() bool { return len(b.stored()) == 2 && n.alike(n.a, b) })
		dir := b.path(".openmachine/memory/app/records")
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		r := apply(b, map[string]any{"id": "w1", "sync": false, "remove": true})
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		want := "native: memory: om memory sync off --remove: om: cannot write " + filepath.Join(dir, id+".md") + ": permission denied"
		if r.Sync || r.Removed || b.switched()["on"] != false || !strings.Contains(logs.String(), want) ||
			b.read(".openmachine/memory-received") != id+"\n" || !maps.Equal(b.stored(), n.a.stored()) {
			t.Fatalf("interrupted removal: %+v, %s", r, logs.String())
		}
		r = apply(b, map[string]any{"id": "w2", "sync": false, "remove": true})
		if r.Sync || !r.Removed || b.read(".openmachine/memory-received") != "" || !maps.Equal(b.stored(), own) {
			t.Fatalf("retried removal: %+v, %v", r, b.stored())
		}
	})
}

// A peer whose rule blocks the export is blocked, asked again after a day or once sync turns
// on; one whose om has no export is old.
func TestMemorySyncBlocked(t *testing.T) {
	t.Parallel()
	times := memTimes
	times.Day = 10 * time.Second
	n := &skNet{t: t, cloud: newStubCloud(t)}
	a, d := n.memMachine("dev_1", times), n.memMachine("dev_4", times)
	n.a = a
	n.converge("both reported", func() bool { return n.alike(a, d) })
	d.set(func() { d.mode = "blocked" })
	d.mem().new(memDoc(memNote), "record")
	n.converge("blocked", func() bool { return n.cloud.memLast("dev_1").Failed["dev_4"] == "blocked" })
	asked := len(d.memExports())
	for range 5 {
		n.settle()
	}
	if got := len(d.memExports()); got != asked {
		t.Errorf("a blocked peer was asked %d more times within the day", got-asked)
	}
	// on alone is what the daemon sees of an off and on between two of its reads.
	on := time.Now()
	a.mem().ok("", "sync", "on")
	n.converge("asked again once sync turned on", func() bool { return len(d.memExports()) == asked+1 })
	if took := d.memExports()[asked].Sub(on); took > times.Day/2 {
		t.Errorf("asked again %v after sync turned on, as after the day", took)
	}
	n.converge("asked again after a day", func() bool { return len(d.memExports()) == asked+2 })
	d.set(func() { d.mode = "old" })
	d.mem().new(memDoc(memNote, `title: "Another"`), "record")
	n.converge("old", func() bool { return n.cloud.memLast("dev_1").Failed["dev_4"] == "old" })
	d.set(func() { d.mode = "" })
	a.mem().ok("", "sync", "off")
	a.mem().ok("", "sync", "on")
	n.converge("copied", func() bool { return n.alike(a, d) })
}

// A dropped connection is unreachable, asked again after 30 seconds, doubling to 15 minutes; a
// read past its time is other; an exit 1 is asked again once the peer shows another digest or
// comes back to the peers.
func TestMemorySyncFailures(t *testing.T) {
	t.Parallel()
	retry := memTimes
	retry.RetryMax = 1600 * time.Millisecond
	n := &skNet{t: t, cloud: newStubCloud(t)}
	a, d := n.memMachine("dev_1", retry), n.memMachine("dev_4", memTimes)
	n.a = a
	n.converge("both reported", func() bool { return n.alike(a, d) })
	d.set(func() { d.mode = "dropped" })
	d.mem().new(memDoc(memNote), "record")
	n.until("asked once", func() bool { a.frame(false); d.frame(false); return len(d.memExports()) > 0 })
	n.until("asked eight times", func() bool { return len(d.memExports()) >= 8 })
	if !slices.ContainsFunc(n.cloud.memReports("dev_1"), func(r *scMemReport) bool { return r.Failed["dev_4"] == "unreachable" }) {
		t.Errorf("after a dropped connection A reported %+v", n.cloud.memReports("dev_1"))
	}
	// Never early; up to a second late on a busy runner, which still tells a wait
	// that starts at the most, or never stops doubling, from one that doubles.
	at := d.memExports()
	for i, ms := range []time.Duration{50, 100, 200, 400, 800, 1600, 1600} {
		want := ms * time.Millisecond
		if took := at[i+1].Sub(at[i]); took < want || took > want+time.Second {
			t.Errorf("asked again after %v, want %v", took, want)
		}
	}

	// A read past its time.
	slow := &skNet{t: t, cloud: newStubCloud(t)}
	times := memTimes
	times.Export = 300 * time.Millisecond
	sa, sd := slow.memMachine("dev_1", times), slow.memMachine("dev_4", memTimes)
	slow.a = sa
	slow.converge("both reported", func() bool { return slow.alike(sa, sd) })
	gate := make(chan struct{})
	defer close(gate)
	sd.set(func() { sd.gate = gate })
	sd.mem().new(memDoc(memNote), "record")
	slow.until("other", func() bool {
		sd.frame(false)
		sa.frame(false)
		return slow.cloud.memLast("dev_1").Failed["dev_4"] == "other"
	})

	// Exit 1: the peer's sync is off while Cloud still names it.
	one := memNet(t, "dev_1", "dev_4")
	oa, od := one.machines[0], one.machines[1]
	od.mem().new(memDoc(memNote), "record")
	one.converge("copied", func() bool { return one.alike(oa, od) })
	od.haltMemory()
	od.mem().ok("", "sync", "off")
	digest := strings.Repeat("e", 64)
	shows := func(digest string, sync bool) {
		one.cloud.set(func() {
			r := *one.cloud.machine("dev_4").memory.last()
			r.Digest, r.Sync = digest, sync
			one.cloud.machine("dev_4").memory.reports = append(one.cloud.machine("dev_4").memory.reports, &r)
			one.cloud.memChanged()
		})
	}
	shows(digest, true)
	one.converge("other", func() bool { return one.cloud.memLast("dev_1").Failed["dev_4"] == "other" })
	asked := len(od.memExports())
	for range 3 {
		one.cloud.set(one.cloud.memChanged)
		one.settle()
	}
	if got := len(od.memExports()); got != asked {
		t.Errorf("an exit 1 was asked again %d times with the same digest", got-asked)
	}
	shows(strings.Repeat("f", 64), true)
	one.converge("asked again at another digest", func() bool { return len(od.memExports()) == asked+1 })
	shows(strings.Repeat("f", 64), false)
	one.converge("gone from the peers", func() bool { return len(one.cloud.memLast("dev_1").Failed) == 0 })
	shows(strings.Repeat("f", 64), true)
	one.converge("asked again once back", func() bool { return len(od.memExports()) == asked+2 })
}

// Reports follow Skills' rule: a new tag brings one, an unchanged report none, at most one in
// Between; a 404 none until a connection's first lease, a 403 memory_person_required none
// until the account changes; no answer, a 409, a 429 and a 5xx go again from Retry, doubling.
func TestMemorySyncReports(t *testing.T) {
	t.Parallel()
	times := memTimes
	times.Between = 300 * time.Millisecond
	n := &skNet{t: t, cloud: newStubCloud(t)}
	b := n.memMachine("dev_2", times)
	n.a = b
	n.converge("reported", func() bool { return n.cloud.memLast("dev_2").Digest != "" })
	reports := func() int { return len(n.cloud.memAt("dev_2")) }
	before := reports()
	for range 5 {
		b.frame(false)
		n.settle()
	}
	if got := reports(); got != before {
		t.Errorf("an unchanged report went %d times", got-before)
	}
	n.cloud.set(n.cloud.memChanged)
	n.converge("a new tag brings a report", func() bool { return reports() == before+1 })

	// At most one in Between.
	for i := range 4 {
		b.mem().new(memDoc(memNote, fmt.Sprintf(`title: "Run %d"`, i)), "record")
		time.Sleep(100 * time.Millisecond)
	}
	n.converge("the last write reported", func() bool { return len(n.cloud.memLast("dev_2").Digest) == 64 && len(b.stored()) == 4 })
	at := n.cloud.memAt("dev_2")
	for i := 1; i < len(at); i++ {
		if at[i].Sub(at[i-1]) < times.Between-50*time.Millisecond { // as the route saw them come
			t.Errorf("two reports %v apart", at[i].Sub(at[i-1]))
		}
	}

	// A 404, then a 403.
	n.cloud.set(func() { n.cloud.statuses = []int{404}; n.cloud.memChanged() })
	n.converge("a 404", func() bool {
		n.cloud.mu.Lock()
		defer n.cloud.mu.Unlock()
		return len(n.cloud.statuses) == 0
	})
	before = reports()
	for range 3 {
		n.cloud.set(n.cloud.memChanged)
		n.settle()
	}
	if got := reports(); got != before {
		t.Errorf("%d reports after a 404, before a first lease", got-before)
	}
	n.cloud.set(func() { n.cloud.machine("dev_2").team = true })
	b.frame(true)
	n.converge("a report at a first lease", func() bool { return reports() == before+1 })
	before = reports()
	for range 3 {
		n.cloud.set(n.cloud.memChanged)
		b.frame(true)
		n.settle()
	}
	if got := reports(); got != before {
		t.Errorf("%d reports after a 403", got-before)
	}
	n.cloud.set(func() { n.cloud.machine("dev_2").team = false })
	b.set(func() { b.account = "carol" })
	n.converge("a report under another account", func() bool { return reports() == before+1 })

	// No answer.
	before = reports()
	n.cloud.set(func() { n.cloud.statuses = []int{409, 429, 503, 500}; n.cloud.memChanged() })
	n.converge("four retries", func() bool { return reports() >= before+5 })
	at = n.cloud.memAt("dev_2")[before:]
	for i, want := range []time.Duration{50, 100, 200, 400} {
		if took := at[i+1].Sub(at[i]); took < want*time.Millisecond {
			t.Errorf("a report went again after %v, want %vms", took, want)
		}
	}
}

// A report that differs from one that got no answer goes at once, not after the retry: here
// the copy the pass made once the answer failed.
func TestMemorySyncChangedReportAfterNoAnswer(t *testing.T) {
	t.Parallel()
	times := memTimes
	times.Day, times.Retry, times.RetryMax = 2*time.Second, time.Hour, time.Hour
	n := &skNet{t: t, cloud: newStubCloud(t)}
	a, d := n.memMachine("dev_1", times), n.memMachine("dev_4", times)
	n.a = a
	n.converge("both reported", func() bool { return n.alike(a, d) })
	d.set(func() { d.mode = "blocked" })
	d.mem().new(memDoc(memNote), "record")
	n.converge("blocked", func() bool { return n.cloud.memLast("dev_1").Failed["dev_4"] == "blocked" })
	before := len(n.cloud.memAt("dev_1"))
	n.cloud.set(func() { n.cloud.machine("dev_1").memory.down = true })
	d.set(func() { d.mode = "" })
	n.until("copied after the day", func() bool { a.frame(false); d.frame(false); return maps.Equal(a.stored(), d.stored()) })
	n.until("the changed report sent", func() bool { a.frame(false); d.frame(false); return len(n.cloud.memAt("dev_1")) >= before+2 })
}

// The day's report goes once a day with nothing new.
func TestMemorySyncDailyReport(t *testing.T) {
	t.Parallel()
	times := memTimes
	times.Day = time.Second
	n := &skNet{t: t, cloud: newStubCloud(t)}
	b := n.memMachine("dev_2", times)
	n.a = b
	n.converge("reported", func() bool { return n.cloud.memLast("dev_2").Digest != "" })
	before := len(n.cloud.memAt("dev_2"))
	n.until("two days", func() bool { b.frame(false); return len(n.cloud.memAt("dev_2")) >= before+2 })
}

// A peer offline is not dialed; its presence starts the copy. A looks at its memory only
// when told to, so nothing else starts it.
func TestMemorySyncPresence(t *testing.T) {
	t.Parallel()
	n := &skNet{t: t, cloud: newStubCloud(t)}
	times := memTimes
	times.Poll = time.Hour
	a, d := n.memMachine("dev_1", times), n.memMachine("dev_4", memTimes)
	n.a = a
	n.converge("both reported", func() bool { return n.alike(a, d) })
	d.set(func() { d.hidden = true })
	d.mem().new(memDoc(memNote), "record")
	n.converge("A knows D's digest", func() bool { return n.cloud.memLast("dev_1").Digest != n.cloud.memLast("dev_4").Digest })
	d.set(func() { d.hidden = false })
	for range 3 {
		n.settle()
	}
	if len(d.memExports()) != 0 || len(a.stored()) != 0 {
		t.Fatalf("a peer was dialed while offline, or with no presence")
	}
	a.presence("dev_4")
	n.converge("copied", func() bool { return n.alike(a, d) })
}

// Memory read with other machines' files: a received record counts toward no skill
// candidate, a workload takes the oldest standing note's spelling, and a hostname two
// machines share makes a conclusion neither's.
func TestMemorySyncReadsOthers(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	ga, gb := &grow{sk: a.sk, m: a.mem()}, &grow{sk: b.sk, m: b.mem(), n: 100}
	ga.dir, gb.dir = ga.m.dir, gb.m.dir
	day := time.Now().Add(-5 * 24 * time.Hour).Truncate(24 * time.Hour)
	ga.note(day.Add(9*time.Hour), "deploy", "failed")
	ga.note(day.Add(15*time.Hour), "deploy", "corrected")
	ga.note(day.Add(34*time.Hour), "deploy", "verified")
	n.converge("A's notes on B", func() bool { return len(b.stored()) == 3 && n.alike(a, b) })
	candidate := "A skill for deploy is worth drafting (3 records since "
	if !strings.Contains(ga.brief(ga.m.dir), candidate) || strings.Contains(gb.brief(gb.m.dir), "worth drafting") {
		t.Errorf("A's brief %q, B's %q", ga.brief(ga.m.dir), gb.brief(gb.m.dir))
	}
	gb.note(day.Add(10*time.Hour), "deploy", "failed")
	gb.note(day.Add(16*time.Hour), "deploy", "corrected")
	gb.note(day.Add(35*time.Hour), "deploy", "verified")
	n.converge("B's notes on A", func() bool { return len(a.stored()) == 6 && n.alike(a, b) })
	if !strings.Contains(ga.brief(ga.m.dir), candidate) || !strings.Contains(gb.brief(gb.m.dir), candidate) {
		t.Errorf("A's brief %q, B's %q", ga.brief(ga.m.dir), gb.brief(gb.m.dir))
	}
	ga.ok("", "reject", "--workload", "deploy", "--scope", "project:app", "--author", "bella", "--reason", "not worth it")
	if strings.Contains(ga.brief(ga.m.dir), "worth drafting") || !strings.Contains(gb.brief(gb.m.dir), candidate) {
		t.Errorf("after a rejection on A: A's brief %q, B's %q", ga.brief(ga.m.dir), gb.brief(gb.m.dir))
	}

	// One spelling.
	ga.note(day.Add(-48*time.Hour), "ios-release", "verified")
	gb.note(day.Add(-24*time.Hour), "ios_release", "verified")
	n.converge("the notes on both", func() bool { return len(a.stored()) == 8 && n.alike(a, b) })
	for _, m := range []*mem{ga.m, gb.m} {
		m.refused(`workload "ios_release" is written "ios-release" here: write that`, memDoc(memNote, `workload: "ios_release"`), "record")
		m.new(memDoc(memNote, `workload: "ios-release"`), "record")
	}

	// A hostname.
	host, _ := os.Hostname()
	host = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), "."), ".local")
	conclusion := func(id, machine, claim string) {
		memPut(t, a.mem().store, "app", "knowledge", id, "created: \"2026-12-01T00:00:00.000000Z\"\ntopic: \"fan\"\nclaim: \""+claim+"\"\nbasis: \"user_stated\"\nauthor: \"bella\"\nmachine: \""+machine+"\"\nom_tool: \"test-tool\"\nom_version: \"0.0.0\"\n")
	}
	conclusion("K-20261201T000000.000000Z-0000000a", host, "The fan of the shared host is loud")
	conclusion("K-20261201T000000.000000Z-0000000b", "node-b", "The fan of node-b is loud")
	n.converge("the conclusions on B", func() bool { return n.alike(a, b) && len(b.stored()) == len(a.stored()) })
	b.mem().names(`{"device_id":"dev_2","self":"node-b"}`)
	brief := b.mem().ok("", "brief")
	if strings.Contains(brief, "shared host") || !strings.Contains(brief, "The fan of node-b is loud") {
		t.Errorf("B's brief:\n%s", brief)
	}
}

// The start, or block, of an exec of exactly om memory export names memory while this
// machine's sync is on, from any app, whether or not commands are recorded.
func TestLogNamesAMemoryExport(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.ok("", "sync", "on")
	export := "om memory export"
	if got := daemon.ExportedMemory("exec", export, m.home); got != "export" {
		t.Errorf("an export names %q", got)
	}
	for _, command := range []string{"/usr/bin/om memory export", "./om memory export", export + " ", " " + export, export + "\n",
		"om  memory export", export + " x", "om memory export; id", "om memory sync", "om skills export pdf@sha256:" + strings.Repeat("0", 64)} {
		if got := daemon.ExportedMemory("exec", command, m.home); got != "" {
			t.Errorf("%q names %q", command, got)
		}
	}
	for _, kind := range []string{"shell", "sftp"} {
		for _, command := range []string{"", export} {
			if got := daemon.ExportedMemory(kind, command, m.home); got != "" {
				t.Errorf("%s %q names %q", kind, command, got)
			}
		}
	}
	m.ok("", "sync", "off")
	if got := daemon.ExportedMemory("exec", export, m.home); got != "" {
		t.Errorf("with sync off an export names %q", got)
	}
	m.ok("", "sync", "on")

	// No test here drives a session of OM SSH, so these write the records as a session's
	// launch does, with the memory ExportedMemory names.
	_, key, _ := ed25519.GenerateKey(nil)
	l := daemon.OpenLog(filepath.Join(t.TempDir(), "log"), "dev_target", key)
	t.Cleanup(l.Stop)
	l.Start()
	source, s := lease(1)
	for _, app := range []string{"Memory", "Skills"} {
		visit := l.Enter(source, s, app)
		for _, c := range []struct {
			r     daemon.Record
			after string
		}{
			{daemon.Record{Type: "start"}, `"kind":"exec"`},
			{daemon.Record{Type: "start", Command: export}, `"command":"` + export + `"`},
			{daemon.Record{Type: "block", Rule: "lock"}, `"kind":"exec"`},
			{daemon.Record{Type: "block", Command: export, Rule: "No memory"}, `"command":"` + export + `"`},
		} {
			c.r.Session, c.r.Kind, c.r.Memory = strings.Repeat("a", 24), "exec", daemon.ExportedMemory("exec", export, m.home)
			if err := visit.Write(c.r); err != nil {
				t.Fatal(err)
			}
			f, _ := l.Frame()
			line := f.Records[len(f.Records)-1]
			var got daemon.Record
			if err := json.Unmarshal(line, &got); err != nil {
				t.Fatal(err)
			}
			if got.Memory != "export" || got.Sign(key) != got.Sig || !strings.Contains(string(line), c.after+`,"memory":"export",`) {
				t.Errorf("from %s recorded %s", app, line)
			}
		}
		visit.Leave()
	}
}
