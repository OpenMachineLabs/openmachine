package daemon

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
	V       int    `json:"v"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	Team    string `json:"team,omitempty"`
	From    string `json:"from_version,omitempty"`
	ToGrant string `json:"to_version,omitempty"`
	To      string `json:"to,omitempty"`
	Return  string `json:"return,omitempty"`
	Work    string `json:"work,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Text    string `json:"text,omitempty"`
	Status  string `json:"status,omitempty"`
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
	m *messages
	link
	c          net.Conn
	a          *chat
	id, notice string
	until      time.Time
	back       *messageRoute // the sender's return address, active only after body release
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
			x.a.write(AgentResult{Status: "closed"})
		}
	}
}

func (x *exchange) active() bool {
	return x.m.streams[x] && !expired(x.until) && x.m.current() && x.m.clients[x.a] && x.m.valid(x.link)
}

func (x *exchange) write(f messageFrame) bool {
	x.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return json.NewEncoder(x.c).Encode(f) == nil
}

func (x *exchange) wait(until time.Time) {
	x.until = until
	x.c.SetReadDeadline(until)
}

func (m *messages) serve(ln net.Listener) {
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
	r := m.routes[offer.To]
	if !x.admit(node, offer, r) {
		if offer.ID != "" {
			x.write(frame("refused", offer.ID))
		}
		return
	}
	x.wait(minTime(time.Now().Add(30*time.Minute), r.until))
	if !x.write(frame("pending", x.id)) || !x.a.write(AgentResult{Event: true, Status: "notice", Notice: x.notice}) {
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
	result := AgentResult{Status: "ok", ID: x.id, Team: x.team, Member: x.peer.Member, Device: x.peer.Device, Name: x.peer.Name, Text: body.Text}
	if offer.Return != "" {
		if len(m.routes) >= maxRoutes {
			x.write(frame("refused", x.id))
			return
		}
		result.Reply = m.put(&messageRoute{link: x.link, owner: x.a, remote: offer.Return, parent: x.id, turn: r.turn + 1})
	}
	if !x.a.write(result) {
		return
	}
	x.fetching = false
	if offer.Parent != "" {
		r.answered = true
		x.a.write(AgentResult{Event: true, ID: offer.Parent, Status: "answered"})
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

func (x *exchange) admit(node string, f messageFrame, r *messageRoute) bool {
	m := x.m
	if !m.streams[x] || !m.live() || f.Type != "offer" || f.Text != "" || f.Status != "" || r == nil || r.remote != "" || r.reserved || r.owner.slot != nil ||
		r.team != f.Team || r.grant != f.ToGrant || f.Work != r.work || f.Parent != r.parent ||
		(r.turn < discussionLimit && !messageID.MatchString(f.Return)) || (r.turn == discussionLimit && f.Return != "") {
		return false
	}
	x.link = r.link
	if r.work != "" {
		for _, p := range m.teams[f.Team].Peers {
			if p.Node == node {
				x.peer = p
				break
			}
		}
	}
	if x.peer.Node != node || x.peer.Device == "" || x.peer.Grant != f.From || x.peer.Device == m.d.id.DeviceID {
		return false
	}
	pair := devicePair{f.Team, x.peer.Device}
	id := receipt{pair, f.ID}
	if _, ok := m.receipts[id]; ok || len(m.receipts) >= maxReceipts || len(m.wakes[pair]) >= 6 {
		return false
	}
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
func (x *exchange) send(ctx context.Context, f messageFrame, text, handle string, reply *messageRoute) {
	m := x.m
	c, err := m.d.dialPeer(ctx, "message peer", x.peer.Node, messagePort)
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
		}
		if x.back == nil || !x.back.answered {
			x.a.write(AgentResult{Status: status, ID: x.id, Event: pending})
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
	if !x.a.write(AgentResult{Status: "pending", ID: x.id}) {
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
