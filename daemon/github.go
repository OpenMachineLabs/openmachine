package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

const (
	// operationTTL bounds an idle Git command credential: each request extends it as it starts and
	// ends, so a long command keeps its account, and a finished command's slot frees up after it.
	operationTTL  = 15 * time.Minute
	maxOperations = 4096
	// maxSessionOperations keeps one session from taking every command's slot on this computer.
	maxSessionOperations = maxOperations / 4
	// ticketReuse lets commands in the same scope share a ticket for a minute: each mint takes a
	// device challenge, which Cloud limits per address. A default change applies within it.
	ticketReuse = time.Minute
	maxTickets  = 1024
	// callDeadline bounds one om github call, its ticket included, under the CLI's 90 seconds.
	callDeadline = 75 * time.Second
)

// notRouted is why a session whose source's allow has no github gets nothing from the broker.
const notRouted = "GitHub does not go through Open Machine in this session"

// ownerRepo is OWNER/REPO, optionally with .git, capturing both names.
const ownerRepo = `([A-Za-z0-9][A-Za-z0-9-]{0,38})/([A-Za-z0-9._-]{1,100}?)(?:\.git)?`

var (
	// githubRemote is a github.com remote over HTTPS or SSH: the forms the session routes here.
	githubRemote = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|git@github\.com:|ssh://git@github\.com/)` + ownerRepo + `/?$`)
	brokerPath   = regexp.MustCompile(`^/github\.com/` + ownerRepo + `/(info/refs|git-upload-pack|git-receive-pack)$`)
	credentialAt = regexp.MustCompile(`^github\.com/` + ownerRepo + `/?$`)
)

// GitSession is what one admitted SSH session may do with GitHub: the binding and policy it was
// admitted under, and the om it runs. Live reports whether it may start new GitHub work, and GitHub
// whether its source's allow has github now; Done closes when its connection ends, which stops its
// requests in flight.
type GitSession struct {
	Source              string
	SourceGrantRevision int64
	TargetGrant         string
	TargetGrantRevision int64
	PolicyRevision      int64
	Mode                string // read_only, workspace or full_access
	Visit               string // the session's connection in the log, which Cloud's records of its Git name
	Client              string // the om the session runs as its credential helper
	Live                func() error
	GitHub              func() bool
	Done                <-chan struct{}
}

type gitSession struct {
	GitSession
	closed   chan struct{}
	route    string // its routing file
	proof    string // what a Full Access session also sends, read from the file only unsandboxed work can read
	proofErr error  // why that file could not be written
}

// errProofRequired asks a Full Access session for its proof.
var errProofRequired = errors.New("a Full Access session's GitHub access needs its proof")

func (g *gitSession) live() error {
	select {
	case <-g.closed:
		return errors.New("this SSH session has ended, and its GitHub access with it")
	default:
	}
	if !g.GitHub() {
		return errors.New(notRouted)
	}
	return g.Live()
}

