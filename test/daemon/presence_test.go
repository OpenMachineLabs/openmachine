package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

func granted() daemon.Lease {
	return daemon.Lease{Target: &daemon.Target{GrantID: "g", GrantRevision: 1, Policy: json.RawMessage(`{"mode":"full_access"}`)}}
}

// presenceRenewal reads the next renewal, checks it has exactly the fields type, seq, online,
// core_version, policies and services, with policies null as before Core reports them, and returns its
// sequence number, online and core_version.
func (p *presence) presenceRenewal() (int64, bool, any) {
	p.t.Helper()
	m := p.read()
	online, ok := m["online"].(bool)
	policies, present := m["policies"]
	if _, listed := m["services"]; m["type"] != "renew" || len(m) != 6 || !ok || !present || policies != nil || !listed {
		p.t.Fatalf("frame %v, want a renewal with online, core_version and null policies", m)
	}
	version, present := m["core_version"]
	if !present {
		p.t.Fatalf("renewal %v without core_version", m)
	}
	return int64(m["seq"].(float64)), online, version
}

// A failed Cloud handshake exposes only the cause, with a bounded retry rate.
func TestPresenceReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		busy := syscall.EADDRINUSE
		if runtime.GOOS == "windows" {
			busy = syscall.Errno(10048) // WSAEADDRINUSE
		}
		trials := []struct {
			after time.Duration
			err   error
			want  string
		}{
			{0, &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", busy)}, "tcp_ports_busy"},
			{5, &net.DNSError{Name: "private.invalid", Err: "not found"}, "dns_failed"},
			{10, &net.OpError{Op: "proxyconnect", Err: io.EOF}, "proxy_failed"},
			{20, &net.OpError{Op: "proxyconnect", Err: busy}, "tcp_ports_busy"},
			{30, io.EOF, "cloud_unavailable"},
			{30, fmt.Errorf("proxyconnect: address already in use"), "cloud_unavailable"},
		}
		var calls atomic.Int32
		client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, trials[calls.Add(1)-1].err
		}}}
		a := daemon.NewAuthority("http://cloud.invalid", "dev", nil, &enforcer{}, nil, client)
		a.Listening()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.Run(ctx)
		for i, trial := range trials {
			time.Sleep(trial.after * time.Second)
			synctest.Wait()
			if got, n := a.Status(), int(calls.Load()); got != trial.want || n != i+1 {
				t.Fatalf("attempt %d: status %q after %d dials, want %q", i+1, got, n, trial.want)
			}
			if _, err := a.Wait(ctx); err != daemon.ErrUnavailable {
				t.Fatalf("admission during reconnect: %v", err)
			}
		}
	})
}

