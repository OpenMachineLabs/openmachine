package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

const (
	maxRoutes       = 1024
	maxStreams      = 128
	maxReceipts     = 8192
	maxText         = 8 << 10
	maxFrame        = 64 << 10
	discussionLimit = 6
)

// MessageContact goes in the private handoff. The route is just an address.
type MessageContact struct {
	V      int    `json:"v"`
	Team   string `json:"team"`
	Member string `json:"member"`
	Device string `json:"device"`
	Route  string `json:"route"`
}

type AgentRequest struct {
	Op      string          `json:"op"`
	Team    string          `json:"team,omitempty"`
	Work    string          `json:"work,omitempty"`
	Member  string          `json:"member,omitempty"`
	Text    string          `json:"text,omitempty"`
	Reply   string          `json:"reply,omitempty"`
	Notice  string          `json:"notice,omitempty"`
	Contact *MessageContact `json:"contact,omitempty"`
}

type AgentResult struct {
	Status  string          `json:"status"`
	Event   bool            `json:"event,omitempty"`
	ID      string          `json:"id,omitempty"`
	Team    string          `json:"team,omitempty"`
	Member  string          `json:"member,omitempty"`
	Name    string          `json:"name,omitempty"`
	Device  string          `json:"device,omitempty"`
	Reply   string          `json:"reply,omitempty"`
	Text    string          `json:"text,omitempty"`
	Notice  string          `json:"notice,omitempty"`
	Contact *MessageContact `json:"contact,omitempty"`
}

// The socket, never an ID supplied by a model, owns one client activation.
type chat struct {
	c    net.Conn
	slot *exchange
}

func (a *chat) write(r AgentResult) bool {
	a.c.SetWriteDeadline(time.Now().Add(time.Second))
	if json.NewEncoder(a.c).Encode(r) != nil {
		a.c.Close()
		return false
	}
	return true
}

func (m *messages) agent(c net.Conn, r *bufio.Reader) {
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
		var q AgentRequest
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
	grant string      // local
	peer  messagePeer // empty until a contact gets an offer
}

func (m *messages) valid(l link) bool {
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

// One of a published work address, a return address (parent), or its
// local, single-use reply handle (parent + remote). All die with the chat.
type messageRoute struct {
	link
	owner                *chat
	until                time.Time
	work, parent, remote string
	turn                 int
	reserved, answered   bool
}

func (m *messages) put(r *messageRoute) string {
	id := state.RandomHex(16)
	r.until = time.Now().Add(24 * time.Hour)
	m.routes[id] = r
	return id
}

func (m *messages) prune() {
	for id, r := range m.routes {
		if !m.clients[r.owner] || expired(r.until) || !m.valid(r.link) {
			delete(m.routes, id)
		}
	}
	for x := range m.streams {
		if x.a != nil && (!m.clients[x.a] || !m.valid(x.link) || expired(x.until)) {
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

func (m *messages) offline() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.streams) > 0 || m.nodes.Load() != nil && len(*m.nodes.Load()) != 0 {
		m.closeStreams()
		m.refreshNodes()
	}
}

func (m *messages) request(a *chat, q AgentRequest) {
	m.prune()
	if q.Op == "take" {
		if x := a.slot; x != nil && x.notice == q.Notice && !x.fetching && x.active() {
			x.fetch()
			return
		}
		a.write(AgentResult{Status: "closed"})
		return
	}
	if !m.live() {
		a.write(AgentResult{Status: "unavailable"})
		return
	}
	switch q.Op {
	case "contact":
		t := m.teams[q.Team]
		if !m.enabled(t) || !messageID.MatchString(q.Work) || len(m.routes) >= maxRoutes {
			break
		}
		id := m.put(&messageRoute{link: link{team: t.Team, grant: t.Grant}, owner: a, work: q.Work, turn: 1})
		a.write(AgentResult{Status: "ok", Contact: &MessageContact{1, t.Team, t.Member, m.d.id.DeviceID, id}})
		return
	case "send":
		l, to, turn, reservation := m.destination(a, q)
		if turn == 0 {
			a.write(AgentResult{Status: "needs_context"})
			return
		}
		if len(q.Text) == 0 || len(q.Text) > maxText || len(m.streams) >= maxStreams || len(m.routes) >= maxRoutes {
			a.write(AgentResult{Status: "not_sent"})
			return
		}
		msg := frame("offer", state.RandomHex(16))
		msg.Team, msg.From, msg.ToGrant, msg.To = l.team, l.grant, l.peer.Grant, to
		msg.Work = q.Work
		if reservation != nil {
			reservation.reserved = true
			msg.Parent = reservation.parent
		}
		x := &exchange{m: m, link: l, a: a, id: msg.ID, until: time.Now().Add(10 * time.Second)}
		if turn < discussionLimit {
			x.back = &messageRoute{link: l, owner: a, parent: msg.ID, turn: turn + 1, reserved: true}
			msg.Return = m.put(x.back)
		}
		m.streams[x] = true
		ctx, cancel := context.WithDeadline(context.Background(), x.until)
		x.cancel = cancel
		go x.send(ctx, msg, q.Text, q.Reply, reservation)
		return
	}
	a.write(AgentResult{Status: "unavailable"})
}

func (m *messages) destination(a *chat, q AgentRequest) (link, string, int, *messageRoute) {
	c := q.Contact
	if q.Reply != "" {
		r := m.routes[q.Reply]
		if c == nil && q.Work == "" && q.Member == "" && q.Team == "" && r != nil && r.owner == a && r.remote != "" && !r.reserved {
			return r.link, r.remote, r.turn, r
		}
	} else if c != nil && c.V == 1 && (q.Team == "" || q.Team == c.Team) && messageID.MatchString(q.Work) && messageID.MatchString(c.Route) {
		t := m.teams[c.Team]
		if m.enabled(t) && q.Member != "" {
			var dest messagePeer
			for _, peer := range t.Peers {
				if q.Member != c.Member && strings.EqualFold(strings.TrimPrefix(q.Member, "@"), peer.Name) && peer.Member != c.Member {
					return link{}, "", 0, nil
				}
				if peer.Device == c.Device && peer.Member == c.Member && (q.Member == c.Member || strings.EqualFold(strings.TrimPrefix(q.Member, "@"), peer.Name)) {
					dest = peer
				}
			}
			if dest.Device != "" {
				return link{t.Team, t.Grant, dest}, c.Route, 1, nil
			}
		}
	}
	return link{}, "", 0, nil
}
