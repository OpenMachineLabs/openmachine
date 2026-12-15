package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Cloud's declared limits, checked here first.
	maxPush         = 90 << 20
	maxFetchRequest = 16 << 20
	maxGitResult    = 1 << 20
)

// git forwards one smart-HTTP request of a Git command to Cloud under its operation's ticket.
func (b *Broker) git(w http.ResponseWriter, r *http.Request) {
	m := brokerPath.FindStringSubmatch(r.URL.Path)
	if m == nil || !validName(m[2]) {
		refuse(w, http.StatusNotFound, "Open Machine routes only github.com/OWNER/REPOSITORY remotes")
		return
	}
	endpoint, service := m[3], m[3]
	if endpoint == "info/refs" {
		service = r.URL.Query().Get("service")
	}
	if (endpoint == "info/refs") != (r.Method == http.MethodGet) || service != "git-upload-pack" && service != "git-receive-pack" ||
		(endpoint == "info/refs") != (r.URL.RawQuery == "service="+service) {
		refuse(w, http.StatusBadRequest, "unsupported Git request")
		return
	}
	op := b.operation(r)
	if op != nil {
		defer b.operation(r) // a long request, such as a large clone, keeps its credential too
	}
	if op == nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="Open Machine"`)
		refuse(w, http.StatusUnauthorized, "this Git command has no Open Machine credential")
		return
	}
	push := service == "git-receive-pack"
	var head []string // the push's capabilities, so a refusal can be shown as git shows remote errors
	probe := false    // git's empty push, which only probes authentication before a large one
	body := io.Reader(nil)
	sent := &counter{}
	refusal := func(status int, message string) {
		if r.Method == http.MethodPost {
			// Read what git is still sending, within bounds, so it reads the reason, not a broken pipe.
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
			sent.drain()
		}
		b.refusePush(w, head, status, message)
	}
	if r.Method == http.MethodPost {
		limit := int64(maxFetchRequest)
		if push {
			limit = maxPush
		}
		br := bufio.NewReaderSize(r.Body, 64<<10)
		if push {
			head, probe = capabilities(br)
		}
		sent.r, sent.max = br, limit
		if r.ContentLength > limit {
			refusal(http.StatusRequestEntityTooLarge, fmt.Sprintf("the request exceeds Open Machine's %d MiB limit; nothing was sent", limit>>20))
			return
		}
		body = sent
	}
	if !strings.EqualFold(m[1]+"/"+m[2], op.repository) {
		refusal(http.StatusForbidden, "this Git command's credential is for another repository")
		return
	}
	if err := op.session.live(); err != nil {
		refusal(http.StatusForbidden, err.Error())
		return
	}
	need := "read"
	if push {
		need = "push"
	}
	if !slices.Contains(op.actions, need) {
		refusal(http.StatusForbidden, op.refused)
		return
	}
	ctx, cancel := op.session.context(r.Context())
	defer cancel()
	unticketed := func(err error) {
		var ce *cloudError
		message := "Open Machine could not reach Cloud; nothing was changed"
		if errors.As(err, &ce) && ce.Message != "" {
			message = ce.Message
		}
		refusal(http.StatusBadGateway, message)
	}
	ticket, err := b.ticket(ctx, op)
	if err != nil {
		unticketed(err)
		return
	}
	op.mu.Lock()
	team := op.team
	op.mu.Unlock()
	length := r.ContentLength
	var held *os.File // a team's push, held whole so it can be sent again once its person approves it
	if push && team && r.Method == http.MethodPost {
		if held, err = os.CreateTemp(b.proofs, "push-*"); err != nil {
			refusal(http.StatusInternalServerError, "Open Machine could not hold this push; nothing was sent")
			return
		}
		defer os.Remove(held.Name())
		defer held.Close()
		if length, err = io.Copy(held, sent); err != nil {
			if over, _, _ := sent.state(); over {
				refusal(http.StatusRequestEntityTooLarge, fmt.Sprintf("the request exceeds Open Machine's %d MiB limit; nothing was sent", maxPush>>20))
			} else {
				refusal(http.StatusInternalServerError, "Open Machine could not hold this push; nothing was sent")
			}
			return
		}
	}
	answered := false // a team's push that waits for its person has had its answer and the lines that say so
	var resent *counted
	for {
		if held != nil { // read anew each time: the transport may still be reading an earlier send
			resent = &counted{r: io.NewSectionReader(held, 0, length)}
			body = resent
		}
		target := b.api.URL("code/github/git/") + m[1] + "/" + m[2] + "/" + endpoint
		if endpoint == "info/refs" {
			target += "?service=" + service
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
		if err != nil {
			refuse(w, http.StatusBadRequest, "unsupported Git request")
			return
		}
		if body != nil {
			req.ContentLength = length
		}
		for _, h := range []string{"Content-Type", "Accept", "Content-Encoding", "Git-Protocol", "User-Agent"} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
		req.Header.Set("Authorization", "Bearer "+ticket)
		req.Header.Set("X-OM-Visit", op.session.Visit)
		res, err := b.api.HTTP.Do(req)
		if err != nil {
			switch over, read, _ := sent.state(); {
			case resent != nil && resent.n.Load() == 0: // a held push Cloud never read changed nothing
				refusal(http.StatusBadGateway, "Open Machine could not reach Cloud; nothing was changed")
			case push && over:
				refusal(http.StatusBadGateway, fmt.Sprintf("this push exceeded Open Machine's %d MiB limit and was cut, so %s", maxPush>>20, unknownOutcome))
			case push && read > 0: // GitHub acts once a whole pack, or deletions alone, arrived, before the body ends
				refusal(http.StatusBadGateway, unknownPush)
			case over: // a fetch changes nothing
				refusal(http.StatusRequestEntityTooLarge, fmt.Sprintf("the request exceeds Open Machine's %d MiB limit; nothing was changed", sent.max>>20))
			default:
				refusal(http.StatusBadGateway, "Open Machine could not reach Cloud; nothing was changed")
			}
			return
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusOK {
			if endpoint == "git-receive-pack" { // the push's result, whole or outcome unknown; its advertisement streams
				reply, err := io.ReadAll(io.LimitReader(res.Body, maxGitResult+1))
				if err != nil || len(reply) > maxGitResult || !probe && !completePkts(reply) {
					refusal(http.StatusBadGateway, unknownPush)
					return
				}
				if _, _, done := sent.state(); !done { // Cloud refused the refs before reading the pack git still sends
					http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
					sent.drain()
				}
				w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
				w.Header().Set("Cache-Control", "no-store")
				w.Write(reply)
				return
			}
			w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
			w.Header().Set("Cache-Control", "no-store")
			copyFlushing(w, res.Body)
			return
		}
		var e struct {
			cloudError
			Effect string `json:"effect"`
		}
		json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)
		if e.Message == "" {
			e.Message = fmt.Sprintf("Cloud answered %d", res.StatusCode)
		}
		b.asks(&e.cloudError)
		if held != nil && e.Code == "github_approval_required" && slices.Contains(head, "side-band-64k") {
			if message := b.approval(ctx, w, &e.cloudError, &answered); message != "" {
				refusal(http.StatusForbidden, message)
				return
			}
			if ticket, err = b.ticket(ctx, op); err != nil {
				unticketed(err)
				return
			}
			continue
		}
		status := res.StatusCode
		if status == http.StatusUnauthorized {
			status = http.StatusBadGateway // a refused ticket is not git's credential to change
		}
		// Once Cloud may have a push's commands, only its explicit no-effect refusal is a known
		// outcome; its own unknown outcome says what it read back from GitHub.
		if _, read, _ := sent.state(); push && read > 0 && (resent == nil || resent.n.Load() > 0) &&
			e.Effect != "known_no_effect" && e.Code != "github_outcome_unknown" {
			e.Message = unknownPush
		}
		refusal(status, e.Message)
		return
	}
}

// counted is a held push as one send reads it.
type counted struct {
	r io.Reader
	n atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

const (
	unknownOutcome = "its outcome is unknown, and it was not retried; check with git ls-remote before pushing again"
	unknownPush    = "the reply to this push was lost, so " + unknownOutcome
)

// refusePush shows a reason as git shows a remote error: in band 3 for a push that asked for
// side-band, which git prints and fails with, and as text otherwise.
func (b *Broker) refusePush(w http.ResponseWriter, capabilities []string, status int, message string) {
	if !slices.Contains(capabilities, "side-band-64k") {
		refuse(w, status, message)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Cache-Control", "no-store")
	payload := append([]byte{3}, "om: "+message+"\n"...)
	fmt.Fprintf(w, "%04x%s0000", len(payload)+4, payload)
}

// capabilities peeks a push's capabilities on its first command, past any shallow lines, and
// whether it has no command at all, as git's probe has.
func capabilities(r *bufio.Reader) ([]string, bool) {
	for at := 0; ; {
		head, err := r.Peek(at + 4)
		if err != nil {
			return nil, false
		}
		n, err := strconv.ParseUint(string(head[at:at+4]), 16, 16)
		if err != nil || n < 4 {
			return nil, err == nil && n == 0 && at == 0
		}
		line, err := r.Peek(at + int(n))
		if err != nil {
			return nil, false
		}
		payload := line[at+4:]
		if bytes.HasPrefix(payload, []byte("shallow ")) {
			at += int(n)
			continue
		}
		if i := bytes.IndexByte(payload, 0); i >= 0 {
			return strings.Fields(string(payload[i+1:])), false
		}
		return nil, false
	}
}

// completePkts reports whether b is whole pkt-lines ending with a flush, as every complete
// receive-pack reply is.
func completePkts(b []byte) bool {
	last := -1
	for len(b) > 0 {
		if len(b) < 4 {
			return false
		}
		n, err := strconv.ParseUint(string(b[:4]), 16, 16)
		if err != nil || n != 0 && n < 4 || int(n) > len(b) {
			return false
		}
		last = int(n)
		b = b[max(int(n), 4):]
	}
	return last == 0
}

// counter passes a request body to Cloud, failing it past max; done means it ended within max.
// Its reads and drain are serialized: the client may still read after it answered.
type counter struct {
	mu                  sync.Mutex
	r                   io.Reader
	n, max              int64
	over, done, stopped bool
}

func (c *counter) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return 0, errors.New("native: request body stopped")
	}
	n, err := c.r.Read(p)
	if c.n += int64(n); c.n > c.max {
		c.over = true
		return 0, errors.New("native: request over its limit")
	}
	if err == io.EOF {
		c.done = true
	}
	return n, err
}

// state reports whether the body went over its limit, how much of it was read and whether all was.
func (c *counter) state() (over bool, read int64, done bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.over, c.n, c.done
}

// drain stops passing the body on and discards up to 64 MiB of what is left.
func (c *counter) drain() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	if c.r != nil && !c.done {
		io.CopyN(io.Discard, c.r, 64<<20)
	}
}

// copyFlushing streams src to w, flushing each read so git sees progress as it comes.
func copyFlushing(w http.ResponseWriter, src io.Reader) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}
