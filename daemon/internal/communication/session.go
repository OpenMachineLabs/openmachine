package communication

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

const (
	maxRoutes       = 1024
	maxStreams      = 128
	maxReceipts     = 8192
	maxText         = 8 << 10
	maxFrame        = 64 << 10
	discussionLimit = 24
	stallLimit      = 4 // two round trips without a new publication
)

type agentRequest struct {
	Op      string `json:"op"`
	Team    string `json:"team,omitempty"`
	Work    string `json:"work,omitempty"`
	Blocker string `json:"blocker,omitempty"`
	Text    string `json:"text,omitempty"`
	Reply   string `json:"reply,omitempty"`
	Notice  string `json:"notice,omitempty"`
}

type agentResult struct {
	Status string `json:"status"`
	Event  bool   `json:"event,omitempty"`
	ID     string `json:"id,omitempty"`
	Team   string `json:"team,omitempty"`
	Member string `json:"member,omitempty"`
	Name   string `json:"name,omitempty"`
	Device string `json:"device,omitempty"`
	Reply  string `json:"reply,omitempty"`
	Text   string `json:"text,omitempty"`
	Notice string `json:"notice,omitempty"`
}

// The socket, never an ID supplied by a model, owns one client activation.
type chat struct {
	c    net.Conn
	slot *exchange
}

func (a *chat) write(r agentResult) bool {
	a.c.SetWriteDeadline(time.Now().Add(time.Second))
	if json.NewEncoder(a.c).Encode(r) != nil {
		a.c.Close()
		return false
	}
	return true
}

func (m *Service) Agent(c net.Conn, r *bufio.Reader) {
	a := &chat{c: c}
	m.mu.Lock()
	if m.disabled || len(m.clients) >= maxRoutes {
		m.mu.Unlock()
		return
	}
	m.clients[a] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.clients, a)
		m.prune()
		m.mu.Unlock()
	}()
	c.SetDeadline(time.Time{})
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		var q agentRequest
		if jsonv2.Unmarshal(scan.Bytes(), &q, jsonv2.RejectUnknownMembers(true)) != nil {
			return
		}
		m.mu.Lock()
		m.request(a, q)
		m.mu.Unlock()
	}
}

type link struct {
	team  string
	grant string    // local
	peer  peerGrant // empty for a published origin
}

func (m *Service) valid(l link) bool {
	t := m.teams[l.team]
	if t.Grant != l.grant || !m.enabled(t) {
		return false
	}
	if l.peer.Device == "" {
		return true
	}
	for _, p := range t.Peers {
		if p.Device == l.peer.Device && p.Node == l.peer.Node && p.Member == l.peer.Member && p.Grant == l.peer.Grant {
			return true
		}
	}
	return false
}

// Only a publication by a verified live client creates an origin. Subsequent
// turns use single-use return routes bound to the same two chat instances.
type route struct {
	link
	owner              *chat
	until              time.Time
	work, blocker      string
	parent, remote     string
	task               *discussion
	turn, idle         int
	reserved, answered bool
}

func (m *Service) put(r *route) string {
	id := state.RandomHex(16)
	if r.task != nil {
		r.until = r.task.until
	} else {
		r.until = time.Now().Add(24 * time.Hour)
	}
	m.routes[id] = r
	return id
}

// One budget per blocker, including revised artifacts and repeated checks.
// Closed entries remain until expiry to prevent a fresh automatic conversation.
type problem struct{ team, blocker string }
type discussion struct {
	link
	owner             *chat
	until             time.Time
	work, reply       string
	requester, closed bool
}

func (m *Service) prune() {
	for k, t := range m.tasks {
		if expired(t.until) {
			delete(m.tasks, k)
		} else if !m.clients[t.owner] || !m.valid(t.link) {
			t.closed, t.owner = true, nil
		}
	}
	for id, r := range m.routes {
		if expired(r.until) || !m.valid(r.link) || r.task != nil && r.task.closed {
			delete(m.routes, id)
		} else if r.task == nil && !m.clients[r.owner] {
			// An ended or conflicting publication cannot be claimed by a
			// successor. Retain only a negative answer until expiry.
			r.owner, r.reserved = nil, true
		}
	}
	for x := range m.streams {
		if x.a != nil && (!m.clients[x.a] || !m.valid(x.link) || expired(x.until) || x.task != nil && x.task.closed) {
			x.close()
		}
	}
	for k, end := range m.receipts {
		if expired(end) {
			delete(m.receipts, k)
		}
	}
	for k, ws := range m.wakes {
		for len(ws) > 0 && time.Since(ws[0]) >= time.Minute {
			ws = ws[1:]
		}
		if len(ws) == 0 {
			delete(m.wakes, k)
		} else {
			m.wakes[k] = ws
		}
	}
}

