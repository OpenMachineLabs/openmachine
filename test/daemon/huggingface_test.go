package daemon

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// What om answers Hugging Face clients with.
const (
	hfOwnFull       = " To use your own Hugging Face login outside Open Machine, run the command with env -u HF_ENDPOINT -u HF_TOKEN_PATH -u SSL_CERT_FILE."
	hfOwnRestricted = " To use your own Hugging Face login outside Open Machine, run the command with env -u HF_ENDPOINT -u HF_TOKEN -u SSL_CERT_FILE."
	hfNotRouted     = "Open Machine doesn't route this Hugging Face request."
	hfReadOnly      = "Open Machine can only read Hugging Face here." + hfOwnRestricted
	hfForeign       = "Remove HF_TOKEN (check your shell profile) or token= from the code: Open Machine adds your Hugging Face login here." + hfOwnFull
	hfNoAccess      = "This session has no Hugging Face access through Open Machine." + hfOwnFull
	hfEnded         = "Hugging Face on this machine ended. Connect to this machine again to start it."
)

// hfCloud is Cloud's Hugging Face routes as a test scripts them. Each call goes to calls: a pass or
// ticket with its body (a pass's binding apart), a hub request with its target and Authorization.
type hfCloud struct {
	mu      sync.Mutex
	calls   chan string
	passes  int  // passes made
	tickets int  // tickets minted
	team    bool // what pass answers
	binding json.RawMessage
	pass    func(body map[string]any) (int, any)
	ticket  func(body map[string]any) (int, any) // nil mints one
	hub     func(w http.ResponseWriter, r *http.Request)
}

func newHFCloud(t *testing.T) (*hfCloud, string) {
	c := &hfCloud{calls: make(chan string, 1<<12)}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	return c, srv.URL
}

func (c *hfCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/devices/dev_target/"
	if r.URL.Path == prefix+"challenge" {
		json.NewEncoder(w).Encode(map[string]string{"challenge_id": strings.Repeat("c", 43), "challenge": strings.Repeat("d", 43)})
		return
	}
	if target, ok := strings.CutPrefix(r.RequestURI, prefix+"code/huggingface/hub"); ok {
		c.calls <- "hub " + r.Method + " " + target + " " + r.Header.Get("Authorization")
		c.mu.Lock()
		hub := c.hub
		c.mu.Unlock()
		if hub == nil {
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, "from Hugging Face")
			return
		}
		hub(w, r)
		return
	}
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	binding, _ := json.Marshal(body["binding"])
	delete(body, "binding")
	b, _ := json.Marshal(body)
	action := strings.TrimPrefix(r.URL.Path, prefix+"code/huggingface/")
	c.calls <- action + " " + string(b)
	c.mu.Lock()
	var status int
	var reply any
	switch action {
	case "pass":
		c.binding = binding
		pass := c.pass
		c.mu.Unlock()
		if pass == nil {
			pass = c.answer
		}
		status, reply = pass(body)
	case "ticket":
		c.tickets++
		status, reply = 200, map[string]any{"ticket": fmt.Sprint("ticket-", c.tickets), "ttl_ms": 15 * 60 * 1000}
		ticket := c.ticket
		c.mu.Unlock()
		if ticket != nil {
			status, reply = ticket(body)
		}
	default:
		c.mu.Unlock()
		status, reply = 404, map[string]string{"error": "not_found", "message": "Not found."}
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(reply)
}

// answer is Cloud's usual pass answer: an end ended, a given pass live, else a new one, for an hour.
func (c *hfCloud) answer(body map[string]any) (int, any) {
	if body["end"] != nil {
		return 200, map[string]bool{"ended": true}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	pass, _ := body["pass"].(string)
	if pass == "" {
		c.passes++
		pass = fmt.Sprint("pass-", c.passes)
	}
	return 200, map[string]any{"pass": pass, "expires_at": time.Now().Add(time.Hour).Unix(), "team": c.team}
}

func (c *hfCloud) script(pass func(map[string]any) (int, any), hub func(http.ResponseWriter, *http.Request)) {
	c.mu.Lock()
	c.pass, c.hub = pass, hub
	c.mu.Unlock()
}

// next fails unless Cloud's next call is want.
func (c *hfCloud) next(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-c.calls:
		if got != want {
			t.Fatalf("Cloud got %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Cloud got no %q", want)
	}
}

// quiet fails if Cloud gets a call within d.
func (c *hfCloud) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case got := <-c.calls:
		t.Fatalf("Cloud got %q", got)
	case <-time.After(d):
	}
}

// refuse answers as Cloud refuses, at hub with its headers too.
func refuse(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("X-OM-Error", body["error"].(string))
	w.Header().Set("X-Error-Message", body["message"].(string))
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// hfMachine is a device's state and lifetimes, which brokers started on it share.
type hfMachine struct {
	origin        string
	key           ed25519.PrivateKey
	device, state string
	mu            sync.Mutex
	lifetimes     map[string]bool // a lifetime's source has huggingface
}

func newHFMachine(t *testing.T, origin string) *hfMachine {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	dir := t.TempDir()
	m := &hfMachine{origin: origin, key: key, device: filepath.Join(dir, "device"), state: dir, lifetimes: map[string]bool{"lt1": true, "lt2": true}}
	if err := os.Mkdir(m.device, 0o700); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *hfMachine) routing() string { return filepath.Join(m.state, "huggingface-routing") }
func (m *hfMachine) proofs() string  { return filepath.Join(m.state, "huggingface-proofs") }

func (m *hfMachine) lifetime(id string) (daemon.PassBinding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	allowed, there := m.lifetimes[id]
	if !there {
		return daemon.PassBinding{}, false
	}
	return daemon.PassBinding{Source: "dev_source", SourceGrantRevision: 1, TargetGrant: "grant", TargetGrantRevision: 1, PolicyRevision: 2}, allowed
}

func (m *hfMachine) drop(id string) {
	m.mu.Lock()
	delete(m.lifetimes, id)
	m.mu.Unlock()
}

// lose takes huggingface from the source of the lifetime id, as a lease after a Disconnect does.
func (m *hfMachine) lose(id string) {
	m.mu.Lock()
	m.lifetimes[id] = false
	m.mu.Unlock()
}

// start starts a broker on m, returning what stops it.
func (m *hfMachine) start(t *testing.T) (*daemon.HuggingFace, func()) {
	t.Helper()
	h, err := daemon.NewHuggingFace(m.origin, "dev_target", m.key, http.DefaultClient, m.device, m.routing(), m.proofs(), m.lifetime)
	if err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { h.Close() })
	t.Cleanup(stop)
	return h, stop
}