// context is parent, also ended when the session's connection ends: revocation, Disconnect or
// link loss stops its GitHub requests in flight.
func (g *gitSession) context(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		select {
		case <-g.Done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// operation is one Git command's or om github call's access to one repository.
type operation struct {
	session    *gitSession
	repository string // owner/name, lowercase
	actions    []string
	refused    string // why the actions exclude push
	expires    time.Time

	mu      sync.Mutex
	ticket  string
	until   time.Time
	account *accountPin // pinned by the first ticket: a default change never redirects the command
	team    bool        // its tickets are for a team's machine, whose person may need to approve a push
}

type accountPin struct {
	ID       string `json:"id"`
	GitHubID int64  `json:"github_id"`
	Revision int64  `json:"revision"`
}

// ticketKey is a ticket's scope: the binding, repository and actions it was minted for.
type ticketKey struct{ binding, repository, actions string }

type sharedTicket struct {
	ticket        string
	minted, until time.Time
	account       accountPin
	team          bool
}

// Broker is the target's Code GitHub broker: a loopback endpoint for the Git
// commands and om github calls of admitted SSH sessions, never the daemon's management socket.
// A session holds a capability in its environment; om git-credential exchanges it for one
// command's credential, for one repository and the actions the session's policy allows there.
// Cloud adds the account's token: neither the broker nor the session ever holds one.
//
// A restricted sandbox can read other processes' environments (kern.procargs2), which Seatbelt
// cannot deny. So a Full Access session's capability, the only one that writes, also needs a
// proof the broker keeps in a file named after it under proofs, in the daemon's state, which Core
// denies to restricted work. om reads it there, outside any sandbox, from the directory its
// own routing names, never from a reply: whatever answers at the broker's port gets nothing else.
//
// Any local process, a restricted sandbox too, may listen on the port a stopped broker freed, where
// detached jobs' routing still points. So the broker serves TLS with a key made in memory each time
// it starts, never stored, and every client pins it: Git through its routing, om by the same
// routing. Whatever else answers there, a later broker too, fails the handshake before a request is
// sent, and Git fails closed.
//
// A session's routing is a file Git includes at every command, named in its environment, so that it
// follows the source's allow while the session lasts: the file exists only while that allow has github.
// Restricted work may read the routing folder, never write it; a file holds no secret.
type Broker struct {
	URL            string // https://127.0.0.1:PORT
	Pin            string // sha256//BASE64 of its key, Git's http.pinnedPubkey form
	api            deviceapi.Client
	stop           func() error
	proofs, routes string

	routing     sync.Mutex // one routing file is written or removed at a time
	mu          sync.Mutex
	sessions    map[string]*gitSession // by capability
	ops         map[string]*operation  // by credential
	tickets     map[ticketKey]*sharedTicket
	waitCtx     context.Context // shared waits outlive individual callers, up to Close
	cancelWaits context.CancelFunc
	waiters     sync.WaitGroup
	waits       map[string]*waiting  // by request
	asked       map[string]time.Time // when each request Cloud refused this broker's calls for expires, kept a minute more
	calls       []time.Time          // Cloud wait calls begun in the last minute, oldest first
	queued      []*waiting           // requests held for one of them
	freed       chan struct{}        // closed when one was taken
}

// NewBroker starts the broker of the device registered under deviceID with key, at the Cloud origin,
// keeping Full Access sessions' proofs and pushes that wait for an approval in the owner-only
// directory proofs, emptied first, and sessions' routing in the directory routes, whose files are
// removed. routes itself stays: a restricted lifetime started earlier holds it.
func NewBroker(origin, deviceID string, key ed25519.PrivateKey, client *http.Client, proofs, routes string) (*Broker, error) {
	cert, pin, err := brokerCertificate()
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(proofs); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(proofs, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(routes, 0o700); err != nil {
		return nil, err
	}
	left, err := os.ReadDir(routes)
	for _, e := range left {
		if err == nil {
			err = os.Remove(filepath.Join(routes, e.Name()))
		}
	}
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := &Broker{URL: "https://" + ln.Addr().String(), Pin: pin, api: deviceapi.New(origin, deviceID, key, client), proofs: proofs,
		routes: routes, sessions: map[string]*gitSession{}, ops: map[string]*operation{}, tickets: map[ticketKey]*sharedTicket{},
		waits: map[string]*waiting{}, asked: map[string]time.Time{}, freed: make(chan struct{})}
	b.waitCtx, b.cancelWaits = context.WithCancel(context.Background())
	b.stop = serveBroker(ln, cert, b)
	return b, nil
}

// Close stops the broker and its shared approval calls.
func (b *Broker) Close() error {
	b.mu.Lock()
	b.cancelWaits() // no new wait can start after this
	b.mu.Unlock()
	err := b.stop()
	b.waiters.Wait()
	return err
}

// Open registers an admitted session, writing its routing if its source's allow has github, and
// returns its capability, and a function that ends the session's GitHub access, called when the
// session ends.
func (b *Broker) Open(s GitSession) (string, func()) {
	id := make([]byte, 16)
	rand.Read(id)
	g, capability := &gitSession{GitSession: s, closed: make(chan struct{}), route: filepath.Join(b.routes, fmt.Sprintf("%x", id))}, secret()
	file := filepath.Join(b.proofs, capability)
	if s.Mode == "full_access" {
		g.proof = secret()
		f, err := state.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, err = f.WriteString(g.proof)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		g.proofErr = err
	}
	b.mu.Lock()
	b.sessions[capability] = g
	b.mu.Unlock()
	b.route(g)
	var once sync.Once
	return capability, func() {
		once.Do(func() {
			if g.proof != "" {
				os.Remove(file)
			}
			b.mu.Lock()
			delete(b.sessions, capability)
			for credential, op := range b.ops {
				if op.session == g {
					delete(b.ops, credential)
				}
			}
			b.mu.Unlock()
			close(g.closed)
			b.route(g)
		})
	}
}

// Reroute writes or removes each session's routing as its source's allow now has github or not.
func (b *Broker) Reroute() {
	b.mu.Lock()
	sessions := slices.Collect(maps.Values(b.sessions))
	b.mu.Unlock()
	for _, g := range sessions {
		b.route(g)
	}
}

// route writes g's routing file while g is open and its source's allow has github, else removes it.
// The file is replaced whole, so Git reads either all of it or none.
func (b *Broker) route(g *gitSession) {
	b.routing.Lock()
	defer b.routing.Unlock()
	select {
	case <-g.closed:
		os.Remove(g.route)
		return
	default:
	}
	if !g.GitHub() {
		os.Remove(g.route)
		return
	}
	f, err := os.CreateTemp(b.routes, ".new-*")
	if err == nil {
		_, err = f.Write(gitConfig(b.pairs(g.Client)))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(f.Name(), 0o644)
		}
		if err == nil {
			err = fsys.Rename(f.Name(), g.route)
		}
		if err != nil {
			os.Remove(f.Name())
		}
	}
	if err != nil {
		log.Printf("native: a session's GitHub routing: %v", err)
	}
}

// gitConfig is pairs in Git's configuration file syntax, each in its own section, with the
// subsection and the value quoted.
func gitConfig(pairs [][2]string) []byte {
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	var b bytes.Buffer
	for _, p := range pairs {
		i, j := strings.IndexByte(p[0], '.'), strings.LastIndexByte(p[0], '.')
		fmt.Fprintf(&b, "[%s \"%s\"]\n\t%s = \"%s\"\n", p[0][:i], escape.Replace(p[0][i+1:j]), p[0][j+1:], escape.Replace(p[1]))
	}
	return b.Bytes()
}

// Environment is the environment of the session whose capability it is: the broker, the capability
// and the absolute path of the session's routing, which Git includes in every command.
func (b *Broker) Environment(capability string) map[string]string {
	b.mu.Lock()
	route := b.sessions[capability].route
	b.mu.Unlock()
	return map[string]string{"OM_BROKER": b.URL, "OM_BROKER_CAPABILITY": capability, "GIT_CONFIG_COUNT": "1",
		"GIT_CONFIG_KEY_0": "include.path", "GIT_CONFIG_VALUE_0": route}
}

// pairs is a session's Git routing: process-scoped configuration, never a global or repository
// edit, that sends github.com remotes over HTTPS or SSH to this broker, with client's git-credential
// as their only credential helper and, for om alone (Git ignores the key), where a Full Access
// session finds its proof.
func (b *Broker) pairs(client string) [][2]string {
	return [][2]string{
		{"url." + b.URL + "/github.com/.insteadOf", "https://github.com/"},
		{"url." + b.URL + "/github.com/.insteadOf", "git@github.com:"},
		{"url." + b.URL + "/github.com/.insteadOf", "ssh://git@github.com/"},
		// No certificate authority vouches for the broker: its pinned key does, and a server without it
		// fails the handshake. The pin is a hash, which a session reading this file cannot use.
		{"http." + b.URL + ".sslVerify", "false"},
		{"http." + b.URL + ".pinnedPubkey", b.Pin},
		{"http." + b.URL + ".proxy", ""},        // straight to it: a proxy from the environment reaches its own loopback
		{"credential." + b.URL + ".helper", ""}, // no other helper sees, or stores, these credentials
		{"credential." + b.URL + ".helper", "!" + quote(client) + " git-credential"},
		{"credential." + b.URL + ".useHttpPath", "true"},
		// Pushes within the limit go with their length, so an oversized one fails before it is sent.
		{"http." + b.URL + ".postBuffer", strconv.Itoa(maxPush)},
		{"credential." + b.URL + "." + ProofsKey, b.proofs},
	}
}

// ProofsKey names, under credential.<broker>, the directory of Full Access proofs.
const ProofsKey = "openmachineProofs"

func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only clients that name this endpoint: a rebound browser page reaches nothing.
	if r.Host != strings.TrimPrefix(b.URL, "https://") {
		refuse(w, http.StatusMisdirectedRequest, "use "+b.URL)
		return
	}
	switch {
	case r.URL.Path == "/v1/credential" && r.Method == http.MethodPost:
		b.credential(w, r)
	case r.URL.Path == "/v1/github" && r.Method == http.MethodPost:
		b.github(w, r)
	case r.URL.Path == "/v1/wait" && r.Method == http.MethodPost:
		b.wait(w, r)
	case strings.HasPrefix(r.URL.Path, "/github.com/"):
		b.git(w, r)
	default:
		refuse(w, http.StatusNotFound, "Open Machine routes only github.com repositories")
	}
}

// refuse answers with a reason; git shows a text/plain one on stderr as remote: lines.
func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, "om: %s\n", message)
}

