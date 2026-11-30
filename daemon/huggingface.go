package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"time"
)

// HubOrigin is Hugging Face, where the allow-list's rows without a token go; tests replace it.
var HubOrigin = "https://huggingface.co"

// The pace of passes; tests shorten them.
var (
	PassEvery = time.Minute // an entry calls pass at most this often, but for one more check after a change
	EndEvery  = time.Hour   // a dropped lifetime's end is sent again
)

const (
	doubtWait    = 5 * time.Second // a session waits at most this for an entry in doubt
	passInFlight = 64              // requests forwarded at once per pass; more wait
)

// What om itself answers a Hugging Face client with, in one or two plain sentences that every client prints.
const (
	ownLoginFull       = " To use your own Hugging Face login outside Open Machine, run the command with env -u HF_ENDPOINT -u HF_TOKEN_PATH -u SSL_CERT_FILE."
	ownLoginRestricted = " To use your own Hugging Face login outside Open Machine, run the command with env -u HF_ENDPOINT -u HF_TOKEN -u SSL_CERT_FILE."
	hfNotRouted        = "Open Machine doesn't route this Hugging Face request."
	hfReadOnly         = "Open Machine can only read Hugging Face here." + ownLoginRestricted
	// Either variant of ownLogin works where no entry tells which: in a restricted session HF_TOKEN_PATH is
	// unset, and an HF_TOKEN of the person's own stays.
	hfForeign       = "Remove HF_TOKEN (check your shell profile) or token= from the code: Open Machine adds your Hugging Face login here." + ownLoginFull
	hfNoAccess      = "This session has no Hugging Face access through Open Machine." + ownLoginFull
	hfUnreachable   = "Open Machine could not reach Cloud, so nothing reached Hugging Face. Try again."
	hfEffectUnknown = "Hugging Face may have saved this. Check the repository before running it again."
)

// hfEnded is Cloud's text of an entry whose pass ended, with why where om knows it.
func hfEnded(reason string) string {
	why := map[string]string{"expired": ": 7 days after your last connection", "stopped": ": you stopped it",
		"off": ": you turned off team machines", "disconnected": ": you disconnected Hugging Face",
		"replaced": ": a newer session replaced it", "lifetime": ": your access there changed",
		"access": ": your access there changed", "port": ": Open Machine restarted there"}[reason]
	return "Hugging Face on this machine ended" + why + ". Connect to this machine again to start it."
}

// PassBinding is what Cloud binds a pass to: a lifetime's binding without its limit.
type PassBinding struct {
	Source              string `json:"source"`
	SourceGrantRevision int64  `json:"source_grant_revision"`
	TargetGrant         string `json:"target_grant_id"`
	TargetGrantRevision int64  `json:"target_grant_revision"`
	PolicyRevision      int64  `json:"policy_revision"`
}

// HuggingFace is the machine's Hugging Face broker: a loopback TLS endpoint that tools in sessions reach as
// HF_ENDPOINT, for the rows of the allow-list only. A session holds a capability, the token its tools send;
// the broker exchanges it for Cloud tickets, and Cloud adds the token. Neither the broker nor a session
// ever holds one.
//
// Each lifetime has one live entry: its capability and its Cloud pass, which outlives the lifetime's
// sessions, so detached jobs keep it. The broker keeps its key and port across restarts, and its
// certificate joins the system roots in the bundle sessions trust. A Full Access entry's capability is in
// a file under proofs, which Core denies to restricted work: a restricted sandbox on macOS can read other
// processes' environments.
type HuggingFace struct {
	URL              string // https://127.0.0.1:PORT
	origin, deviceID string
	key              ed25519.PrivateKey
	client           *http.Client // never follows a redirect
	device, routing  string       // where its files are, and the bundle's folder
	proofs           string
	lifetime         func(id string) (PassBinding, bool) // a lifetime's binding while it exists, and whether its source's allow has huggingface
	srv              *http.Server
	done             chan struct{}

	mu      sync.Mutex
	entries []*passEntry
	closed  bool           // Close began: no Cloud call starts
	calls   sync.WaitGroup // its Cloud calls in flight, which Close waits for
}

