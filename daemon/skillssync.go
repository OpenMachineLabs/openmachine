package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

// What the skills routes may take and give.
const (
	skillsReply  = 256 << 10 // a reply's bytes read
	skillsUpload = 16 << 20  // an uploaded file's
	skillsExport = 18 << 20  // one version's tar from another machine: a skill's limit and its headers
	skillsSigned = 12        // signed skills requests in any minute
	skillsOther  = 10        // of them, those that are neither a file's answer nor a reads call
)

// SkillsMachine is the daemon side of a SkillsSync: this machine's lease, the account it is
// of, Cloud's skills routes and the OM SSH streams out of it.
type SkillsMachine interface {
	// Lease returns the lease held now, its Target nil for a device with no Code authority;
	// nil without a current one.
	Lease() *Lease
	// Account identifies the lease's account.
	Account() string
	// Name is a device's name as the account view lists it, its ID when it lists none.
	Name(deviceID string) string
	// Post makes one signed request of this device's to a skills route: "" the report's,
	// /upload, /reads or /file. It returns the status, the headers and at most limit bytes.
	Post(ctx context.Context, route string, body []byte, limit int64) (status int, header http.Header, answer []byte, err error)
	// Dial opens an OM SSH stream to the machine alias names, for the app named.
	Dial(alias, app string) (net.Conn, error)
}

// SkillsTimes are how long a SkillsSync waits; a zero one is replaced by the time the design gives.
type SkillsTimes struct {
	Between  time.Duration // between two reports: 6 seconds
	Poll     time.Duration // between two looks at skills.lock: 10 seconds
	Local    time.Duration // between two passes that only reconcile: 15 minutes
	Retry    time.Duration // before the first retry: 30 seconds, doubling each time
	RetryMax time.Duration // up to 15 minutes
	Minute   time.Duration // the time 12 signed requests may be made in: a minute
	Day      time.Duration // between two daily passes: 24 hours
}

// A SkillsSync keeps this machine's skills with the person's account: it reports what the
// machine has when something changed, and makes the machine what the reply says. It syncs
// only on a change. One pass runs at a time, and a trigger during a pass runs one more
// after it; a trigger never waits.
type SkillsSync struct {
	sync   *skills.Sync
	m      SkillsMachine
	device string
	t      SkillsTimes
	wake   chan struct{}

	mu      sync.Mutex
	wants   skillsWant
	tag     *string // the tag last acted on
	tagged  bool    // a frame or a reply set it
	reading bool    // a reads call runs
	reread  bool    // one more follows it
	made    []time.Time
	waiting [3]int // those waiting for a signed request, by priority

	// The rest is the pass's own.
	last       []byte    // the last reply
	lastSum    [32]byte  // the SHA-256 of the last report Cloud answered
	answered   bool      // Cloud answered a report
	reported   time.Time // when the last report was sent
	backoff    time.Duration
	retryAt    time.Time // when what waits is tried again; zero when nothing waits
	retryPost  bool      // a report got no answer: it is owed until one is answered
	refused    string    // device and account of a 403 skills_person_required
	refusedAt  time.Time
	dailyOwing atomic.Bool     // the day's minute passed with no pass under a lease
	owed       atomic.Bool     // a pass had something to send and no lease with a target: the next lease frame with one sends it
	busy       atomic.Bool     // a pass runs
	waited     []string        // the machines a skill here waits for
	run        context.Context // under mu: Run's, which reads calls end with
}

// A skillsWant is what the next pass was asked for.
type skillsWant struct {
	any    bool
	report bool // a frame's tag differed: it reports
	first  bool // a connection's first lease: a report's retry is due
	daily  bool
}

// NewSkillsSync returns the skills sync of the machine m, whose device is deviceID, on the
// store of home.
func NewSkillsSync(home, deviceID string, m SkillsMachine, t SkillsTimes) *SkillsSync {
	def := func(d *time.Duration, to time.Duration) {
		if *d == 0 {
			*d = to
		}
	}
	def(&t.Between, 6*time.Second)
	def(&t.Poll, 10*time.Second)
	def(&t.Local, 15*time.Minute)
	def(&t.Retry, 30*time.Second)
	def(&t.RetryMax, 15*time.Minute)
	def(&t.Minute, time.Minute)
	def(&t.Day, 24*time.Hour)
	s := &SkillsSync{m: m, device: deviceID, t: t, wake: make(chan struct{}, 1), run: context.Background()}
	host := SkillsHost()
	s.sync = skills.NewSync(home, skills.System{Git: host.Git, XcodeSelect: host.XcodeSelect, Transport: host.Transport, Now: host.Now}, skills.Machine{
		Device: deviceID, Reach: func(holder string) bool { return s.host(holder) != nil }, Export: s.export, Name: m.Name, Upload: s.upload,
		Public: host.Public, Resolve: host.Resolve})
	return s
}

