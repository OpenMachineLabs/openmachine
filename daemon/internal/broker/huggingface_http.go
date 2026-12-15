package broker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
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
		h.forward(w, r, nil, row, http.MaxBytesReader(nil, r.Body, max(row.limit, 1)), r.ContentLength, h.hub.Origin+r.RequestURI, "")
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
	target := h.api.URL("code/huggingface/hub") + r.RequestURI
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
	err := h.api.PostJSON(ctx, "code/huggingface/ticket",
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
	err := h.api.PostJSON(ctx, "code/huggingface/ticket", body, &r)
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
	if !errors.As(err, &ce) || ce.Message == "" || !deviceapi.ValidCode(ce.Code) {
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
		t = "om-" + ce.Request // one request's text is printed once per process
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
	if length > 0 && req.GetBody == nil {
		// Cloud can answer the last byte before Transport checks for EOF.
		// Starting the reply can close r.Body, so answer that read here.
		req.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(req.Body, length), req.Body}
	}
	for name, values := range r.Header {
		if !hopHeader(name) && name != "Authorization" && name != "Cookie" && !strings.HasPrefix(name, "X-Om-") {
			req.Header[name] = values
		}
	}
	if ticket != "" {
		req.Header.Set("Authorization", "Bearer "+ticket)
	}
	res, err := h.api.HTTP.Do(req)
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
