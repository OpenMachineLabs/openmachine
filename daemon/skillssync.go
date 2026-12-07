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
	"maps"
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
	// report's, skills/upload, skills/reads, skills/file, skills/version, skills/store or
	// memory, with a body of contentType. It returns the status, the headers and at most
	// limit bytes.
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

// filled is t with each zero time the design's: between and export are the sync's own.
func (t SkillsTimes) filled(between, export time.Duration) SkillsTimes {
	for _, d := range []struct {
		at *time.Duration
		to time.Duration
	}{{&t.Between, between}, {&t.Poll, 10 * time.Second}, {&t.Local, 15 * time.Minute}, {&t.Retry, 30 * time.Second},
		{&t.RetryMax, 15 * time.Minute}, {&t.Minute, time.Minute}, {&t.Day, 24 * time.Hour}, {&t.Export, export}} {
		if *d.at == 0 {
			*d.at = d.to
		}
	}
	return t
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

	mu    sync.Mutex
	wants skillsWant
	made  []time.Time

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
	busy     atomic.Bool   // a pass runs
}

// A SkillsSync keeps this machine's skills with the person's account: it reports what the
// machine has when something changed, and makes the machine what the reply says. It syncs
// only on a change.
type SkillsSync struct {
	reporter
	sync *skills.Sync

	// Under mu.
	reading bool            // a reads call runs
	reread  bool            // one more follows it
	waited  []string        // the machines a skill here waits for
	run     context.Context // Run's, which reads calls end with

	// The pass's own.
	last     []byte            // the last reply
	fetchAt  time.Time         // a skill that waits for a holder or the team space asks again then
	fetchOff time.Duration     // its backoff
	spaced   map[string]string // a key and version the team space gave none of: the tag seen then
	storeAt  time.Time         // a store waits till then: one the space neither took nor refused, or the minute's requests left
	storeOff time.Duration     // the backoff of a store the space neither took nor refused, as a report's
}

// A skillsWant is what the next pass was asked for.
type skillsWant struct {
	any  bool
	news bool // a new tag, a connection's first lease or a changed skills.lock: a report goes before its retry
}

// NewSkillsSync returns the skills sync of the machine m, whose device is deviceID, on the
// store of home.
func NewSkillsSync(home, deviceID string, m SkillsMachine, t SkillsTimes) *SkillsSync {
	s := &SkillsSync{reporter: reporter{m: m, device: deviceID, t: t.filled(6*time.Second, 60*time.Second), wake: make(chan struct{}, 1)}, run: context.Background(),
		spaced: map[string]string{}}
	host := SkillsHost()
	s.sync = skills.NewSync(home, skills.System{Git: host.Git, XcodeSelect: host.XcodeSelect, Transport: host.Transport, Now: host.Now}, skills.Machine{
		Device: deviceID, Team: s.team, Reach: func(holder string) bool { return s.host(holder) != nil }, Export: s.export, Version: s.version,
		Store: s.store, Name: m.Name, Upload: s.upload, Public: host.Public, Resolve: host.Resolve})
	return s
}

// team is the team account the current lease is of, "" for a person's; ok is false without
// a current lease with a target.
func (s *SkillsSync) team() (string, bool) {
	if lease := s.m.Lease(); lease == nil || lease.Target == nil {
		return "", false
	} else if s.m.Person() {
		return "", true
	}
	return s.m.Account(), true
}

// want asks for a pass.
func (s *reporter) want(news bool) {
	s.mu.Lock()
	s.wants.any, s.wants.news = true, s.wants.news || news
	s.mu.Unlock()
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
			s.want(false)
		}
	case f.Lease:
		s.mu.Lock()
		news := tagOf(f.Tag) != s.seen || f.First
		s.seen = tagOf(f.Tag)
		s.mu.Unlock()
		// A renewal with nothing new starts no pass, so a frame every 20 seconds sends nothing more.
		if news || s.ready(false) {
			s.want(news)
		}
	}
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

// Run syncs until ctx ends. Each look at skills.lock also asks the rule, so a retry, the
// day's minute and a lease that came back need no timer of their own; the wall clock is
// read each time, so a minute that passed while the machine slept counts too.
func (s *SkillsSync) Run(ctx context.Context) {
	s.mu.Lock()
	s.run = ctx
	// A daemon that was not running at the day's minute owes that report.
	s.dailyAt = s.sync.LastAnswer()
	s.mu.Unlock()
	poll, local := time.NewTicker(s.t.Poll), time.NewTicker(s.t.Local)
	defer poll.Stop()
	defer local.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-poll.C:
			switch changed := s.sync.Changed(); {
			case changed || s.ready(false):
				s.want(changed)
			case !s.fetchAt.IsZero() && !time.Now().Before(s.fetchAt):
				s.want(false)
			case !s.storeAt.IsZero() && !time.Now().Before(s.storeAt):
				s.storeAt = time.Time{}
				s.want(false)
			default:
				continue
			}
		case <-local.C:
			s.want(false)
		}
		s.passes(ctx, s.pass)
	}
}

