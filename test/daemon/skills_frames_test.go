package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/coder/websocket/wsjson"
)

// What Cloud's frames say of the account's skills reaches the device: the tag of a lease and
// of a renewal, a changed that carries a read, and another machine's presence.
func TestSkillsFrames(t *testing.T) {
	t.Parallel()
	c, e, _ := start(t)
	frames := make(chan daemon.SkillsFrame, 16)
	// The device takes an import that is a JSON object.
	took := "im_" + strings.Repeat("b", 24)
	e.skills = func(f daemon.SkillsFrame) string {
		frames <- f
		if bytes.HasPrefix(f.Import, []byte("{")) {
			return took
		}
		return ""
	}
	next := func(what string) daemon.SkillsFrame {
		t.Helper()
		select {
		case f := <-frames:
			return f
		case <-time.After(5 * time.Second):
			t.Fatalf("the device was not told of %s", what)
			return daemon.SkillsFrame{}
		}
	}
	tagged := func(f daemon.SkillsFrame, tag string, first bool) bool {
		return f.Lease && f.Tag != nil && *f.Tag == tag && f.First == first && f.Read == nil && f.Presence == ""
	}
	p := c.presence()

	// A connection's first lease, with the account's tag.
	lease := frame(p.renewal(), "r1", 60000, granted())
	lease["skills"] = "tag-1"
	p.write(lease)
	e.want(t, "apply r1")
	p.applied(t, "r1")
	if f := next("the first lease"); !tagged(f, "tag-1", true) {
		t.Fatalf("the first lease told the device %+v", f)
	}

	// The renewal a changed brings carries the tag: a tag Cloud changed is acted on then, and
	// without the changed at the next renewal, which the daemon sends every 20 seconds.
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000, "skills": "tag-2"})
	if f := next("a renewal"); !tagged(f, "tag-2", false) {
		t.Fatalf("a renewal told the device %+v", f)
	}
	// Before any tag it is "", and a frame without skills, as a team's presence's, is null.
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000, "skills": ""})
	if f := next("a renewal"); !tagged(f, "", false) {
		t.Fatalf("a renewal before any tag told the device %+v", f)
	}
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000})
	if f := next("a renewal"); !f.Lease || f.Tag != nil || f.First {
		t.Fatalf("a renewal without skills told the device %+v", f)
	}
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000, "skills": nil})
	if f := next("a renewal"); !f.Lease || f.Tag != nil {
		t.Fatalf("a renewal whose skills is null told the device %+v", f)
	}

	// The same lease again, with another tag, is not a connection's first.
	p.changed()
	lease = frame(p.renewal(), "r1", 60000, granted())
	lease["skills"] = "tag-3"
	p.write(lease)
	if f := next("a lease"); !tagged(f, "tag-3", false) {
		t.Fatalf("a later lease told the device %+v", f)
	}

	// A changed with a read asks for the read alone: nothing else changed, and nothing is renewed.
	changes := e.changes.Load()
	read := daemon.SkillsRead{ID: "rd_" + strings.Repeat("a", 24), Key: "personal/pdf", Version: "sha256:" + strings.Repeat("1", 64), File: "SKILL.md", Base: "sha256:" + strings.Repeat("2", 64)}
	p.write(map[string]any{"type": "changed", "read": read})
	if f := next("a changed with a read"); f.Read == nil || *f.Read != read || f.Lease || f.Tag != nil || f.Presence != "" {
		t.Fatalf("a changed with a read told the device %+v", f)
	}
	if e.changes.Load() != changes {
		t.Fatal("a changed with a read was told as a change")
	}
	// A base of null is none.
	p.write(map[string]any{"type": "changed", "read": map[string]any{"id": read.ID, "key": read.Key, "version": read.Version, "file": read.File, "base": nil}})
	if f := next("a changed with a read"); f.Read == nil || f.Read.Base != "" || f.Read.File != read.File {
		t.Fatalf("a changed with a read whose base is null told the device %+v", f)
	}
	// A changed with an import gives the device the import unread, and one it takes is
	// answered with taking, on that socket.
	job := map[string]any{"id": took, "kind": "link", "link": "https://github.com/example/skills/tree/main/skills/pdf", "ref": "main", "commit": strings.Repeat("c", 40)}
	p.write(map[string]any{"type": "changed", "import": job})
	var given map[string]any
	if f := next("a changed with an import"); json.Unmarshal(f.Import, &given) != nil || !reflect.DeepEqual(given, job) || f.Read != nil || f.Lease || f.Presence != "" {
		t.Fatalf("a changed with an import told the device %+v", f)
	}
	if m := p.read(); m["type"] != "taking" || m["id"] != took || len(m) != 2 {
		t.Fatalf("frame %v after a taken import, want taking", m)
	}
	// One it does not take, whatever it holds, is answered with nothing.
	p.write(map[string]any{"type": "changed", "import": "not a job"})
	if f := next("a changed with an import"); string(f.Import) != `"not a job"` {
		t.Fatalf("a changed with a malformed import told the device %+v", f)
	}
	if e.changes.Load() != changes {
		t.Fatal("a changed with an import was told as a change")
	}
	// None renewed, and the socket stays: the next frame the machine sends confirms an update Cloud asks for.
	e.updates.Store(true)
	p.write(map[string]string{"type": "update", "id": strings.Repeat("0", 32)})
	e.want(t, "update")
	if m := p.read(); m["type"] != "updating" {
		t.Fatalf("frame %v after a changed with a read, want the update's confirmation", m)
	}
	// reads, of an older Cloud, is no field of a frame: a changed with it is a change.
	p.write(map[string]any{"type": "changed", "reads": true})
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000, "skills": "tag-4"})
	if f := next("a renewal"); !tagged(f, "tag-4", false) || e.changes.Load() != changes+1 {
		t.Fatalf("a changed with reads told the device %+v", f)
	}
	// Another machine's presence.
	p.write(map[string]any{"type": "presence", "device_id": "dev_9", "name": "linux-9", "online": true})
	if f := next("a presence"); f.Presence != "dev_9" || f.Lease || f.Read != nil {
		t.Fatalf("a presence told the device %+v", f)
	}
	select {
	case f := <-frames:
		t.Fatalf("the device was told %+v", f)
	case <-time.After(200 * time.Millisecond):
	}
}

