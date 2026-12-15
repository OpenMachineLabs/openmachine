package daemon

// Skills and memory across machines: each machine is a home under /tmp with its own skills
// sync and memory sync, as the daemon runs them, signing its requests to a stub Cloud; a
// machine reaches another over OM SSH to an SSH server in this process, which runs om skills
// export or om memory export on the holder's home and writes the holder's records.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/crypto/ssh"
)

// skTimes are a sync's waits, shortened: a test's minute is 40 milliseconds.
var skTimes = daemon.SkillsTimes{Between: time.Millisecond, Poll: 10 * time.Millisecond, Local: time.Hour, Retry: 50 * time.Millisecond,
	RetryMax: 400 * time.Millisecond, Minute: 40 * time.Millisecond}

// A skNet is one test's account: the stub Cloud and its machines, the first of them a.
type skNet struct {
	t     *testing.T
	cloud *stubCloud
	a     *skMachine

	mu       sync.Mutex
	machines []*skMachine
}

// A skMachine is one machine: its home, its sync and its OM SSH server.
type skMachine struct {
	*sk
	n      *skNet
	id     string
	key    ed25519.PrivateKey
	signer ssh.Signer
	ln     net.Listener
	log    *daemon.Log
	times  daemon.SkillsTimes

	// Under n.mu.
	sync      *daemon.SkillsSync
	stop      func()
	memory    *daemon.MemorySync
	memStop   func()
	leased    bool                     // it holds a current lease
	offline   bool                     // set offline: its frames come, and its lease is not used
	signedIn  bool                     // whose target is set
	account   string                   // the account its lease is of
	team      bool                     // that account is a team's
	hidden    bool                     // the account view shows it offline
	tagless   bool                     // its frames carry no skills, as a team's presence's
	cut       map[string]bool          // the machines Connections does not let it reach
	down      bool                     // its OM SSH answers nobody
	mode      string                   // how its export answers: "", old, blocked, silent, wrong, forged, read-only or dropped
	wrong     string                   // the version a wrong holder gives instead
	tar       []byte                   // what a forged om memory export prints
	manifests [][]byte                 // what each om memory export read
	printed   []int64                  // and how many bytes it printed
	record    bool                     // its account records commands
	ran       []string                 // the commands run on it over OM SSH
	ranAt     []time.Time              // when each began
	posts     func(route string) error // before each signed request: an error is Cloud not reached
	posted    func(route string)       // after each, before the daemon acts on its answer
	gate      chan struct{}            // its export waits for this to close
}

// skNetwork returns an account with one machine, dev_1, signed in and syncing.
func skNetwork(t *testing.T) *skNet {
	t.Helper()
	n := &skNet{t: t, cloud: newStubCloud(t)}
	n.a = n.machine(skHome(t), "dev_1")
	n.a.start()
	return n
}

// add gives the account one more machine, signed in and syncing.
func (n *skNet) add(id string) *skMachine {
	n.t.Helper()
	m := n.idle(id)
	m.start()
	return m
}

// idle gives the account one more machine whose sync has not started.
func (n *skNet) idle(id string) *skMachine {
	n.t.Helper()
	dir, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() {
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(path, 0o700)
			}
			return nil
		})
		os.RemoveAll(dir)
	})
	home, err := filepath.EvalSymlinks(dir)
	if err != nil {
		n.t.Fatal(err)
	}
	s := &sk{t: n.t, home: home}
	if n.a != nil {
		s.skHost = n.a.skHost
	}
	s.write(".local/state/openmachine-om/names.json", `{"device_id":"`+id+`","self":"`+id+`","hosts":[]}`)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		n.t.Fatal(err)
	}
	return n.machine(s, id)
}