func TestPresence(t *testing.T) {
	t.Parallel()
	t.Run("renewals report whether this computer serves Code, Core's version and the modes it enforces, at once when one changes", func(t *testing.T) {
		c, e, a := start(t)
		p := c.presence()
		if _, online, version := p.presenceRenewal(); online || version != nil {
			t.Fatalf("first renewal online %v, core_version %v; want false and null", online, version)
		}
		if a.Recheck() != nil {
			t.Fatal("Recheck reported this computer offline")
		}
		a.Listening() // online only once the SSH host listens
		if _, online, version := p.presenceRenewal(); !online || version != nil {
			t.Fatalf("renewal online %v, core_version %v; want true and null", online, version)
		}
		a.Core("0.2.29", nil)
		if _, online, version := p.presenceRenewal(); !online || version != "0.2.29" {
			t.Fatalf("renewal online %v, core_version %v; want true and 0.2.29", online, version)
		}
		a.Core("0.2.29", nil) // unchanged: no renewal
		a.Recheck()
		e.offline.Store(true)
		if a.Recheck() == nil {
			t.Fatal("Recheck reported an offline computer online")
		}
		seq, online, version := p.presenceRenewal()
		if online || version != "0.2.29" || seq != 4 {
			t.Fatalf("renewal %d online %v, core_version %v; want 4, false and 0.2.29", seq, online, version)
		}
		for _, bad := range []string{"", "0.2.29 beta", strings.Repeat("1", 33), "0.2/29"} {
			a.Core(bad, nil)
			if _, _, version := p.presenceRenewal(); version != nil {
				t.Fatalf("core_version %q reported as %v, want null", bad, version)
			}
			a.Core("0.2.29", nil)
			if _, _, version := p.presenceRenewal(); version != "0.2.29" {
				t.Fatalf("renewal core_version %v, want 0.2.29", version)
			}
		}
		// Core's modes are reported as it states them, and as unknown unless all three are.
		modes := map[string]string{"read_only": "platform_unsupported", "workspace": "platform_unsupported", "full_access": "available"}
		a.Core("0.2.29", modes)
		if m := p.read(); m["type"] != "renew" || fmt.Sprint(m["policies"]) != fmt.Sprint(modes) {
			t.Fatalf("frame %v, want a renewal with policies %v", m, modes)
		}
		a.Core("0.2.29", modes) // unchanged: no renewal
		a.Core("0.2.29", map[string]string{"full_access": "available"})
		if m := p.read(); m["type"] != "renew" || m["policies"] != nil {
			t.Fatalf("frame %v, want a renewal with null policies for two modes missing", m)
		}
	})

	t.Run("status names the first reason this computer is not connected", func(t *testing.T) {
		e := &enforcer{events: make(chan string, 16), release: make(chan struct{})}
		_, key, _ := ed25519.GenerateKey(nil)
		idle := daemon.NewAuthority("http://127.0.0.1:1", "dev", key, e, daemon.OpenLog(t.TempDir(), "dev", key), http.DefaultClient) // never runs: no Cloud session
		e.offline.Store(true)
		want := func(a *daemon.Authority, reason string) {
			t.Helper()
			if got := a.Status(); got != reason {
				t.Fatalf("Status = %q, want %q", got, reason)
			}
		}
		want(idle, "offline")
		e.offline.Store(false)
		want(idle, "joining")
		idle.Listening()
		want(idle, "cloud_unavailable")

		c, e, a := start(t)
		p := c.presence()
		p.lease(p.renewal(), "r1", 60000, granted())
		e.want(t, "apply r1")
		p.applied(t, "r1")
		want(a, "joining")
		a.Listening()
		p.renewal()
		want(a, "")
		p.changed()
		p.lease(p.renewal(), "denied", 60000, daemon.Lease{})
		e.want(t, "apply denied")
		p.applied(t, "denied")
		want(a, "no_authority")
		e.offline.Store(true)
		want(a, "offline")
		e.offline.Store(false)
		c.newer.Store(true)
		p.conn.CloseNow()
		waitFor(t, 5*time.Second, "the session to end", func() bool { return a.Status() == "cloud_unavailable" })
		// Cloud answers the next connection 426: this om is too old.
		waitFor(t, 15*time.Second, "Cloud's refusal of this Code protocol", func() bool { return a.Status() == "update_required" })
		select { // which asks a headless installation for an update
		case <-a.Refused():
		default:
			t.Fatal("the refusal asked for no update")
		}
		// The reason goes once Cloud takes a connection again.
		c.newer.Store(false)
		waitFor(t, 15*time.Second, "the next session", func() bool { return a.Status() == "no_authority" })
		p = c.presence()
		p.lease(p.renewal(), "restored", 60000, granted())
		e.want(t, "apply restored")
		p.applied(t, "restored")
		want(a, "")
		p.conn.CloseNow()
		// A valid lease resets the wait to 5 seconds instead of the next 20.
		waitFor(t, 12*time.Second, "a prompt reconnect after recovery", func() bool { return len(c.conns) > 0 })
		c.presence()
	})
}

// runDaemon signs device in at origin under a new HOME and runs its daemon there until t ends, with Core's
// interpreter the shell script body in that HOME and, in lifetimes, the lifetimes.json an earlier daemon of
// the device left. It returns the HOME once the daemon's socket listens.
func runDaemon(t *testing.T, origin, device, body string, lifetimes ...string) string {
	t.Helper()
	// A short HOME: the daemon's socket path has a 104-byte limit on macOS.
	home, err := os.MkdirTemp(shortTemp, "omd-")
	if err != nil {
		t.Fatal(err)
	}
	home, _ = filepath.EvalSymlinks(home)
	t.Cleanup(func() { os.RemoveAll(home) })
	signIn(t, home, origin, device, make([]byte, ed25519.SeedSize))
	onHardware(t, "hardware-A", nil)
	core := coreScript(t, home, body)
	for _, file := range lifetimes {
		dir := filepath.Join(daemon.StateDir(home), "devices", device)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "lifetimes.json"), []byte(file), 0o600)
	}
	entry := ownEntry(t)
	ctx, cancel := context.WithCancel(context.Background())
	var ended error
	done := make(chan struct{})
	go func() { ended = runNative(ctx, core); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, 10*time.Second, "the daemon's socket", func() bool {
		select {
		case <-done:
			t.Fatalf("the daemon ended: %v", ended)
		default:
		}
		_, err := os.Stat(filepath.Join(daemon.StateDir(home), socketFile))
		return err == nil
	})
	// Its entry listens, so the daemon has read OM_LOCAL_PORT before another of t's sets it anew.
	waitFor(t, 10*time.Second, "the daemon's entry", func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+entry)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	return home
}

