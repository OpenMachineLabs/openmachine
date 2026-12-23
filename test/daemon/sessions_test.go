package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/crypto/ssh"
)

// om holds the om commands this test binary answers, as om would, for the daemons it runs: they start their
// own executable for them. Its ssh_config names it as om proxy on macOS and Linux; Windows adds pty-host.
var om = map[string]func(args []string) int{"proxy": proxy}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && om[os.Args[1]] != nil {
		os.Exit(om[os.Args[1]](os.Args[2:]))
	}
	os.Exit(m.Run())
}

// proxy is om proxy -state DIR HOST.
func proxy(args []string) int {
	flags := flag.NewFlagSet("proxy", flag.ContinueOnError)
	state := flags.String("state", "", "the daemon's state directory")
	if flags.Parse(args) != nil || flags.NArg() != 1 {
		return 2
	}
	if err := daemon.Proxy(*state, flags.Arg(0), os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "om: %v\n", err)
		return 255
	}
	return 0
}

// sessions is a target and a client machine, each a daemon in this process with a HOME of its own, joined to
// a real Headscale and DERP through a stub Cloud.
type sessions struct {
	target, client string      // their HOMEs
	core           daemon.Core // the target's
	stop           func()      // ends the target's daemon
}

// startSessions starts the stub Cloud on n and the target's daemon with target's Core in a new HOME, then the
// client's in client, and returns once ssh target.om runs a command. The client runs no Core.
func startSessions(t *testing.T, n *network, target daemon.Core, client string) *sessions {
	return startCloud(t, n, false).start(t, target, client)
}

func (cloud *sessionCloud) start(t *testing.T, target daemon.Core, client string) *sessions {
	h := &sessions{target: newHome(t), client: client, core: target}
	h.core.Home = h.target
	onHardware(t, "hardware-A", nil)
	signIn(t, h.target, cloud.URL, "dev_target", make([]byte, ed25519.SeedSize))
	signIn(t, h.client, cloud.URL, "dev_client", make([]byte, ed25519.SeedSize))
	h.stop = runFor(t, h.core)
	runFor(t, daemon.Core{Home: h.client})
	h.reached(t)
	return h
}

// reached waits until om's configuration names target.om, as ssh -G shows without connecting anywhere, and
// then until ssh target.om runs a command. target.om is also a name on the internet, which ssh would reach
// before.
func (h *sessions) reached(t *testing.T) {
	waitFor(t, time.Minute, "om's ssh configuration of target.om", func() bool {
		out, _, _ := output(t, h.command("ssh", "-G", "target.om"), "")
		return slices.ContainsFunc(strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n"), func(line string) bool {
			return strings.HasPrefix(line, "proxycommand ") && strings.HasSuffix(line, " target.om")
		})
	})
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		out, errout, code := output(t, h.command("ssh", "target.om", "true"), "")
		if code == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ssh target.om true = %q, %q, exit %d", out, errout, code)
		}
	}
}

// command is the system OpenSSH program name, ssh, scp or sftp, as an agent on the client runs it. OpenSSH
// reads ~ from the account, not HOME: on Windows the client's HOME is the account's profile, and elsewhere
// HOME is set to it.
func (h *sessions) command(name string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.Command(filepath.Join(os.Getenv("SystemRoot"), `System32\OpenSSH`, name+".exe"), args...)
	}
	return exec.Command(name, append([]string{"-F", filepath.Join(h.client, ".ssh", "config")}, args...)...)
}