// want asks for a pass.
func (s *SkillsSync) want(change func(w *skillsWant)) {
	s.mu.Lock()
	s.wants.any = true
	if change != nil {
		change(&s.wants)
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Frame is told what one of Cloud's frames says of the account's skills.
func (s *SkillsSync) Frame(f SkillsFrame) {
	switch {
	case f.Reads:
		s.reads()
	case f.Presence != "":
		s.mu.Lock()
		waited := slices.Contains(s.waited, f.Presence)
		s.mu.Unlock()
		if waited {
			s.want(nil)
		}
	case f.Lease:
		s.mu.Lock()
		differs := !s.tagged || (s.tag == nil) != (f.Tag == nil) || s.tag != nil && *s.tag != *f.Tag
		if differs {
			// A frame that begins a pass sets the tag acted on.
			s.tag, s.tagged = f.Tag, true
		}
		s.mu.Unlock()
		// What a pass could not send for want of a lease with a target goes once a frame brings one;
		// until then a renewal starts no pass, so a frame every 20 seconds sends nothing more.
		owed := s.owed.Load() && s.targeted()
		if differs || f.First || owed {
			s.want(func(w *skillsWant) { w.report, w.first = w.report || differs, w.first || f.First || owed })
		}
	}
}

// targeted reports whether this machine holds a current lease with a target, under which a pass reports.
func (s *SkillsSync) targeted() bool {
	lease := s.m.Lease()
	return lease != nil && lease.Target != nil
}

// minute is the minute of the day, UTC, the device's daily pass runs at.
func (s *SkillsSync) minute() time.Duration {
	sum := sha256.Sum256([]byte(s.device))
	return s.t.Day / 1440 * time.Duration(binary.BigEndian.Uint16(sum[:2])%1440)
}

// due is the last time the day's minute came, at or before now.
func (s *SkillsSync) due(now time.Time) time.Time {
	at := now.UTC().Truncate(s.t.Day).Add(s.minute())
	if at.After(now) {
		at = at.Add(-s.t.Day)
	}
	return at
}

// Run syncs until ctx ends.
func (s *SkillsSync) Run(ctx context.Context) {
	s.mu.Lock()
	s.run = ctx
	s.mu.Unlock()
	poll, local := time.NewTicker(s.t.Poll), time.NewTicker(s.t.Local)
	defer poll.Stop()
	defer local.Stop()
	// A daemon that was not running at the day's minute owes that pass at its first lease.
	if at := s.sync.LastAnswer(); at.Before(s.due(time.Now())) {
		s.dailyOwing.Store(true)
	}
	// next is when the day's minute comes, by the wall clock: a timer does not count the time a
	// machine sleeps, so each look at skills.lock also sees a minute that passed in its sleep.
	next := s.due(time.Now()).Add(s.t.Day)
	retry, daily := time.NewTimer(time.Hour), time.NewTimer(time.Until(next))
	defer retry.Stop()
	defer daily.Stop()
	day := func() {
		at := time.Now()
		if at.Before(next) {
			at = next // a timer that fired early: the next minute is a day after this one
		}
		next = s.due(at).Add(s.t.Day)
		daily.Reset(time.Until(next))
		s.want(func(w *skillsWant) { w.daily = true })
	}
	for {
		retry.Stop()
		if !s.retryAt.IsZero() {
			retry.Reset(max(time.Until(s.retryAt), 0))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-poll.C:
			switch {
			case !time.Now().Before(next):
				day()
			case s.sync.Changed():
				s.want(nil)
			default:
				continue
			}
		case <-local.C:
			s.want(nil)
		case <-retry.C:
			s.want(nil)
		case <-daily.C:
			day()
		}
		for ctx.Err() == nil {
			s.mu.Lock()
			w := s.wants
			s.wants = skillsWant{}
			s.busy.Store(w.any)
			s.mu.Unlock()
			if !w.any {
				break
			}
			s.pass(ctx, w)
		}
	}
}

// pass is one pass: the store reconciled with the lock; then, under a current lease with a
// target, the report where one is due, and what its reply says; then again while something
// changed or was cut, at most three times.
func (s *SkillsSync) pass(ctx context.Context, w skillsWant) {
	// A report that got no answer stays owed until one is answered: a pass that comes before
	// its retry, or with no lease, leaves it and the time it is tried again.
	retry := !s.retryAt.IsZero() && !time.Now().Before(s.retryAt)
	post := w.report || (retry || w.first) && s.retryPost
	if w.daily {
		s.dailyOwing.Store(true)
	}
	w.daily = s.dailyOwing.Load()
	if retry {
		s.retryAt = time.Time{}
	}
	later := func(report bool) {
		// What waits is tried again after 30 seconds, doubling each time up to 15 minutes.
		if s.retryPost = s.retryPost || report; s.retryAt.IsZero() {
			s.backoff = min(max(s.backoff*2, s.t.Retry), s.t.RetryMax)
			s.retryAt = time.Now().Add(s.backoff)
		}
	}
	for round := 0; round < 3 && ctx.Err() == nil; round++ {
		report, err := s.sync.Prepare(w.daily)
		if err != nil {
			log.Printf("native: skills: %v", err)
			return
		}
		lease := s.m.Lease()
		if lease == nil {
			// Offline, or Cloud unreachable: skills stay as they are, and what this pass had to send
			// stays owed, a report that got no answer with it, until a lease frame with a target.
			if post || w.daily || !s.answered || report.Sum != s.lastSum || report.Cut {
				s.retryPost = s.retryPost || post
				s.owed.Store(true)
			}
			return
		} else if lease.Target == nil {
			if err := s.sync.Note("signed_out"); err != nil {
				log.Printf("native: skills: %v", err)
			}
			// Signed out: the first lease with a target reports, since what changed meanwhile is
			// this machine's to tell, and the reply kept is no longer the account's last word.
			s.answered, s.last = false, nil
			s.owed.Store(true)
			return
		}
		if s.owed.Swap(false) {
			post = post || s.retryPost // the first pass with a target sends what was owed
		}
		if who := s.device + " " + s.m.Account(); s.refused == who && time.Since(s.refusedAt) < s.t.Day {
			return // a team's machine: none until the device or the account changes, or a day passes
		}
		if !post && !w.daily && s.answered && report.Sum == s.lastSum && !report.Cut {
			// Nothing to report: the last reply is acted on, as for a version a holder may give now.
			if round == 0 && s.last != nil {
				out, err := s.sync.Apply(report, s.last, false, false)
				if err != nil {
					log.Printf("native: skills: %v", err)
					return
				}
				s.noteWaiting()
				if out.Waiting {
					later(false)
				}
				if out.Changed || s.sync.Changed() {
					// What acting on it changed, such as a version a holder gave now, is reported.
					continue
				}
			}
			break
		}
		if !s.spend(ctx, 2, s.reported.Add(s.t.Between)) {
			return
		}
		s.reported, s.retryAt = time.Now(), time.Time{}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		status, _, body, err := s.m.Post(rctx, "", report.Body, skillsReply)
		cancel()
		var refusal struct {
			Code string `json:"error"`
		}
		json.Unmarshal(body, &refusal)
		switch {
		case err != nil || status == http.StatusConflict || status == http.StatusTooManyRequests || status >= 500:
			// No answer: again later, or at the next connection's first lease.
			later(true)
			return
		case status == http.StatusForbidden && refusal.Code == "skills_person_required":
			s.refused, s.refusedAt, s.retryPost = s.device+" "+s.m.Account(), time.Now(), false
			s.dailyOwing.Store(false)
			if err := s.sync.Note("skills_person_required"); err != nil {
				log.Printf("native: skills: %v", err)
			}
			return
		case status != http.StatusOK:
			// Any other status counts as answered, a Cloud without skills yet included: the
			// next pass that reports tries again.
			s.lastSum, s.answered, s.retryPost = report.Sum, true, false
			s.dailyOwing.Store(false)
			return
		}
		out, err := s.sync.Apply(report, body, true, w.daily)
		if err != nil {
			log.Printf("native: skills: %v", err)
			later(true)
			return
		}
		s.sync.Answered(report)
		s.last, s.lastSum, s.answered, s.backoff, s.retryPost = body, report.Sum, true, 0, false
		s.mu.Lock()
		s.tag, s.tagged = &out.Tag, true
		s.mu.Unlock()
		if w.daily {
			s.dailyOwing.Store(false)
		}
		s.noteWaiting()
		post, w.daily = false, false
		if out.Waiting {
			later(false)
		}
		if round == 2 && (out.Cut || report.Cut) {
			// What a cut report or reply left after three waits.
			later(true)
		} else if out.Cut || report.Cut {
			post = true
		}
	}
}

// Idle reports whether no pass runs and none is asked for, nor a reads call.
func (s *SkillsSync) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.wants.any && !s.busy.Load() && !s.reading
}

// noteWaiting keeps the machines a skill here waits for, whose presence begins a pass.
func (s *SkillsSync) noteWaiting() {
	waited := s.sync.Waiting()
	s.mu.Lock()
	s.waited = waited
	s.mu.Unlock()
}

// spend waits for one of the 12 signed skills requests this device makes in any minute, and
// takes it: file answers first (0), then reads calls (1), then the rest (2), which leave two
// for the others. It also waits until not before. It reports false when ctx ended first.
func (s *SkillsSync) spend(ctx context.Context, priority int, not time.Time) bool {
	s.mu.Lock()
	s.waiting[priority]++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.waiting[priority]--
		s.mu.Unlock()
	}()
	for {
		now := time.Now()
		s.mu.Lock()
		s.made = slices.DeleteFunc(s.made, func(at time.Time) bool { return now.Sub(at) >= s.t.Minute })
		limit := skillsSigned
		if priority == 2 {
			limit = skillsOther
		}
		first := true
		for higher := 0; higher < priority; higher++ {
			first = first && s.waiting[higher] == 0
		}
		wait := time.Until(not)
		if len(s.made) >= limit {
			wait = max(wait, s.made[len(s.made)-limit].Add(s.t.Minute).Sub(now))
		} else if !first {
			wait = max(wait, 50*time.Millisecond)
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

// reads calls the reads route and answers each file the Console asks this machine to read,
// outside the pass, one call at a time: one asked for during a call brings one more after it.
func (s *SkillsSync) reads() {
	s.mu.Lock()
	if s.reading {
		s.reread = true
		s.mu.Unlock()
		return
	}
	s.reading = true
	ctx := s.run
	s.mu.Unlock()
	go func() {
		for {
			s.read(ctx)
			s.mu.Lock()
			if !s.reread || ctx.Err() != nil {
				s.reading = false
				s.mu.Unlock()
				return
			}
			s.reread = false
			s.mu.Unlock()
		}
	}()
}

// read is one reads call, and its files' answers.
func (s *SkillsSync) read(ctx context.Context) {
	if lease := s.m.Lease(); lease == nil || lease.Target == nil || !s.spend(ctx, 1, time.Time{}) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	status, _, body, err := s.m.Post(rctx, "/reads", []byte(`{"v":1}`), skillsReply)
	cancel()
	var asked struct {
		Reads []struct {
			ID      string  `json:"id"`
			Key     string  `json:"key"`
			Version string  `json:"version"`
			File    string  `json:"file"`
			Base    *string `json:"base"`
		} `json:"reads"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &asked) != nil {
		return
	}
	for _, r := range asked.Reads {
		base := ""
		if r.Base != nil {
			base = *r.Base
		}
		answer := map[string]any{"v": 1, "id": r.ID}
		if text, before, code := skills.File(s.sync.Home(), r.Key, r.Version, r.File, base); code != "" {
			answer["code"] = code
		} else {
			answer["text"], answer["before"] = base64.StdEncoding.EncodeToString(text), nil
			if before != nil {
				answer["before"] = base64.StdEncoding.EncodeToString(before)
			}
		}
		raw, _ := json.Marshal(answer)
		if !s.spend(ctx, 0, time.Time{}) {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		s.m.Post(rctx, "/file", raw, 1024)
		cancel()
	}
}

// upload reads an uploaded file's bytes from Cloud, once, and its name.
func (s *SkillsSync) upload(id string) (data []byte, name string, gone bool, err error) {
	if !s.spend(s.run, 2, time.Time{}) {
		return nil, "", false, s.run.Err()
	}
	ctx, cancel := context.WithTimeout(s.run, 60*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"v": 1, "id": id})
	status, header, body, err := s.m.Post(ctx, "/upload", raw, skillsUpload+1)
	switch {
	case err != nil:
		return nil, "", false, err
	case status == http.StatusNotFound:
		return nil, "", true, nil
	case status != http.StatusOK:
		return nil, "", false, errors.New("the upload route answered " + http.StatusText(status))
	case len(body) > skillsUpload:
		return nil, "", true, nil
	}
	name, _ = url.PathUnescape(header.Get("OM-Skill-Name"))
	return body, name, false, nil
}

// host is the lease's host of a device, nil when the lease lists none.
func (s *SkillsSync) host(deviceID string) *Host {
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

// export runs om skills export SPEC on a holder over OM SSH, as the app Skills, one session
// a version: what it printed, within one skill's limits and 60 seconds, and its exit status.
func (s *SkillsSync) export(holder, spec string) ([]byte, int, error) {
	h := s.host(holder)
	if h == nil {
		return nil, 0, ErrUnreachable
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(h.Key))
	if err != nil {
		return nil, 0, err
	}
	nc, err := s.m.Dial(h.Aliases[0], "Skills")
	if err != nil {
		return nil, 0, err
	}
	defer nc.Close()
	nc.SetDeadline(time.Now().Add(60 * time.Second))
	conn, chans, reqs, err := ssh.NewClientConn(nc, h.Aliases[0], &ssh.ClientConfig{User: h.User, HostKeyCallback: ssh.FixedHostKey(key)})
	if err != nil {
		return nil, 0, err
	}
	client := ssh.NewClient(conn, chans, reqs)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return nil, 0, err
	}
	defer session.Close()
	var out bytes.Buffer
	session.Stdout = &limited{w: &out, left: skillsExport}
	err = session.Run("om skills export " + spec)
	var exit *ssh.ExitError
	switch {
	case errors.As(err, &exit):
		return nil, exit.ExitStatus(), nil
	case err != nil:
		return nil, 0, err
	}
	return out.Bytes(), 0, nil
}

// limited writes at most left bytes, and fails past them.
type limited struct {
	w    io.Writer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errors.New("more than one skill may hold")
	}
	l.left -= len(p)
	return l.w.Write(p)
}

// SkillsPost returns a SkillsMachine's Post for the device registered under deviceID at
// origin: one signed om-device-v1 request under a fresh challenge.
func SkillsPost(client *http.Client, origin, deviceID string, key ed25519.PrivateKey) func(ctx context.Context, route string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return func(ctx context.Context, route string, body []byte, limit int64) (int, http.Header, []byte, error) {
		path := "/api/devices/" + deviceID + "/skills" + route
		h, err := proof(ctx, client, origin, deviceID, key, "POST", path, body)
		if err != nil {
			return 0, nil, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", origin+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header = h
		req.Header.Set("Content-Type", "application/json")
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

// skillsMachine is the daemon as its SkillsSync sees it.
type skillsMachine struct{ d *daemon }

func (m skillsMachine) Lease() *Lease {
	if m.d.id.Admission() != nil {
		return nil // this computer is offline
	}
	return m.d.authority.Held()
}

func (m skillsMachine) Account() string { return m.d.authority.Principal() }

func (m skillsMachine) Name(deviceID string) string {
	for _, device := range m.d.authority.Devices() {
		if device.DeviceID == deviceID && device.Name != "" {
			return device.Name
		}
	}
	return deviceID
}

func (m skillsMachine) Post(ctx context.Context, route string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return SkillsPost(CloudClient, m.d.id.Origin, m.d.id.DeviceID, m.d.id.Key)(ctx, route, body, limit)
}

func (m skillsMachine) Dial(alias, app string) (net.Conn, error) { return m.d.dialAs(alias, app) }

// Skills is told what a frame says of the account's skills.
func (d *daemon) Skills(f SkillsFrame) {
	if d.skills != nil {
		d.skills.Frame(f)
	}
}
