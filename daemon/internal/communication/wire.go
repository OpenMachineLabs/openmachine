package communication

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net"
	"regexp"
	"time"

	"github.com/OpenMachineLabs/openmachine/connector"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

var messageID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type messageFrame struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ID       string `json:"id"`
	Team     string `json:"team,omitempty"`
	From     string `json:"from_version,omitempty"`
	ToGrant  string `json:"to_version,omitempty"`
	To       string `json:"to,omitempty"`
	Return   string `json:"return,omitempty"`
	Work     string `json:"work,omitempty"`
	Blocker  string `json:"blocker,omitempty"`
	Revision string `json:"revision,omitempty"`
	Parent   string `json:"parent,omitempty"`
	Text     string `json:"text,omitempty"`
	Status   string `json:"status,omitempty"`
}

func frame(kind, id string) messageFrame { return messageFrame{V: 1, Type: kind, ID: id} }

func readFrame(r *bufio.Reader) messageFrame {
	b, err := r.ReadSlice('\n')
	var f messageFrame
	if err != nil || jsonv2.Unmarshal(b, &f, jsonv2.RejectUnknownMembers(true)) != nil || f.V != 1 || !messageID.MatchString(f.ID) {
		return messageFrame{}
	}
	return f
}

type devicePair struct{ team, device string }
type receipt struct {
	devicePair
	id string
}

// One exchange owns one stream. Reads wait without holding the service lock.
// Its deadline covers a silent peer even if neither chat makes another call.
type exchange struct {
	m *Service
	link
	c          net.Conn
	a          *chat
	id, notice string
	until      time.Time
	task       *discussion
	back       *route // the sender's return address, active only after body release
	fetching   bool
	cancel     context.CancelFunc
}

func (x *exchange) close() {
	if !x.m.streams[x] {
		return
	}
	delete(x.m.streams, x)
	if x.cancel != nil {
		x.cancel()
	}
	if x.c != nil {
		x.c.Close()
	}
	if x.a != nil && x.a.slot == x {
		x.a.slot = nil
		if x.fetching {
			x.a.write(agentResult{Status: "closed"})
		}
	}
}

func (x *exchange) active() bool {
	return x.m.streams[x] && (x.task == nil || !x.task.closed && !expired(x.task.until)) && !expired(x.until) && x.m.current() && x.m.clients[x.a] && x.m.valid(x.link)
}

func (x *exchange) write(f messageFrame) bool {
	x.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return json.NewEncoder(x.c).Encode(f) == nil
}

func (x *exchange) wait(until time.Time) {
	x.until = minTime(until, x.task.until)
	x.c.SetReadDeadline(x.until)
}

func (m *Service) Serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		if !m.current() || len(m.streams) >= maxStreams {
			m.mu.Unlock()
			c.Close()
			continue
		}
		x := &exchange{m: m, c: c}
		m.streams[x] = true
		m.mu.Unlock()
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		go x.receive(c.(*connector.Conn).Peer().NodeKey)
	}
}