// TestRootOnLinux runs the daemon as root, as which Open Machine is installed on a Linux server.
func TestRootOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getuid() != 0 {
		t.Skip("NOT RUN: needs uid 0 on Linux")
	}
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", http.StatusServiceUnavailable) }))
	defer cloud.Close()
	runDaemon(t, cloud.URL, "dev_root", "exit 1") // which fails unless the daemon serves its socket
}

// TestLeaseFolders leases a daemon Workspace folders its Core's check refuses, accepts, spells otherwise or
// cannot check. Only a Linux build runs the check; Core records each one in
// $HOME/requests.
func TestLeaseFolders(t *testing.T) {
	c, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_leased", `case "$*" in *" folders") ;; *) exit 1 ;; esac
body=$(cat)
echo x >> "$HOME/requests"
case "$body" in
*refused*) echo '{"error":{"code":"folder_missing","index":1}}' ;;
*link*) echo '{"folders":["/srv/a","/srv/real"]}' ;;
*beyond*) echo '{"error":{"code":"folder_missing","index":2}}' ;;
*shape*) echo '{"error":{"code":"invalid_request"}}' ;;
*broken*) exit 3 ;;
*) printf '%s' "$body" ;;
esac
`)
	requests := func() int { b, _ := os.ReadFile(filepath.Join(home, "requests")); return bytes.Count(b, []byte("x")) }
	p := c.presence()
	n := 0
	// lease issues a new lease under policy and returns its revision.
	lease := func(policy string) string {
		if n++; n > 1 {
			p.changed()
		}
		revision := fmt.Sprint("r", n)
		p.lease(p.renewal(), revision, 60000, daemon.Lease{Target: &daemon.Target{GrantID: "g", GrantRevision: 1, Policy: json.RawMessage(policy)}})
		return revision
	}
	workspace := func(second string) string {
		return lease(fmt.Sprintf(`{"revision":%d,"mode":"workspace","folders":["/srv/a",%q]}`, n+1, second))
	}
	if runtime.GOOS != "linux" {
		p.applied(t, workspace("/srv/refused"))
		if requests() != 0 {
			t.Fatal("a build for another system than Linux ran the folder check")
		}
		return
	}
	refusal := func(code string, index float64) map[string]any { return map[string]any{"code": code, "index": index} }
	for _, tc := range []struct {
		folder string
		want   any
	}{
		{"/srv/refused", refusal("folder_missing", 1)},
		{"/srv/good", nil},
		{"/srv/link", refusal("folder_changed", 1)},        // admission refuses a path that is not the kernel's
		{"/srv/beyond", refusal("folders_unavailable", 0)}, // an index the lease does not have
		{"/srv/shape", refusal("folders_unavailable", 0)},  // a refusal that names no folder
		{"/srv/broken", refusal("folders_unavailable", 0)}, // Core gave no answer
	} {
		before := requests()
		p.refused(t, workspace(tc.folder), tc.want)
		if requests() != before+1 {
			t.Fatalf("%s: %d folder checks, want one", tc.folder, requests()-before)
		}
	}
	// Only Workspace has folders to check.
	before := requests()
	p.applied(t, lease(fmt.Sprintf(`{"revision":%d,"mode":"full_access","folders":[]}`, n+1)))
	if requests() != before {
		t.Fatal("a Full access lease ran the folder check")
	}
}

// TestCoreRead runs a daemon whose Core cannot build the sandbox until $HOME/fixed exists: its renewals
// then report the modes available, with no restart.
func TestCoreRead(t *testing.T) {
	saved := daemon.CoreRead
	daemon.CoreRead = 100 * time.Millisecond
	t.Cleanup(func() { daemon.CoreRead = saved })
	c, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_fixed", `case "$*" in *" capabilities") ;; *) exit 1 ;; esac
