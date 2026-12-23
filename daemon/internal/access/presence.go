package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	maxLease = 60 * time.Second // Cloud may shorten a lease, never lengthen it
	renewal  = 20 * time.Second // also how long a renewal may go unanswered
	maxFrame = 1 << 20          // a lease lists every device its view, sources and hosts name
)

var (
	updateID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	moveSecret = regexp.MustCompile(`^ommove_[A-Za-z0-9_-]{43}$`)
)

// MessageControl shares the presence clock, never the SSH applied revision.
// A full lease first withdraws old message access, then enables new grants
// only after the device has applied the rest of the lease.
type MessageControl interface {
	Consent(seq int64) *Consent
	Prepare(seq int64, raw, account json.RawMessage)
	Renew(seq int64, until time.Time)
	Suspend()
}

type Consent struct {
	Team            string `json:"team"`
	Membership      string `json:"membership"`
	ExpectedVersion int64  `json:"expected_version"`
	Enabled         bool   `json:"enabled"`
}

// Run holds the lease until ctx ends, reconnecting to Cloud as needed.
func (a *Authority) Run(ctx context.Context) {
	wait := deviceapi.Retry
	for ctx.Err() == nil {
		err := a.session(ctx)
		if a.Messages != nil {
			a.Messages.Suspend()
		}
		a.mu.Lock()
		if a.leased { // A WebSocket alone does not mean Cloud renewed our lease.
			wait = deviceapi.Retry
		}
		a.failure = deviceapi.NetworkReason(err)
		if errors.Is(err, errUpdateRequired) {
			a.failure = "update_required"
			select {
			case a.refused <- struct{}{}:
			default:
			}
		}
		if a.live {
			a.leased = false
			a.set(false, nil, time.Time{}, 0)
		}
		a.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		log.Printf("native: Code session ended: %v", err)
		deviceapi.Sleep(ctx, wait)
		wait = min(2*wait, 30*time.Second)
	}
}

// message is one frame from Cloud: a change notice, a lease with the account
// view, the confirmation of a renewal under an unchanged lease, a device's
// presence, a request to update now or to move to another account, or the
// confirmation of log records.
type message struct {
	Type       string            `json:"type"`
	ID         string            `json:"id"`      // of a request to update or move
	Key        string            `json:"key"`     // a move's one-time secret
	Queue      string            `json:"queue"`   // of confirmed log records
	Through    int64             `json:"through"` // the last place confirmed
	Seq        int64             `json:"seq"`
	TTLms      int64             `json:"ttl_ms"`
	Epoch      int64             `json:"epoch"`
	Revision   string            `json:"revision"`
	Messages   json.RawMessage   `json:"messages"`
	Target     json.RawMessage   `json:"target"`
	Sources    []json.RawMessage `json:"sources"`
	Hosts      []json.RawMessage `json:"hosts"`
	Machine    json.RawMessage   `json:"machine"`
	Account    json.RawMessage   `json:"account"`
	Devices    []ViewDevice      `json:"devices"`
	Approval   *Approval         `json:"approval"`
	Skills     *string           `json:"skills"` // the account's skills tag, on a lease and a renewal
	Memory     *string           `json:"memory"` // and its memory tag
	Read       *SkillsRead       `json:"read"`   // a changed that asks this machine to read files
	Import     json.RawMessage   `json:"import"` // a changed that gives it an import to check
	ViewDevice                   // of a presence frame
}