// client is a session's Hugging Face client: it trusts the bundle and follows no redirect.
func (m *hfMachine) client(t *testing.T) *http.Client {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.routing(), "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		t.Fatal("no certificate in the bundle")
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// capabilityOf is the capability a session's environment gives its tools.
func capabilityOf(t *testing.T, env map[string]string) string {
	t.Helper()
	if path, ok := env["HF_TOKEN_PATH"]; ok {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return env["HF_TOKEN"]
}

// hfDo sends one request to the broker at origin with token as its bearer, if any.
func hfDo(t *testing.T, c *http.Client, method, url, token string, body []byte, header ...string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	if body == nil {
		req.Body = nil
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(out)
}

// refused fails unless an answer is a refusal every client prints: text in X-Error-Message, in
// X-HF-Warning under an om- topic, and but for a HEAD in the body; a read row's is GatedRepo.
func refused(t *testing.T, method string, status int, header http.Header, body string, wantStatus int, text string, read bool) {
	t.Helper()
	want := ""
	if method != http.MethodHead {
		b, _ := json.Marshal(map[string]string{"error": text})
		want = string(b) + "\n"
	}
	warning := header.Get("X-HF-Warning")
	if status != wantStatus || header.Get("X-Error-Message") != text || !strings.HasPrefix(warning, "om-") ||
		!strings.HasSuffix(warning, "; "+text) || strings.Contains(strings.SplitN(warning, ";", 2)[0], " ") ||
		(header.Get("X-Error-Code") == "GatedRepo") != read || body != want {
		t.Fatalf("got %d %v %q, want %d %q (read %t)", status, header, body, wantStatus, text, read)
	}
}

// mode fails unless path, not followed, has the mode want: on Windows, which keeps no Unix permissions, its type.
func mode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err == nil && runtime.GOOS == "windows" {
		want = want.Type() | info.Mode().Perm()
	}
	if err != nil || info.Mode() != want {
		t.Fatalf("%s: %v %v, want %v", path, info, err, want)
	}
}

// systemBundle is the system certificate bundle the bundle starts with.
func systemBundle(t *testing.T) []byte {
	paths := []string{"/etc/ssl/cert.pem"}
	if runtime.GOOS != "darwin" {
		paths = []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem",
			"/etc/pki/tls/cacert.pem", "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", "/etc/ssl/cert.pem"}
	}
	for _, path := range paths {
		if b, err := os.ReadFile(path); err == nil {
			return b
		}
	}
	t.Skip("no system certificate bundle")
	return nil
}

// served is the certificate the broker at url serves, as PEM.
func served(t *testing.T, url string) []byte {
	t.Helper()
	conn, err := tls.Dial("tcp", strings.TrimPrefix(url, "https://"), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: conn.ConnectionState().PeerCertificates[0].Raw})
}