// passEntry is one lifetime's capability and pass, as huggingface-passes.json keeps them.
type passEntry struct {
	Lifetime   string  `json:"lifetime"`
	Capability string  `json:"capability"`
	Full       bool    `json:"full"`
	Pass       *string `json:"pass"`
	Ended      *string `json:"ended"`

	// Under HuggingFace.mu, never kept:
	dropped bool      // its lifetime was dropped: it waits for Cloud's answer to its end
	known   bool      // a pass answer this run gave expires and team
	expires time.Time // the last expires_at Cloud gave
	team    bool      // on a team's machine: a read or write ticket is for one repository
	doubt   bool      // its pass may have ended: after a start, a change, or its expiry
	again   bool      // a change came after the last check began
	checked time.Time // when the last pass call began
	call    *passCall // the pass call in flight, or nil
	last    error     // the last pass call's refusal
	tickets map[string]hubTicket
	minting sync.Mutex    // one ticket is minted at a time
	slots   chan struct{} // its requests in flight
}

type passCall struct{ done chan struct{} }

type hubTicket struct {
	ticket string
	until  time.Time
}

type brokerFile struct {
	Format      int    `json:"format"`
	Port        int    `json:"port"`
	Key         []byte `json:"key"`         // PKCS #8
	Certificate []byte `json:"certificate"` // DER
}

type passesFile struct {
	Format int          `json:"format"`
	Passes []*passEntry `json:"passes"`
}

// NewHuggingFace starts the broker of the device registered under deviceID with key, at the Cloud origin,
// with its files in the owner-only directory device, Full Access proofs in proofs and the bundle in
// routing, and lifetime telling a lifetime's binding. Without a system certificate bundle there is none.
func NewHuggingFace(origin, deviceID string, key ed25519.PrivateKey, client *http.Client, device, routing, proofs string,
	lifetime func(string) (PassBinding, bool)) (*HuggingFace, error) {
	var roots []byte
	for _, path := range systemBundles() {
		if b, err := os.ReadFile(path); err == nil {
			roots = b
			break
		}
	}
	if roots == nil {
		return nil, errors.New("no system certificate bundle")
	}
	var passes passesFile
	if b, err := readPrivate(device, "huggingface-passes.json", maxLifetimes); err == nil {
		if err := json.Unmarshal(b, &passes); err != nil || passes.Format != 1 || slices.Contains(passes.Passes, nil) {
			return nil, errors.New("huggingface-passes.json is unreadable")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, cert, fresh, err := brokerListener(device)
	if err != nil {
		return nil, err
	}
	h := &HuggingFace{URL: "https://" + ln.Addr().String(), origin: origin, deviceID: deviceID, key: key, device: device,
		routing: routing, proofs: proofs, lifetime: lifetime, done: make(chan struct{}),
		client: &http.Client{Transport: client.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if err := h.start(passes.Passes, fresh, append(append(bytes.TrimRight(roots, "\n"), '\n'),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})...)); err != nil {
		ln.Close()
		return nil, err
	}
	h.srv = &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(io.Discard, "", 0),
		TLSConfig:    &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}} // HTTP/1.1 only
	go h.srv.ServeTLS(ln, "", "")
	go h.retry(time.NewTicker(EndEvery))
	return h, nil
}

// systemBundles are Go's system certificate bundle paths, in its order.
func systemBundles() []string {
	if runtime.GOOS == "darwin" {
		return []string{"/etc/ssl/cert.pem"}
	}
	return []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem", "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", "/etc/ssl/cert.pem"}
}

// brokerListener listens on the port huggingface-broker.json keeps, with its key and certificate; without
// the file, or with its port taken, on a new port with a new key, kept there, and reports fresh.
func brokerListener(device string) (net.Listener, tls.Certificate, bool, error) {
	var f brokerFile
	if b, err := readPrivate(device, "huggingface-broker.json", maxState); err == nil && json.Unmarshal(b, &f) == nil && f.Format == 1 && f.Port > 0 {
		if key, err := x509.ParsePKCS8PrivateKey(f.Key); err == nil {
			if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.Port))); err == nil {
				return ln, tls.Certificate{Certificate: [][]byte{f.Certificate}, PrivateKey: key}, false, nil
			}
		}
	}
	cert, _, err := brokerCertificate()
	if err != nil {
		return nil, cert, false, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return nil, cert, false, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, cert, false, err
	}
	b, _ := json.Marshal(brokerFile{1, ln.Addr().(*net.TCPAddr).Port, der, cert.Certificate[0]})
	if err := replace(device, "huggingface-broker.json", b, 0o600); err != nil {
		ln.Close()
		return nil, cert, false, err
	}
	return ln, cert, true, nil
}