// dial connects to target.om as the client's ssh does, through the client's daemon.
func (h *sessions) dial(t *testing.T) *ssh.Client {
	login := h.core.Login
	if runtime.GOOS != "windows" {
		u, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		login = u.Username
	}
	ours, theirs := net.Pipe()
	go func() {
		daemon.Proxy(daemon.StateDir(h.client), "target.om", theirs, theirs)
		theirs.Close()
	}()
	c, chans, reqs, err := ssh.NewClientConn(ours, "target.om", &ssh.ClientConfig{User: login, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(c, chans, reqs)
	t.Cleanup(func() { client.Close() })
	return client
}

// channel opens a session channel, and returns it and what its command exits with, -1 for no exit status.
func channel(t *testing.T, c *ssh.Client) (ssh.Channel, <-chan int) {
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	status := make(chan int, 1)
	go func() {
		code := -1
		for r := range reqs {
			var p struct{ Status uint32 }
			if r.Type == "exit-status" && ssh.Unmarshal(r.Payload, &p) == nil {
				code = int(p.Status)
			}
		}
		status <- code
	}()
	return ch, status
}

// send sends the channel request name with payload, which the target must accept.
func send(t *testing.T, ch ssh.Channel, name string, payload []byte) {
	t.Helper()
	if ok, err := ch.SendRequest(name, true, payload); !ok || err != nil {
		t.Fatalf("%s answered %v, %v", name, ok, err)
	}
}

// output runs cmd with stdin and returns its output, its error output and its exit code.
func output(t *testing.T, cmd *exec.Cmd, stdin string) (string, string, int) {
	t.Helper()
	var out, errout bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errout
	err := cmd.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Fatalf("%s: %v", cmd, err)
	}
	return out.String(), errout.String(), cmd.ProcessState.ExitCode()
}

// newHome is a new HOME for t: short, for the macOS limit on a socket's path, and removed after t as far as
// programs a test leaves running let it be.
func newHome(t *testing.T) string {
	base := "/tmp"
	if runtime.GOOS == "windows" {
		base = os.TempDir()
	}
	dir, err := os.MkdirTemp(base, "omd-")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ = filepath.EvalSymlinks(dir)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// runFor runs a daemon with core until t ends, and returns what ends it sooner. It returns once the daemon
// listens on its entry, so it has read OM_LOCAL_PORT before another sets it anew.
func runFor(t *testing.T, core daemon.Core) (stop func()) {
	entry := ownEntry(t)
	ctx, cancel := context.WithCancel(context.Background())
	var ended error
	done := make(chan struct{})
	go func() { ended = runNative(ctx, core); close(done) }()
	stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	waitFor(t, 10*time.Second, "the daemon's entry", func() bool {
		select {
		case <-done:
			t.Fatalf("the daemon ended: %v", ended)
		default:
		}
		c, err := net.Dial("tcp", "127.0.0.1:"+entry)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	return stop
}

// sessionCloud answers every call the two daemons make to Cloud: it enrolls each into Headscale, records its node
// key and SSH host, and over each Code presence leases the target to the client.
type sessionCloud struct {
	*httptest.Server
	editLease func(device string, renewal, lease map[string]any)
	mu        sync.Mutex
	hosts     map[string]daemon.Host // what each device registered: its node key, SSH host key and user
	presences []*websocket.Conn      // told of each registration, so they renew
}

func startCloud(t *testing.T, n *network, teamWorkspace bool) *sessionCloud {
	c := &sessionCloud{hosts: map[string]daemon.Host{}}
	key := n.key()
	route := regexp.MustCompile(`^/api/devices/(dev_target|dev_client)/(challenge|network/enroll|network/bind|code/host|code)$`)
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := route.FindStringSubmatch(r.URL.Path)
		if m == nil {
			http.NotFound(w, r)
			return
		}
		var body struct {
			NodeKey string `json:"node_key"`
			HostKey string `json:"host_key"`
			OSUser  string `json:"os_user"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		switch m[2] {
		case "challenge":
			w.Write([]byte(`{"challenge_id":"c","challenge":"c"}`))
		case "network/enroll":
			json.NewEncoder(w).Encode(map[string]string{"state": "pending", "bootstrap_key": key, "control_url": n.control})
		case "network/bind", "code/host":
			c.mu.Lock()
			h := c.hosts[m[1]]
			if m[2] == "network/bind" {
				h.NodeKey = body.NodeKey
			} else {
				h.Key, h.User = body.HostKey, body.OSUser
			}
			c.hosts[m[1]] = h
			for _, p := range c.presences {
				wsjson.Write(context.Background(), p, map[string]string{"type": "changed"})
			}
			c.mu.Unlock()
			w.Write([]byte(`{"state":"done"}`))
		case "code":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			c.mu.Lock()
			c.presences = append(c.presences, conn)
			c.mu.Unlock()
			c.lease(conn, m[1], teamWorkspace)
		}
	}))
	t.Cleanup(c.Close)
	return c
}

// lease answers each renewal of device's presence with its lease, until the presence ends.
func (c *sessionCloud) lease(conn *websocket.Conn, device string, teamWorkspace bool) {
	provider, home := "github", ""
	policy := json.RawMessage(`{"revision":1,"mode":"full_access","folders":[]}`)
	if teamWorkspace && device == "dev_target" {
		provider, home = "team", "0123456789abcdef0123456789abcdef"
		policy = json.RawMessage(`{"revision":1,"mode":"workspace","folders":["/workspace/project"]}`)
	}
	for {
		var m map[string]any
		if wsjson.Read(context.Background(), conn, &m) != nil {
			return
		}
		if m["type"] != "renew" {
			continue
		}
		l := daemon.Lease{Target: &daemon.Target{GrantID: "g", GrantRevision: 1, Policy: policy},
			Machine: &daemon.Machine{Name: strings.TrimPrefix(device, "dev_")}}
		c.mu.Lock()
		client, target := c.hosts["dev_client"], c.hosts["dev_target"]
		c.mu.Unlock()
		if device == "dev_target" && client.NodeKey != "" {
			l.Target.Rules = &daemon.Rules{Head: "Blocked", Commands: []daemon.CommandRule{
				{Title: "Test rule", Match: []daemon.Pattern{{W: [][]string{{"echo"}, {"blocked"}}}}},
			}}
			l.Sources = []daemon.Source{{DeviceID: "dev_client", NodeKey: client.NodeKey, GrantRevision: 1, Home: home}}
		}
		if device == "dev_client" && target.Key != "" {
			target.DeviceID, target.Aliases = "dev_target", []string{"target"}
			l.Hosts = []daemon.Host{target}
		}
		f := frame(int64(m["seq"].(float64)), fmt.Sprintf("r%d%d", len(l.Sources), len(l.Hosts)), 60000, l)
		f["account"] = map[string]string{"login": "tester", "principal_id": "acct_one", "provider": provider}
		f["devices"] = json.RawMessage(`[` +
			`{"device_id":"dev_target","name":"target","mode":"full_access","alias":"target","state":"online","last_seen_at":null,"core_version":null},` +
			`{"device_id":"dev_client","name":"client","mode":"full_access","alias":"client","state":"online","last_seen_at":null,"core_version":null}]`)
		if c.editLease != nil {
			c.editLease(device, m, f)
		}
		wsjson.Write(context.Background(), conn, f)
	}
}

// network is a Headscale and a DERP server on loopback, as connector/test's network proof runs them.
type network struct {
	t                      *testing.T
	dir, headscale, config string
	control                string // Headscale's URL
	user                   string // the ID of the Headscale user every machine joins as
}

func startNetwork(t *testing.T) *network {
	headscale, derper := os.Getenv("OM_HEADSCALE"), os.Getenv("OM_DERPER")
	if headscale == "" || derper == "" {
		t.Skip("NOT RUN: set OM_HEADSCALE and OM_DERPER to the pinned upstream binaries")
	}
	n := &network{t: t, dir: t.TempDir(), headscale: headscale}
	hsPort, derpPort, stunPort := freePort(t, "tcp"), freePort(t, "tcp"), freePort(t, "udp")
	n.control = "http://127.0.0.1:" + hsPort

	// derper creates and serves a self-signed certificate for 127.0.0.1;
	// clients pin its hash. It admits only clients Headscale verifies.
	certs := filepath.Join(n.dir, "certs")
	n.daemon("derper", derper, "-c", filepath.Join(n.dir, "derper.json"), "-a", "127.0.0.1:"+derpPort, "-http-port", "-1",
		"-stun-port", stunPort, "-certmode", "manual", "-certdir", certs, "-hostname", "127.0.0.1",
		"-verify-client-url", n.control+"/verify", "-verify-client-url-fail-open=false")
	var pinned string
	waitFor(t, 15*time.Second, "derper certificate", func() bool {
		b, err := os.ReadFile(filepath.Join(certs, "127.0.0.1.crt"))
		if blk, _ := pem.Decode(b); err == nil && blk != nil {
			sum := sha256.Sum256(blk.Bytes)
			pinned = "sha256-raw:" + hex.EncodeToString(sum[:])
		}
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+derpPort, time.Second)
		if err == nil {
			c.Close()
		}
		return pinned != "" && err == nil
	})
	n.write("derp.yaml", fmt.Sprintf(`regions:
  900:
    regionid: 900
    regioncode: om-test
    regionname: OM loopback
    nodes:
      - name: 900a
        regionid: 900
        hostname: 127.0.0.1
        ipv4: 127.0.0.1
        ipv6: none
        certname: %s
        derpport: %s
        stunport: %s
`, pinned, derpPort, stunPort))
	// Headscale reads a path as absolute only when it begins with a
	// separator, so its files are names in n.dir, where it runs.
	n.config = n.write("config.yaml", fmt.Sprintf(`server_url: %[1]s
listen_addr: 127.0.0.1:%[2]s
metrics_listen_addr: 127.0.0.1:%[3]s
grpc_listen_addr: 127.0.0.1:%[4]s
noise:
  private_key_path: noise_private.key
prefixes:
  v4: 100.64.0.0/10
  v6: fd7a:115c:a1e0::/48
  allocation: sequential
derp:
  server:
    enabled: false
  urls: []
  paths: [derp.yaml]
  auto_update_enabled: false
disable_check_updates: true
database:
  type: sqlite
  sqlite:
    path: db.sqlite
log:
  level: warn
dns:
  magic_dns: false
  override_local_dns: false
  nameservers:
    global: []
unix_socket: headscale.sock
unix_socket_permission: "0700"
`, n.control, hsPort, freePort(t, "tcp"), freePort(t, "tcp")))
	n.daemon("headscale", headscale, "-c", n.config, "serve")
	waitFor(t, 30*time.Second, "headscale health", func() bool {
		r, err := http.Get(n.control + "/health")
		if err == nil {
			r.Body.Close()
		}
		return err == nil && r.StatusCode == http.StatusOK
	})
	var user struct {
		ID uint64 `json:"id"`
	}
	if err := json.Unmarshal(n.hs("users", "create", "om"), &user); err != nil {
		t.Fatal(err)
	}
	n.user = fmt.Sprint(user.ID)
	return n
}

func (n *network) write(name, content string) string {
	p := filepath.Join(n.dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		n.t.Fatal(err)
	}
	return p
}

// daemon runs a server until the test ends, its output kept in <name>.log, whose tail is printed if the test fails.
func (n *network) daemon(name, bin string, args ...string) {
	f, err := os.Create(filepath.Join(n.dir, name+".log"))
	if err != nil {
		n.t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = n.dir, f, f
	if err := cmd.Start(); err != nil {
		n.t.Fatal(err)
	}
	n.t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		f.Close()
		if n.t.Failed() {
			b, _ := os.ReadFile(f.Name())
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			n.t.Logf("--- %s.log (tail)\n%s", name, strings.Join(lines[max(0, len(lines)-30):], "\n"))
		}
	})
}

func (n *network) hs(args ...string) []byte {
	cmd := exec.Command(n.headscale, append([]string{"-c", n.config, "--force", "-o", "json"}, args...)...)
	cmd.Dir = n.dir
	out, err := cmd.Output()
	if err != nil {
		n.t.Fatalf("headscale %v: %v\n%s", args, err, out)
	}
	return out
}

// key creates a registration key every machine may use.
func (n *network) key() string {
	var key struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(n.hs("preauthkeys", "create", "--user", n.user, "--reusable", "--expiration", "1h"), &key); err != nil || key.Key == "" {
		n.t.Fatalf("preauth key: %v", err)
	}
	return key.Key
}

func freePort(t *testing.T, network string) string {
	var addr net.Addr
	if network == "udp" {
		c, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = c.LocalAddr()
		c.Close()
	} else {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr = l.Addr()
		l.Close()
	}
	_, port, _ := net.SplitHostPort(addr.String())
	return port
}