func TestHuggingFaceBrokerKeepsItsPortKeyAndPassesAcrossARestart(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, stop := m.start(t)
	env := h.Environment("lt1", true)
	c.next(t, `pass {"v":1}`)
	c.mu.Lock()
	binding := string(c.binding)
	c.mu.Unlock()
	if want := `{"policy_revision":2,"source":"dev_source","source_grant_revision":1,"target_grant_id":"grant","target_grant_revision":1}`; binding != want {
		t.Fatalf("binding %s, want %s", binding, want)
	}
	capability := capabilityOf(t, env)
	if status, _, body := hfDo(t, m.client(t), "GET", h.URL+"/api/models/a/b", capability, nil); status != 200 || body != "from Hugging Face" {
		t.Fatalf("got %d %q", status, body)
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	mode(t, filepath.Join(m.device, "huggingface-broker.json"), 0o600)
	mode(t, filepath.Join(m.device, "huggingface-passes.json"), 0o600)
	mode(t, filepath.Join(m.routing(), "ca.pem"), 0o644)
	mode(t, m.proofs(), os.ModeDir|0o700)
	mode(t, env["HF_TOKEN_PATH"], 0o400)
	bundle, _ := os.ReadFile(filepath.Join(m.routing(), "ca.pem"))
	cert := served(t, h.URL)
	if runtime.GOOS == "windows" { // its roots come from its store, as TestHuggingFaceRootsOnWindows checks
		if !bytes.HasSuffix(bundle, append([]byte("-----END CERTIFICATE-----\n"), cert...)) {
			t.Fatal("the bundle is not the system roots, then the broker's certificate")
		}
	} else if system := bytes.TrimRight(systemBundle(t), "\n"); !bytes.Equal(bundle, append(append(system, '\n'), cert...)) {
		t.Fatal("the bundle is not the system bundle, then the broker's certificate")
	}
	url := h.URL
	stop()

	// A restart keeps the port, the key and the entry, which is in doubt; a bundle that is a link is
	// replaced, not followed, and a proof with no entry is deleted.
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, []byte("kept"), 0o600)
	os.Remove(filepath.Join(m.routing(), "ca.pem"))
	os.Symlink(outside, filepath.Join(m.routing(), "ca.pem"))
	stray := filepath.Join(m.proofs(), strings.Repeat("0", 32))
	os.WriteFile(stray, nil, 0o400)
	h, stop = m.start(t)
	if h.URL != url || !bytes.Equal(served(t, h.URL), cert) {
		t.Fatalf("restarted at %s with another key, was %s", h.URL, url)
	}
	if b, _ := os.ReadFile(outside); string(b) != "kept" {
		t.Fatal("the bundle followed a link")
	}
	mode(t, filepath.Join(m.routing(), "ca.pem"), 0o644)
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatal("a proof with no entry was kept")
	}
	if again := h.Environment("lt1", true); !slices.Equal(slices.Sorted(maps.Keys(again)), slices.Sorted(maps.Keys(env))) || again["HF_TOKEN_PATH"] != env["HF_TOKEN_PATH"] {
		t.Fatalf("after a restart %v, was %v", again, env)
	}
	c.next(t, `pass {"pass":"pass-1","v":1}`)
	if status, _, _ := hfDo(t, m.client(t), "GET", h.URL+"/api/models/a/b", capability, nil); status != 200 {
		t.Fatalf("after a restart %d", status)
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-2")
	stop()

	// A taken port: a new port and key, and every pass ended.
	ln, err := net.Listen("tcp", strings.TrimPrefix(url, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h, _ = m.start(t)
	if h.URL == url || bytes.Equal(served(t, h.URL), cert) {
		t.Fatal("a taken port kept its key or port")
	}
	c.next(t, `pass {"end":"port","pass":"pass-1","v":1}`)
	status, header, body := hfDo(t, m.client(t), "GET", h.URL+"/api/models/a/b", capability, nil)
	refused(t, "GET", status, header, body, 403, "Hugging Face on this machine ended: Open Machine restarted there. Connect to this machine again to start it.", true)
	if next := h.Environment("lt1", true); capabilityOf(t, next) == capability {
		t.Fatal("a session got an ended entry")
	}
	c.next(t, `pass {"v":1}`)
	c.quiet(t, 300*time.Millisecond)
}

func TestHuggingFaceEnvironmentPerPolicyAndPlatform(t *testing.T) {
	c, origin := newHFCloud(t)
	release := make(chan struct{})
	c.script(func(body map[string]any) (int, any) { <-release; return c.answer(body) }, nil)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	began := time.Now()
	full := h.Environment("lt1", true)
	restricted := h.Environment("lt2", false)
	again := h.Environment("lt1", true)
	if time.Since(began) > time.Second {
		t.Fatal("a session waited for its pass")
	}
	c.next(t, `pass {"v":1}`)
	c.next(t, `pass {"v":1}`)
	c.quiet(t, 300*time.Millisecond) // one call in flight per entry
	close(release)
	want := map[string][]string{"full": {"HF_ENDPOINT", "HF_TOKEN_PATH", "SSL_CERT_FILE"}, "restricted": {"HF_ENDPOINT", "HF_TOKEN", "SSL_CERT_FILE"}}
	for name, env := range map[string]map[string]string{"full": full, "restricted": restricted} {
		keys := want[name]
		if runtime.GOOS != "linux" {
			keys = append(keys, "HF_HUB_DISABLE_XET")
			if env["HF_HUB_DISABLE_XET"] != "1" {
				t.Errorf("%s: HF_HUB_DISABLE_XET %q", name, env["HF_HUB_DISABLE_XET"])
			}
		}
		if got := slices.Sorted(maps.Keys(env)); !slices.Equal(got, slices.Sorted(slices.Values(keys))) {
			t.Errorf("%s: %v, want %v", name, got, keys)
		}
		if env["HF_ENDPOINT"] != h.URL || env["SSL_CERT_FILE"] != filepath.Join(m.routing(), "ca.pem") {
			t.Errorf("%s: %v", name, env)
		}
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(filepath.Base(full["HF_TOKEN_PATH"])) || filepath.Dir(full["HF_TOKEN_PATH"]) != m.proofs() {
		t.Errorf("HF_TOKEN_PATH %q", full["HF_TOKEN_PATH"])
	}
	capability := regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	if !capability.MatchString(capabilityOf(t, full)) || !capability.MatchString(restricted["HF_TOKEN"]) || capabilityOf(t, full) == restricted["HF_TOKEN"] {
		t.Errorf("capabilities %q %q", capabilityOf(t, full), restricted["HF_TOKEN"])
	}
	if again["HF_TOKEN_PATH"] != full["HF_TOKEN_PATH"] {
		t.Error("a lifetime's second session got another entry")
	}
}

func TestHuggingFaceChecksAnEntryInDoubtFirst(t *testing.T) {
	defer func(every time.Duration) { daemon.PassEvery = every }(daemon.PassEvery)
	daemon.PassEvery = time.Second
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	first := capabilityOf(t, h.Environment("lt1", false))
	c.next(t, `pass {"v":1}`)
	if status, _, _ := hfDo(t, client, "GET", h.URL+"/api/models/a/b", first, nil); status != 200 {
		t.Fatalf("got %d", status)
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-1")

	// After a change it is checked first: live, it is kept.
	h.Changed()
	if capabilityOf(t, h.Environment("lt1", false)) != first {
		t.Fatal("a live entry was replaced")
	}
	c.next(t, `pass {"pass":"pass-1","v":1}`)
	c.quiet(t, 200*time.Millisecond)

	// Ended: the session gets a new entry with the answer's new pass, and the old one is ended.
	c.script(func(map[string]any) (int, any) {
		return 200, map[string]any{"pass": "pass-2", "expires_at": time.Now().Add(time.Hour).Unix(), "team": false}
	}, nil)
	h.Changed()
	second := capabilityOf(t, h.Environment("lt1", false))
	c.next(t, `pass {"pass":"pass-1","v":1}`)
	if second == first {
		t.Fatal("an ended entry was kept")
	}
	status, header, body := hfDo(t, client, "GET", h.URL+"/api/models/a/b", first, nil)
	refused(t, "GET", status, header, body, 403, hfEnded, true)
	if status, _, _ := hfDo(t, client, "GET", h.URL+"/api/models/a/b", second, nil); status != 200 {
		t.Fatalf("got %d", status)
	}
	c.next(t, `ticket {"action":"read","pass":"pass-2","v":1}`)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-2")

	// No answer within 5 seconds: used as it is. A change while the call is in flight keeps the doubt
	// through its answer, so the next session checks again, and the one after that does not.
	release := make(chan struct{})
	c.script(func(body map[string]any) (int, any) { <-release; return c.answer(body) }, nil)
	h.Changed()
	began := time.Now()
	waited := make(chan string)
	go func() { waited <- h.Environment("lt1", false)["HF_TOKEN"] }()
	c.next(t, `pass {"pass":"pass-2","v":1}`)
	h.Changed()
	if got := <-waited; got != second || time.Since(began) < 4500*time.Millisecond || time.Since(began) > 7*time.Second {
		t.Fatalf("waited %v for %q", time.Since(began), got)
	}
	close(release)
	time.Sleep(200 * time.Millisecond)
	c.script(nil, nil)
	h.Environment("lt1", false)
	c.next(t, `pass {"pass":"pass-2","v":1}`)
	h.Environment("lt1", false)
	c.quiet(t, 300*time.Millisecond)

	// A passed expires_at puts it in doubt, checked at most once a PassEvery.
	c.script(func(body map[string]any) (int, any) {
		return 200, map[string]any{"pass": body["pass"], "expires_at": time.Now().Add(-time.Second).Unix(), "team": false}
	}, nil)
	h.Changed()
	h.Environment("lt1", false)
	c.next(t, `pass {"pass":"pass-2","v":1}`)
	h.Environment("lt1", false)
	c.quiet(t, 300*time.Millisecond)
	time.Sleep(daemon.PassEvery)
	h.Environment("lt1", false)
	c.next(t, `pass {"pass":"pass-2","v":1}`)
}

func TestHuggingFaceRequestAsksForAPassAtMostOnceAMinute(t *testing.T) {
	defer func(every time.Duration) { daemon.PassEvery = every }(daemon.PassEvery)
	daemon.PassEvery = 2 * time.Second
	c, origin := newHFCloud(t)
	const text = "Connect Hugging Face in Open Machine first."
	c.script(func(map[string]any) (int, any) {
		return 403, map[string]string{"error": "huggingface_not_connected", "message": text}
	}, nil)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	for range 2 {
		status, header, body := hfDo(t, client, "GET", h.URL+"/api/models/a/b/revision/main", capability, nil)
		refused(t, "GET", status, header, body, 403, text, true)
	}
	c.quiet(t, 300*time.Millisecond)
	c.script(nil, nil)
	time.Sleep(daemon.PassEvery)
	if status, _, _ := hfDo(t, client, "GET", h.URL+"/api/models/a/b/revision/main", capability, nil); status != 200 {
		t.Fatalf("got %d", status)
	}
	c.next(t, `pass {"v":1}`)
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /api/models/a/b/revision/main Bearer ticket-1")
}

func TestHuggingFaceRefusesBeforeCloud(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	full := h.Environment("lt1", true)
	c.next(t, `pass {"v":1}`)
	restricted := capabilityOf(t, h.Environment("lt2", false))
	c.next(t, `pass {"v":1}`)
	own := capabilityOf(t, full)
	for _, r := range []struct {
		method, path, token string
		status              int
		text                string
		read                bool
	}{
		{"GET", "/api/models/a/b", "", 401, hfNoAccess, true},
		{"HEAD", "/a/b/resolve/main/config.json", "", 401, hfNoAccess, true},
		{"GET", "/api/models/a/b", "hf_" + strings.Repeat("x", 34), 401, hfForeign, true},
		{"GET", "/api/models/a/b", restricted + "x", 401, hfForeign, true},
		{"GET", "/api/spaces/a/b", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/api/spaces/a/b", restricted, 403, hfNotRouted + hfOwnRestricted, false},
		{"HEAD", "/api/spaces/a/b", own, 403, hfNotRouted + hfOwnFull, false},
		{"PUT", "/a/b/resolve/main/x", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/api/models/a/../b", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/api/models/a/%2e%2e/b", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/a/b/resolve/main/x%2f%2E./y", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/api/models/a%2fb/c", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/a/b/resolve/main/x%5cy", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/a/b/resolve/main/x%00", own, 403, hfNotRouted + hfOwnFull, false},
		{"GET", "/api/models/api/x", own, 403, hfNotRouted + hfOwnFull, false},
		{"POST", "/api/models/a/b/commit/main", restricted, 403, hfReadOnly, false},
		{"POST", "/api/repos/create", restricted, 403, hfReadOnly, false},
		{"POST", "/a/b.git/info/lfs/objects/batch", restricted, 403, hfReadOnly, false},
	} {
		var body []byte
		if r.method == "POST" {
			body = []byte(`{"operation":"upload"}`)
		}
		status, header, out := hfDo(t, client, r.method, h.URL+r.path, r.token, body)
		refused(t, r.method, status, header, out, r.status, r.text, r.read)
	}
	c.quiet(t, 300*time.Millisecond)

	// A deleted proof is written again at the next request, which, sending no token, is refused.
	os.Remove(full["HF_TOKEN_PATH"])
	status, header, out := hfDo(t, client, "GET", h.URL+"/api/models/a/b", "", nil)
	refused(t, "GET", status, header, out, 401, hfNoAccess, true)
	if capabilityOf(t, full) != own {
		t.Fatal("the proof was written with another capability")
	}

	// Cloud's refusals are printed the same way; an approval's topic is its request.
	request := strings.Repeat("ab", 16)
	const asked = "Open Machine needs the user's approval to read a/b on Hugging Face. " + approvalHint +
		", then run this again. This machine won't ask again for it."
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		refuse(w, 403, map[string]any{"error": "huggingface_approval_required", "message": asked, "request": request, "expires_in": 300})
	})
	for _, method := range []string{"GET", "HEAD"} { // a HEAD's answer has no body to say the request
		status, header, out := hfDo(t, client, method, h.URL+"/a/b/resolve/main/config.json", own, nil)
		refused(t, method, status, header, out, 403, asked, true)
		if method == "GET" && header.Get("X-HF-Warning") != "om-"+request+"; "+asked {
			t.Fatalf("X-HF-Warning %q", header.Get("X-HF-Warning"))
		}
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /a/b/resolve/main/config.json Bearer ticket-1")
	c.next(t, "hub HEAD /a/b/resolve/main/config.json Bearer ticket-1")

	// Cloud unreachable: nothing reached Hugging Face, or for a write with a body, it may have.
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	status, header, out = hfDo(t, client, "GET", h.URL+"/api/models/a/b", own, nil)
	refused(t, "GET", status, header, out, 502, "Open Machine could not reach Cloud, so nothing reached Hugging Face. Try again.", true)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	// Go's client sends a GET again each time a connection it reused closes, and can have several idle.
	// Each call is in calls before its connection closes, so all are there once the client gives up.
	for len(c.calls) > 0 {
		c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	}
	status, header, out = hfDo(t, client, "POST", h.URL+"/api/models/a/b/commit/main", own, []byte(`{"key":"header"}`))
	refused(t, "POST", status, header, out, 502, "Hugging Face may have saved this. Check the repository before running it again.", false)
	c.next(t, `ticket {"action":"write","pass":"pass-1","v":1}`)
	c.next(t, "hub POST /api/models/a/b/commit/main Bearer ticket-2")

	// A pass Cloud says ended ends the entry: its later requests reach no Cloud. A HEAD's refusal, which
	// has no body to say why, ends nothing.
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		refuse(w, 403, map[string]any{"error": "huggingface_pass_ended", "message": "Hugging Face on this machine ended: you stopped it. Connect to this machine again to start it.", "ended": "stopped"})
	})
	status, header, out = hfDo(t, client, "HEAD", h.URL+"/a/b/resolve/main/config.json", own, nil)
	refused(t, "HEAD", status, header, out, 403, "Hugging Face on this machine ended: you stopped it. Connect to this machine again to start it.", true)
	c.next(t, "hub HEAD /a/b/resolve/main/config.json Bearer ticket-1")
	status, header, out = hfDo(t, client, "GET", h.URL+"/api/models/a/b", own, nil)
	refused(t, "GET", status, header, out, 403, "Hugging Face on this machine ended: you stopped it. Connect to this machine again to start it.", true)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	status, header, out = hfDo(t, client, "GET", h.URL+"/api/models/a/b", own, nil)
	refused(t, "GET", status, header, out, 403, "Hugging Face on this machine ended: you stopped it. Connect to this machine again to start it.", true)
	c.quiet(t, 300*time.Millisecond)
}

func TestHuggingFaceTicketsPerMachineKind(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	own := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	c.mu.Lock()
	c.team = true
	c.mu.Unlock()
	team := capabilityOf(t, h.Environment("lt2", true))
	c.next(t, `pass {"v":1}`)
	for _, r := range []struct{ method, path, token, body, calls string }{
		// On the account's own machine, one ticket per action.
		{"GET", "/api/models/a/b/revision/main", own, "", `ticket {"action":"read","pass":"pass-1","v":1}`},
		{"GET", "/datasets/c/d/resolve/main/x.csv", own, "", ""},
		{"POST", "/api/models/a/b/preupload/main", own, `{"files":[]}`, `ticket {"action":"write","pass":"pass-1","v":1}`},
		{"POST", "/api/repos/create", own, `{"name":"x"}`, `ticket {"action":"create","pass":"pass-1","v":1}`},
		{"GET", "/api/whoami-v2", own, "", `ticket {"action":"account","pass":"pass-1","v":1}`},
		// On a team's machine, a read or write ticket per repository, compared lowercase.
		{"GET", "/api/models/Org/Model/revision/main", team, "", `ticket {"action":"read","pass":"pass-2","repo_type":"model","repository":"Org/Model","v":1}`},
		{"GET", "/org/model/resolve/main/config.json", team, "", ""},
		{"GET", "/api/datasets/org/model/tree/main", team, "", `ticket {"action":"read","pass":"pass-2","repo_type":"dataset","repository":"org/model","v":1}`},
		{"GET", "/gpt2/resolve/main/config.json", team, "", `ticket {"action":"read","pass":"pass-2","repo_type":"model","repository":"gpt2","v":1}`},
		{"POST", "/org/model.git/info/lfs/objects/batch", team, `{"operation":"download"}`, ""},
		{"POST", "/org/model.git/info/lfs/objects/batch", team, `{"operation":"upload"}`, `ticket {"action":"write","pass":"pass-2","repo_type":"model","repository":"org/model","v":1}`},
		{"POST", "/api/repos/create", team, `{"name":"y"}`, `ticket {"action":"create","pass":"pass-2","v":1}`},
	} {
		var body []byte
		if r.body != "" {
			body = []byte(r.body)
		}
		if status, _, _ := hfDo(t, client, r.method, h.URL+r.path, r.token, body); status != 200 {
			t.Fatalf("%s %s: %d", r.method, r.path, status)
		}
		if r.calls != "" {
			c.next(t, r.calls)
		}
		select {
		case got := <-c.calls:
			if !strings.HasPrefix(got, "hub "+r.method+" "+r.path+" Bearer ticket-") {
				t.Fatalf("Cloud got %q for %s %s", got, r.method, r.path)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no hub request")
		}
	}

	// A stale ticket is dropped and the request sent again with a new one, once.
	var bodies []string
	var mu sync.Mutex
	stale := 1
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, string(b))
		if stale > 0 {
			stale--
			refuse(w, 403, map[string]any{"error": "huggingface_ticket_stale", "message": "The approval this used is gone; run it again."})
			return
		}
		io.WriteString(w, "{}")
	})
	if status, _, _ := hfDo(t, client, "POST", h.URL+"/api/models/a/b/paths-info/main", own, []byte(`{"paths":["x"]}`)); status != 200 {
		t.Fatalf("after a stale ticket %d", status)
	}
	c.next(t, "hub POST /api/models/a/b/paths-info/main Bearer ticket-1")
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub POST /api/models/a/b/paths-info/main Bearer ticket-10")
	if !slices.Equal(bodies, []string{`{"paths":["x"]}`, `{"paths":["x"]}`}) {
		t.Fatalf("Cloud got %q", bodies)
	}
	mu.Lock()
	stale = 2
	mu.Unlock()
	status, header, out := hfDo(t, client, "POST", h.URL+"/api/models/a/b/paths-info/main", own, []byte(`{"paths":["x"]}`))
	refused(t, "POST", status, header, out, 403, "The approval this used is gone; run it again.", true)
}