// session runs one Code presence: it renews every 20 seconds, at once when
// Cloud announces a change or Wait asks, and applies replies as they come. A
// renewal unanswered for 20 seconds ends the session, so a silently dead
// connection is replaced. Its lease ends with it. It returns only after its
// reader has stopped.
func (a *Authority) session(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	conn, err := a.dial(ctx)
	if err != nil {
		cancel()
		return err
	}
	conn.SetReadLimit(maxFrame)
	a.mu.Lock()
	a.set(true, nil, time.Time{}, 0)
	a.mu.Unlock()
	var (
		mu   sync.Mutex
		sent = map[int64]time.Time{} // renewals awaiting a reply
		seq  int64
		read = make(chan error, 1)
		done = make(chan struct{})
	)
	defer func() {
		cancel()
		conn.CloseNow()
		<-done
	}()
	go func() {
		defer close(done)
		read <- a.read(ctx, conn, &mu, sent)
	}()
	go a.upload(ctx, conn)
	periodic := time.NewTimer(0)
	defer periodic.Stop()
	var last, due time.Time // when a renewal was last sent; when periodic fires
	for {
		mu.Lock()
		left := renewal // until the oldest renewal goes unanswered; a later one never extends it
		for _, at := range sent {
			left = min(left, renewal-time.Since(at))
		}
		mu.Unlock()
		if left <= 0 {
			return errors.New("native: Code renewal unanswered")
		}
		select {
		case err := <-read:
			return err
		case <-time.After(left):
			continue
		case <-a.renew:
		case <-periodic.C:
		case <-a.waiting:
			mu.Lock()
			answered := len(sent) == 0
			mu.Unlock()
			if !answered {
				continue // its answer wakes every waiter
			}
			if next := last.Add(time.Second); time.Now().Before(next) { // admissions renew at most once a second
				if next.Before(due) {
					due = next
					periodic.Reset(time.Until(due))
				}
				continue
			}
		}
		mu.Lock()
		seq++
		sent[seq] = time.Now()
		mu.Unlock()
		a.mu.Lock()
		renew := map[string]any{"type": "renew", "seq": seq, "online": a.online, "core_version": a.version, "policies": a.policies, "services": a.services}
		a.mu.Unlock()
		if a.Messages != nil {
			if change := a.Messages.Consent(seq); change != nil {
				renew["message_consent"] = change
			}
		}
		if err := wsjson.Write(ctx, conn, renew); err != nil {
			return err
		}
		periodic.Reset(renewal)
		last = time.Now()
		due = last.Add(renewal)
	}
}

// upload sends the log over one presence: a frame at a
// time, from the first place Cloud has not confirmed, and again when Cloud
// leaves it unanswered for 30 seconds. A frame travels as the queue holds it:
// escaping its records again would grow it past its bound.
func (a *Authority) upload(ctx context.Context, conn *websocket.Conn) {
	var from int64   // where the frame awaiting its answer starts
	var at time.Time // when it was sent
	for {
		f, changed := a.log.Frame()
		if f != nil && (f.From != from || time.Since(at) >= logResend) {
			var frame bytes.Buffer
			enc := json.NewEncoder(&frame)
			enc.SetEscapeHTML(false)
			if enc.Encode(f) != nil || conn.Write(ctx, websocket.MessageText, frame.Bytes()) != nil {
				return
			}
			from, at = f.From, time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(logResend):
		}
	}
}