// start takes the entries an earlier broker kept: those of lifetimes gone are dropped, and on a new port
// every live one ends. Every other entry is in doubt. Proofs with no entry are deleted, and the bundle,
// roots, is written.
func (h *HuggingFace) start(entries []*passEntry, fresh bool, roots []byte) error {
	if err := os.MkdirAll(h.proofs, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(h.routing, 0o700); err != nil {
		return err
	}
	if err := replace(h.routing, "ca.pem", roots, 0o644); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range entries {
		e.doubt = true
		h.add(e)
	}
	var gone []string
	for _, e := range entries {
		if _, ok := h.lifetime(e.Lifetime); !ok {
			gone = append(gone, e.Lifetime)
		} else if fresh && e.Pass != nil && e.Ended == nil {
			h.end(e, "port")
			h.spawn(func() { h.post("code/huggingface/pass", map[string]any{"v": 1, "pass": *e.Pass, "end": "port"}, nil) })
		}
	}
	h.drop(gone)
	files, err := os.ReadDir(h.proofs)
	for _, file := range files {
		if !slices.ContainsFunc(h.entries, func(e *passEntry) bool { return proofName(e.Capability) == file.Name() }) {
			os.Remove(filepath.Join(h.proofs, file.Name()))
		}
	}
	h.save()
	return err
}

// add keeps e, which needs h.mu.
func (h *HuggingFace) add(e *passEntry) {
	e.tickets, e.slots = map[string]hubTicket{}, make(chan struct{}, passInFlight)
	h.entries = append(h.entries, e)
}

// save writes the entries, which needs h.mu.
func (h *HuggingFace) save() {
	b, _ := json.Marshal(passesFile{1, h.entries})
	if err := replace(h.device, "huggingface-passes.json", b, 0o600); err != nil {
		log.Printf("native: keeping Hugging Face passes: %v", err)
	}
}

// end marks e ended for reason, which needs h.mu; its tickets go.
func (h *HuggingFace) end(e *passEntry, reason string) {
	if e.Ended == nil {
		e.Ended = &reason
		clear(e.tickets)
		h.save()
	}
}

func proofName(capability string) string {
	sum := sha256.Sum256([]byte(capability))
	return hex.EncodeToString(sum[:16])
}

// proof writes e's proof, by rename, when e is a live Full Access entry and it is missing or not whole.
func (h *HuggingFace) proof(e *passEntry) error {
	if !e.Full || e.Ended != nil || e.dropped {
		return nil
	}
	name := proofName(e.Capability)
	if fi, err := os.Lstat(filepath.Join(h.proofs, name)); err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(e.Capability)) {
		return nil
	}
	return replace(h.proofs, name, []byte(e.Capability), 0o400)
}

// Close stops the broker and waits for its Cloud calls in flight.
func (h *HuggingFace) Close() error {
	close(h.done)
	err := h.srv.Close()
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	h.calls.Wait()
	return err
}

// spawn runs f, a Cloud call, unless Close began; it needs h.mu.
func (h *HuggingFace) spawn(f func()) {
	if !h.closed {
		h.calls.Go(f)
	}
}

// Changed puts every entry in doubt, allowing one more check each.
func (h *HuggingFace) Changed() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.entries {
		e.doubt, e.again = true, true
	}
}

// Drop deletes the entries of lifetimes dropped: their proofs at once, and each entry once Cloud answered
// its end, or at once when it has no live pass.
func (h *HuggingFace) Drop(lifetimes ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(lifetimes)
}

func (h *HuggingFace) drop(lifetimes []string) {
	h.entries = slices.DeleteFunc(h.entries, func(e *passEntry) bool {
		if !slices.Contains(lifetimes, e.Lifetime) {
			return false
		}
		os.Remove(filepath.Join(h.proofs, proofName(e.Capability)))
		if e.call == nil && (e.Pass == nil || e.Ended != nil) {
			return true
		}
		if !e.dropped {
			e.dropped = true
			if e.call == nil { // else its call's answer ends the pass it gives
				pass := *e.Pass
				h.spawn(func() { h.ending(e, pass) })
			}
		}
		return false
	})
	h.save()
}

// ending sends the end of e's pass, and deletes e once Cloud answered it or refused it for good.
func (h *HuggingFace) ending(e *passEntry, pass string) {
	var ce *cloudError
	if err := h.post("code/huggingface/pass", map[string]any{"v": 1, "pass": pass, "end": "lifetime"}, nil); err != nil && !(errors.As(err, &ce) && final(ce)) {
		return // sent again within EndEvery
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = slices.DeleteFunc(h.entries, func(o *passEntry) bool { return o == e })
	h.save()
}

// retry sends every dropped lifetime's end again at each tick of t, each hour, until Close.
func (h *HuggingFace) retry(t *time.Ticker) {
	defer t.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-t.C:
		}
		h.mu.Lock()
		for _, e := range h.entries {
			if pass := e.Pass; e.dropped && e.call == nil && pass != nil {
				h.spawn(func() { h.ending(e, *pass) })
			}
		}
		h.mu.Unlock()
	}
}