func TestHuggingFaceForwardsHeadersAndRewritesHubURLs(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	var got http.Header
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Location", "https://huggingface.co/a/b/resolve/abc/x?y=1")
		w.Header().Add("Link", `<https://huggingface.co/api/models/a/b/tree/main?cursor=2>; rel="next"`)
		w.Header().Add("Link", `<https://cdn-lfs.huggingface.co/x>; rel="other"`)
		w.Header().Set("Set-Cookie", "session=1")
		w.Header().Set("X-Repo-Commit", "abc")
		w.WriteHeader(http.StatusFound)
	})
	status, header, _ := hfDo(t, m.client(t), "GET", h.URL+"/a/b/resolve/main/x?y=1", capability, nil,
		"Cookie", "token=1", "X-OM-Visit", "1", "Range", "bytes=0-9")
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /a/b/resolve/main/x?y=1 Bearer ticket-1")
	if status != http.StatusFound || header.Get("Location") != h.URL+"/a/b/resolve/abc/x?y=1" ||
		!slices.Equal(header.Values("Link"), []string{"<" + h.URL + `/api/models/a/b/tree/main?cursor=2>; rel="next"`, `<https://cdn-lfs.huggingface.co/x>; rel="other"`}) ||
		header.Get("Set-Cookie") != "" || header.Get("X-Repo-Commit") != "abc" {
		t.Fatalf("got %d %v", status, header)
	}
	if got.Get("Cookie") != "" || got.Get("X-OM-Visit") != "" || got.Get("Range") != "bytes=0-9" {
		t.Fatalf("Cloud got %v", got)
	}
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://cdn-lfs.huggingface.co/repos/x")
		w.WriteHeader(http.StatusFound)
	})
	if _, header, _ = hfDo(t, m.client(t), "GET", h.URL+"/a/b/resolve/main/x", capability, nil); header.Get("Location") != "https://cdn-lfs.huggingface.co/repos/x" {
		t.Fatalf("Location %q", header.Get("Location"))
	}
}

