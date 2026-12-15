package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// SkillsFrame is what one of Cloud's frames says of the account's skills and memory: a lease
// or a renewal with the account's tags, each nil from a team's presence or a Cloud without
// them; a change that asks this machine to read a version's files for the Console, or that
// gives it an import to check; or another machine's presence.
type SkillsFrame struct {
	Lease    bool            // a lease or a renewal, with Tag and Memory
	Tag      *string         // the account's skills tag
	Memory   *string         // the account's memory tag
	First    bool            // the first lease of a Code connection
	Read     *SkillsRead     // the Console asks this machine to read a version's files
	Import   json.RawMessage // an import to check, as the account's reply gives one, unread
	Presence string          // the device a presence frame is of
}

// SkillsRead is a read the Console asks of this machine: the files of the version Version of
// the skill Key, File first, and what each was in the version Base, "" for none.
type SkillsRead struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Version string `json:"version"`
	File    string `json:"file"`
	Base    string `json:"base"`
}

// SkillsMachine is the daemon side of a SkillsSync and a MemorySync: this machine's lease,
// the account it is of, Cloud's device routes and the OM SSH streams out of it.
type SkillsMachine interface {
	// Lease returns the lease held now, its Target nil for a device with no Code authority;
	// nil without a current one.
	Lease() *Lease
	// Account identifies the lease's account.
	Account() string
	// Person reports whether the lease's account is a person's, not a team's.
	Person() bool
	// Name is a device's name as the account view lists it, its ID when it lists none.
	Name(deviceID string) string
	// Online reports whether the account view shows a device Online.
	Online(deviceID string) bool
	// Post makes one signed request of this device's to a device route: skills, the skills
	// report's, skills/upload, skills/file, skills/version, skills/store or memory, with a
	// body of contentType. It returns the status, the headers and at most limit bytes.
	Post(ctx context.Context, route, contentType string, body []byte, limit int64) (status int, header http.Header, answer []byte, err error)
	// Dial opens an OM SSH stream to the machine alias names, for the app named.
	Dial(alias, app string) (net.Conn, error)
}

// SkillsTimes are how long a SkillsSync or a MemorySync waits; a zero one is replaced by the
// time the design gives.
type SkillsTimes struct {
	Between  time.Duration // between two reports: 6 seconds for skills, 10 for memory
	Poll     time.Duration // between two looks at skills.lock, or at memory: 10 seconds
	Local    time.Duration // between two passes that only reconcile: 15 minutes
	Retry    time.Duration // before the first retry: 30 seconds, doubling each time
	RetryMax time.Duration // up to 15 minutes
	Minute   time.Duration // the time a sync's signed requests are counted in: a minute
	Day      time.Duration // between two daily passes: 24 hours
	Export   time.Duration // what one export another machine runs may take: 60 seconds for a skill's, 10 minutes for memory's
}

func newReporter(m SkillsMachine, device string, t SkillsTimes, between, export time.Duration) reporter {
	t.Between = cmp.Or(t.Between, between)
	t.Poll = cmp.Or(t.Poll, 10*time.Second)
	t.Local = cmp.Or(t.Local, 15*time.Minute)
	t.Retry = cmp.Or(t.Retry, 30*time.Second)
	t.RetryMax = cmp.Or(t.RetryMax, 15*time.Minute)
	t.Minute = cmp.Or(t.Minute, time.Minute)
	t.Day = cmp.Or(t.Day, 24*time.Hour)
	t.Export = cmp.Or(t.Export, export)
	return reporter{m: m, device: device, t: t, wake: make(chan struct{}, 1)}
}

// A reporter is what the syncs of skills and memory share: when a report to the account goes,
// and the passes that send it. One pass runs at a time, and a trigger during a pass runs one
// more after it; a trigger never waits.
//
// One rule says when a report goes: when the account and this machine have not heard each
// other's latest (behind) and one may go now (open). What was answered is all it keeps; a
// report that got no answer changes none of it, so the same rule sends it again.
type reporter struct {
	m      SkillsMachine
	device string
	t      SkillsTimes
	wake   chan struct{}

	mu      sync.Mutex
	pending bool // a pass was requested
	news    bool // the next pass can report before its retry
	busy    bool // a pass is running
	made    []time.Time

	// What the rule reads.
	seen        string    // the account's latest tag, by a frame or an answer: "" before any, "-" for none
	known       string    // the tag of the account's last whole answer, "" when it was cut
	ahead       bool      // the last report made is not the last one answered, or was cut
	dailyAt     time.Time // when the account last answered the day's report
	retryAt     time.Time // a report that got no answer goes again then, or with news
	refused     string    // device and account of a refusal
	refusedTill time.Time // which stands until then

	// The pass's own.
	lastSum  [32]byte // the SHA-256 of the last report answered, zero for none since start or signing in
	reported time.Time
	backoff  time.Duration // of a report that got no answer
}

