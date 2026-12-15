package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
)

// HubOrigin is Hugging Face, where the allow-list's rows without a token go; tests replace it.
var HubOrigin = "https://huggingface.co"

// errNoHub is systemRoots' error on Windows when its request to the Hub fails.
var errNoHub = errors.New("the request to the Hub failed")

// The pace of passes; tests shorten them.
var (
	PassEvery = time.Minute // an entry calls pass at most this often, but for one more check after a change
	EndEvery  = time.Hour   // a dropped lifetime's end is sent again
)

const (
	doubtWait    = 5 * time.Second // a session waits at most this for an entry in doubt
	passInFlight = 64              // requests forwarded at once per pass; more wait
)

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
	URL             string           // https://127.0.0.1:PORT
	api             deviceapi.Client // never follows a redirect
	ctx             context.Context  // bounds background pass calls to this daemon run
	device, routing string           // where its files are, and the bundle's folder
	proofs          string
	lifetime        func(id string) (PassBinding, bool) // a lifetime's binding while it exists, and whether its source's allow has huggingface
	stop            func() error
	done            chan struct{}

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
	return newHuggingFace(context.Background(), deviceapi.New(origin, deviceID, key, client), device, routing, proofs, lifetime)
}

func newHuggingFace(ctx context.Context, api deviceapi.Client, device, routing, proofs string,
	lifetime func(string) (PassBinding, bool)) (*HuggingFace, error) {
	roots, err := systemRoots(ctx, api.HTTP)
	if err != nil {
		return nil, err
	}
	var passes passesFile
	if b, err := state.ReadPrivate(device, "huggingface-passes.json", state.MaxLifetimes); err == nil {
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
	api.HTTP = &http.Client{Transport: api.HTTP.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	h := &HuggingFace{URL: "https://" + ln.Addr().String(), api: api, ctx: ctx, device: device,
		routing: routing, proofs: proofs, lifetime: lifetime, done: make(chan struct{})}
	if err := h.start(passes.Passes, fresh, append(append(bytes.TrimRight(roots, "\n"), '\n'),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})...)); err != nil {
		ln.Close()
		return nil, err
	}
	h.stop = serveBroker(ln, cert, h)
	go h.retry(time.NewTicker(EndEvery))
	return h, nil
}

// brokerListener listens on the port huggingface-broker.json keeps, with its key and certificate; without
// the file, or with its port taken, on a new port with a new key, kept there, and reports fresh.
func brokerListener(device string) (net.Listener, tls.Certificate, bool, error) {
	var f brokerFile
	if b, err := state.ReadPrivate(device, "huggingface-broker.json", state.MaxSize); err == nil && json.Unmarshal(b, &f) == nil && f.Format == 1 && f.Port > 0 {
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
	if err := state.Replace(device, "huggingface-broker.json", b, 0o600); err != nil {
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
	if err := state.Replace(h.routing, "ca.pem", roots, 0o644); err != nil {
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
	if err := state.Replace(h.device, "huggingface-passes.json", b, 0o600); err != nil {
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
	return state.Replace(h.proofs, name, []byte(e.Capability), 0o400)
}

// Close stops the broker and waits for its Cloud calls in flight.
func (h *HuggingFace) Close() error {
	close(h.done)
	err := h.stop()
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
	if err := h.post("code/huggingface/pass", map[string]any{"v": 1, "pass": pass, "end": "lifetime"}, nil); err != nil && !(errors.As(err, &ce) && ce.Final()) {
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
	return h.api.PostJSON(h.ctx, action, body, out)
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
	if runtime.GOOS != "linux" {
		env["HF_HUB_DISABLE_XET"] = "1" // hf_xet trusts only the system's store there, not SSL_CERT_FILE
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
		refused := errors.As(err, &ce) && ce.Final()
		h.mu.Lock()
		defer h.mu.Unlock()
		e.call = nil
		close(c.done)
		switch {
		case e.dropped: // its lifetime was dropped while the call was in flight: end the pass Cloud gave, if any
			if err == nil {
				e.Pass = &r.Pass
				h.save() // restart must retry the end if it gets no answer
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