func TestHuggingFaceNoneRowsGoStraightOut(t *testing.T) {
	c, origin := newHFCloud(t)
	var got []string
	var mu sync.Mutex
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+r.RequestURI+" "+r.Header.Get("Authorization")+r.Header.Get("Cookie")+" "+string(b))
		mu.Unlock()
		io.WriteString(w, "{}")
	}))
	defer hub.Close()
	defer func(origin string) { daemon.HubOrigin = origin }(daemon.HubOrigin)
	daemon.HubOrigin = hub.URL
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	capability := capabilityOf(t, h.Environment("lt1", false))
	c.next(t, `pass {"v":1}`)
	for _, r := range []struct{ method, path, token string }{{"GET", "/api/agent-harnesses", capability}, {"POST", "/api/complete_multipart?uploadId=1", "hf_mine"}} {
		var body []byte
		if r.method == "POST" {
			body = []byte(`{"parts":[]}`)
		}
		if status, _, _ := hfDo(t, client, r.method, h.URL+r.path, r.token, body, "Cookie", "token=1"); status != 200 {
			t.Fatalf("%s: %d", r.path, status)
		}
	}
	want := []string{"GET /api/agent-harnesses  ", `POST /api/complete_multipart?uploadId=1  {"parts":[]}`}
	if runtime.GOOS == "windows" { // the broker's start, for Windows to check the Hub and fetch a root it lacks
		want = append([]string{"HEAD /  "}, want...)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Hugging Face got %q, want %q", got, want)
	}
	status, header, out := hfDo(t, client, "POST", h.URL+"/api/complete_multipart", "", make([]byte, 1<<20+1))
	refused(t, "POST", status, header, out, http.StatusRequestEntityTooLarge, hfNotRouted+hfOwnFull, false)
	c.quiet(t, 300*time.Millisecond)
}

func TestHuggingFaceDroppedLifetimeEndsItsPass(t *testing.T) {
	defer func(every time.Duration) { daemon.EndEvery = every }(daemon.EndEvery)
	daemon.EndEvery = time.Second
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	env := h.Environment("lt1", true)
	c.next(t, `pass {"v":1}`)
	capability := capabilityOf(t, env)
	if status, _, _ := hfDo(t, client, "GET", h.URL+"/api/models/a/b", capability, nil); status != 200 {
		t.Fatalf("got %d", status)
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	c.next(t, "hub GET /api/models/a/b Bearer ticket-1")

	// Cloud fails the first end, which is sent again, and the entry kept until Cloud answers.
	failed := false
	c.script(func(body map[string]any) (int, any) {
		if !failed {
			failed = true
			return 503, map[string]string{"error": "unavailable", "message": "Try again."}
		}
		return c.answer(body)
	}, nil)
	m.drop("lt1")
	h.Drop("lt1")
	if _, err := os.Stat(env["HF_TOKEN_PATH"]); !os.IsNotExist(err) {
		t.Fatal("a dropped lifetime's proof was kept")
	}
	c.next(t, `pass {"end":"lifetime","pass":"pass-1","v":1}`)
	status, header, out := hfDo(t, client, "GET", h.URL+"/api/models/a/b", capability, nil)
	refused(t, "GET", status, header, out, 403, hfEnded, true)
	c.next(t, `pass {"end":"lifetime","pass":"pass-1","v":1}`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(m.device, "huggingface-passes.json")); string(b) == `{"format":1,"passes":[]}` {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("passes %s", b)
		}
	}
	status, header, out = hfDo(t, client, "GET", h.URL+"/api/models/a/b", capability, nil)
	refused(t, "GET", status, header, out, 401, hfForeign, true)
	c.quiet(t, 1500*time.Millisecond)

	// A lifetime found gone at a request ends as at its drop.
	restricted := capabilityOf(t, h.Environment("lt2", false))
	c.next(t, `pass {"v":1}`)
	time.Sleep(100 * time.Millisecond)
	m.drop("lt2")
	status, header, out = hfDo(t, client, "GET", h.URL+"/api/models/a/b", restricted, nil)
	refused(t, "GET", status, header, out, 403, "Hugging Face on this machine ended: your access there changed. Connect to this machine again to start it.", true)
	c.next(t, `pass {"end":"lifetime","pass":"pass-2","v":1}`)
}

// A source that lost huggingface, as at a Disconnect, ends with why Cloud ended its pass.
func TestHuggingFaceLostAtARequestSaysWhyCloudEndedIt(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(m.device, "huggingface-passes.json")); strings.Contains(string(b), `"pass":"pass-1"`) {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("passes %s", b)
		}
	}
	const disconnected = "Hugging Face on this machine ended: you disconnected Hugging Face. Connect to this machine again to start it."
	c.mu.Lock()
	c.ticket = func(map[string]any) (int, any) {
		return 403, map[string]any{"error": "huggingface_pass_ended", "message": disconnected, "ended": "disconnected"}
	}
	c.mu.Unlock()
	m.lose("lt1")
	status, header, out := hfDo(t, client, "GET", h.URL+"/api/models/a/b", capability, nil)
	refused(t, "GET", status, header, out, 403, disconnected, true)
	c.next(t, `ticket {"action":"account","pass":"pass-1","v":1}`)
	c.next(t, `pass {"end":"lifetime","pass":"pass-1","v":1}`)
	c.quiet(t, 300*time.Millisecond)
}

