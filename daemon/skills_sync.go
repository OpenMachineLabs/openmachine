package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

// What the skills routes may take and give.
const (
	skillsReply  = 256 << 10 // a reply's bytes read
	skillsUpload = 16 << 20  // an uploaded file's
	skillsExport = 18 << 20  // one version's tar from another machine: a skill's limit and its headers
	skillsSigned = 12        // signed skills requests in any minute
	skillsOther  = 10        // of them, those other than a file's answer
)

// A SkillsSync keeps this machine's skills with the person's account: it reports what the
// machine has when something changed, and makes the machine what the reply says. It syncs
// only on a change.
type SkillsSync struct {
	reporter
	sync *skills.Sync

	// Under mu.
	answering int             // the file answers in flight
	waited    []string        // the machines a skill here waits for
	run       context.Context // Run's, which file answers end with

	// The pass's own.
	last     []byte            // the last reply
	fetchAt  time.Time         // a skill that waits for a holder or the team space asks again then
	fetchOff time.Duration     // its backoff
	spaced   map[string]string // a key and version the team space gave none of: the tag seen then
	storeAt  time.Time         // a store waits till then: one the space neither took nor refused, or the minute's requests left
	storeOff time.Duration     // the backoff of a store the space neither took nor refused, as a report's
}

// NewSkillsSync returns the skills sync of the machine m, whose device is deviceID, on the
// store of home and the computer host.
func NewSkillsSync(home, deviceID string, host SkillsSystem, m SkillsMachine, t SkillsTimes) *SkillsSync {
	s := &SkillsSync{reporter: newReporter(m, deviceID, t, 6*time.Second, time.Minute), run: context.Background(),
		spaced: map[string]string{}}
	s.sync = skills.NewSync(home, skills.System{Git: host.Git, XcodeSelect: host.XcodeSelect, Transport: host.Transport, Now: host.Now, Env: host.Env}, skills.Machine{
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

// Frame is told what one of Cloud's frames says of the account's skills, and returns the ID
// of the import it took from it, "" for none.
func (s *SkillsSync) Frame(f SkillsFrame) string {
	switch {
	case f.Import != nil:
		// Taken under a lease with a target, and only while no pass runs: a busy machine leaves
		// it to the reply. The next pass runs it before its report.
		if lease := s.m.Lease(); lease == nil || lease.Target == nil {
			return ""
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.busy {
			return ""
		}
		id := s.sync.Take(f.Import)
		if id != "" {
			s.queue(true)
		}
		return id
	case f.Read != nil:
		// Answered outside the pass, which may be waiting on a fetch, and counted first so Idle sees it.
		s.mu.Lock()
		s.answering++
		ctx := s.run
		s.mu.Unlock()
		go func() {
			s.answer(ctx, f.Read)
			s.mu.Lock()
			s.answering--
			s.mu.Unlock()
		}()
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
	return ""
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

// pass is one pass: the store reconciled with the lock; then, under a current lease with a
// target, the report where the rule says one goes, and what its reply says, or else the last
// reply acted on; then again while that changed something or was cut, at most three times.
func (s *SkillsSync) pass(ctx context.Context, news bool) {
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
		send := behind && s.open(now, news, lease, who)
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
		// A report carrying an import's result goes at once: the person waits for it.
		not := s.reported.Add(s.t.Between)
		if report.Results() {
			not = time.Time{}
		}
		if !s.spend(ctx, skillsOther, not) {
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
			s.news = false // news that came before the answer goes with the retry, not sooner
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

// Idle reports whether no pass runs and none is asked for, nor a file's answer.
func (s *SkillsSync) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.pending && !s.busy && s.answering == 0
}

// noteWaiting keeps the machines a skill here waits for, whose presence begins a pass.
func (s *SkillsSync) noteWaiting() {
	waited := s.sync.Waiting()
	s.mu.Lock()
	s.waited = waited
	s.mu.Unlock()
}

// answer answers the Console's read r with one signed request, under a current lease with a
// target: the version's files as skills.Files gives them. Cloud waits 30 seconds for it, so
// one that cannot go by then is not sent.
func (s *SkillsSync) answer(ctx context.Context, r *SkillsRead) {
	if lease := s.m.Lease(); lease == nil || lease.Target == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body := skills.Files(s.sync.Home(), r.ID, r.Key, r.Version, r.File, r.Base)
	if !s.spend(ctx, skillsSigned, time.Time{}) {
		return
	}
	s.m.Post(ctx, "skills/file", "application/json", body, 1024)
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