func (h *HuggingFace) post(action string, body, out any) error {
	if out == nil {
		out = &json.RawMessage{}
	}
	return signedPost(context.Background(), h.client, h.origin, h.deviceID, h.key, action, body, out)
}

// live returns the lifetime's live entry, or nil; it needs h.mu.
func (h *HuggingFace) live(lifetime string) *passEntry {
	for _, e := range h.entries {
		if e.Lifetime == lifetime && e.Ended == nil && !e.dropped {
			return e
		}
	}
	return nil
}

// Environment is the Hugging Face environment of a new session in lifetime, Full Access or not: its live
// entry, made when it has none, whose pass is asked for in the background. An entry in doubt is checked
// first, for at most 5 seconds.
func (h *HuggingFace) Environment(lifetime string, full bool) map[string]string {
	h.mu.Lock()
	if _, ok := h.lifetime(lifetime); !ok {
		h.mu.Unlock()
		return nil // dropped since the session's lifetime was found
	}
	e := h.live(lifetime)
	if e == nil {
		e = &passEntry{Lifetime: lifetime, Capability: secret(), Full: full}
		h.add(e)
		h.save()
		h.check(e)
	} else if e.Pass == nil {
		h.check(e)
	} else if e.doubt || e.known && time.Now().After(e.expires) {
		if c := h.check(e); c != nil {
			h.mu.Unlock()
			select {
			case <-c.done:
			case <-time.After(doubtWait):
			}
			h.mu.Lock()
			if next := h.live(lifetime); next != nil {
				e = next // the check found its pass ended, and replaced it
			}
		}
	}
	defer h.mu.Unlock()
	if e.dropped || !slices.Contains(h.entries, e) { // dropped during the wait
		return nil
	}
	env := map[string]string{"HF_ENDPOINT": h.URL, "SSL_CERT_FILE": filepath.Join(h.routing, "ca.pem")}
	if runtime.GOOS == "darwin" {
		env["HF_HUB_DISABLE_XET"] = "1" // hf_xet trusts only the Keychain there, not SSL_CERT_FILE
	}
	if !e.Full {
		env["HF_TOKEN"] = e.Capability
		return env
	}
	env["HF_TOKEN_PATH"] = filepath.Join(h.proofs, proofName(e.Capability))
	if err := h.proof(e); err != nil { // its next request writes it again
		log.Printf("native: a session's Hugging Face proof: %v", err)
	}
	return env
}

// check returns e's pass call in flight, or starts one unless e ended or its last began within a
// minute with no change since; it needs h.mu.
func (h *HuggingFace) check(e *passEntry) *passCall {
	if e.call != nil {
		return e.call
	}
	if h.closed || e.Ended != nil || e.dropped || time.Since(e.checked) < PassEvery && !e.again {
		return nil
	}
	binding, ok := h.lifetime(e.Lifetime)
	if !ok {
		return nil
	}
	c := &passCall{done: make(chan struct{})}
	e.call, e.checked, e.again = c, time.Now(), false
	body := map[string]any{"v": 1, "binding": binding}
	if e.Pass != nil {
		body["pass"] = *e.Pass
	}
	h.calls.Go(func() {
		var r struct {
			Pass      string `json:"pass"`
			ExpiresAt int64  `json:"expires_at"`
			Team      bool   `json:"team"`
		}
		err := h.post("code/huggingface/pass", body, &r)
		if err == nil && r.Pass == "" {
			err = errors.New("native: Cloud answered pass without one")
		}
		var ce *cloudError
		refused := errors.As(err, &ce) && final(ce)
		h.mu.Lock()
		defer h.mu.Unlock()
		e.call = nil
		close(c.done)
		switch {
		case e.dropped: // its lifetime was dropped while the call was in flight: end the pass Cloud gave, if any
			if err == nil {
				e.Pass = &r.Pass
			}
			if pass := e.Pass; pass != nil && e.Ended == nil && !refused {
				h.spawn(func() { h.ending(e, *pass) })
			} else {
				h.entries = slices.DeleteFunc(h.entries, func(o *passEntry) bool { return o == e })
				h.save()
			}
		case err == nil && (e.Pass == nil || *e.Pass == r.Pass):
			e.Pass, e.known, e.expires, e.team, e.last = &r.Pass, true, time.Unix(r.ExpiresAt, 0), r.Team, nil
			e.doubt = e.again
			h.save()
		case err != nil && !refused: // no answer: used as it is
			if e.Pass == nil {
				e.last = err
			}
		case e.Pass == nil: // refused a first pass
			e.last = err
		default: // its pass is not live: the lifetime's sessions get a new entry, with Cloud's new pass if any
			h.end(e, "")
			next := &passEntry{Lifetime: e.Lifetime, Capability: secret(), Full: e.Full, checked: e.checked, doubt: e.again, again: e.again}
			if err == nil {
				next.Pass, next.known, next.expires, next.team = &r.Pass, true, time.Unix(r.ExpiresAt, 0), r.Team
			} else {
				next.last = err
			}
			h.add(next)
			h.save()
		}
	})
	return c
}