func (m *Service) request(a *chat, q agentRequest) {
	m.prune()
	if q.Op == "take" {
		if x := a.slot; x != nil && x.notice == q.Notice && !x.fetching && x.active() {
			x.fetch()
			return
		}
		a.write(agentResult{Status: "closed"})
		return
	}
	if !m.live() {
		a.write(agentResult{Status: "unavailable"})
		return
	}
	if q.Op == "send" {
		r := m.routes[q.Reply]
		if r == nil || r.owner != a || r.remote == "" || r.reserved || q.Team != "" || q.Work != "" || q.Blocker != "" {
			a.write(agentResult{Status: "needs_context"})
			return
		}
		m.send(q, r, r.remote)
		return
	}
	t := m.teams[q.Team]
	if !m.enabled(t) || !messageID.MatchString(q.Work) || !messageID.MatchString(q.Blocker) {
		a.write(agentResult{Status: "needs_context"})
		return
	}
	status := "needs_context"
	key := problem{q.Team, q.Blocker}
	task := m.tasks[key]
	switch q.Op {
	case "publish":
		status = m.publish(a, t, q, task)
	case "ask":
		if len(q.Text) == 0 || len(q.Text) > maxText {
			a.write(agentResult{Status: "not_sent"})
			return
		}
		if task == nil {
			m.discover(a, t, q, key)
			return
		}
		status = "active"
		if task.closed || task.owner != a || !task.requester {
			status = "paused"
		}
	case "verified":
		if task != nil && !task.closed && task.requester && task.owner == a && task.work == q.Work {
			task.closed = true
			m.prune()
			status = "verified"
		}
	}
	// A revised publication or a failed check of that revision is itself
	// the reply. Consume the same one-use handle as a manual clarification.
	if task != nil && !task.closed && task.owner == a && task.work == q.Work && len(q.Text) > 0 &&
		(task.requester && status == "active" || !task.requester && status == "ok") {
		if r := m.routes[task.reply]; r != nil && !r.reserved && r.work != q.Work {
			q.Reply = task.reply
			m.send(q, r, r.remote)
			return
		}
	}
	a.write(agentResult{Status: status})
}

func (m *Service) send(q agentRequest, r *route, to string) {
	if len(q.Text) == 0 || len(q.Text) > maxText || len(m.streams) >= maxStreams || len(m.routes) >= maxRoutes {
		if r.parent == "" {
			r.task.closed = true
		}
		r.owner.write(agentResult{Status: "not_sent"})
		return
	}
	msg := frame("offer", state.RandomHex(16))
	msg.Team, msg.From, msg.ToGrant, msg.To = r.team, r.grant, r.peer.Grant, to
	idle := r.idle
	var reservation *route
	if r.parent == "" {
		msg.Work, msg.Blocker = q.Work, q.Blocker
	} else {
		if !r.task.requester && r.task.work != r.work {
			msg.Revision = r.task.work
			idle = 0
		} else if idle >= stallLimit {
			r.owner.write(agentResult{Status: "paused"})
			return
		}
		reservation = r
		r.reserved = true
		r.task.reply = "" // never automatically retry an attempted reply
		msg.Parent = r.parent
	}
	x := &exchange{m: m, link: r.link, a: r.owner, task: r.task, id: msg.ID, until: minTime(r.task.until, time.Now().Add(10*time.Second))}
	if r.turn < discussionLimit {
		work := r.task.work
		if q.Op == "send" && r.task.requester {
			work = r.work // asking for clarification did not report a failed check
		}
		x.back = &route{link: r.link, owner: r.owner, parent: msg.ID, task: r.task, turn: r.turn + 1, idle: idle + 1, work: work, reserved: true}
		msg.Return = m.put(x.back)
	}
	m.streams[x] = true
	ctx, cancel := context.WithDeadline(context.Background(), x.until)
	x.cancel = cancel
	go x.send(ctx, msg, q.Text, q.Reply, reservation)
}