// want asks for a pass.
func (s *reporter) want(news bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue(news)
}

// queue coalesces requests under mu, including an import taken between passes.
func (s *reporter) queue(news bool) {
	s.pending, s.news = true, s.news || news
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// tagOf is a frame's or a reply's tag as the rule compares it.
func tagOf(tag *string) string {
	if tag == nil {
		return "-"
	}
	return "=" + *tag
}

// behind reports, under mu, whether the account and this machine have not heard each
// other's latest: a tag no report was answered with, a report other than the last one
// answered, or the day's report.
func (s *reporter) behind(now time.Time) bool {
	return s.seen != s.known || s.ahead || s.dailyAt.Before(s.due(now))
}

// open reports, under mu, whether a report may go now: under a lease with a target, with no
// refusal standing, past the retry of one that got no answer unless news came.
func (s *reporter) open(now time.Time, news bool, lease *Lease, who string) bool {
	return lease != nil && lease.Target != nil && (s.refused != who || !now.Before(s.refusedTill)) && (news || !now.Before(s.retryAt))
}

// ready reports whether a report is due and may go now. The lease is read only then.
func (s *reporter) ready(news bool) bool {
	now := time.Now()
	s.mu.Lock()
	behind := s.behind(now)
	s.mu.Unlock()
	if !behind {
		return false
	}
	lease, who := s.m.Lease(), s.device+" "+s.m.Account()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open(now, news, lease, who)
}

// minute is the minute of the day, UTC, the device's daily pass runs at.
func (s *reporter) minute() time.Duration {
	sum := sha256.Sum256([]byte(s.device))
	return s.t.Day / 1440 * time.Duration(binary.BigEndian.Uint16(sum[:2])%1440)
}

// due is the last time the day's minute came, at or before now.
func (s *reporter) due(now time.Time) time.Time {
	at := now.UTC().Truncate(s.t.Day).Add(s.minute())
	if at.After(now) {
		at = at.Add(-s.t.Day)
	}
	return at
}

// passes runs pass for what was asked, again while more was asked meanwhile, until ctx ends.
func (s *reporter) passes(ctx context.Context, pass func(context.Context, bool)) {
	for ctx.Err() == nil {
		s.mu.Lock()
		pending, news := s.pending, s.news
		s.busy, s.pending, s.news = pending, false, false
		s.mu.Unlock()
		if !pending {
			return
		}
		pass(ctx, news)
	}
}

// later has what failed go again after 30 seconds, doubling up to 15 minutes, with news, or
// at a connection's first lease; what was answered stays as it was, so the rule still says so.
func (s *reporter) later() {
	s.backoff = min(max(s.backoff*2, s.t.Retry), s.t.RetryMax)
	s.mu.Lock()
	s.retryAt = time.Now().Add(s.backoff)
	s.mu.Unlock()
}

// answered keeps what the account answered the report of sum with, sent when its tag was seen:
// the answer's tag, "" as known for a cut answer; ahead when the report was cut; and whether
// it answered the day's report.
func (s *reporter) answered(sum [32]byte, seen, tag string, cut, ahead, daily bool) {
	s.lastSum, s.backoff = sum, 0
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == seen {
		s.seen = tag // newer than the frames before the report, not one during it
	}
	if s.known, s.ahead, s.retryAt = tag, ahead, (time.Time{}); cut {
		s.known = "" // the rest of a cut answer is asked for
	}
	if daily {
		s.dailyAt = time.Now()
	}
}

// spend waits for one of the signed requests this sync makes in any minute, at most limit
// of them, and takes it: skills' file answers may take all 12, the rest only 10, so two are
// always left for a read; memory's reports, 6. It also waits until not before.
// It reports false when ctx ended first.
func (s *reporter) spend(ctx context.Context, limit int, not time.Time) bool {
	for {
		now := time.Now()
		s.mu.Lock()
		s.made = slices.DeleteFunc(s.made, func(at time.Time) bool { return now.Sub(at) >= s.t.Minute })
		wait := time.Until(not)
		if len(s.made) >= limit {
			wait = max(wait, s.made[len(s.made)-limit].Add(s.t.Minute).Sub(now))
		}
		if wait <= 0 {
			s.made = append(s.made, now)
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(wait, time.Second)):
		}
	}
}