func TestHuggingFaceDroppedDuringItsFirstCallEndsThePassCloudGives(t *testing.T) {
	defer func(every time.Duration) { daemon.EndEvery = every }(daemon.EndEvery)
	daemon.EndEvery = 100 * time.Millisecond // the hourly end runs while the call is in flight
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	grant, end := make(chan struct{}), make(chan struct{})
	issue := sync.OnceFunc(func() { close(grant) })
	finish := sync.OnceFunc(func() { close(end) })
	defer issue()
	defer finish()
	c.script(func(body map[string]any) (int, any) {
		if body["end"] == nil {
			<-grant
		} else {
			<-end
		}
		return c.answer(body)
	}, nil)
	env := h.Environment("lt1", true)
	c.next(t, `pass {"v":1}`)
	m.drop("lt1")
	h.Drop("lt1")
	if h.Environment("lt1", true) != nil {
		t.Fatal("a dropped lifetime got an environment")
	}
	c.quiet(t, 3*daemon.EndEvery)
	issue()
	c.next(t, `pass {"end":"lifetime","pass":"pass-1","v":1}`)
	// A tick while Cloud is still answering must not send a second end.
	c.quiet(t, 3*daemon.EndEvery)
	finish()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(m.device, "huggingface-passes.json")); string(b) == `{"format":1,"passes":[]}` {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("passes %s", b)
		}
	}
	if _, err := os.Stat(env["HF_TOKEN_PATH"]); !os.IsNotExist(err) {
		t.Fatal("a dropped lifetime's proof was kept")
	}
	c.quiet(t, 300*time.Millisecond)

	// A proof left empty is written again whole.
	env = h.Environment("lt2", true)
	c.next(t, `pass {"v":1}`)
	path := env["HF_TOKEN_PATH"]
	want, _ := os.ReadFile(path)
	os.Remove(path)
	if err := os.WriteFile(path, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	h.Environment("lt2", true)
	if got, _ := os.ReadFile(path); len(want) == 0 || string(got) != string(want) {
		t.Fatalf("proof %q, want %q", got, want)
	}
	mode(t, path, 0o400)
}

// A pass issued after its lifetime was dropped still needs an end. If that
// end fails, a restart must retry it even though no session used the pass.
func TestHuggingFaceRetriesLatePassEndAfterRestart(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, stop := m.start(t)
	release := make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
	c.script(func(body map[string]any) (int, any) {
		if body["end"] != nil {
			return 503, map[string]string{"error": "unavailable"}
		}
		<-release
		return c.answer(body)
	}, nil)
	h.Environment("lt1", true)
	c.next(t, `pass {"v":1}`)
	m.drop("lt1")
	h.Drop("lt1")
	answer()
	const end = `pass {"end":"lifetime","pass":"pass-1","v":1}`
	c.next(t, end)
	stop()
	c.script(nil, nil)
	m.start(t)
	c.next(t, end)
}

func TestHuggingFaceForwardsAtMost64RequestsOfAPass(t *testing.T) {
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	client := m.client(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	release := make(chan struct{})
	c.script(nil, func(w http.ResponseWriter, r *http.Request) { <-release })
	var wg sync.WaitGroup
	statuses := make(chan int, 70)
	for range 70 {
		wg.Go(func() {
			status, _, _ := hfDo(t, client, "GET", h.URL+"/api/models/a/b", capability, nil)
			statuses <- status
		})
	}
	c.next(t, `ticket {"action":"read","pass":"pass-1","v":1}`)
	for range 64 {
		c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	}
	c.quiet(t, 500*time.Millisecond)
	close(release)
	wg.Wait()
	for range 6 {
		c.next(t, "hub GET /api/models/a/b Bearer ticket-1")
	}
	for range 70 {
		if status := <-statuses; status != 200 {
			t.Fatalf("got %d", status)
		}
	}
}

// The server can close the incoming body as soon as Cloud answers the last byte.
func TestHuggingFaceStopsAtContentLength(t *testing.T) {
	c, origin := newHFCloud(t)
	c.script(nil, func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	h, _ := newHFMachine(t, origin).start(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	const upload = "commit"
	body := io.MultiReader(strings.NewReader(upload), iotest.ErrReader(http.ErrBodyReadAfterClose))
	req := httptest.NewRequest("POST", "/api/models/a/b/commit/main", body)
	req.ContentLength = int64(len(upload))
	req.Header.Set("Authorization", "Bearer "+capability)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != upload {
		t.Fatalf("got %d %q", w.Code, w.Body.String())
	}
}

// TestHuggingFaceStreamsBothWays: a 200 MiB body reaches Cloud before the client has sent it all, and
// an answer as large reaches the client before Cloud has sent it all.
func TestHuggingFaceStreamsBothWays(t *testing.T) {
	const size, chunk = 200 << 20, 1 << 20
	c, origin := newHFCloud(t)
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	capability := capabilityOf(t, h.Environment("lt1", true))
	c.next(t, `pass {"v":1}`)
	arrived, read := make(chan struct{}), make(chan struct{})
	wait := func(ch chan struct{}) error {
		select {
		case <-ch:
			return nil
		case <-time.After(30 * time.Second):
			return fmt.Errorf("not streamed")
		}
	}
	received := make(chan int64, 1)
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.CopyN(io.Discard, r.Body, chunk)
		close(arrived)
		rest, _ := io.Copy(io.Discard, r.Body)
		received <- n + rest
		w.Write(make([]byte, chunk))
		w.(http.Flusher).Flush()
		if wait(read) != nil {
			return
		}
		io.CopyN(w, zeros{}, size-chunk)
	})
	body, upload := io.Pipe()
	go func() {
		upload.Write(make([]byte, chunk))
		if err := wait(arrived); err != nil {
			upload.CloseWithError(err)
			return
		}
		io.CopyN(upload, zeros{}, size-chunk)
		upload.Close()
	}()
	req, _ := http.NewRequest("POST", h.URL+"/api/models/a/b/commit/main", body)
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+capability)
	res, err := m.client(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if n, _ := io.CopyN(io.Discard, res.Body, chunk); n != chunk {
		t.Fatalf("read %d", n)
	}
	close(read)
	rest, _ := io.Copy(io.Discard, res.Body)
	if got := <-received; got != size || rest != size-chunk {
		t.Fatalf("Cloud received %d, the client %d", got, chunk+rest)
	}
}

// fakeHub is enough of Hugging Face for its real clients: two public repositories, the uploads they make,
// and every request it got, with those it could not answer.
type fakeHub struct {
	storage   string // where LFS and Xet uploads go, as Hugging Face's storage takes them
	mu        sync.Mutex
	files     map[string]map[string][]byte // repository "model:dev/model" → path → content
	requests  []string
	unhandled []string
	commits   []string
}

const fakeSHA = "0123456789abcdef0123456789abcdef01234567"

func newFakeHub(storage string) *fakeHub {
	return &fakeHub{storage: storage, files: map[string]map[string][]byte{
		"model:dev/model":  {"config.json": []byte(`{"model_type": "gpt2"}`), "README.md": []byte("# Model\n")},
		"dataset:dev/data": {"data.csv": []byte("a,b\n1,2\n"), "README.md": []byte("# Data\n")},
	}}
}

func (f *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _, _ := strings.Cut(r.RequestURI, "?")
	var parts []string
	for _, p := range strings.Split(strings.TrimPrefix(raw, "/"), "/") {
		u, _ := url.PathUnescape(p)
		parts = append(parts, u)
	}
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+raw)
	f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	reply := func(v any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(v) }
	kind := map[string]string{"models": "model", "datasets": "dataset"}
	switch {
	case raw == "/api/whoami-v2":
		reply(map[string]any{"type": "user", "name": "dev", "fullname": "Dev", "auth": map[string]any{"type": "access_token", "accessToken": map[string]any{"role": "write", "displayName": "om"}}})
		return
	case raw == "/api/complete_multipart":
		reply(map[string]any{})
		return
	case raw == "/api/agent-harnesses":
		reply(map[string]any{"standardEnvVars": []string{}, "harnesses": map[string]any{}})
		return
	case raw == "/api/repos/create":
		var c struct{ Name, Organization string }
		json.Unmarshal(body, &c)
		reply(map[string]any{"url": "https://huggingface.co/" + c.Organization + "/" + c.Name})
		return
	case len(parts) >= 4 && parts[0] == "api" && kind[parts[1]] != "":
		f.api(w, r, kind[parts[1]], parts[2]+"/"+parts[3], parts[4:], body, reply)
		return
	}
	repoType, rest := "model", parts
	if parts[0] == "datasets" {
		repoType, rest = "dataset", parts[1:]
	}
	if len(rest) >= 4 && rest[2] == "resolve" {
		f.mu.Lock()
		content, ok := f.files[repoType+":"+rest[0]+"/"+rest[1]][strings.Join(rest[4:], "/")]
		f.mu.Unlock()
		if ok {
			w.Header().Set("X-Repo-Commit", fakeSHA)
			w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(content)))
			w.Header().Set("Content-Length", fmt.Sprint(len(content)))
			w.Write(content)
			return
		}
	}
	if len(rest) == 6 && strings.HasSuffix(rest[1], ".git") && rest[2] == "info" && rest[3] == "lfs" && rest[4] == "objects" {
		repo := strings.TrimSuffix(rest[0]+"/"+rest[1], ".git")
		if rest[5] == "verify" {
			reply(map[string]any{})
			return
		}
		var batch struct {
			Objects []struct {
				Oid  string `json:"oid"`
				Size int64  `json:"size"`
			} `json:"objects"`
		}
		json.Unmarshal(body, &batch)
		var objects []any
		transfer := "basic"
		for _, o := range batch.Objects {
			upload := map[string]any{"href": f.storage + "/put/" + o.Oid}
			if o.Size > 5<<20 {
				transfer = "multipart"
				header := map[string]any{"chunk_size": fmt.Sprint(5 << 20)}
				for n := int64(1); n <= (o.Size+5<<20-1)/(5<<20); n++ {
					header[fmt.Sprintf("%05d", n)] = fmt.Sprintf("%s/part/%s/%d", f.storage, o.Oid, n)
				}
				upload = map[string]any{"href": "https://huggingface.co/api/complete_multipart?uploadId=" + o.Oid, "header": header}
			}
			objects = append(objects, map[string]any{"oid": o.Oid, "size": o.Size, "authenticated": true, "actions": map[string]any{
				"upload": upload, "verify": map[string]any{"href": "https://huggingface.co/" + repo + ".git/info/lfs/objects/verify"}}})
		}
		reply(map[string]any{"transfer": transfer, "objects": objects})
		return
	}
	f.miss(w, r)
}