// fail answers a /v1 request in the shape of Cloud's refusals.
func fail(w http.ResponseWriter, status int, code, message string) {
	answer(w, &cloudError{Status: status, Code: code, Message: message})
}

// answer passes on e, a refusal of no effect, with an approval's fields.
func answer(w http.ResponseWriter, e *cloudError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	json.NewEncoder(w).Encode(struct {
		*cloudError
		Effect string `json:"effect"`
	}{e, "known_no_effect"})
}

func (b *Broker) session(r *http.Request) (*gitSession, error) {
	capability, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	b.mu.Lock()
	g := b.sessions[capability]
	b.mu.Unlock()
	if !ok || g == nil {
		return nil, errors.New("this SSH session's GitHub capability is not valid here")
	}
	if g.proof != "" {
		if g.proofErr != nil {
			return nil, fmt.Errorf("Open Machine could not keep this session's GitHub proof: %w", g.proofErr)
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-OM-Broker-Proof")), []byte(g.proof)) != 1 {
			return nil, errProofRequired
		}
	}
	return g, g.live()
}

// unavailable refuses a /v1 request whose session cannot use GitHub, or asks for its proof.
func unavailable(w http.ResponseWriter, err error) {
	if errors.Is(err, errProofRequired) {
		fail(w, http.StatusUnauthorized, "code_proof_required", err.Error())
		return
	}
	fail(w, http.StatusForbidden, "code_session_unavailable", err.Error())
}