mode=sandbox_unavailable
[ -e "$HOME/fixed" ] && mode=available
printf '{"protocol":4,"version":"1.0.0","policies":{"full_access":"available","read_only":"%s","workspace":"%s"}}\n' $mode $mode
`)
	p := c.presence()
	reported := func(mode string) {
		t.Helper()
		want := fmt.Sprint(map[string]any{"full_access": "available", "read_only": mode, "workspace": mode})
		for deadline := time.Now().Add(10 * time.Second); ; {
			m := p.read()
			if m["type"] == "renew" && fmt.Sprint(m["policies"]) == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no renewal reported %s; the last was %v", mode, m)
			}
		}
	}
	reported("sandbox_unavailable")
	os.WriteFile(filepath.Join(home, "fixed"), nil, 0o600)
	reported("available")
}

// TestCoreProtocol runs a daemon whose Core speaks the access protocol before this one. It runs no session
// of this one, so it is reported with its version and every mode unavailable, also
// once a Core that answered is replaced by such a one.
func TestCoreProtocol(t *testing.T) {
	saved := daemon.CoreRead
	daemon.CoreRead = 100 * time.Millisecond
	t.Cleanup(func() { daemon.CoreRead = saved })
	const core = `case "$*" in *" capabilities") ;; *) exit 1 ;; esac