func (f *fakeHub) miss(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.unhandled = append(f.unhandled, r.Method+" "+r.RequestURI)
	f.mu.Unlock()
	w.Header().Set("X-Error-Code", "EntryNotFound")
	http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
}

// api answers /api/{t}/{repo}/…
func (f *fakeHub) api(w http.ResponseWriter, r *http.Request, repoType, repo string, rest []string, body []byte, reply func(any)) {
	f.mu.Lock()
	files, ok := f.files[repoType+":"+repo]
	entries := []map[string]any{}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		entries = append(entries, map[string]any{"type": "file", "path": path, "size": len(files[path]), "oid": fmt.Sprintf("%x", sha256.Sum256(files[path]))[:40]})
	}
	f.mu.Unlock()
	if !ok {
		f.miss(w, r)
		return
	}
	action := ""
	if len(rest) > 0 {
		action = rest[0]
	}
	switch action {
	case "", "revision":
		var siblings []map[string]any
		for _, e := range entries {
			siblings = append(siblings, map[string]any{"rfilename": e["path"], "size": e["size"]})
		}
		reply(map[string]any{"id": repo, "_id": "6500000000000000000000aa", "sha": fakeSHA, "private": false, "gated": false, "disabled": false,
			"siblings": siblings, "lastModified": "2026-01-01T00:00:00.000Z", "createdAt": "2026-01-01T00:00:00.000Z", "tags": []string{},
			"downloads": 0, "likes": 0, "cardData": map[string]any{}, "author": "dev"})
	case "tree":
		reply(entries)
	case "paths-info":
		reply(entries)
	case "refs":
		reply(map[string]any{"branches": []any{map[string]any{"name": "main", "ref": "refs/heads/main", "targetCommit": fakeSHA}}, "tags": []any{}, "converts": []any{}})
	case "preupload":
		var p struct {
			Files []struct {
				Path string `json:"path"`
				Size int64  `json:"size"`
			} `json:"files"`
		}
		json.Unmarshal(body, &p)
		var out []any
		for _, file := range p.Files {
			mode := "regular"
			if file.Size > 64<<10 {
				mode = "lfs"
			}
			out = append(out, map[string]any{"path": file.Path, "uploadMode": mode, "shouldIgnore": false, "oid": nil})
		}
		reply(map[string]any{"files": out, "commitOid": fakeSHA})
	case "xet-write-token":
		exp := time.Now().Add(time.Hour).Unix()
		w.Header().Set("X-Xet-Cas-Url", f.storage+"/cas")
		w.Header().Set("X-Xet-Access-Token", "xet-token")
		w.Header().Set("X-Xet-Token-Expiration", fmt.Sprint(exp))
		reply(map[string]any{"casUrl": f.storage + "/cas", "accessToken": "xet-token", "exp": exp})
	case "commit":
		f.mu.Lock()
		f.commits = append(f.commits, r.URL.RawQuery+" "+string(body))
		f.mu.Unlock()
		out := map[string]any{"success": true, "commitOid": strings.Repeat("b", 40), "commitUrl": "https://huggingface.co/" + repo + "/commit/" + strings.Repeat("b", 40)}
		if r.URL.Query().Get("create_pr") == "1" {
			out["pullRequestUrl"] = "https://huggingface.co/" + repo + "/discussions/1"
		}
		reply(out)
	case "discussions":
		reply(map[string]any{"num": 1, "title": "Upload folder", "status": "draft", "isPullRequest": true, "pinned": false,
			"createdAt": "2026-01-01T00:00:00.000Z", "author": map[string]any{"name": "dev"}, "events": []any{},
			"repo": map[string]any{"name": repo, "type": repoType}, "url": "https://huggingface.co/" + repo + "/discussions/1",
			"changes": map[string]any{"base": "refs/heads/main"}, "filesWithConflicts": []any{},
			"diffUrl": "https://huggingface.co/" + repo + "/discussions/1/files", "endpoint": "https://huggingface.co"})
	default:
		f.miss(w, r)
	}
}