// allowed returns the actions s may take and, when they exclude push, why. Only Full Access pushes
// and opens pull requests. In a Workspace folder no repository can be verified, outside the
// sandbox, as one restricted work could not have configured, so it fetches and reads like Read Only.
func allowed(s *gitSession) ([]string, string) {
	switch s.Mode {
	case "full_access":
		return []string{"read", "push", "pull_request"}, ""
	case "workspace":
		return []string{"read"}, "Workspace fetches and reads through Open Machine but does not push or open pull requests; that needs Full access"
	}
	return []string{"read"}, "Read Only access fetches through Open Machine but does not push or open pull requests"
}

func validName(name string) bool { return name != "." && name != ".." }

// credential gives one Git command a credential for the repository its remote names: git calls
// om git-credential, which sends the capability and the remote's path.
func (b *Broker) credential(w http.ResponseWriter, r *http.Request) {
	g, err := b.session(r)
	if err != nil {
		unavailable(w, err)
		return
	}
	var in struct {
		Path string `json:"path"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in) != nil {
		fail(w, http.StatusBadRequest, "invalid_fields", "send the remote's path")
		return
	}
	m := credentialAt.FindStringSubmatch(in.Path)
	if m == nil || !validName(m[2]) {
		fail(w, http.StatusNotFound, "github_repository_unsupported", "Open Machine routes only github.com/OWNER/REPOSITORY remotes")
		return
	}
	op := &operation{session: g, repository: strings.ToLower(m[1] + "/" + m[2]), expires: time.Now().Add(operationTTL)}
	op.actions, op.refused = allowed(g)
	ctx, cancel := g.context(r.Context())
	defer cancel()
	if _, err := b.ticket(ctx, op); err != nil {
		cloudFailure(w, err)
		return
	}
	credential := secret()
	b.mu.Lock()
	mine := 0
	for c, o := range b.ops {
		if time.Now().After(o.expires) {
			delete(b.ops, c)
		} else if o.session == g {
			mine++
		}
	}
	if len(b.ops) >= maxOperations || mine >= maxSessionOperations {
		b.mu.Unlock()
		fail(w, http.StatusTooManyRequests, "code_github_busy", "too many recent Git commands; try again in a few minutes")
		return
	}
	b.ops[credential] = op
	b.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]string{"username": "om", "password": credential})
}

// cloudFailure answers with Cloud's refusal, or that Cloud could not be reached.
func cloudFailure(w http.ResponseWriter, err error) {
	var ce *cloudError
	if errors.As(err, &ce) && ce.Status >= 400 && ce.Status < 500 {
		answer(w, ce)
		return
	}
	fail(w, http.StatusBadGateway, "cloud_unavailable", "Open Machine could not reach Cloud; nothing was changed")
}

// ticket returns a current Cloud ticket for op, minted under a fresh device proof, or one minted
// for the same scope within the last minute. Its account then stays pinned: every later ticket of
// op must keep it. A ticket's lifetime is counted on this computer's clock from before its request.
func (b *Broker) ticket(ctx context.Context, op *operation) (string, error) {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.ticket != "" && time.Until(op.until) > ticketMargin {
		return op.ticket, nil
	}
	s := op.session
	key := ticketKey{fmt.Sprint(s.Source, "/", s.SourceGrantRevision, "/", s.TargetGrant, "/", s.TargetGrantRevision, "/", s.PolicyRevision),
		op.repository, strings.Join(op.actions, ",")}
	fresh := op.account == nil // a new command resolves the current default; a pinned one keeps its account
	if fresh {
		b.mu.Lock()
		t := b.tickets[key]
		b.mu.Unlock()
		if t != nil && time.Since(t.minted) < ticketReuse && time.Until(t.until) > ticketMargin {
			op.ticket, op.until, op.account, op.team = t.ticket, t.until, &t.account, t.team
			return op.ticket, nil
		}
	}
	var r struct {
		Ticket  string     `json:"ticket"`
		TTL     int64      `json:"ttl_ms"`
		Account accountPin `json:"account"`
		Team    bool       `json:"team"`
	}
	minted := time.Now()
	err := b.api.PostJSON(ctx, "code/github/ticket", map[string]any{"v": 1,
		"repository": op.repository, "actions": op.actions, "account": op.account,
		"binding": map[string]any{"source": s.Source, "source_grant_revision": s.SourceGrantRevision, "target_grant_id": s.TargetGrant,
			"target_grant_revision": s.TargetGrantRevision, "policy_revision": s.PolicyRevision}}, &r)
	if err != nil {
		var ce *cloudError
		if errors.As(err, &ce) {
			b.asks(ce)
		}
		return "", err
	}
	if r.Ticket == "" || r.TTL < 1 || (op.account != nil && r.Account != *op.account) {
		return "", errors.New("native: Cloud answered with another GitHub account")
	}
	op.ticket, op.until, op.account, op.team = r.Ticket, minted.Add(time.Duration(r.TTL)*time.Millisecond), &r.Account, r.Team
	b.mu.Lock()
	for k, t := range b.tickets {
		if time.Since(t.minted) >= ticketReuse {
			delete(b.tickets, k)
		}
	}
	if fresh && len(b.tickets) < maxTickets {
		b.tickets[key] = &sharedTicket{op.ticket, minted, op.until, r.Account, r.Team}
	}
	b.mu.Unlock()
	return op.ticket, nil
}

// operation returns the operation of a request's credential, extending its expiry.
func (b *Broker) operation(r *http.Request) *operation {
	_, credential, ok := r.BasicAuth()
	b.mu.Lock()
	defer b.mu.Unlock()
	if op := b.ops[credential]; ok && op != nil && time.Now().Before(op.expires) {
		op.expires = time.Now().Add(operationTTL)
		return op
	}
	return nil
}

// github runs one fixed om github call: the session's capability, the repository the CLI
// resolved, and the operation Cloud validates and performs.
func (b *Broker) github(w http.ResponseWriter, r *http.Request) {
	g, err := b.session(r)
	if err != nil {
		unavailable(w, err)
		return
	}
	var in struct {
		Repository string          `json:"repository"`
		Call       json.RawMessage `json:"call"`
	}
	var call struct {
		Operation string `json:"operation"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&in) != nil || json.Unmarshal(in.Call, &call) != nil {
		fail(w, http.StatusBadRequest, "invalid_fields", "send the repository and the call")
		return
	}
	m := credentialAt.FindStringSubmatch("github.com/" + in.Repository)
	need := "read"
	if call.Operation == "pull_create" {
		need = "pull_request"
	}
	if m == nil || !validName(m[2]) || !slices.Contains([]string{"pull_create", "pull_view", "pull_list", "checks"}, call.Operation) {
		fail(w, http.StatusBadRequest, "invalid_fields", "unsupported repository or operation")
		return
	}
	op := &operation{session: g, repository: strings.ToLower(m[1] + "/" + m[2]), expires: time.Now().Add(operationTTL)}
	actions, refused := allowed(g)
	if !slices.Contains(actions, need) {
		fail(w, http.StatusForbidden, "code_github_not_permitted", refused)
		return
	}
	op.actions = []string{need}
	// One deadline for the ticket and the call, under om github's own, so the CLI always hears
	// whether a pull request may exist.
	ctx, cancel := context.WithTimeout(r.Context(), callDeadline)
	defer cancel()
	ctx, stop := g.context(ctx)
	defer stop()
	ticket, err := b.ticket(ctx, op)
	if err != nil {
		cloudFailure(w, err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.api.URL("code/github/call"), bytes.NewReader(in.Call))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_fields", "unsupported call")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ticket)
	req.Header.Set("X-OM-Visit", g.Visit)
	effect := "known_no_effect" // a lost reply leaves a creation unknown, a read without effect
	if need == "pull_request" {
		effect = "effect_unknown"
	}
	res, err := b.api.HTTP.Do(req)
	var reply []byte
	if err == nil {
		defer res.Body.Close()
		reply, err = io.ReadAll(io.LimitReader(res.Body, 4<<20))
	}
	var parsed struct {
		cloudError
		Result json.RawMessage `json:"result"`
	}
	if err != nil || json.Unmarshal(reply, &parsed) != nil || (res.StatusCode == http.StatusOK) == (parsed.Code != "") {
		// A lost or unreadable reply: a pull request may have been created, a read had no effect.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": "cloud_unavailable", "message": "Open Machine lost Cloud's reply", "effect": effect})
		return
	}
	b.asks(&parsed.cloudError) // a pull request may wait for its person's approval
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	w.Write(reply)
}
