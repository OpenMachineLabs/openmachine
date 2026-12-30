package daemon

// A stub Cloud for skill sync and memory sync: it takes a machine's signed reports strictly,
// as the device routes' JSON is written down, keeps the account's skills as the report rules
// say, and answers. A test plays the Console on it.

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	scKey     = regexp.MustCompile(`^personal/[a-z0-9]+(-[a-z0-9]+)*$`)
	scName    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	scDigest  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	scDevice  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	scTime    = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?Z$`)
	scAsk     = regexp.MustCompile(`^p_[A-Za-z0-9_-]{1,64}$`)
	scImport  = regexp.MustCompile(`^im_[0-9a-f]{24}$`)
	scRead    = regexp.MustCompile(`^rd_[0-9a-f]{24}$`)
	scBase64  = regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)
	scRoute   = regexp.MustCompile(`^/api/devices/([A-Za-z0-9_-]{1,128})/(challenge|skills|skills/share|skills/upload|skills/file|skills/version|skills/store|memory)$`)
	scRules   = []string{"script", "run-on-load", "permissions", "pipe-to-shell", "decode-run", "secrets", "send-out", "override", "hidden", "secret"}
	scStates  = []string{"failed", "conflict", "review", "waiting", "edited", "off", "installed"}
	scSources = []string{"dir", "file", "archive", "upload", "promoted"}
)

// scFields reads a JSON object that must hold every one of must and nothing but them and may.
func scFields(raw json.RawMessage, must []string, may ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("not an object: %s", raw)
	}
	for _, name := range must {
		if _, ok := fields[name]; !ok {
			return nil, fmt.Errorf("no %s in %s", name, raw)
		}
	}
	for name := range fields {
		if !slices.Contains(must, name) && !slices.Contains(may, name) {
			return nil, fmt.Errorf("an unknown %s in %s", name, raw)
		}
	}
	return fields, nil
}

func scNull(raw json.RawMessage) bool { return string(raw) == "null" }

// scText reads a string of at most max characters, which may be null where nullable.
func scText(raw json.RawMessage, max int, nullable bool) error {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil || text == nil && !nullable || text != nil && utf8.RuneCountInString(*text) > max {
		return fmt.Errorf("not a text of at most %d: %s", max, raw)
	}
	return nil
}

func scMatch(raw json.RawMessage, form *regexp.Regexp, nullable bool) error {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil || text == nil && !nullable || text != nil && !form.MatchString(*text) {
		return fmt.Errorf("%s is not as %s", raw, form)
	}
	return nil
}

func scPath(raw json.RawMessage, nullable bool) error {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil || text == nil && !nullable || text != nil && (*text == "" || utf8.RuneCountInString(*text) > 255) {
		return fmt.Errorf("not a path: %s", raw)
	}
	return nil
}

// scURL is a link with no user or password.
func scURL(raw json.RawMessage) error {
	var link string
	if json.Unmarshal(raw, &link) != nil || utf8.RuneCountInString(link) > 2048 {
		return fmt.Errorf("not a link: %s", raw)
	}
	if u, err := url.Parse(link); err == nil && u.User != nil && !(u.Scheme == "ssh" && func() bool { _, has := u.User.Password(); return !has }()) {
		return fmt.Errorf("a link with a user or password: %s", raw)
	}
	return nil
}

func scFlags(raw json.RawMessage, nullable bool) error {
	if scNull(raw) && nullable {
		return nil
	}
	var flags []json.RawMessage
	if json.Unmarshal(raw, &flags) != nil || flags == nil || len(flags) > 100 {
		return fmt.Errorf("not findings: %s", raw)
	}
	for _, flag := range flags {
		f, err := scFields(flag, []string{"rule", "path"}, "line")
		if err != nil {
			return err
		}
		var rule string
		var line int
		if json.Unmarshal(f["rule"], &rule) != nil || !slices.Contains(scRules, rule) || scPath(f["path"], false) != nil ||
			f["line"] != nil && (json.Unmarshal(f["line"], &line) != nil || line < 1) {
			return fmt.Errorf("not a finding: %s", flag)
		}
	}
	return nil
}

func scSource(raw json.RawMessage) error {
	var head struct {
		Type string `json:"type"`
	}
	json.Unmarshal(raw, &head)
	switch {
	case head.Type == "git":
		f, err := scFields(raw, []string{"type", "url", "ref", "commit", "path"})
		if err != nil {
			return err
		}
		for _, err := range []error{scURL(f["url"]), scText(f["ref"], 255, true), scText(f["commit"], 64, true), scText(f["path"], 1024, false)} {
			if err != nil {
				return err
			}
		}
	case head.Type == "url":
		f, err := scFields(raw, []string{"type", "url"})
		if err != nil {
			return err
		}
		return scURL(f["url"])
	case slices.Contains(scSources, head.Type):
		_, err := scFields(raw, []string{"type"})
		return err
	default:
		return fmt.Errorf("not a source: %s", raw)
	}
	return nil
}

func scPaths(raw json.RawMessage) error {
	var paths []json.RawMessage
	if json.Unmarshal(raw, &paths) != nil || paths == nil || len(paths) > 512 {
		return fmt.Errorf("not paths: %s", raw)
	}
	for _, path := range paths {
		if err := scPath(path, false); err != nil {
			return err
		}
	}
	return nil
}

// scRecord checks a version record: the same wherever it appears.
func scRecord(raw json.RawMessage) error {
	f, err := scFields(raw, []string{"digest", "description", "source", "count", "size", "files", "flags", "changes"})
	if err != nil {
		return err
	}
	var count, size int
	var files [][]json.RawMessage
	if json.Unmarshal(f["count"], &count) != nil || count < 0 || count > 512 || json.Unmarshal(f["size"], &size) != nil || size < 0 || size > 16<<20 ||
		json.Unmarshal(f["files"], &files) != nil || files == nil || len(files) > 512 {
		return fmt.Errorf("not a version record: %s", raw)
	}
	for _, file := range files {
		var bytes int
		if len(file) != 2 || scPath(file[0], false) != nil || json.Unmarshal(file[1], &bytes) != nil || bytes < 0 {
			return fmt.Errorf("not a file: %s", file)
		}
	}
	for _, err := range []error{scMatch(f["digest"], scDigest, false), scText(f["description"], 1024, false), scSource(f["source"]), scFlags(f["flags"], false)} {
		if err != nil {
			return err
		}
	}
	if scNull(f["changes"]) {
		return nil
	}
	c, err := scFields(f["changes"], []string{"base", "added", "removed", "changed", "compare"})
	if err != nil {
		return err
	}
	for _, err := range []error{scMatch(c["base"], scDigest, true), scPaths(c["added"]), scPaths(c["removed"]), scPaths(c["changed"]), scText(c["compare"], 2048, true)} {
		if err != nil {
			return err
		}
	}
	return nil
}

// An scEntry is one skill of a report.
type scEntry struct {
	Key    string          `json:"key"`
	Digest *string         `json:"digest"`
	Own    bool            `json:"own"`
	Off    bool            `json:"off"`
	State  string          `json:"state"`
	Detail json.RawMessage `json:"detail"`
	Held   []string        `json:"held"`
	Review *struct {
		Digest string       `json:"digest"`
		Flags  *[]skFinding `json:"flags"`
	} `json:"review"`
	Found *struct {
		Digest  string          `json:"digest"`
		Flags   *[]skFinding    `json:"flags"`
		Version json.RawMessage `json:"version"`
	} `json:"found"`
	Newer *struct {
		Commit *string `json:"commit"`
		Digest string  `json:"digest"`
	} `json:"newer"`
	Offer *struct {
		Via     string          `json:"via"`
		By      *string         `json:"by"`
		At      *string         `json:"at"`
		Version json.RawMessage `json:"version"`
	} `json:"offer"`
}

// An scReport is a report as a machine sent it.
type scReport struct {
	Git       bool              `json:"git"`
	Skills    []scEntry         `json:"skills"`
	Staged    []string          `json:"staged"`
	Proposals []json.RawMessage `json:"proposals"`
	Imports   []json.RawMessage `json:"imports"`
}

func (r *scReport) entry(key string) *scEntry {
	for i := range r.Skills {
		if r.Skills[i].Key == key {
			return &r.Skills[i]
		}
	}
	return nil
}

// scCheck is the route's strict schema: a field outside it, or one missing, refuses the report.
func scCheck(raw []byte) (*scReport, error) {
	if len(raw) > 512<<10 {
		return nil, fmt.Errorf("a report of %d bytes", len(raw))
	}
	top, err := scFields(raw, []string{"v", "git", "skills", "staged", "proposals", "imports"})
	if err != nil {
		return nil, err
	}
	var entries, staged, asks, imports []json.RawMessage
	var git *bool
	if string(top["v"]) != "1" || json.Unmarshal(top["git"], &git) != nil || git == nil || json.Unmarshal(top["skills"], &entries) != nil || entries == nil || len(entries) > 100 ||
		json.Unmarshal(top["staged"], &staged) != nil || staged == nil || len(staged) > 300 || json.Unmarshal(top["proposals"], &asks) != nil || asks == nil || len(asks) > 200 ||
		json.Unmarshal(top["imports"], &imports) != nil || imports == nil || len(imports) > 300 {
		return nil, fmt.Errorf("not a report: %.200s", raw)
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		f, err := scFields(entry, []string{"key", "digest", "own", "off", "state", "detail", "held", "review", "found", "newer"}, "offer")
		if err != nil {
			return nil, err
		}
		var key, state string
		var held []json.RawMessage
		var own, off *bool
		json.Unmarshal(f["key"], &key)
		if !scKey.MatchString(key) || len(key) > 73 || seen[key] || scMatch(f["digest"], scDigest, true) != nil || json.Unmarshal(f["own"], &own) != nil || own == nil ||
			json.Unmarshal(f["off"], &off) != nil || off == nil || json.Unmarshal(f["state"], &state) != nil || !slices.Contains(scStates, state) ||
			json.Unmarshal(f["held"], &held) != nil || held == nil || len(held) > 16 {
			return nil, fmt.Errorf("not an entry: %.300s", entry)
		}
		seen[key] = true
		for _, digest := range held {
			if err := scMatch(digest, scDigest, false); err != nil {
				return nil, err
			}
		}
		// detail is its state's.
		detail := f["detail"]
		switch state {
		case "failed":
			d, err := scFields(detail, []string{"code", "path", "holder", "name"})
			if err != nil {
				return nil, err
			}
			for _, err := range []error{scText(d["code"], 64, false), scPath(d["path"], true), scMatch(d["holder"], scDevice, true), scMatch(d["name"], scName, true)} {
				if err != nil {
					return nil, err
				}
			}
		case "waiting":
			// A holder, connections, or null for the team space.
			var holder *string
			if json.Unmarshal(detail, &holder) != nil || holder != nil && *holder != "connections" && !scDevice.MatchString(*holder) {
				return nil, fmt.Errorf("a waiting entry's detail is %s", detail)
			}
		case "conflict":
			var path *string
			if json.Unmarshal(detail, &path) != nil || path != nil && (*path == "" || len(*path) > 1024) {
				return nil, fmt.Errorf("a conflict's detail is %s", detail)
			}
		default:
			if !scNull(detail) {
				return nil, fmt.Errorf("a %s entry's detail is %s", state, detail)
			}
		}
		if !scNull(f["review"]) {
			r, err := scFields(f["review"], []string{"digest", "flags"})
			if err == nil {
				err = scMatch(r["digest"], scDigest, false)
			}
			if err == nil {
				err = scFlags(r["flags"], true)
			}
			if err != nil {
				return nil, err
			}
		}
		if !scNull(f["found"]) {
			r, err := scFields(f["found"], []string{"digest", "flags", "version"})
			if err == nil {
				err = scMatch(r["digest"], scDigest, false)
			}
			if err == nil {
				err = scFlags(r["flags"], true)
			}
			if err == nil && !scNull(r["version"]) {
				err = scRecord(r["version"])
			}
			if err != nil {
				return nil, err
			}
		}
		if !scNull(f["newer"]) {
			r, err := scFields(f["newer"], []string{"commit", "digest"})
			if err == nil {
				err = scText(r["commit"], 64, true)
			}
			if err == nil {
				err = scMatch(r["digest"], scDigest, false)
			}
			if err != nil {
				return nil, err
			}
		}
		if offer, ok := f["offer"]; ok {
			o, err := scFields(offer, []string{"via", "by", "at", "version"})
			if err != nil {
				return nil, err
			}
			var via string
			if json.Unmarshal(o["via"], &via) != nil || via != "local" && via != "draft" {
				return nil, fmt.Errorf("an offer via %s", o["via"])
			}
			for _, err := range []error{scText(o["by"], 256, true), scMatch(o["at"], scTime, true), scRecord(o["version"])} {
				if err != nil {
					return nil, err
				}
			}
		}
	}
	for _, digest := range staged {
		if err := scMatch(digest, scDigest, false); err != nil {
			return nil, err
		}
	}
	for _, ask := range asks {
		var head struct {
			Kind string `json:"kind"`
		}
		json.Unmarshal(ask, &head)
		must := []string{"id", "kind", "key"}
		if head.Kind == "version" {
			must = append(must, "version")
		} else if head.Kind == "scope" {
			must = append(must, "scope", "scope_tag")
		} else if head.Kind != "remove" {
			return nil, fmt.Errorf("not an ask: %.200s", ask)
		}
		var may []string
		if head.Kind == "version" {
			may = []string{"update_tag"}
		}
		f, err := scFields(ask, must, may...)
		if err == nil {
			err = scMatch(f["id"], scAsk, false)
		}
		if tag, ok := f["update_tag"]; ok && err == nil {
			err = scText(tag, 64, false)
		}
		if err == nil {
			err = scMatch(f["key"], scKey, false)
		}
		if err == nil && head.Kind == "version" {
			err = scRecord(f["version"])
		}
		if err != nil {
			return nil, err
		}
	}
	for _, result := range imports {
		var head struct {
			State string `json:"state"`
		}
		json.Unmarshal(result, &head)
		switch head.State {
		case "ready":
			f, err := scFields(result, []string{"id", "state", "found"})
			if err != nil {
				return nil, err
			}
			var found []json.RawMessage
			if scMatch(f["id"], scImport, false) != nil || json.Unmarshal(f["found"], &found) != nil || len(found) < 1 || len(found) > 512 {
				return nil, fmt.Errorf("not an import's result: %.200s", result)
			}
			for _, item := range found {
				if with, err := scFields(item, []string{"name", "version"}); err == nil {
					if scMatch(with["name"], scName, false) != nil || scRecord(with["version"]) != nil {
						return nil, fmt.Errorf("not a found skill: %.200s (%v)", item, scRecord(with["version"]))
					}
				} else if refused, err := scFields(item, []string{"name", "code", "path"}); err != nil || scText(refused["name"], 255, false) != nil ||
					scText(refused["code"], 64, false) != nil || scPath(refused["path"], true) != nil {
					return nil, fmt.Errorf("not a found skill: %.200s", item)
				}
			}
		case "failed":
			f, err := scFields(result, []string{"id", "state", "code", "path", "name"})
			if err != nil {
				return nil, err
			}
			for _, err := range []error{scMatch(f["id"], scImport, false), scText(f["code"], 64, false), scPath(f["path"], true), scText(f["name"], 255, true)} {
				if err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("not an import's result: %.200s", result)
		}
	}
	report := &scReport{}
	if err := json.Unmarshal(raw, report); err != nil {
		return nil, err
	}
	return report, nil
}

// An scVersion is a version record as the account keeps it.
type scVersion struct {
	Digest      string          `json:"digest"`
	Description string          `json:"description"`
	Source      json.RawMessage `json:"source"`
	Flags       []skFinding     `json:"flags"`
	Changes     *struct {
		Base    *string  `json:"base"`
		Changed []string `json:"changed"`
		Compare *string  `json:"compare"`
	} `json:"changes"`
	raw json.RawMessage
}

func scVersionOf(raw json.RawMessage) *scVersion {
	v := &scVersion{raw: raw}
	json.Unmarshal(raw, v)
	return v
}

// An scSkill is one skill of the account.
type scSkill struct {
	scope         string
	scopeRevision int
	key           string
	version       *string // the account version; nil while its first waits for review
	change        int64
	disabled      bool
	paused        []skFinding // findings a machine found that the approval lacks
	approved      map[string]any
	source        json.RawMessage
	versions      []string              // the account's versions, the newest last
	records       map[string]*scVersion // every version told of
	all           bool                  // the target is All machines
	target        []string              // else the machines it names
	except        []string              // the machines that removed it themselves
	proposed      map[string]string     // each device's version waiting for review
	drop          map[string]string     // each device's own version the Console undid
	check         bool                  // its source is checked for newer versions
	copy          bool                  // a person's copy of a team's skill: its version comes from the team space once stored
	bound         string                // the device the account takes for its source, whose replies carry an update tag
}

// scUpdateTag is the update tag the account gives device, its skill's source, for the account version.
func scUpdateTag(device, version string) string { return "up:" + device + ":" + version[7:23] }

func (s *scSkill) scopeTag() string {
	return fmt.Sprintf("scope%d:%d", s.scopeRevision, s.change)
}

// An scMachine is one device as the account knows it.
type scMachine struct {
	team, deactivated, offline bool
	last                       *scReport
	reports                    []*scReport
	at                         []time.Time               // when each report came
	sent                       [][]byte                  // and what it was
	imports                    []map[string]any          // the imports asked of it
	results                    map[string]map[string]any // their results
	keep                       []string
	memory                     scMemory
	space                      []scPost // its requests to the team space's routes
	stale                      []string // a key and version it is asked to send whatever it reports, as by a Cloud that learned them before
}

// An scPost is one request a machine made to the team space.
type scPost struct {
	route, kind string // the route, and the body's content type
	body        []byte
	at          time.Time
}

// A stubCloud is the account: its skills and its machines.
type stubCloud struct {
	*httptest.Server
	t  *testing.T
	mu sync.Mutex

	tag      string
	tags     int
	keys     map[string]ed25519.PublicKey // each registered device's key
	skills   map[string]*scSkill
	machines map[string]*scMachine
	limit    int                  // the skills an account may have
	statuses []int                // what the next reports are answered with: 0 answers them
	cut      int                  // how many keys a reply gives holders of; 0 is all
	uploads  map[string][2][]byte // an uploaded file's name and bytes, until read
	answers  map[string]map[string]any
	times    []time.Time // when each signed skills request came
	refusing bool        // answer no report at all
	memTag   string      // the account's memory tag
	memTags  int
	space    map[string][]byte // the team space: each stored version's tar, by key and version
	shares   map[string]string // a version of a skill the person shared with their team, by key
	says     map[string][]int  // what the next requests to a team space route are answered with: 0 as the route does
	admin    bool              // a team's admin approves at once each version with no findings a team's device offers
	share    func(w http.ResponseWriter, body []byte)
}

func newStubCloud(t *testing.T) *stubCloud {
	c := &stubCloud{t: t, skills: map[string]*scSkill{}, machines: map[string]*scMachine{}, limit: 100, uploads: map[string][2][]byte{}, answers: map[string]map[string]any{},
		keys: map[string]ed25519.PublicKey{}, space: map[string][]byte{}, shares: map[string]string{}, says: map[string][]int{}, admin: true}
	c.Server = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.Close)
	return c
}

func (c *stubCloud) machine(id string) *scMachine {
	if c.machines[id] == nil {
		c.machines[id] = &scMachine{results: map[string]map[string]any{}}
	}
	return c.machines[id]
}

// changed sets a new tag, as a batch that changes what a device would be sent does.
func (c *stubCloud) changed() {
	c.tags++
	c.tag = fmt.Sprintf("tag-%d", c.tags)
}

func (c *stubCloud) refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": code, "message": code, "effect": "known_no_effect"})
}

func (c *stubCloud) serve(w http.ResponseWriter, r *http.Request) {
	route := scRoute.FindStringSubmatch(r.URL.Path)
	if route == nil || r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	if route[2] == "challenge" {
		w.Write([]byte(`{"challenge_id":"id","challenge":"c"}`))
		return
	}
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	// The om-device-v1 proof: the device's key over the origin, method, path, challenge and the body's SHA-256.
	sum := sha256.Sum256(body)
	signed := strings.Join([]string{"om-device-v1", c.URL, "POST", r.URL.Path, r.Header.Get("X-Om-Challenge-Id"), r.Header.Get("X-Om-Challenge"), hex.EncodeToString(sum[:])}, "\n")
	if sig, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Om-Signature")); err != nil || c.keys[route[1]] == nil || !ed25519.Verify(c.keys[route[1]], []byte(signed), sig) {
		c.t.Errorf("a request to %s that its device did not sign", r.URL.Path)
		c.refuse(w, 401, "invalid_signature")
		return
	}
	c.times = append(c.times, time.Now())
	m := c.machine(route[1])
	if route[2] == "memory" {
		m.memory.at = append(m.memory.at, time.Now())
	}
	if m.team && route[2] == "memory" {
		c.refuse(w, 403, "memory_person_required")
		return
	}
	switch route[2] {
	case "skills/store", "skills/version":
		m.space = append(m.space, scPost{route: route[2], kind: r.Header.Get("Content-Type"), body: body, at: time.Now()})
		if says := c.says[route[2]]; len(says) > 0 {
			if c.says[route[2]] = says[1:]; says[0] != 0 {
				c.refuse(w, says[0], map[int]string{400: "invalid_fields", 404: "not_stored", 429: "rate_limited", 503: "unavailable"}[says[0]])
				return
			}
		}
		if route[2] == "skills/store" {
			c.store(w, m, body)
		} else {
			c.version(w, route[1], m, body)
		}
	case "skills/share":
		c.share(w, body)
	case "memory":
		c.memoryReport(w, route[1], m, body)
	case "skills/file":
		// A read's answer, within 3 MiB: a code, or 1 to 512 files, each its text with what it was
		// before, or binary.
		f, err := scFields(body, []string{"v", "id", "files"})
		if err == nil {
			var files []json.RawMessage
			if json.Unmarshal(f["files"], &files) != nil || len(files) < 1 || len(files) > 512 {
				err = fmt.Errorf("not files: %.200s", f["files"])
			}
			for _, raw := range files {
				text, notText := scFields(raw, []string{"path", "text"}, "before")
				binary, notBinary := scFields(raw, []string{"path", "binary"})
				switch {
				case notText == nil && (scPath(text["path"], false) != nil || scMatch(text["text"], scBase64, false) != nil || text["before"] != nil && scMatch(text["before"], scBase64, false) != nil),
					notText != nil && (notBinary != nil || scPath(binary["path"], false) != nil || string(binary["binary"]) != "true"):
					err = fmt.Errorf("not a file: %.200s", raw)
				}
			}
		} else if f, err = scFields(body, []string{"v", "id", "code"}); err == nil && string(f["code"]) != `"not_held"` && string(f["code"]) != `"not_file"` {
			err = fmt.Errorf("a code %s", f["code"])
		}
		if err != nil || len(body) > 3<<20 || r.Header.Get("Content-Type") != "application/json" || string(f["v"]) != "1" || scMatch(f["id"], scRead, false) != nil {
			c.t.Errorf("a file answer of %.200s: %v", body, err)
			c.refuse(w, 400, "invalid_fields")
			return
		}
		var answer map[string]any
		json.Unmarshal(body, &answer)
		id := answer["id"].(string)
		if _, seen := c.answers[id]; seen {
			c.t.Errorf("duplicate signed answer to read %s", id)
		}
		c.answers[id] = answer
		w.WriteHeader(204)
	case "skills/upload":
		var asked struct {
			V  int    `json:"v"`
			ID string `json:"id"`
		}
		if f, err := scFields(body, []string{"v", "id"}); err != nil || json.Unmarshal(body, &asked) != nil || asked.V != 1 || scMatch(f["id"], scImport, false) != nil {
			c.t.Errorf("an upload call of %s", body)
			c.refuse(w, 400, "invalid_fields")
			return
		}
		file, held := c.uploads[asked.ID]
		if !held {
			c.refuse(w, 404, "import_unknown")
			return
		}
		delete(c.uploads, asked.ID)
		w.Header().Set("OM-Skill-Name", url.PathEscape(string(file[0])))
		w.Write(file[1])
	default:
		m.at, m.sent = append(m.at, time.Now()), append(m.sent, body)
		if c.refusing {
			panic(http.ErrAbortHandler)
		}
		if len(c.statuses) > 0 {
			status := c.statuses[0]
			if c.statuses = c.statuses[1:]; status != 0 {
				c.refuse(w, status, map[int]string{404: "not_found", 409: "skill_changed", 429: "rate_limited"}[status])
				return
			}
		}
		report, err := scCheck(body)
		if err != nil {
			c.t.Errorf("a report the route refuses: %v", err)
			c.refuse(w, 400, "invalid_fields")
			return
		}
		var out bytes.Buffer
		json.NewEncoder(&out).Encode(c.report(route[1], m, report))
		w.Header().Set("Content-Type", "application/json")
		w.Write(out.Bytes())
	}
}

// scExport reads a tar as the store route takes it, the tar om skill export writes: regular
// files of mode 644 or 755, with no owner and no time, named <name>/<path> with one name for
// all, the paths strictly increasing, a long one in a USTAR prefix or a PAX path record alone.
// It returns the name and the files' ID.
func scExport(body []byte) (name, digest string, err error) {
	r := tar.NewReader(bytes.NewReader(body))
	lines := sha256.New()
	last := ""
	for {
		h, err := r.Next()
		if err == io.EOF && name != "" {
			return name, "sha256:" + hex.EncodeToString(lines.Sum(nil)), nil
		} else if err != nil {
			return "", "", err
		}
		skill, path, _ := strings.Cut(h.Name, "/")
		records := slices.Collect(mapKeys(h.PAXRecords))
		if h.Typeflag != tar.TypeReg || h.Mode != 0o644 && h.Mode != 0o755 || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || h.ModTime.Unix() != 0 ||
			h.Format == tar.FormatGNU || len(records) > 1 || len(records) == 1 && records[0] != "path" || !scName.MatchString(skill) || name != "" && skill != name ||
			path <= last || !scPortable(path) {
			return "", "", fmt.Errorf("not an export's entry: %+v", h)
		}
		data, _ := io.ReadAll(r)
		sum := sha256.Sum256(data)
		fmt.Fprintf(lines, "%o %x %s\n", h.Mode, sum, path)
		name, last = skill, path
	}
}

// scPortable reports whether a path is one the store route takes: at most 255 characters,
// with no empty, . or .. part and no control character.
func scPortable(path string) bool {
	if !utf8.ValidString(path) || utf8.RuneCountInString(path) > 255 || strings.ContainsFunc(path, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	return !slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool { return part == "" || part == "." || part == ".." })
}

// store is the store route: a version the device is asked for is kept in the team space once.
func (c *stubCloud) store(w http.ResponseWriter, m *scMachine, body []byte) {
	name, digest, err := scExport(body)
	if err != nil {
		c.t.Errorf("a store the route refuses: %v", err)
		c.refuse(w, 400, "invalid_fields")
		return
	}
	key := "personal/" + name
	s := c.skills[key]
	switch {
	case !(m.team && s != nil && s.version != nil && *s.version == digest) && c.shares[key] != digest:
		c.refuse(w, 409, "skill_changed")
		return
	case c.space[key+" "+digest] == nil:
		c.space[key+" "+digest] = body
		c.changed()
	}
	w.WriteHeader(204)
}

// version is the version route: the team space's tar of a version in use, to a device wanted
// for it whose versions of that key come from the space.
func (c *stubCloud) version(w http.ResponseWriter, device string, m *scMachine, body []byte) {
	var asked struct {
		V            int
		Key, Version string
	}
	if f, err := scFields(body, []string{"v", "key", "version"}); err != nil || len(body) > 1024 || json.Unmarshal(body, &asked) != nil || asked.V != 1 ||
		scMatch(f["key"], scKey, false) != nil || scMatch(f["version"], scDigest, false) != nil {
		c.t.Errorf("a version call of %s", body)
		c.refuse(w, 400, "invalid_fields")
		return
	}
	s, tar := c.skills[asked.Key], c.space[asked.Key+" "+asked.Version]
	if s == nil || !s.wanted(device) || m.deactivated || s.version == nil || *s.version != asked.Version || tar == nil || !m.team && !s.copy {
		c.refuse(w, 404, "not_stored")
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Write(tar)
}

// wanted reports whether the skill's target reaches the device.
func (s *scSkill) wanted(device string) bool {
	return (s.all || slices.Contains(s.target, device)) && !slices.Contains(s.except, device)
}

func (s *scSkill) status() string {
	switch {
	case s.disabled:
		return "disabled"
	case len(s.paused) > 0:
		return "paused"
	}
	return "active"
}

// holds reports whether a machine's last report has the version in use, held or staged.
func (m *scMachine) holds(key, version string) bool {
	if m.last == nil {
		return false
	}
	e := m.last.entry(key)
	return e != nil && (e.Digest != nil && *e.Digest == version || slices.Contains(e.Held, version)) || slices.Contains(m.last.Staged, version)
}

// report applies a device's report as the report rules say, and answers it.
func (c *stubCloud) report(device string, m *scMachine, r *scReport) map[string]any {
	tag := c.tag
	offers, results := []map[string]any{}, []map[string]any{}
	active := !m.deactivated
	joined := map[string]bool{}
	if active {
		created := map[string]bool{}
		// 1. Offers.
		for _, e := range r.Skills {
			if e.Offer == nil {
				continue
			}
			v := scVersionOf(e.Offer.Version)
			answer := func(result string, code any) {
				offers = append(offers, map[string]any{"key": e.Key, "result": result, "code": code})
			}
			take := func(s *scSkill) {
				s.except = slices.DeleteFunc(s.except, func(d string) bool { return d == device })
				if !s.wanted(device) {
					s.target = append(s.target, device)
				}
				s.records[v.Digest] = v
				c.changed()
			}
			s := c.skills[e.Key]
			switch {
			case s == nil && len(c.skills) >= c.limit:
				answer("refused", "skill_limit")
			case s == nil:
				s = &scSkill{key: e.Key, records: map[string]*scVersion{}, proposed: map[string]string{}, drop: map[string]string{}, source: v.Source}
				c.skills[e.Key] = s
				take(s)
				if len(v.Flags) == 0 && !m.team {
					at := "2026-12-02T08:15:00Z"
					if e.Offer.At != nil {
						at = *e.Offer.At
					}
					s.version, s.change, s.versions = &v.Digest, 1, []string{v.Digest}
					// As Cloud records it: a local approval by the device that offered it.
					by := e.Offer.By
					if e.Offer.Via == "local" {
						by = &device
					}
					s.approved = map[string]any{"via": e.Offer.Via, "by": by, "at": at, "flags": []skFinding{}}
					created[e.Key] = true
					answer("created", nil)
				} else {
					// A team's device's new key waits for an admin, one with no findings too.
					s.proposed[device] = v.Digest
					answer("review", nil)
					if m.team && len(v.Flags) == 0 && c.admin {
						c.approve(s, v.Digest)
					}
				}
			default:
				known := func(digest string) bool { return slices.Contains(s.versions, digest) }
				var mine, theirs struct{ Type, URL, Path string }
				json.Unmarshal(v.Source, &mine)
				json.Unmarshal(s.source, &theirs)
				same := (mine.Type == "git" || mine.Type == "url") && mine == theirs
				base := v.Changes != nil && v.Changes.Base != nil && known(*v.Changes.Base)
				if !known(v.Digest) && !base && !slices.ContainsFunc(e.Held, known) && !same && !(s.wanted(device) && s.version == nil) {
					answer("refused", "skill_name_taken")
					continue
				}
				take(s)
				if known(v.Digest) {
					joined[e.Key] = true
					answer("joined", nil)
				} else {
					s.proposed[device] = v.Digest
					answer("review", nil)
				}
			}
		}
		// 2. What the machine asks.
		for _, raw := range r.Proposals {
			var ask struct {
				ID, Kind, Key, Scope string
				ScopeTag             string `json:"scope_tag"`
				Version              json.RawMessage
			}
			json.Unmarshal(raw, &ask)
			s := c.skills[ask.Key]
			answer := func(result string, code any) {
				results = append(results, map[string]any{"id": ask.ID, "result": result, "code": code})
			}
			switch {
			case s == nil || !s.wanted(device):
				answer("refused", "skill_unknown")
			case ask.Kind == "scope":
				if m.team || !created[s.key] && ask.ScopeTag != s.scopeTag() && ask.Scope != s.scope {
					answer("refused", "scope_changed")
					continue
				}
				if s.scope != ask.Scope {
					s.scope, s.scopeRevision = ask.Scope, s.scopeRevision+1
					c.changed()
				}
				answer("applied", nil)
			case ask.Kind == "remove":
				s.target = slices.DeleteFunc(s.target, func(d string) bool { return d == device })
				s.except = append(s.except, device)
				delete(s.proposed, device)
				if s.version == nil && !slices.ContainsFunc(slices.Collect(mapKeys(c.machines)), s.wanted) {
					delete(c.skills, ask.Key)
				}
				c.changed()
				answer("applied", nil)
			default:
				v := scVersionOf(ask.Version)
				if s.version != nil && *s.version == v.Digest {
					answer("applied", nil)
					continue
				}
				if s.proposed[device] != v.Digest {
					c.changed()
				}
				s.records[v.Digest], s.proposed[device] = v, v.Digest
				answer("review", nil)
			}
		}
		// 4. States, and a finding a machine found for the account's version that its approval lacks.
		for _, e := range r.Skills {
			s := c.skills[e.Key]
			if s == nil || !s.wanted(device) {
				continue
			}
			if e.Found != nil && s.version != nil && e.Found.Digest == *s.version && e.Found.Flags != nil {
				approved, _ := s.approved["flags"].([]skFinding)
				for _, f := range *e.Found.Flags {
					has := func(o skFinding) bool { return o.Rule == f.Rule && o.Path == f.Path }
					if !slices.ContainsFunc(approved, has) && !slices.ContainsFunc(s.paused, has) {
						s.paused = append(s.paused, f)
						c.changed()
					}
				}
			}
			// A proposal goes once its device's report has the key with that version neither in use nor held for review.
			if p := s.proposed[device]; p != "" && !(e.Digest != nil && *e.Digest == p) && !(e.Review != nil && e.Review.Digest == p) {
				delete(s.proposed, device)
				c.changed()
			}
			if d := s.drop[device]; d != "" && !(e.Digest != nil && *e.Digest == d && e.Own) && !(e.Review != nil && e.Review.Digest == d) {
				delete(s.drop, device)
			}
		}
		// 5. Imports take one result each, from the import's device.
		for _, raw := range r.Imports {
			var result map[string]any
			json.Unmarshal(raw, &result)
			id := result["id"].(string)
			if slices.ContainsFunc(m.imports, func(j map[string]any) bool { return j["id"] == id }) && m.results[id] == nil {
				m.results[id] = result
				c.changed()
			}
		}
		if m.last == nil || fmt.Sprint(m.last.Staged, len(m.last.Skills)) != fmt.Sprint(r.Staged, len(r.Skills)) {
			c.changed() // holders of a version may have changed
		}
		// So does this device coming to hold, or no longer holding, a version another device waits for or failed to fetch.
		next := &scMachine{last: r}
		for id, o := range c.machines {
			if id == device || o.last == nil {
				continue
			}
			for _, e := range o.last.Skills {
				if s := c.skills[e.Key]; s != nil && s.version != nil && (e.State == "waiting" || e.State == "failed") &&
					m.holds(e.Key, *s.version) != next.holds(e.Key, *s.version) {
					c.changed()
				}
			}
		}
	}
	m.last = r
	m.reports = append(m.reports, r)

	list, send := []map[string]any{}, []map[string]any{}
	keep := slices.Clone(m.keep)
	given := 0
	// A team's machine is asked for a version in use the space has not stored, and keeps it
	// until then; a person's, for a version they shared.
	for _, key := range slices.Sorted(mapKeys(c.shares)) {
		if version := c.shares[key]; active && !m.team && m.holds(key, version) && c.space[key+" "+version] == nil {
			send, keep = append(send, map[string]any{"key": key, "version": version}), append(keep, version)
		}
	}
	for _, stale := range m.stale {
		key, version, _ := strings.Cut(stale, " ")
		send = append(send, map[string]any{"key": key, "version": version})
	}
	for _, key := range slices.Sorted(mapKeys(c.skills)) {
		s := c.skills[key]
		if m.team && active && s.version != nil && m.holds(key, *s.version) && c.space[key+" "+*s.version] == nil {
			send, keep = append(send, map[string]any{"key": key, "version": *s.version}), append(keep, *s.version)
		}
		if !s.wanted(device) {
			// A machine the target no longer reaches keeps the account version while no wanted machine has it.
			if !m.team && s.version != nil && m.holds(key, *s.version) && !c.held(s, device) {
				keep = append(keep, *s.version)
			}
			continue
		}
		space := m.team || s.copy && s.version != nil && c.space[key+" "+*s.version] != nil
		item := map[string]any{"key": key, "version": s.version, "change": s.change, "status": s.status(), "check": s.check, "drop": nil, "space": space}
		var src struct{ Type string }
		json.Unmarshal(s.source, &src)
		if !m.team && slices.Contains([]string{"team", "dir", "promoted"}, src.Type) {
			item["scope"], item["scope_tag"] = s.scope, s.scopeTag()
			if src.Type == "team" {
				item["origin"] = "Build Team"
			}
		}
		if d := s.drop[device]; d != "" {
			item["drop"] = d
		}
		if s.bound == device && s.version != nil {
			item["update_tag"] = scUpdateTag(device, *s.version)
		}
		e := r.entry(key)
		inUse := e != nil && s.version != nil && e.Digest != nil && *e.Digest == *s.version
		if s.version != nil && !inUse {
			if given++; c.cut == 0 || given <= c.cut {
				holders := []string{}
				for _, online := range []bool{true, false} {
					for _, id := range slices.Sorted(mapKeys(c.machines)) {
						if o := c.machines[id]; !space && id != device && !o.deactivated && o.offline != online && o.holds(key, *s.version) {
							holders = append(holders, id)
						}
					}
				}
				item["approved"], item["source"], item["holders"] = s.approved, s.source, holders
			}
		}
		if s.version != nil && (joined[key] || s.check) {
			item["source"] = s.source
		}
		if !m.team && s.version != nil && m.holds(key, *s.version) && !c.held(s, device) {
			keep = append(keep, *s.version)
		}
		list = append(list, item)
	}
	jobs := []map[string]any{}
	for _, j := range m.imports {
		if m.results[j["id"].(string)] == nil {
			jobs = append(jobs, j)
		}
	}
	return map[string]any{"v": 1, "tag": tag, "active": active, "skills": list, "keep": keep, "offers": offers, "results": results, "imports": jobs, "send": send}
}

// held reports whether a wanted, active device other than device has the account version in use or held.
func (c *stubCloud) held(s *scSkill, device string) bool {
	for id, o := range c.machines {
		if id != device && s.wanted(id) && !o.deactivated && o.last != nil {
			if e := o.last.entry(s.key); e != nil && (e.Digest != nil && *e.Digest == *s.version || slices.Contains(e.Held, *s.version)) {
				return true
			}
		}
	}
	return false
}

func mapKeys[V any](m map[string]V) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// The Console's actions, as a test takes them.

// do runs a Console action under the account's lock, and sets a new tag.
func (c *stubCloud) do(action func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	action()
	c.changed()
}

func (c *stubCloud) skill(name string) *scSkill {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.skills["personal/"+name]
	if s == nil {
		c.t.Fatalf("the account has no skill %s", name)
	}
	return s
}

// install makes a version the account told of the account version, approved in the Console
// with its findings, and sets the target when machines are named: "*" is All machines.
func (c *stubCloud) install(name, digest string, machines ...string) {
	c.t.Helper()
	s := c.skill(name)
	c.do(func() {
		if s.records[digest] == nil {
			c.t.Fatalf("the account was told of no version %s of %s", digest, name)
		}
		c.approve(s, digest)
		c.aim(s, machines)
	})
}

// approve makes a version the account was told of its version, approved in the Console with
// its findings.
func (c *stubCloud) approve(s *scSkill, digest string) {
	v := s.records[digest]
	s.version, s.versions, s.paused = &digest, append(slices.DeleteFunc(s.versions, func(d string) bool { return d == digest }), digest), nil
	s.change++
	s.approved = map[string]any{"via": "web", "by": "bella-chai", "at": "2026-12-03T08:15:00Z", "flags": append([]skFinding{}, v.Flags...)}
	s.source = v.Source
	for device, proposed := range s.proposed {
		if proposed == digest {
			delete(s.proposed, device)
		}
	}
}

func (c *stubCloud) aim(s *scSkill, machines []string) {
	if len(machines) == 0 {
		return
	}
	s.all, s.target, s.except = slices.Contains(machines, "*"), nil, nil
	for _, device := range machines {
		if device != "*" && device != "" {
			s.target = append(s.target, device)
		}
	}
}

// target sets the machines a skill goes on; target(name, "") is no machine.
func (c *stubCloud) target(name string, machines ...string) {
	s := c.skill(name)
	c.do(func() { c.aim(s, machines) })
}

func (c *stubCloud) remove(name string) {
	c.do(func() { delete(c.skills, "personal/"+name) })
}

func (c *stubCloud) disable(name string, disabled bool) {
	s := c.skill(name)
	c.do(func() { s.disabled = disabled })
}

// keepUsing adds a pause's findings to the approval, and ends it.
func (c *stubCloud) keepUsing(name string) {
	s := c.skill(name)
	c.do(func() {
		flags, _ := s.approved["flags"].([]skFinding)
		s.approved["flags"], s.paused = append(flags, s.paused...), nil
	})
}

// undo is Undo the edit: the device is told to drop its own version.
func (c *stubCloud) undo(name, device string) {
	s := c.skill(name)
	c.do(func() {
		s.drop[device] = s.proposed[device]
		delete(s.proposed, device)
	})
}

// ask gives a machine an import to check, and returns its ID: a link's, a skill's update's,
// or an uploaded file's, with the file's name and bytes, which the upload route gives once.
func (c *stubCloud) ask(device string, job map[string]any, file ...[]byte) string {
	id := fmt.Sprintf("im_%024x", time.Now().UnixNano())
	job["id"] = id
	c.do(func() {
		if len(file) == 2 {
			c.uploads[id] = [2][]byte{file[0], file[1]}
		}
		c.machine(device).imports = append(c.machine(device).imports, job)
	})
	return id
}

// found is the version record an import's result gives for the skill name, nil when it gives none.
func (c *stubCloud) found(device, id, name string) *scVersion {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := c.machine(device).results[id]
	if result == nil {
		return nil
	}
	list, _ := result["found"].([]any)
	for _, item := range list {
		if found, _ := item.(map[string]any); found["name"] == name && found["version"] != nil {
			raw, _ := json.Marshal(found["version"])
			return scVersionOf(raw)
		}
	}
	return nil
}

// take is Install of a skill an import found: its version becomes the account's, approved
// in the Console with its findings, wanted on the machines named.
func (c *stubCloud) take(device, id, name string, machines ...string) {
	c.t.Helper()
	v := c.found(device, id, name)
	if v == nil {
		c.t.Fatalf("the import %s found no %s", id, name)
	}
	c.do(func() {
		s := c.skills["personal/"+name]
		if s == nil {
			s = &scSkill{key: "personal/" + name, records: map[string]*scVersion{}, proposed: map[string]string{}, drop: map[string]string{}}
			c.skills[s.key] = s
		}
		s.records[v.Digest] = v
		s.version, s.versions, s.source = &v.Digest, append(slices.DeleteFunc(s.versions, func(d string) bool { return d == v.Digest }), v.Digest), v.Source
		s.change++
		s.approved = map[string]any{"via": "web", "by": "bella-chai", "at": "2026-12-03T08:15:00Z", "flags": append([]skFinding{}, v.Flags...)}
		c.aim(s, machines)
		// The import is over.
		m := c.machine(device)
		m.imports = slices.DeleteFunc(m.imports, func(j map[string]any) bool { return j["id"] == id })
	})
}

// result is what a machine reported for an import, nil before it did.
func (c *stubCloud) result(device, id string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.machine(device).results[id]
}

// reports is how many reports a machine has sent, answered or not.
func (c *stubCloud) reports(device string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.machine(device).sent)
}

// last is a machine's last report's entry for a skill, nil when it has none.
func (c *stubCloud) last(device, name string) *scEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.machine(device); m.last != nil {
		return m.last.entry("personal/" + name)
	}
	return nil
}

// tagNow is the account's tag, as a lease or renewed frame carries it.
func (c *stubCloud) tagNow() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tag
}

func (c *stubCloud) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

// detail is an entry's detail as text.
func (e *scEntry) detail() string { return strings.TrimSpace(string(e.Detail)) }

// read is a new read's ID, as the Console makes one when the person opens a file.
func (c *stubCloud) read() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tags++
	return fmt.Sprintf("rd_%024x", c.tags)
}

// answer is what a machine answered a read with, nil before it did.
func (c *stubCloud) answer(id string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.answers[id]
}

// attempts are when each report of a machine's came, answered or not.
func (c *stubCloud) attempts(device string) []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.machine(device).at)
}

// jsonInto reads raw JSON into v.
func jsonInto(raw json.RawMessage, v any) error { return json.Unmarshal(raw, v) }