// fakeStorage takes LFS uploads and answers Xet's storage as an empty store does.
func fakeStorage(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	switch {
	case strings.HasPrefix(r.URL.Path, "/part/"):
		w.Header().Set("ETag", fmt.Sprintf(`"part-%d"`, n))
	case strings.HasPrefix(r.URL.Path, "/cas/v1/chunks/"), strings.HasPrefix(r.URL.Path, "/cas/v1/reconstructions/"):
		http.NotFound(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/cas/v1/xorbs/"):
		json.NewEncoder(w).Encode(map[string]bool{"was_inserted": true})
		return
	case strings.HasPrefix(r.URL.Path, "/cas/v2/shards"): // the client falls back to v1
		http.NotFound(w, r)
		return
	case strings.HasPrefix(r.URL.Path, "/cas/v1/shards"):
		json.NewEncoder(w).Encode(map[string]int{"result": 1})
		return
	}
}

// The real clients' checks, run in a session's environment: argv[1] is full or restricted.
const hfClients = `
import logging, os, subprocess, sys, tempfile
logs = []
class Keep(logging.Handler):
    def emit(self, record):
        logs.append(record.getMessage())
logging.getLogger("huggingface_hub").addHandler(Keep())
from huggingface_hub import HfApi, HfFileSystem, hf_hub_download, snapshot_download
mode, api, asked = sys.argv[1], HfApi(), sys.argv[2]

def refused(call, text):
    try:
        call()
    except Exception as error:
        assert text in str(error) or any(text in line for line in logs), (str(error), logs[-3:])
        return
    raise AssertionError("not refused")

path = snapshot_download("dev/model")
assert open(os.path.join(path, "config.json")).read() == '{"model_type": "gpt2"}'
assert open(hf_hub_download("dev/data", "data.csv", repo_type="dataset")).read() == "a,b\n1,2\n"
fs = HfFileSystem()
assert sorted(fs.ls("dev/model", detail=False)) == ["dev/model/README.md", "dev/model/config.json"], fs.ls("dev/model", detail=False)
assert fs.read_text("datasets/dev/data/data.csv") == "a,b\n1,2\n"
print("read: snapshot_download, hf_hub_download, HfFileSystem")

from transformers import AutoConfig
refused(lambda: AutoConfig.from_pretrained("dev/private"), asked)
hf = os.path.join(os.path.dirname(sys.executable), "hf")
for args in (["download", "dev/private"], ["download", "dev/private-data", "--repo-type", "dataset"]):
    out = subprocess.run([hf, *args], capture_output=True, text=True)
    assert out.returncode != 0 and asked in out.stdout + out.stderr, (args, out.stdout, out.stderr)
import datasets
refused(lambda: datasets.load_dataset("dev/private-data"), asked)
print("refused: from_pretrained, hf download, load_dataset print the request")

work = tempfile.mkdtemp()
small, large = os.path.join(work, "small.bin"), os.path.join(work, "large.bin")
open(small, "wb").write(os.urandom(1 << 20))
open(large, "wb").write(os.urandom(12 << 20))
folder = os.path.join(work, "folder")
os.mkdir(folder)
open(os.path.join(folder, "notes.txt"), "w").write("notes\n")
open(os.path.join(folder, "weights.bin"), "wb").write(os.urandom(256 << 10))
if mode == "restricted":
    refused(lambda: api.upload_file(path_or_fileobj=small, path_in_repo="small.bin", repo_id="dev/model"), "can only read")
    print("write refused")
else:
    api.upload_file(path_or_fileobj=small, path_in_repo="small.bin", repo_id="dev/model")
    api.upload_file(path_or_fileobj=large, path_in_repo="large.bin", repo_id="dev/model")
    info = api.upload_folder(folder_path=folder, repo_id="dev/model", create_pr=True)
    assert info.pr_url, info
    print("wrote: upload_file 1 MiB and 12 MiB, upload_folder", info.pr_url)
    proof = os.environ["HF_TOKEN_PATH"]
    os.remove(proof)
    refused(lambda: api.model_info("dev/model"), "no Hugging Face access")
    assert os.path.exists(proof)
    api.model_info("dev/model")
    print("a deleted proof is written again")
assert not [line for line in logs if "om-not_routed" in line], logs
print("ok")
`

// TestHuggingFaceWithRealClients runs huggingface_hub, hf, transformers and datasets from the Python
// that OM_HUGGINGFACE_PYTHON names against the broker, a fake Cloud and a fake Hugging Face, in a Full
// access session's environment and a restricted one's.
func TestHuggingFaceWithRealClients(t *testing.T) {
	python := os.Getenv("OM_HUGGINGFACE_PYTHON")
	if python == "" {
		t.Skip("set OM_HUGGINGFACE_PYTHON to a Python with huggingface_hub, hf_xet, transformers and datasets")
	}
	storage := httptest.NewServer(http.HandlerFunc(fakeStorage))
	defer storage.Close()
	hub := newFakeHub(storage.URL)
	direct := httptest.NewServer(hub)
	defer direct.Close()
	defer func(origin string) { daemon.HubOrigin = origin }(daemon.HubOrigin)
	daemon.HubOrigin = direct.URL
	c, origin := newHFCloud(t)
	request := strings.Repeat("ab", 16)
	c.script(nil, func(w http.ResponseWriter, r *http.Request) {
		target := strings.TrimPrefix(r.RequestURI, "/api/devices/dev_target/code/huggingface/hub")
		if strings.Contains(target, "/dev/private") {
			refuse(w, 403, map[string]any{"error": "huggingface_approval_required", "request": request, "expires_in": 300,
				"message": "Open Machine needs the user's approval to read dev/private on Hugging Face. " + approvalHint +
					", then run this again. This machine won't ask again for it."})
			return
		}
		r2 := r.Clone(r.Context())
		r2.RequestURI = target
		r2.URL, _ = url.ParseRequestURI(target)
		hub.ServeHTTP(w, r2)
	})
	m := newHFMachine(t, origin)
	h, _ := m.start(t)
	for _, run := range []struct {
		lifetime, mode string
		full           bool
	}{{"lt1", "full", true}, {"lt2", "restricted", false}} {
		env := h.Environment(run.lifetime, run.full)
		cmd := exec.Command(python, "-I", "-c", hfClients, run.mode, approvalHint)
		cmd.Env = []string{"HOME=" + t.TempDir(), "HF_HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "HF_HUB_DISABLE_PROGRESS_BARS=1",
			"HF_HUB_DISABLE_TELEMETRY=1", "TRANSFORMERS_VERBOSITY=error",
			"NO_PROXY=127.0.0.1"} // Python reads a Mac's system proxy, which may take loopback too
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		out, err := cmd.CombinedOutput()
		t.Logf("%s session:\n%s", run.mode, out)
		if err != nil {
			t.Errorf("%s session: %v", run.mode, err)
		}
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	t.Logf("Hugging Face got, through the broker or straight:\n%s", strings.Join(slices.Compact(slices.Sorted(slices.Values(hub.requests))), "\n"))
	t.Logf("commits:\n%s", strings.Join(hub.commits, "\n"))
	if len(hub.unhandled) > 0 {
		t.Errorf("Hugging Face could not answer:\n%s", strings.Join(hub.unhandled, "\n"))
	}
}