// A tag Cloud changed whose changed never arrived is acted on within 25 seconds: the daemon
// renews every 20 seconds, and that renewal's reply carries the tag.
func TestSkillsTagWithoutAChanged(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the daemon's own renewal")
	}
	t.Parallel()
	c, e, _ := start(t)
	frames := make(chan daemon.SkillsFrame, 16)
	e.skills = func(f daemon.SkillsFrame) string { frames <- f; return "" }
	p := c.presence()
	lease := frame(p.renewal(), "r1", 60000, granted())
	lease["skills"] = "tag-1"
	p.write(lease)
	e.want(t, "apply r1")
	p.applied(t, "r1")
	if f := <-frames; !f.Lease || f.Tag == nil || *f.Tag != "tag-1" {
		t.Fatalf("the first lease told the device %+v", f)
	}

	changed := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	for {
		var m map[string]any
		if err := wsjson.Read(ctx, p.conn, &m); err != nil {
			t.Fatalf("no renewal within 25 seconds: %v", err)
		}
		if m["type"] == "renew" {
			p.write(map[string]any{"type": "renewed", "seq": m["seq"], "ttl_ms": 60000, "skills": "tag-2"})
			break
		}
	}
	select {
	case f := <-frames:
		if !f.Lease || f.Tag == nil || *f.Tag != "tag-2" || f.First {
			t.Fatalf("the renewal told the device %+v", f)
		}
	case <-time.After(25*time.Second - time.Since(changed)):
		t.Fatal("the device was not told of the tag within 25 seconds")
	}
}