// host is the lease's host of a device, nil when the lease lists none.
func (s *reporter) host(deviceID string) *Host {
	lease := s.m.Lease()
	if lease == nil || lease.Target == nil {
		return nil
	}
	for _, h := range lease.Hosts {
		if h.DeviceID == deviceID && len(h.Aliases) > 0 {
			return &h
		}
	}
	return nil
}

// remote runs command on the machine h over OM SSH, as the app named, with stdin on its
// standard input, within the sync's time for an export, writing what it prints to stdout: its
// exit status, or why it did not run or end. A write to stdout that fails ends the
// connection, and so does the end of ctx.
func (s *reporter) remote(ctx context.Context, h *Host, app, command string, stdin io.Reader, stdout io.Writer) (int, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(h.Key))
	if err != nil {
		return 0, err
	}
	nc, err := s.m.Dial(h.Aliases[0], app)
	if err != nil {
		return 0, err
	}
	defer nc.Close()
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	defer stop()
	nc.SetDeadline(time.Now().Add(s.t.Export))
	conn, chans, reqs, err := ssh.NewClientConn(nc, h.Aliases[0], &ssh.ClientConfig{User: h.User, HostKeyCallback: ssh.FixedHostKey(key)})
	if err != nil {
		return 0, err
	}
	client := ssh.NewClient(conn, chans, reqs)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return 0, err
	}
	defer session.Close()
	session.Stdin, session.Stdout = stdin, failing{stdout, func() { nc.Close() }}
	err = session.Run(command)
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus(), nil
	}
	return 0, err
}

// failing is a writer whose failed write runs stop.
type failing struct {
	io.Writer
	stop func()
}

func (f failing) Write(p []byte) (int, error) {
	n, err := f.Writer.Write(p)
	if err != nil {
		f.stop()
	}
	return n, err
}

// limited writes at most left bytes, and fails past them, which over then says.
type limited struct {
	w    io.Writer
	left int
	over bool // it was given more than left
	lost bool // a write to w failed
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.left {
		l.over = true
		return 0, errors.New("more than it may print")
	}
	l.left -= len(p)
	n, err := l.w.Write(p)
	l.lost = l.lost || err != nil
	return n, err
}

// DevicePost returns a SkillsMachine's Post for the device registered under deviceID at
// origin: one signed om-device-v1 request under a fresh challenge.
func DevicePost(client *http.Client, origin, deviceID string, key ed25519.PrivateKey) func(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return func(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
		path := "/api/devices/" + deviceID + "/" + route
		h, err := proof(ctx, client, origin, deviceID, key, "POST", path, body)
		if err != nil {
			return 0, nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", origin+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header = h
		req.Header.Set("Content-Type", contentType)
		res, err := client.Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		defer res.Body.Close()
		answer, err := io.ReadAll(io.LimitReader(res.Body, limit))
		if err != nil {
			return 0, nil, nil, err
		}
		return res.StatusCode, res.Header, answer, nil
	}
}

// syncMachine is the device as both syncs see it.
type syncMachine struct{ d *daemon }

func (m syncMachine) Lease() *Lease {
	if m.d.id.Admission() != nil {
		return nil // this computer is offline
	}
	return m.d.authority.Held()
}

func (m syncMachine) Account() string { return m.d.authority.Principal() }

func (m syncMachine) Person() bool { return m.d.authority.Person() }

func (m syncMachine) Online(deviceID string) bool {
	return slices.ContainsFunc(m.d.authority.Devices(), func(device ViewDevice) bool { return device.DeviceID == deviceID && device.State == "online" })
}

func (m syncMachine) Name(deviceID string) string {
	for _, device := range m.d.authority.Devices() {
		if device.DeviceID == deviceID && device.Name != "" {
			return device.Name
		}
	}
	return deviceID
}

func (m syncMachine) Post(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return DevicePost(CloudClient, m.d.id.Origin, m.d.id.DeviceID, m.d.id.Key)(ctx, route, contentType, body, limit)
}

func (m syncMachine) Dial(alias, app string) (net.Conn, error) { return m.d.dialAs(alias, app) }

// Skills is told what a frame says of the account's skills and memory, and returns the ID of
// the import skills took from it.
func (d *daemon) Skills(f SkillsFrame) (taken string) {
	if d.skills != nil {
		taken = d.skills.Frame(f)
	}
	if d.memory != nil {
		d.memory.Frame(f)
	}
	return taken
}