protocol=PROTOCOL
printf '{"protocol":%s,"version":"1.0.0","policies":{"full_access":"available","read_only":"available","workspace":"available"}}\n' $protocol
`
	reported := func(p *presence, mode string) {
		t.Helper()
		want := map[string]any{"read_only": mode, "workspace": mode, "full_access": mode}
		for deadline := time.Now().Add(10 * time.Second); ; {
			if m := p.read(); m["type"] == "renew" && m["core_version"] == "1.0.0" && reflect.DeepEqual(m["policies"], want) {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("no renewal reported every mode as %s; the last was %v", mode, m)
			}
		}
	}
	c, srv := codeCloud(t)
	runDaemon(t, srv.URL, "dev_old", strings.Replace(core, "PROTOCOL", "3", 1))
	reported(c.presence(), "core_protocol")
	c, srv = codeCloud(t) // its own, so that the presence is this daemon's
	home := runDaemon(t, srv.URL, "dev_replaced", strings.Replace(core, "PROTOCOL", `4; [ -e "$HOME/old" ] && protocol=3`, 1))
	p := c.presence()
	reported(p, "available")
	os.WriteFile(filepath.Join(home, "old"), nil, 0o600)
	reported(p, "core_protocol")
}

// TestLifetimes leases a restarted daemon that kept the lifetimes of three sources. A lifetime, as a
// connection, holds only under the limit its source was admitted with, so a changed limit starts a new one;
// and a target Cloud adds a field to closes nothing, where the same policy read would.
// The sessions themselves need the network: TestSSH has them.
func TestLifetimes(t *testing.T) {
	c, srv := codeCloud(t)
	lifetime := func(source, limit string) string {
		return fmt.Sprintf(`{"id":"c-%[1]s","binding":{"source":%[1]q,"source_grant_revision":1,%[2]s"target_grant_id":"g","target_grant_revision":1,"policy_revision":1}}`, source, limit)
	}
	home := runDaemon(t, srv.URL, "dev_limits", "exit 1", `{"format":1,"lifetimes":[`+
		lifetime("open", "")+","+lifetime("lifted", `"limit":"read_only",`)+","+lifetime("limited", `"limit":"read_only",`)+`]}`)
	kept := func() string {
		var f struct{ Lifetimes []struct{ ID string } }
		b, _ := os.ReadFile(filepath.Join(daemon.StateDir(home), "devices/dev_limits/lifetimes.json"))
		json.Unmarshal(b, &f)
		var ids []string
		for _, lt := range f.Lifetimes {
			ids = append(ids, lt.ID)
		}
		slices.Sort(ids)
		return strings.Join(ids, " ")
	}
	p := c.presence()
	for i, tc := range []struct{ target, lifted, want, why string }{
		{`"policy":{"revision":1,"mode":"full_access","folders":[]}`, "read_only", "c-lifted c-limited", "a source now limited keeps a lifetime admitted without the limit"},
		{`"policy":{"revision":2,"mode":"full_access","folders":[]},"later":true`, "", "c-limited", "a target with an unknown field closed a lifetime, or a lifted limit kept one"},
		{`"policy":{"revision":2,"mode":"full_access","folders":[]}`, "", "", "a new policy revision kept a lifetime"},
	} {
		if i > 0 {
			p.changed()
		}
		revision := fmt.Sprint("r", i+1)
		m := frame(p.renewal(), revision, 60000, daemon.Lease{Sources: []daemon.Source{{DeviceID: "open", GrantRevision: 1, Limit: "read_only"},
			{DeviceID: "lifted", GrantRevision: 1, Limit: tc.lifted}, {DeviceID: "limited", GrantRevision: 1, Limit: "read_only"}}})
		m["target"] = json.RawMessage(`{"grant_id":"g","grant_revision":1,` + tc.target + `}`)
		p.write(m)
		p.applied(t, revision)
		if got := kept(); got != tc.want {
			t.Fatalf("lifetimes kept under %s: %q, want %q: %s", revision, got, tc.want, tc.why)
		}
	}
}

// TestWatch reads the account view from a daemon's socket while a scripted
// Cloud leases it, changes a device's presence and goes away.
func TestWatch(t *testing.T) {
	c, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_watch", "exit 1")
	conn, err := dialSocket(daemon.StateDir(home))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "watch\n")
	lines := bufio.NewReader(conn)
	want := func(view string) {
		t.Helper()
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if line, err := lines.ReadString('\n'); err != nil || line != view+"\n" {
			t.Fatalf("view %q, %v; want %s", line, err, view)
		}
	}
	const account, policy = `{"login":"alice","principal_id":"acct_one"}`, `{"mode":"full_access"}`
	device := func(id, state, seen, version string) string {
		return fmt.Sprintf(`{"device_id":%q,"name":"Mac","mode":"full_access","alias":%q,"state":%q,"last_seen_at":%s,"core_version":%s}`,
			id, strings.Replace(id, "_", "-", 1), state, seen, version)
	}
	// A team's machine this device's owner reaches, under the name its members type.
	team := func(state string) string {
		return fmt.Sprintf(`{"device_id":"dev_team","name":"GPU 01","mode":"read_only","alias":"gpu-01.acme","state":%q,"last_seen_at":null,`+
			`"core_version":null,"team":{"slug":"acme","name":"Acme"}}`, state)
	}
	view := func(live bool, account, policy string, devices ...string) string {
		return fmt.Sprintf(`{"account":%s,"device_id":"dev_watch","devices":[%s],"live":%t,"policy":%s,"requests":null}`, account, strings.Join(devices, ","), live, policy)
	}
	want(view(false, "null", "null")) // before the first lease

	p := c.presence()
	lease := frame(p.renewal(), "r1", 60000, granted())
	lease["account"] = json.RawMessage(account)
	lease["devices"] = json.RawMessage("[" + device("dev_watch", "online", "1", `"0.2.29"`) + "," + device("dev_other", "offline", "null", "null") + "," + team("online") + "]")
	p.write(lease)
	p.applied(t, "r1")
	want(view(true, account, policy, device("dev_watch", "online", "1", `"0.2.29"`), device("dev_other", "offline", "null", "null"), team("online")))

	// A device's presence changes its row; one the view does not list and a confirmed renewal write nothing.
	presence := func(id string) {
		p.write(map[string]any{"type": "presence", "device_id": id, "state": "online", "last_seen_at": 5, "core_version": "0.2.30"})
	}
	presence("dev_other")
	want(view(true, account, policy, device("dev_watch", "online", "1", `"0.2.29"`), device("dev_other", "online", "5", `"0.2.30"`), team("online")))
	presence("dev_unlisted")
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000})

	// Without Cloud the last values stay and every state is unknown.
	p.conn.CloseNow()
	want(view(false, account, policy, device("dev_watch", "unknown", "1", `"0.2.29"`), device("dev_other", "unknown", "5", `"0.2.30"`), team("unknown")))
}