// An import a notice gives the machine is taken only while no pass runs, under a lease with a
// target and a lock of this device's active account, and is run by the next pass before its
// report, once: the reply that carries it too does not run it again.
func TestSkillsImportFromNotice(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	v, origin := n.hosted()
	const repo = "git.example.com/team/skills.git"
	v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs\n"))
	a.git = a.program("git", "#!/bin/sh\necho \"$*\" >> "+filepath.ToSlash(a.path("git.log"))+"\nexec git \"$@\"\n")
	a.start()
	n.settle()
	notice := func(s *daemon.SkillsSync, job any) string {
		raw, _ := json.Marshal(job)
		return s.Frame(daemon.SkillsFrame{Import: raw})
	}
	running := func() *daemon.SkillsSync {
		a.n.mu.Lock()
		defer a.n.mu.Unlock()
		return a.sync
	}
	link := origin + "/git/" + repo

	id := n.cloud.ask("dev_1", map[string]any{"kind": "link", "link": link})
	reports := n.cloud.reports("dev_1")
	if took := notice(running(), map[string]any{"id": id, "kind": "link", "link": link}); took != id {
		t.Fatalf("the notice's import was taken as %q", took)
	}
	a.frame(false) // the renewal the changed after it brings
	n.until("the import's result", func() bool { return n.cloud.result("dev_1", id) != nil })
	var first string
	n.cloud.set(func() { first = string(n.cloud.machine("dev_1").sent[reports]) })
	if result := n.cloud.result("dev_1", id); result["state"] != "ready" || !strings.Contains(first, `"id":"`+id+`"`) {
		t.Fatalf("the import's result %v, and the first report after the notice:\n%.500s", result, first)
	}
	fetches := strings.Count(a.read("git.log"), " fetch ")
	n.cloud.do(func() { delete(n.cloud.machine("dev_1").results, id) })
	n.settle()
	if n.cloud.result("dev_1", id) != nil || strings.Count(a.read("git.log"), " fetch ") != fetches {
		t.Fatalf("the reply's copy of a taken import ran again:\n%s", a.read("git.log"))
	}

	// Not while a pass runs: one held as it sends its report.
	gate := make(chan struct{})
	held := make(chan struct{}, 1)
	a.set(func() {
		a.posts = func(route string) error {
			if route == "skills" {
				held <- struct{}{}
				<-gate
			}
			return nil
		}
	})
	n.cloud.do(func() {})
	a.frame(false)
	<-held
	busy := "im_" + strings.Repeat("a", 24)
	if took := notice(running(), map[string]any{"id": busy, "kind": "link", "link": link}); took != "" {
		t.Errorf("a pass ran, and the import was taken as %q", took)
	}
	a.set(func() { a.posts = nil })
	close(gate)
	n.settle()
	a.halt()

	// Of a sync with no pass running, so that only what the notice holds and the lock decide.
	fresh := func() *daemon.SkillsSync { return daemon.NewSkillsSync(a.home, a.id, a.host(), a, a.times) }
	job := map[string]any{"id": "im_" + strings.Repeat("c", 24), "kind": "upload"}
	s := fresh()
	if took := notice(s, job); took != job["id"] || notice(s, job) != "" {
		t.Fatalf("an upload was taken as %q, or taken twice", took)
	}
	for what, job := range map[string]any{
		"text": "a job", "a list": []int{1}, "a number for an ID": map[string]any{"id": 5, "kind": "link"},
		"another ID": map[string]any{"id": "rd_" + strings.Repeat("c", 24), "kind": "link", "link": link},
		"an update":  map[string]any{"id": job["id"], "kind": "update", "key": "personal/docs"},
	} {
		if took := notice(fresh(), job); took != "" {
			t.Errorf("%s was taken as %q", what, took)
		}
	}
	a.set(func() { a.signedIn = false })
	if took := notice(fresh(), job); took != "" {
		t.Errorf("under a lease without a target, an import was taken as %q", took)
	}
	a.set(func() { a.signedIn = true })
	was := a.read(".openmachine/skills.lock")
	for what, change := range map[string]map[string]any{"another device's": {"device": "dev_9"}, "an inactive": {"active": false}, "a signed out": {"code": "signed_out"}} {
		var lock map[string]any
		json.Unmarshal([]byte(was), &lock)
		account := lock["account"].(map[string]any)
		for k, v := range change {
			account[k] = v
		}
		raw, _ := json.Marshal(lock)
		a.write(".openmachine/skills.lock", string(raw))
		if took := notice(fresh(), job); took != "" {
			t.Errorf("with %s account in the lock, an import was taken as %q", what, took)
		}
	}
}