// hubRow is a request's row in the allow-list: its action (read, write, create, account or none, or
// batch until its body says), its repository's type and name, its body's limit, and whether it is Git
// LFS's, whose repository ends in .git.
type hubRow struct {
	action, repoType, repository string
	limit                        int64
	lfs                          bool
}

var repoPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

// hubRoute is target's row of the allow-list for method, parsed from the raw request target so that no
// decoding changes what Cloud parses: %2f only in a revision or path, no dot segment raw or encoded, also
// past a %2f, and no backslash or NUL, raw or encoded.
func hubRoute(method, target string) (hubRow, bool) {
	path, _, _ := strings.Cut(target, "?")
	lower := strings.ToLower(target)
	if !strings.HasPrefix(path, "/") || strings.Contains(target, `\`) || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return hubRow{}, false
	}
	if _, err := url.PathUnescape(path); err != nil {
		return hubRow{}, false
	}
	for _, s := range strings.Split(strings.ReplaceAll(strings.ToLower(path), "%2f", "/"), "/") {
		if s = strings.ReplaceAll(s, "%2e", "."); s == "." || s == ".." {
			return hubRow{}, false
		}
	}
	fixed := map[string]hubRow{"POST /api/repos/create": {action: "create", limit: 64 << 10}, "GET /api/whoami-v2": {action: "account"},
		"POST /api/validate-yaml": {action: "account", limit: 1 << 20}, "POST /api/complete_multipart": {action: "none", limit: 1 << 20},
		"GET /api/agent-harnesses": {action: "none"}}
	if row, ok := fixed[method+" "+path]; ok {
		return row, true
	}
	parts := strings.Split(path[1:], "/")
	if slices.Contains(parts, "") {
		return hubRow{}, false
	}
	types := map[string]string{"models": "model", "datasets": "dataset"}
	switch {
	case len(parts) > 3 && parts[0] == "api" && parts[1] == "resolve-cache" && types[parts[2]] != "":
		return repoRow(types[parts[2]], parts[3:], func(tail []string) (hubRow, bool) {
			return hubRow{action: "read"}, len(tail) >= 2 && (method == http.MethodGet || method == http.MethodHead)
		})
	case len(parts) > 2 && parts[0] == "api" && types[parts[1]] != "":
		return repoRow(types[parts[1]], parts[2:], func(tail []string) (hubRow, bool) { return apiRow(method, tail) })
	case len(parts) > 1 && parts[0] == "datasets":
		return repoRow("dataset", parts[1:], func(tail []string) (hubRow, bool) { return fileRow(method, tail) })
	}
	return repoRow("model", parts, func(tail []string) (hubRow, bool) { return fileRow(method, tail) })
}

// repoRow reads a repository of one or two parts at the start of parts, two first, and the row its tail
// is in. A model's first part is never one of Hugging Face's own paths.
func repoRow(repoType string, parts []string, tail func([]string) (hubRow, bool)) (hubRow, bool) {
	for n := min(2, len(parts)); n >= 1; n-- {
		row, ok := tail(parts[n:])
		names := slices.Clone(parts[:n])
		if ok && row.lfs {
			names[n-1], ok = strings.CutSuffix(names[n-1], ".git")
		}
		if ok && repoPart.MatchString(names[0]) && repoPart.MatchString(names[n-1]) &&
			!(repoType == "model" && slices.Contains([]string{"api", "datasets", "spaces", "buckets"}, strings.ToLower(names[0]))) {
			row.repoType, row.repository = repoType, strings.Join(names, "/")
			return row, true
		}
	}
	return hubRow{}, false
}

// apiRow is the row of an /api/{t}/{repo} request by the rest of its path.
func apiRow(method string, tail []string) (hubRow, bool) {
	if len(tail) == 0 {
		return hubRow{action: "read"}, method == http.MethodGet
	}
	switch key := method + " " + tail[0]; {
	case len(tail) == 1 && key == "GET refs":
		return hubRow{action: "read"}, true
	case len(tail) == 1 && key == "POST discussions":
		return hubRow{action: "write", limit: 64 << 10}, true
	case len(tail) == 2 && key == "GET discussions":
		return hubRow{action: "read"}, strings.Trim(tail[1], "0123456789") == ""
	case len(tail) >= 2:
		row, ok := map[string]hubRow{"GET revision": {action: "read"}, "GET tree": {action: "read"}, "GET commits": {action: "read"},
			"POST paths-info": {action: "read", limit: 1 << 20}, "GET xet-read-token": {action: "read"},
			"POST preupload": {action: "write", limit: 1 << 20}, "GET xet-write-token": {action: "write"},
			"POST commit": {action: "write", limit: 90 << 20}, "POST branch": {action: "write", limit: 64 << 10}}[key]
		return row, ok
	}
	return hubRow{}, false
}

// fileRow is the row of a /{p}{repo} request by the rest of its path: a file it resolves, or Git LFS.
func fileRow(method string, tail []string) (hubRow, bool) {
	switch {
	case len(tail) >= 3 && tail[0] == "resolve":
		return hubRow{action: "read"}, method == http.MethodGet || method == http.MethodHead
	case method == http.MethodPost && slices.Equal(tail, []string{"info", "lfs", "objects", "batch"}):
		return hubRow{action: "batch", limit: 1 << 20, lfs: true}, true
	case method == http.MethodPost && slices.Equal(tail, []string{"info", "lfs", "objects", "verify"}):
		return hubRow{action: "write", limit: 64 << 10, lfs: true}, true
	}
	return hubRow{}, false
}

// topic is a fresh X-HF-Warning topic for code, so that huggingface_hub, which logs a topic once per
// process, prints every refusal.
func topic(code string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return "om-" + code + "-" + hex.EncodeToString(b)
}

// refuseHub answers a Hugging Face client with text, which every client prints: in X-Error-Message, in
// X-HF-Warning under topic, and but for a HEAD in the body. A read row's refusal is a GatedRepo error,
// whose text transformers keeps.
func refuseHub(w http.ResponseWriter, r *http.Request, status int, read bool, topic, text string) {
	w.Header().Set("X-Error-Message", text)
	w.Header().Set("X-HF-Warning", topic+"; "+text)
	if read {
		w.Header().Set("X-Error-Code", "GatedRepo")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		json.NewEncoder(w).Encode(map[string]string{"error": text})
	}
}

func (h *HuggingFace) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	row, routed := hubRoute(r.Method, r.RequestURI)
	read := routed && row.action == "read"
	refuse := func(status int, code, text string) { refuseHub(w, r, status, read, topic(code), text) }
	if routed && row.action == "none" {
		if r.ContentLength > row.limit {
			refuse(http.StatusRequestEntityTooLarge, "not_routed", hfNotRouted+ownLoginFull)
			return
		}
		h.forward(w, r, nil, row, http.MaxBytesReader(nil, r.Body, max(row.limit, 1)), r.ContentLength, HubOrigin+r.RequestURI, "")
		return
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	h.mu.Lock()
	var e *passEntry
	for _, o := range h.entries {
		if bearer != "" && subtle.ConstantTimeCompare([]byte(o.Capability), []byte(bearer)) == 1 {
			e = o
		}
		if bearer == "" { // a Full Access session whose proof was deleted, as by hf auth logout, finds it again
			h.proof(o)
		}
	}
	var ended *string
	if e != nil {
		if ended = e.Ended; e.dropped {
			ended = new(string)
		}
		h.proof(e)
	}
	h.mu.Unlock()
	switch {
	case e == nil && bearer == "":
		refuse(http.StatusUnauthorized, "no_access", hfNoAccess)
		return
	case e == nil:
		refuse(http.StatusUnauthorized, "foreign_token", hfForeign)
		return
	case ended != nil:
		refuse(http.StatusForbidden, "pass_ended", hfEnded(*ended))
		return
	case !routed && e.Full:
		refuse(http.StatusForbidden, "not_routed", hfNotRouted+ownLoginFull)
		return
	case !routed:
		refuse(http.StatusForbidden, "not_routed", hfNotRouted+ownLoginRestricted)
		return
	}
	// A body within 1 MiB is held, so that it can be sent again and a batch says its action; Cloud
	// refuses one over its row's limit.
	body, length, held := io.Reader(r.Body), r.ContentLength, []byte(nil)
	if r.ContentLength != 0 && row.limit <= 1<<20 {
		var err error
		if held, err = io.ReadAll(io.LimitReader(r.Body, row.limit+1)); err != nil {
			if own := ownLoginRestricted; r.Context().Err() == nil {
				if e.Full {
					own = ownLoginFull
				}
				refuse(http.StatusBadRequest, "not_routed", hfNotRouted+own)
			}
			return
		}
		if int64(len(held)) <= row.limit {
			length = int64(len(held))
		} else {
			body, held = io.MultiReader(bytes.NewReader(held), r.Body), nil
		}
	}
	if row.action == "batch" {
		var batch struct {
			Operation string `json:"operation"`
		}
		json.Unmarshal(held, &batch)
		row.action, read = "read", true
		if batch.Operation == "upload" {
			row.action, read = "write", false
		}
	}
	if !e.Full && (row.action == "write" || row.action == "create") {
		refuse(http.StatusForbidden, "read_only", hfReadOnly)
		return
	}
	if binding, ok := h.lifetime(e.Lifetime); !ok {
		why := "lifetime"
		if binding != (PassBinding{}) { // its source lost huggingface, as at a Disconnect: Cloud knows why
			why = h.why(r.Context(), e)
		}
		h.Drop(e.Lifetime)
		refuse(http.StatusForbidden, "pass_ended", hfEnded(why))
		return
	}
	select { // at most passInFlight requests of a pass at once
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	case <-r.Context().Done():
		return
	}
	if err := h.ready(r.Context(), e); err != nil {
		h.refuseCloud(w, r, e, read, err)
		return
	}
	target := h.origin + "/api/devices/" + h.deviceID + "/code/huggingface/hub" + r.RequestURI
	for again := true; ; again = false {
		ticket, err := h.ticket(r.Context(), e, row)
		if err != nil {
			h.refuseCloud(w, r, e, read, err)
			return
		}
		if held != nil {
			body = bytes.NewReader(held)
		}
		stale := h.forward(w, r, e, row, body, length, target, ticket)
		if stale == nil {
			return
		}
		h.mu.Lock()
		delete(e.tickets, ticketScope(e, row))
		h.mu.Unlock()
		if !again || length != 0 && held == nil { // a streamed body cannot be sent again
			h.refuseCloud(w, r, e, read, stale)
			return
		}
	}
}

// ready waits for e's pass when it has none yet, or when Cloud has not said this run whether it is on a
// team's machine.
func (h *HuggingFace) ready(ctx context.Context, e *passEntry) error {
	h.mu.Lock()
	if e.Pass != nil && e.known {
		h.mu.Unlock()
		return nil
	}
	c := h.check(e)
	h.mu.Unlock()
	if c != nil {
		select {
		case <-c.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case e.Ended != nil:
		return &cloudError{Status: http.StatusForbidden, Code: "huggingface_pass_ended", Message: hfEnded(*e.Ended)}
	case e.Pass != nil && e.known:
		return nil
	case e.last != nil:
		return e.last
	}
	return errors.New("native: no pass yet")
}

// why is why Cloud ended e's pass, whose source's allow lost huggingface: Cloud answers a ticket for a pass
// it ended, as at a Disconnect or Turn off, with why. Else it is e's lifetime. A ticket Cloud mints is not used.
func (h *HuggingFace) why(ctx context.Context, e *passEntry) string {
	h.mu.Lock()
	pass := e.Pass
	h.mu.Unlock()
	if pass == nil {
		return "lifetime"
	}
	var ce *cloudError
	err := signedPost(ctx, h.client, h.origin, h.deviceID, h.key, "code/huggingface/ticket",
		map[string]any{"v": 1, "pass": *pass, "action": "account"}, &json.RawMessage{})
	if !errors.As(err, &ce) || ce.Code != "huggingface_pass_ended" || ce.Ended == "" {
		return "lifetime"
	}
	return ce.Ended
}

// ticketScope is the scope of a ticket for row: its action, and on a team's machine the repository of a read or write.
func ticketScope(e *passEntry, row hubRow) string {
	if e.team && (row.action == "read" || row.action == "write") {
		return row.action + " " + row.repoType + " " + strings.ToLower(row.repository)
	}
	return row.action
}

// ticket returns e's ticket for row, minted under a fresh device proof unless one has more than a minute left.
func (h *HuggingFace) ticket(ctx context.Context, e *passEntry, row hubRow) (string, error) {
	e.minting.Lock()
	defer e.minting.Unlock()
	h.mu.Lock()
	key, pass := ticketScope(e, row), *e.Pass
	t := e.tickets[key]
	h.mu.Unlock()
	if time.Until(t.until) > ticketMargin {
		return t.ticket, nil
	}
	body := map[string]any{"v": 1, "pass": pass, "action": row.action}
	if key != row.action {
		body["repo_type"], body["repository"] = row.repoType, row.repository
	}
	var r struct {
		Ticket string `json:"ticket"`
		TTL    int64  `json:"ttl_ms"`
	}
	minted := time.Now()
	err := signedPost(ctx, h.client, h.origin, h.deviceID, h.key, "code/huggingface/ticket", body, &r)
	if err == nil && (r.Ticket == "" || r.TTL < 1) {
		err = errors.New("native: Cloud answered a ticket without one")
	}
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	if e.Ended == nil {
		maps.DeleteFunc(e.tickets, func(_ string, t hubTicket) bool { return minted.After(t.until) })
		e.tickets[key] = hubTicket{r.Ticket, minted.Add(time.Duration(r.TTL) * time.Millisecond)}
	}
	h.mu.Unlock()
	return r.Ticket, nil
}

// refuseCloud answers with Cloud's refusal err, or that Cloud could not be reached. A pass Cloud says
// ended ends e.
func (h *HuggingFace) refuseCloud(w http.ResponseWriter, r *http.Request, e *passEntry, read bool, err error) {
	var ce *cloudError
	if !errors.As(err, &ce) || ce.Message == "" || !policyState.MatchString(ce.Code) {
		if r.Context().Err() == nil {
			refuseHub(w, r, http.StatusBadGateway, read, topic("cloud_unavailable"), hfUnreachable)
		}
		return
	}
	if ce.Code == "huggingface_pass_ended" && ce.Ended != "" { // a HEAD's refusal has no body to say why: a later request asks
		h.mu.Lock()
		h.end(e, ce.Ended)
		h.mu.Unlock()
	}
	t := topic(ce.Code)
	if ce.Code == "huggingface_approval_required" && requestID.MatchString(ce.Request) {
		t = "om-" + ce.Request // one request's number is printed once per process
	}
	refuseHub(w, r, ce.Status, read, t, ce.Message)
}

// forward sends r, with body of length, to target: to Cloud with ticket, or else to Hugging Face. It
// streams the answer back with Hugging Face's URLs at the start of Location and in Link made the
// broker's. It returns Cloud's refusal of a stale ticket unanswered, and answers every other refusal
// of Cloud's as refuseCloud does.
func (h *HuggingFace) forward(w http.ResponseWriter, r *http.Request, e *passEntry, row hubRow, body io.Reader, length int64,
	target, ticket string) *cloudError {
	read := row.action == "read"
	if length == 0 {
		body = nil
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		refuseHub(w, r, http.StatusForbidden, read, topic("not_routed"), hfNotRouted+ownLoginFull)
		return nil
	}
	req.ContentLength = length
	for name, values := range r.Header {
		if !hopHeader(name) && name != "Authorization" && name != "Cookie" && !strings.HasPrefix(name, "X-Om-") {
			req.Header[name] = values
		}
	}
	if ticket != "" {
		req.Header.Set("Authorization", "Bearer "+ticket)
	}
	res, err := h.client.Do(req)
	if err != nil {
		if r.Context().Err() == nil {
			code, text := "cloud_unavailable", hfUnreachable
			if length != 0 && row.action != "read" && row.action != "account" {
				code, text = "effect_unknown", hfEffectUnknown
			}
			refuseHub(w, r, http.StatusBadGateway, read, topic(code), text)
		}
		return nil
	}
	defer res.Body.Close()
	if ticket != "" && res.Header.Get("X-OM-Error") != "" {
		ce := &cloudError{Status: res.StatusCode}
		json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(ce)
		ce.Code, ce.Message = res.Header.Get("X-OM-Error"), cmp.Or(ce.Message, res.Header.Get("X-Error-Message"))
		if ce.Code == "huggingface_ticket_stale" {
			return ce
		}
		h.refuseCloud(w, r, e, read, ce)
		return nil
	}
	for name, values := range res.Header {
		if hopHeader(name) || name == "Set-Cookie" {
			continue
		}
		for _, v := range values {
			switch name {
			case "Location":
				if rest, ok := strings.CutPrefix(v, "https://huggingface.co"); ok && (rest == "" || strings.ContainsAny(rest[:1], "/?#")) {
					v = h.URL + rest
				}
			case "Link":
				v = strings.ReplaceAll(v, "<https://huggingface.co/", "<"+h.URL+"/")
			}
			w.Header().Add(name, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body)
	return nil
}

// hopHeader reports whether a header belongs to one connection only.
func hopHeader(name string) bool {
	return slices.Contains([]string{"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
		"Te", "Trailer", "Transfer-Encoding", "Upgrade"}, name)
}