// read applies Cloud's frames until the connection fails. sent holds the
// renewals awaiting a reply, under mu.
func (a *Authority) read(ctx context.Context, conn *websocket.Conn, mu *sync.Mutex, sent map[int64]time.Time) error {
	for {
		var m message
		if err := wsjson.Read(ctx, conn, &m); err != nil {
			return err
		}
		a.mu.Lock()
		leased := a.leased
		// A presence of a device the view lists; the lease that adds another already holds its state.
		if i := slices.IndexFunc(a.devices, func(d ViewDevice) bool { return d.DeviceID == m.DeviceID }); m.Type == "presence" && i >= 0 {
			a.devices[i].State, a.devices[i].LastSeenAt, a.devices[i].CoreVersion = m.State, m.LastSeenAt, m.CoreVersion
			a.touch()
		}
		a.mu.Unlock()
		switch m.Type {
		case "changed":
			if m.Read != nil {
				// Sent to this machine alone, for files the person opens in the Console: nothing else changed.
				a.device.Skills(SkillsFrame{Read: m.Read})
				continue
			} else if m.Import != nil {
				// Sent to this machine alone, just before the changed of the same change, which is the one renewed for.
				if id := a.device.Skills(SkillsFrame{Import: m.Import}); id != "" {
					wsjson.Write(ctx, conn, map[string]string{"type": "taking", "id": id})
				}
				continue
			}
			a.RequestRenewal()
			a.device.Changed()
			continue
		case "presence":
			a.device.Skills(SkillsFrame{Presence: m.DeviceID})
			continue
		case "logged":
			a.log.Logged(m.Queue, m.Through)
			continue
		case "update":
			// Acted on at once or never: only while this computer is online under a
			// current lease, and confirmed only once the update started.
			if updateID.MatchString(m.ID) && a.device.Admission() == nil && a.Current() != nil && a.device.Update() {
				wsjson.Write(ctx, conn, map[string]string{"type": "updating", "id": m.ID})
			}
			continue
		case "move":
			// As an update: at once or never, and confirmed only once the move started.
			if updateID.MatchString(m.ID) && moveSecret.MatchString(m.Key) && a.device.Admission() == nil && a.Current() != nil && a.device.Move(m.Key) {
				wsjson.Write(ctx, conn, map[string]string{"type": "moving", "id": m.ID})
			}
			continue
		}
		// A lease lists the view's devices; a renewal is confirmed only under a lease of this session.
		if m.TTLms < 1 || !(m.Type == "lease" && m.Epoch >= 1 && m.Revision != "" && m.Devices != nil || m.Type == "renewed" && leased) {
			return fmt.Errorf("native: unexpected Code frame %q", m.Type)
		}
		mu.Lock()
		start, ok := sent[m.Seq]
		for s := range sent {
			if s <= m.Seq {
				delete(sent, s) // an older reply arriving later never applies
			}
		}
		mu.Unlock()
		if !ok {
			continue
		}
		ttl := min(time.Duration(m.TTLms)*time.Millisecond, maxLease)
		if m.Type == "renewed" { // the lease held runs on from this renewal: nothing to apply or acknowledge
			a.mu.Lock()
			a.set(true, a.lease, start, ttl)
			a.mu.Unlock()
			if a.Messages != nil {
				a.Messages.Renew(m.Seq, start.Add(ttl))
			}
			a.device.Skills(SkillsFrame{Lease: true, Tag: m.Skills, Memory: m.Memory})
			continue
		}
		l, err := m.lease()
		if err != nil {
			return err
		}
		if a.Messages != nil {
			account := m.Account
			if l.Target == nil {
				account = nil
			}
			a.Messages.Prepare(m.Seq, m.Messages, account)
		}
		if a.apply(l, m, start, ttl) { // acknowledged only after it closed what it must
			go a.acknowledge(ctx, conn, l)
		}
		if a.Messages != nil {
			a.Messages.Renew(m.Seq, start.Add(ttl))
		}
		if !leased { // a session's first lease: changes made while none was open went unannounced
			a.device.Changed()
		}
		a.device.Skills(SkillsFrame{Lease: true, Tag: m.Skills, Memory: m.Memory, First: !leased})
	}
}

// acknowledge tells Cloud that l was applied, with the device's check of its
// folders. That check may outlast a renewal, so it runs beside the reader: one
// at a time, and a lease that another replaced meanwhile is neither checked nor
// acknowledged. A failed write shows in the reader.
func (a *Authority) acknowledge(ctx context.Context, conn *websocket.Conn, l Lease) {
	key := leaseVersion{l.Epoch, l.Revision}
	applied := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.applied == key
	}
	a.checking.Lock()
	defer a.checking.Unlock()
	if !applied() {
		return
	}
	if folders := a.device.Folders(l); applied() {
		wsjson.Write(ctx, conn, map[string]any{"type": "applied", "revision": l.Revision, "folders": folders})
	}
}

// dial opens a Code presence with a fresh signed proof, within one renewal
// interval. Cloud answers an om of another Code protocol 426.
func (a *Authority) dial(ctx context.Context) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, renewal)
	defer cancel()
	path := a.api.Path("code")
	h, err := a.api.Proof(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	h.Set("X-OM-Protocol", "4") // Cloud refuses any other Code protocol
	if a.Messages != nil {
		h.Set("X-OM-Messages", "1")
	}
	conn, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(a.api.Origin, "http")+path, &websocket.DialOptions{HTTPClient: a.api.HTTP, HTTPHeader: h})
	if err != nil && res != nil && res.StatusCode == http.StatusUpgradeRequired {
		err = errUpdateRequired
	}
	return conn, err
}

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