func (n *skNet) machine(s *sk, id string) *skMachine {
	n.t.Helper()
	public, key, _ := ed25519.GenerateKey(nil)
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		n.t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		n.t.Fatal(err)
	}
	m := &skMachine{sk: s, n: n, id: id, key: key, signer: signer, ln: ln, times: skTimes, leased: true, signedIn: true, account: "bella", cut: map[string]bool{}}
	m.log = daemon.OpenLog(filepath.Join(n.t.TempDir(), "log"), id, key)
	n.t.Cleanup(m.log.Stop)
	m.log.Start()
	n.cloud.set(func() { n.cloud.keys[id] = public })
	n.mu.Lock()
	n.machines = append(n.machines, m)
	n.mu.Unlock()
	go m.serve()
	n.t.Cleanup(func() {
		ln.Close()
		n.mu.Lock()
		stop, memStop := m.stop, m.memStop
		n.mu.Unlock()
		for _, stop := range []func(){stop, memStop} {
			if stop != nil {
				stop()
			}
		}
	})
	return m
}

// start starts the machine's sync, as a daemon that starts does; again, as one that restarts.
func (m *skMachine) start() {
	m.halt()
	ctx, cancel := context.WithCancel(context.Background())
	s := daemon.NewSkillsSync(m.home, m.id, m.host(), m, m.times)
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	m.n.mu.Lock()
	m.sync, m.stop = s, func() { cancel(); <-done }
	m.n.mu.Unlock()
}