func (x *exchange) receive(node string) {
	m := x.m
	rd := bufio.NewReaderSize(x.c, maxFrame)
	offer := readFrame(rd)
	m.mu.Lock()
	defer m.mu.Unlock()
	defer x.close()
	m.prune()
	if offer.Type == "lookup" {
		x.answerLookup(node, offer)
		return
	}
	r := m.routes[offer.To]
	if !x.admit(node, offer, r) {
		if offer.ID != "" {
			x.write(frame("refused", offer.ID))
		}
		return
	}
	x.wait(minTime(time.Now().Add(30*time.Minute), r.until))
	if !x.write(frame("pending", x.id)) || !x.a.write(agentResult{Event: true, Status: "notice", Notice: x.notice}) {
		return
	}
	m.mu.Unlock()
	body := readFrame(rd)
	m.mu.Lock()
	want := frame("body", x.id)
	want.Text = body.Text
	if !x.active() || !x.fetching || len(body.Text) == 0 || len(body.Text) > maxText || body != want {
		if x.active() && x.write(frame("refused", x.id)) && !x.fetching && r.parent != "" {
			m.routes[offer.To] = r
		}
		return
	}
	result := agentResult{Status: "ok", ID: x.id, Team: x.team, Member: x.peer.Member, Device: x.peer.Device, Name: x.peer.Name, Text: body.Text}
	if offer.Revision != "" {
		x.task.work = offer.Revision
	}
	if offer.Return != "" {
		if len(m.routes) >= maxRoutes {
			x.write(frame("refused", x.id))
			return
		}
		idle := r.idle + 1
		if offer.Revision != "" {
			idle = 1
		}
		// r.work is the last version actually communicated by the publisher.
		// A newer publication while waiting must still count on its next reply.
		result.Reply = m.put(&route{link: x.link, owner: x.a, remote: offer.Return, parent: x.id, turn: r.turn + 1, task: x.task, work: r.work, idle: idle})
		x.task.reply = result.Reply
	}
	if !x.a.write(result) {
		return
	}
	x.fetching = false
	if offer.Parent != "" {
		r.answered = true
		x.a.write(agentResult{Event: true, ID: offer.Parent, Status: "answered"})
	}
	answer := frame("result", x.id)
	answer.Status = "handed"
	x.write(answer)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (x *exchange) admit(node string, f messageFrame, r *route) bool {
	m := x.m
	l, ok := m.peer(node, f)
	if !ok || !m.streams[x] || f.Type != "offer" || f.Text != "" || f.Status != "" || r == nil || r.remote != "" || r.reserved || r.owner.slot != nil ||
		r.team != f.Team || r.grant != f.ToGrant || r.parent != f.Parent ||
		(r.turn < discussionLimit && !messageID.MatchString(f.Return)) || (r.turn == discussionLimit && f.Return != "") {
		return false
	}
	pair := devicePair{f.Team, l.peer.Device}
	id := receipt{pair, f.ID}
	if _, ok := m.receipts[id]; ok || len(m.receipts) >= maxReceipts || len(m.wakes[pair]) >= 6 {
		return false
	}
	if r.task == nil {
		key := problem{f.Team, f.Blocker}
		if f.Work != r.work || f.Blocker != r.blocker || f.Revision != "" || m.tasks[key] != nil || len(m.tasks) >= maxRoutes {
			return false
		}
		x.task = &discussion{link: l, owner: r.owner, work: r.work, until: r.until}
		m.tasks[key] = x.task
	} else {
		if f.Work != "" || f.Blocker != "" || l.peer.Device != r.peer.Device ||
			(f.Revision == "" && r.idle >= stallLimit) ||
			(f.Revision != "" && (!r.task.requester || !messageID.MatchString(f.Revision) || f.Revision == r.task.work)) {
			return false
		}
		x.task = r.task
	}
	x.link = l
	m.receipts[id] = r.until
	m.wakes[pair] = append(m.wakes[pair], time.Now())
	if r.parent != "" {
		delete(m.routes, f.To)
	}
	x.id, x.a, x.notice = f.ID, r.owner, state.RandomHex(16)
	x.a.slot = x
	return true
}

func (x *exchange) fetch() {
	x.fetching = true
	x.wait(minTime(x.until, time.Now().Add(10*time.Second)))
	if !x.write(frame("fetch", x.id)) {
		x.close()
	}
}

// send replies to the local caller at pending, not when the peer next runs.
// Once a body write is possible, only a definitive refusal proves non-delivery.
func (x *exchange) send(ctx context.Context, f messageFrame, text, handle string, reply *route) {
	m := x.m
	c, err := m.machine.DialMessage(ctx, x.peer.Node)
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := false
	offered := false
	status := "not_sent"
	defer func() {
		if reply != nil {
			if !offered {
				reply.reserved = false
			}
			if reply.reserved {
				delete(m.routes, handle)
			}
		}
		if status == "not_sent" {
			delete(m.routes, f.Return)
			if reply == nil {
				x.task.closed = true
			}
		}
		if x.back == nil || !x.back.answered {
			x.a.write(agentResult{Status: status, ID: x.id, Event: pending})
		}
		x.close()
	}()
	if err != nil {
		return
	}
	if !x.active() {
		c.Close()
		return
	}
	x.c = c
	c.SetReadDeadline(x.until)
	offered = true
	if !x.write(f) {
		return
	}
	rd := bufio.NewReaderSize(c, maxFrame)
	m.mu.Unlock()
	got := readFrame(rd)
	m.mu.Lock()
	if got == frame("refused", f.ID) && reply != nil {
		reply.reserved = false
	}
	if got != frame("pending", f.ID) || !x.active() {
		return
	}
	if !x.a.write(agentResult{Status: "pending", ID: x.id}) {
		return
	}
	pending = true
	x.wait(time.Now().Add(30 * time.Minute))
	m.mu.Unlock()
	got = readFrame(rd)
	m.mu.Lock()
	if got == frame("refused", x.id) && reply != nil {
		reply.reserved = false
	}
	if got != frame("fetch", x.id) || !x.active() {
		return
	}
	if x.back != nil {
		x.back.reserved = false
	}
	body := frame("body", x.id)
	body.Text = text
	x.wait(time.Now().Add(10 * time.Second))
	status = "unknown"
	if !x.write(body) {
		return
	}
	m.mu.Unlock()
	got = readFrame(rd)
	m.mu.Lock()
	if got == frame("refused", x.id) {
		status = "not_sent"
	}
	ack := frame("result", x.id)
	ack.Status = "handed"
	if got == ack {
		status = "handed"
	}
}