// passes runs pass for what was asked, again while more was asked meanwhile, until ctx ends.
func (s *reporter) passes(ctx context.Context, pass func(context.Context, skillsWant)) {
	for ctx.Err() == nil {
		s.mu.Lock()
		w := s.wants
		s.wants = skillsWant{}
		s.busy.Store(w.any)
		s.mu.Unlock()
		if !w.any {
			return
		}
		pass(ctx, w)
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

// pass is one pass: the store reconciled with the lock; then, under a current lease with a
// target, the report where the rule says one goes, and what its reply says, or else the last
// reply acted on; then again while that changed something or was cut, at most three times.
func (s *SkillsSync) pass(ctx context.Context, w skillsWant) {
	if !s.fetchAt.IsZero() && !time.Now().Before(s.fetchAt) {
		s.fetchAt = time.Time{}
	}
	fetchLater := func() {
		// A skill that waits for a holder asks again after 30 seconds, doubling up to 15 minutes.
		if s.fetchAt.IsZero() {
			s.fetchOff = min(max(s.fetchOff*2, s.t.Retry), s.t.RetryMax)
			s.fetchAt = time.Now().Add(s.fetchOff)
		}
	}
	for round := 0; round < 3 && ctx.Err() == nil; round++ {
		now := time.Now()
		s.mu.Lock()
		daily := s.dailyAt.Before(s.due(now))
		s.mu.Unlock()
		report, err := s.sync.Prepare(daily)
		if err != nil {
			log.Printf("native: skills: %v", err)
			s.later()
			return
		}
		lease, who := s.m.Lease(), s.device+" "+s.m.Account()
		s.mu.Lock()
		s.ahead = report.Sum != s.lastSum || report.Cut
		behind := s.behind(now)
		send := behind && s.open(now, w.news, lease, who)
		seen := s.seen
		s.mu.Unlock()
		if lease != nil && lease.Target == nil {
			if err := s.sync.Note("signed_out"); err != nil {
				log.Printf("native: skills: %v", err)
			}
			// Signed out: what changed meanwhile is this machine's to tell, and the reply kept is
			// no longer the account's last word.
			s.lastSum, s.last = [32]byte{}, nil
			s.mu.Lock()
			s.ahead = true // whatever the lease brings next with a target
			s.mu.Unlock()
			return
		}
		if !send {
			if round == 0 && !s.ahead && lease != nil && s.last != nil {
				// Nothing to report: the last reply is acted on, as for a version a holder may give now.
				out, err := s.sync.Apply(report, s.last, false, false)
				if err != nil {
					log.Printf("native: skills: %v", err)
					return
				}
				s.noteWaiting()
				if out.Waiting {
					fetchLater()
				}
				if out.Changed {
					continue // what acting on it changed, such as a version a holder gave now, is reported
				}
			}
			return
		}
		if !s.spend(ctx, skillsOther, s.reported.Add(s.t.Between)) {
			return
		}
		s.reported = time.Now()
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		status, _, body, err := s.m.Post(rctx, "skills", "application/json", report.Body, skillsReply)
		cancel()
		// Findings are sent only with a 200: a cut report answered otherwise waits for news.
		answered := func(tag string, cut bool) {
			s.answered(report.Sum, seen, tag, cut, report.Cut && status == http.StatusOK, daily)
		}
		switch {
		case err != nil || status == http.StatusConflict || status == http.StatusTooManyRequests || status >= 500:
			s.later() // no answer
			s.mu.Lock()
			s.wants.news = false // news that came before the answer goes with the retry, not sooner
			s.mu.Unlock()
			return
		case status != http.StatusOK:
			// Any other status counts as answered, a Cloud without skills yet included.
			answered(seen, false)
			return
		}
		out, err := s.sync.Apply(report, body, true, daily)
		if err != nil {
			log.Printf("native: skills: %v", err)
			s.later()
			return
		}
		s.sync.Answered(report)
		s.last = body
		answered(tagOf(&out.Tag), out.Cut)
		s.noteWaiting()
		if out.Waiting {
			fetchLater()
		} else {
			s.fetchOff = 0
		}
		if round == 2 && (out.Cut || report.Cut) {
			s.later() // what a cut report or reply left after three rounds
		}
		// The next round reports what the reply changed, an import's result or what was cut.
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

// spend waits for one of the signed requests this sync makes in any minute, at most limit
// of them, and takes it: skills' reads calls and file answers may take all 12, the rest only
// 10, so two are always left for a read; memory's reports, 6. It also waits until not before.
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
	if lease := s.m.Lease(); lease == nil || lease.Target == nil || !s.spend(ctx, skillsSigned, time.Time{}) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	status, _, body, err := s.m.Post(rctx, "skills/reads", "application/json", []byte(`{"v":1}`), skillsReply)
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
		if !s.spend(ctx, skillsSigned, time.Time{}) {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		s.m.Post(rctx, "skills/file", "application/json", raw, 1024)
		cancel()
	}
}

// upload reads an uploaded file's bytes from Cloud, once, and its name.
func (s *SkillsSync) upload(id string) (data []byte, name string, gone bool, err error) {
	if !s.spend(s.run, skillsOther, time.Time{}) {
		return nil, "", false, s.run.Err()
	}
	ctx, cancel := context.WithTimeout(s.run, 60*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"v": 1, "id": id})
	status, header, body, err := s.m.Post(ctx, "skills/upload", "application/json", raw, skillsUpload+1)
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

// version reads a version of the skill key from the team space: its tar, within one
// version's limit and 60 seconds. A key and version the space gave none of, not stored yet
// or with no answer, is asked again only once the waiting ends or a reply has a new tag.
func (s *SkillsSync) version(key, digest, tag string) ([]byte, bool) {
	mark := key + " " + digest
	if was, asked := s.spaced[mark]; asked && was == tag && !s.fetchAt.IsZero() {
		return nil, false
	}
	maps.DeleteFunc(s.spaced, func(_, was string) bool { return was != tag })
	s.spaced[mark] = tag
	if !s.spend(s.run, skillsOther, time.Time{}) {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(s.run, 60*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"v": 1, "key": key, "version": digest})
	status, _, body, err := s.m.Post(ctx, "skills/version", "application/json", raw, skillsExport)
	if err != nil || status != http.StatusOK {
		return nil, false
	}
	delete(s.spaced, mark)
	return body, true
}

// store sends the team space a version's tar, when the minute's signed requests leave one
// for it, and returns the status: 0 for none, or no answer. After a store the space neither
// took nor refused, stores wait for a backoff that doubles as a report's does; what the
// minute's requests leave, for the next pass a retry starts.
func (s *SkillsSync) store(tar []byte) int {
	if time.Now().Before(s.storeAt) {
		return 0
	}
	// Under an ended context spend takes a request left now, and waits for none.
	ended, end := context.WithCancel(s.run)
	end()
	if !s.spend(ended, skillsOther, time.Time{}) {
		s.storeAt = time.Now().Add(s.t.Retry)
		return 0
	}
	ctx, cancel := context.WithTimeout(s.run, 60*time.Second)
	defer cancel()
	status, _, _, err := s.m.Post(ctx, "skills/store", "application/x-tar", tar, 1024)
	switch {
	case err == nil && (status == http.StatusNoContent || status == http.StatusConflict || status == http.StatusBadRequest):
		s.storeOff = 0
	default:
		s.storeOff = min(max(s.storeOff*2, s.t.Retry), s.t.RetryMax)
		s.storeAt = time.Now().Add(s.storeOff)
		if err != nil {
			status = 0
		}
	}
	return status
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

// export runs om skills export SPEC on a holder over OM SSH, as the app Skills, one session
// a version: what it printed, within one skill's limits and 60 seconds, and its exit status.
func (s *SkillsSync) export(holder, spec string) ([]byte, int, error) {
	h := s.host(holder)
	if h == nil {
		return nil, 0, ErrUnreachable
	}
	var out bytes.Buffer
	status, err := s.remote(s.run, h, "Skills", "om skills export "+spec, nil, &limited{w: &out, left: skillsExport})
	if err != nil || status != 0 {
		return nil, status, err
	}
	return out.Bytes(), 0, nil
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

// skillsMachine is the daemon as its SkillsSync sees it.
type skillsMachine struct{ d *daemon }

func (m skillsMachine) Lease() *Lease {
	if m.d.id.Admission() != nil {
		return nil // this computer is offline
	}
	return m.d.authority.Held()
}

func (m skillsMachine) Account() string { return m.d.authority.Principal() }

func (m skillsMachine) Person() bool { return m.d.authority.Person() }

func (m skillsMachine) Online(deviceID string) bool {
	return slices.ContainsFunc(m.d.authority.Devices(), func(device ViewDevice) bool { return device.DeviceID == deviceID && device.State == "online" })
}

func (m skillsMachine) Name(deviceID string) string {
	for _, device := range m.d.authority.Devices() {
		if device.DeviceID == deviceID && device.Name != "" {
			return device.Name
		}
	}
	return deviceID
}

func (m skillsMachine) Post(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return DevicePost(CloudClient, m.d.id.Origin, m.d.id.DeviceID, m.d.id.Key)(ctx, route, contentType, body, limit)
}

func (m skillsMachine) Dial(alias, app string) (net.Conn, error) { return m.d.dialAs(alias, app) }

// Skills is told what a frame says of the account's skills and memory.
func (d *daemon) Skills(f SkillsFrame) {
	if d.skills != nil {
		d.skills.Frame(f)
	}
	if d.memory != nil {
		d.memory.Frame(f)
	}
}