// halt stops the machine's sync, as a daemon that stops.
func (m *skMachine) halt() {
	m.n.mu.Lock()
	stop := m.stop
	m.sync, m.stop = nil, nil
	m.n.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// set changes the machine's state under the account's lock.
func (m *skMachine) set(change func()) {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	change()
}

func (m *skMachine) alias() string { return "m-" + strings.ReplaceAll(m.id, "_", "-") }

// Lease is the machine's lease: its hosts are the account's other machines, but those cut.
func (m *skMachine) Lease() *daemon.Lease {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	if !m.leased || m.offline {
		return nil
	}
	l := &daemon.Lease{}
	if !m.signedIn {
		return l
	}
	l.Target = &daemon.Target{GrantID: "g", GrantRevision: 3, Policy: json.RawMessage(`{"revision":1,"mode":"workspace","folders":["/srv/app"]}`)}
	for _, o := range m.n.machines {
		if o != m && o.account == m.account && o.signedIn && !m.cut[o.id] {
			// The user it signs in as tells the holder, which takes any, who asks.
			l.Hosts = append(l.Hosts, daemon.Host{DeviceID: o.id, Key: string(ssh.MarshalAuthorizedKey(o.signer.PublicKey())), User: m.id, Aliases: []string{o.alias()}})
		}
	}
	return l
}

func (m *skMachine) Account() string {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	return m.account
}

func (m *skMachine) Person() bool {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	return !m.team
}

func (m *skMachine) Online(device string) bool {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	return slices.ContainsFunc(m.n.machines, func(o *skMachine) bool { return o.id == device && !o.hidden })
}

func (m *skMachine) Name(device string) string {
	return map[string]string{"dev_1": "mac-1", "dev_2": "linux-2", "dev_3": "linux-3"}[device]
}

func (m *skMachine) Post(ctx context.Context, route, kind string, body []byte, limit int64) (int, http.Header, []byte, error) {
	m.n.mu.Lock()
	posts := m.posts
	m.n.mu.Unlock()
	if posts != nil {
		if err := posts(route); err != nil {
			return 0, nil, nil, err
		}
	}
	status, header, answer, err := daemon.DevicePost(m.n.cloud.Client(), m.n.cloud.URL, m.id, m.key)(ctx, route, kind, body, limit)
	m.n.mu.Lock()
	posted := m.posted
	m.n.mu.Unlock()
	if posted != nil {
		posted(route)
	}
	return status, header, answer, err
}

// Dial opens an OM SSH stream to the machine alias names, as the daemon's does: the app's line first.
func (m *skMachine) Dial(alias, app string) (net.Conn, error) {
	m.n.mu.Lock()
	var to *skMachine
	for _, o := range m.n.machines {
		if o.alias() == alias {
			to = o
		}
	}
	down, silent := to == nil || to.down, to != nil && to.mode == "silent"
	m.n.mu.Unlock()
	switch {
	case down:
		return nil, fmt.Errorf("%s is %w", alias, daemon.ErrUnreachable)
	case silent:
		return nil, errors.New("i/o timeout")
	}
	c, err := net.Dial("tcp", to.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(c, "OM-APP "+app+"\r\n"); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// A skStream is a connection read through the reader that took its app's line.
type skStream struct {
	net.Conn
	r *bufio.Reader
}

func (s skStream) Read(p []byte) (int, error) { return s.r.Read(p) }

// serve is the machine's OM SSH: every source is admitted, and its sessions recorded.
func (m *skMachine) serve() {
	for {
		c, err := m.ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			r := bufio.NewReaderSize(c, 64)
			app := daemon.ReadApp(r)
			cfg := &ssh.ServerConfig{NoClientAuth: true}
			cfg.AddHostKey(m.signer)
			sc, chans, reqs, err := ssh.NewServerConn(skStream{c, r}, cfg)
			if err != nil {
				return
			}
			defer sc.Close()
			go ssh.DiscardRequests(reqs)
			m.n.mu.Lock()
			mode := m.mode
			m.n.mu.Unlock()
			source := daemon.Source{DeviceID: sc.User(), NodeKey: "nodekey:" + sc.User(), GrantRevision: 5}
			if mode == "read-only" {
				source.Limit = "read_only"
			}
			visit := m.log.Enter(m.Lease(), source, app)
			defer visit.Leave()
			for nch := range chans {
				if nch.ChannelType() != "session" {
					nch.Reject(ssh.UnknownChannelType, "sessions only")
					continue
				}
				ch, reqs, err := nch.Accept()
				if err != nil {
					return
				}
				go m.session(ch, reqs, visit, mode)
			}
		}()
	}
}

// session runs one session's command, an exec, and records its start.
func (m *skMachine) session(ch ssh.Channel, reqs <-chan *ssh.Request, visit *daemon.Visit, mode string) {
	defer ch.Close()
	for req := range reqs {
		if req.Type != "exec" {
			req.Reply(false, nil)
			continue
		}
		var exec struct{ Command string }
		ssh.Unmarshal(req.Payload, &exec)
		req.Reply(true, nil)
		m.n.mu.Lock()
		m.ran, m.ranAt = append(m.ran, exec.Command), append(m.ranAt, time.Now())
		record, wrong, gate := m.record, m.wrong, m.gate
		m.n.mu.Unlock()
		if gate != nil {
			<-gate
		}
		start := daemon.Record{Type: "start", Session: fmt.Sprint("s", len(exec.Command)), Kind: "exec", Skill: daemon.ExportedSkill("exec", exec.Command, m.home),
			Memory: daemon.ExportedMemory("exec", exec.Command, m.home)}
		if record {
			start.Command = exec.Command
		}
		status := 0
		spec, export := strings.CutPrefix(exec.Command, "om skills export ")
		memory := exec.Command == "om memory export"
		switch {
		case mode == "blocked":
			start.Type, start.Rule = "block", "no-om"
			status = 126
		case mode == "old":
			io.WriteString(ch.Stderr(), "usage: om skills add|list|show|update|rollback|remove|enable|disable|sync|recover\n")
			status = 2
		case !export && !memory:
			status = 127
		}
		visit.Write(start)
		if status == 0 && memory {
			var read bytes.Buffer
			out := &memCounted{Writer: ch}
			switch mode {
			case "dropped":
				return // no exit status: the connection drops
			case "forged":
				io.Copy(&read, ch)
				out.Write(m.tar)
			default:
				status = daemon.Memory("/x/bin/om", m.home, m.home, []string{"export"}, m.host().Now, io.TeeReader(ch, &read), out, ch.Stderr())
			}
			m.n.mu.Lock()
			m.manifests, m.printed = append(m.manifests, read.Bytes()), append(m.printed, out.n)
			m.n.mu.Unlock()
		} else if status == 0 && mode == "forged" {
			ch.Write(m.forged(spec))
		} else if status == 0 {
			if mode == "wrong" {
				spec = wrong
			}
			if mode == "read-only" {
				m.writable(false)
			}
			status = daemon.Skills("/x/bin/om", m.home, m.home, []string{"export", spec}, m.host(), strings.NewReader(""), ch, ch.Stderr())
			if mode == "read-only" {
				m.writable(true)
			}
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
		return
	}
}

// writable makes the machine's store writable, or not, as it is to a Read only session.
func (m *skMachine) writable(yes bool) {
	mode := os.FileMode(0o500)
	if yes {
		mode = 0o700
	}
	filepath.WalkDir(m.path(".openmachine"), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(path, mode)
		}
		return nil
	})
}

// exports are the versions asked of the machine's om skills export, in turn.
func (m *skMachine) exports() []string {
	m.n.mu.Lock()
	defer m.n.mu.Unlock()
	var specs []string
	for _, command := range m.ran {
		specs = append(specs, strings.TrimPrefix(command, "om skills export "))
	}
	return specs
}

// records are the machine's log's records.
func (m *skMachine) records() []daemon.Record {
	records, _ := held(m.t, m.log)
	return records
}

// frame sends the machine's syncs a lease frame with the account's tags, as a renewal brings.
func (m *skMachine) frame(first bool) {
	m.n.mu.Lock()
	s, memory, leased, tagless := m.sync, m.memory, m.leased, m.tagless
	m.n.mu.Unlock()
	if !leased {
		return
	}
	f := daemon.SkillsFrame{Lease: true, First: first}
	if !tagless {
		tag, memoryTag := m.n.cloud.tagNow(), m.n.cloud.memoryTag()
		f.Tag, f.Memory = &tag, &memoryTag
	}
	m.tell(s, memory, f)
}

// tell tells the machine's syncs, those started, of the frame f.
func (m *skMachine) tell(s *daemon.SkillsSync, memory *daemon.MemorySync, f daemon.SkillsFrame) {
	if s != nil {
		s.Frame(f)
	}
	if memory != nil {
		memory.Frame(f)
	}
}

// presence tells the machine's syncs that device came Online.
func (m *skMachine) presence(device string) {
	m.n.mu.Lock()
	s, memory := m.sync, m.memory
	m.n.mu.Unlock()
	m.tell(s, memory, daemon.SkillsFrame{Presence: device})
}

func (m *skMachine) idle() bool {
	m.n.mu.Lock()
	s, memory := m.sync, m.memory
	m.n.mu.Unlock()
	return (s == nil || s.Idle()) && (memory == nil || memory.Idle())
}

// settle gives every machine with a lease the account's tag, as its renewal after a changed
// does, until none has a pass running or due and the tag is the one they were given.
func (n *skNet) settle() {
	n.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for quiet := 0; quiet < 8; {
		if time.Now().After(deadline) {
			n.t.Fatal("the machines' skills and memory did not settle")
		}
		tag := n.cloud.tagNow() + " " + n.cloud.memoryTag()
		n.mu.Lock()
		machines := slices.Clone(n.machines)
		n.mu.Unlock()
		busy := false
		for _, m := range machines {
			m.frame(false)
			busy = busy || !m.idle()
		}
		if quiet++; busy || tag != n.cloud.tagNow()+" "+n.cloud.memoryTag() {
			quiet = 0
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// until waits for what to hold, with the machines left to their own triggers.
func (n *skNet) until(what string, holds func() bool) {
	n.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !holds(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			n.t.Fatalf("waited 20 seconds for %s", what)
		}
	}
}

// digest is the version the machine has name in use at, "" when it has none.
func (m *skMachine) digest(name string) string {
	if !m.exists(".openmachine/skills.lock") {
		return ""
	}
	if e := m.lock().Skills["personal/"+name]; e != nil && e.Digest != nil {
		return *e.Digest
	}
	return ""
}

// entry is the machine's lock's entry for name, which it must hold.
func (m *skMachine) entry(name string) *skSkill {
	m.t.Helper()
	e := m.lock().Skills["personal/"+name]
	if e == nil {
		m.t.Fatalf("%s has no entry for %s:\n%s", m.id, name, m.read(".openmachine/skills.lock"))
	}
	return e
}

// linked reports whether agents on the machine read the skill.
func (m *skMachine) linked(name string) bool {
	return m.link(".claude/skills/"+name) != "" && m.link(".agents/skills/"+name) != ""
}

// has reports whether the machine has name in use at digest, and linked.
func (m *skMachine) has(name, digest string) bool {
	return digest != "" && m.digest(name) == digest && m.linked(name)
}

// line is the machine's om skills list line for name, "" when it lists none.
func (m *skMachine) line(name string) string {
	m.t.Helper()
	_, out, _ := m.run("", "list")
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, name+" ") {
			return line
		}
	}
	return ""
}

// says fails the test unless the machine's list line for name holds each of texts.
func (m *skMachine) says(name string, texts ...string) {
	m.t.Helper()
	line := m.line(name)
	for _, text := range texts {
		if !strings.Contains(line, text) {
			_, out, _ := m.run("", "list")
			m.t.Fatalf("%s lists %s as %q, without %q:\n%s", m.id, name, line, text, out)
		}
	}
}

// added adds a skill named name to the machine from a folder of its own, with body in its
// SKILL.md, and returns the version installed.
func (m *skMachine) added(name, body string) string {
	m.t.Helper()
	m.write("src/"+name+"/SKILL.md", skMD(name, body))
	m.install(m.path("src/" + name))
	return m.digest(name)
}

// A machine can be idle until the next poll notices a command's change.
func (m *skMachine) waitForReport(name, version string) {
	m.t.Helper()
	m.n.until(m.id+" to report "+name+"@"+version, func() bool {
		e := m.n.cloud.last(m.id, name)
		return e != nil && e.Digest != nil && *e.Digest == version
	})
}

// TestSkillsReachAnotherMachine is acceptance 1: a skill added on A is offered; once B is
// wanted, B fetches it from A, checks and links it, and A's records hold the fetch.
func TestSkillsReachAnotherMachine(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	version := a.added("pdf", "# PDF\n")
	a.waitForReport("pdf", version)
	n.settle()

	s := n.cloud.skill("pdf")
	if s.version == nil || *s.version != version || !s.wanted("dev_1") || s.wanted("dev_2") {
		t.Fatalf("the account has pdf as %+v, want version %s on dev_1 alone", s, version)
	}
	if e := a.entry("pdf"); e.Cloud == nil || e.Cloud.Device != "dev_1" || e.Cloud.Version == nil || *e.Cloud.Version != version || e.Pin != nil {
		t.Fatalf("A's entry after its offer: %s", a.read(".openmachine/skills.lock"))
	}
	if b.exists(".openmachine/skills/personal/pdf") || len(a.exports()) != 0 {
		t.Fatal("B has a skill it is not wanted for")
	}

	n.cloud.target("pdf", "*")
	n.settle()
	if !b.has("pdf", version) {
		t.Fatalf("B did not install pdf:\n%s", b.read(".openmachine/skills.lock"))
	}
	if got := b.read(".claude/skills/pdf/SKILL.md"); got != skMD("pdf", "# PDF\n") {
		t.Fatalf("B reads %q", got)
	}
	if e := b.entry("pdf"); e.Approved == nil || e.Approved.Via != "local" || e.Cloud == nil || e.Cloud.Device != "dev_2" || e.Source["type"] != "dir" {
		t.Fatalf("B's entry: %s", b.read(".openmachine/skills.lock"))
	}
	b.says("pdf", "approved on another machine")
	if got, want := a.exports(), []string{"pdf@" + version}; !slices.Equal(got, want) {
		t.Fatalf("A exported %v, want %v", got, want)
	}
	// A's records: B's connect from the app Skills, and a start that names the skill, with recording off.
	var connect, start *daemon.Record
	for _, r := range a.records() {
		switch r.Type {
		case "connect":
			connect = &r
		case "start":
			start = &r
		}
	}
	if connect == nil || connect.App != "Skills" || connect.Source != "dev_2" {
		t.Fatalf("A's connect record: %+v", connect)
	}
	if start == nil || start.Skill != "pdf@"+version || start.Command != "" || start.Kind != "exec" {
		t.Fatalf("A's start record: %+v", start)
	}

	t.Run("ten skills wanted at once arrive, one export each", func(t *testing.T) {
		versions := map[string]string{}
		for i := range 10 {
			name := fmt.Sprintf("skill-%d", i)
			versions[name] = a.added(name, fmt.Sprintf("# %d\n", i))
		}
		n.settle()
		before := len(a.exports())
		n.cloud.set(func() {
			for name := range versions {
				n.cloud.skills["personal/"+name].all = true
			}
			n.cloud.changed()
		})
		n.settle()
		for name, version := range versions {
			if !b.has(name, version) {
				t.Errorf("B did not install %s", name)
			}
		}
		exported := a.exports()[before:]
		slices.Sort(exported)
		if len(exported) != 10 || len(slices.Compact(exported)) != 10 {
			t.Fatalf("A exported %v, want each of ten once", exported)
		}
	})
}

// tree lists what the machine's store holds, for a failure's message.
func (m *skMachine) tree() string {
	var paths []string
	filepath.WalkDir(m.path(".openmachine"), func(path string, d os.DirEntry, err error) error {
		if rel, _ := filepath.Rel(m.home, path); err == nil && !d.IsDir() {
			paths = append(paths, rel)
		}
		return nil
	})
	return strings.Join(paths, "\n") + "\n" + m.read(".openmachine/skills.lock")
}

// staged reports whether the machine holds the version of name in .staged.
func (m *skMachine) staged(name, digest string) bool {
	return m.exists(".openmachine/skills/personal/.staged/" + strings.TrimPrefix(digest, "sha256:") + "/" + name + "/SKILL.md")
}

// keeps reports whether the machine holds the version of name in .versions.
func (m *skMachine) keeps(name, digest string) bool {
	return m.exists(".openmachine/skills/personal/.versions/" + name + "/" + strings.TrimPrefix(digest, "sha256:") + "/SKILL.md")
}

// renamed registers the machine again, as signing in after its device was revoked does: the
// same home under a new device ID, its sync started.
func (n *skNet) renamed(m *skMachine, id string) *skMachine {
	n.t.Helper()
	next := n.registered(m, id)
	next.start()
	return next
}

// registered is the machine's home under a new device ID, its sync not started, as signing in
// again or moving it into a team leaves it.
func (n *skNet) registered(m *skMachine, id string) *skMachine {
	n.t.Helper()
	m.halt()
	n.mu.Lock()
	n.machines = slices.DeleteFunc(n.machines, func(o *skMachine) bool { return o == m })
	n.mu.Unlock()
	m.write(".local/state/openmachine-om/names.json", `{"device_id":"`+id+`","self":"`+id+`","hosts":[]}`)
	return n.machine(m.sk, id)
}

// requests is how many signed skills requests the account's machines have made.
func (c *stubCloud) requests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.times)
}

// quiet fails the test if a machine makes a signed skills request within d.
func (n *skNet) quiet(d time.Duration, during func()) {
	n.t.Helper()
	before := n.cloud.requests()
	if during != nil {
		during()
	}
	time.Sleep(d)
	if after := n.cloud.requests(); after != before {
		n.t.Fatalf("%d signed skills requests with nothing changed", after-before)
	}
}
