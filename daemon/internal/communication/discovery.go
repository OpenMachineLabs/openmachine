package communication

import (
	"bufio"
	"context"
	"slices"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// An empty ID is a definite miss. Conflicting publications never resolve,
// even if one of the sessions disconnects after reporting the conflict.
func (m *Service) origin(team, work string) (string, bool) {
	for id, r := range m.routes {
		if r.task == nil && r.team == team && r.work == work {
			return id, !r.reserved
		}
	}
	return "", true
}

func (m *Service) publish(a *chat, t teamGrant, q agentRequest, task *discussion) string {
	if id, ok := m.origin(t.Team, q.Work); id != "" {
		r := m.routes[id]
		if !ok || r.owner != a || r.blocker != q.Blocker {
			r.reserved = true
			return "needs_context"
		}
		return "ok" // replaying the same event cannot extend a budget
	}
	if len(m.routes) >= maxRoutes {
		return "unavailable"
	}
	// Never redirect a check of an obsolete release to a newer one.
	for _, r := range m.routes {
		if r.task == nil && r.team == t.Team && r.owner == a && r.blocker == q.Blocker {
			r.reserved = true
		}
	}
	m.put(&route{link: link{team: t.Team, grant: t.Grant}, owner: a, work: q.Work, blocker: q.Blocker, turn: 1})
	if task != nil && task.owner == a && !task.requester && !task.closed {
		task.work = q.Work
		if task.reply == "" {
			return "waiting"
		}
	}
	return "ok"
}

type match struct {
	peer peerGrant
	id   string
	ok   bool
}

// Query only the opted-in team's daemons. No model receives the lookup.
// A partial view cannot distinguish a unique match from an ambiguous one.
func (m *Service) discover(a *chat, t teamGrant, q agentRequest, key problem) {
	local, ok := m.origin(t.Team, q.Work)
	if !ok || local != "" || len(t.Peers) == 0 || len(m.tasks) >= maxRoutes || len(m.streams)+len(t.Peers) > maxStreams {
		a.write(agentResult{Status: "needs_context"})
		return
	}
	task := &discussion{link: link{team: t.Team, grant: t.Grant}, owner: a, work: q.Work, requester: true, until: time.Now().Add(24 * time.Hour)}
	m.tasks[key] = task
	deadline := time.Now().Add(10 * time.Second)
	results := make(chan match, len(t.Peers))
	for _, peer := range t.Peers {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		x := &exchange{m: m, link: link{t.Team, t.Grant, peer}, a: a, task: task, id: state.RandomHex(16), until: deadline, cancel: cancel}
		m.streams[x] = true
		go func() { results <- x.lookup(ctx, q.Work) }()
	}
	go func() {
		var found match
		valid := true
		for range t.Peers {
			hit := <-results
			if !hit.ok || hit.id != "" && found.id != "" {
				valid = false
			}
			if hit.id != "" {
				found = hit
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		current := m.teams[t.Team]
		local, ok := m.origin(t.Team, q.Work)
		if !valid || !ok || local != "" || found.id == "" || !m.clients[a] || task.closed || !m.live() || expired(deadline) ||
			current.Grant != t.Grant || !m.enabled(current) || !slices.Equal(t.Peers, current.Peers) {
			if m.tasks[key] == task && !task.closed {
				delete(m.tasks, key)
			}
			a.write(agentResult{Status: "needs_context"})
			return
		}
		task.peer = found.peer
		m.send(q, &route{link: task.link, owner: a, task: task, turn: 1}, found.id)
	}()
}

func (x *exchange) lookup(ctx context.Context, work string) match {
	c, err := x.m.machine.DialMessage(ctx, x.peer.Node)
	x.m.mu.Lock()
	defer x.m.mu.Unlock()
	defer x.close()
	if err != nil {
		return match{}
	}
	if !x.active() {
		c.Close()
		return match{}
	}
	x.c = c
	c.SetReadDeadline(x.until)
	q := frame("lookup", x.id)
	q.Team, q.From, q.ToGrant, q.Work = x.team, x.grant, x.peer.Grant, work
	if !x.write(q) {
		return match{}
	}
	x.m.mu.Unlock()
	answer := readFrame(bufio.NewReaderSize(c, maxFrame))
	x.m.mu.Lock()
	want := frame("match", x.id)
	want.To = answer.To
	return match{x.peer, answer.To, x.active() && answer == want && (answer.To == "" || messageID.MatchString(answer.To))}
}

func (m *Service) peer(node string, f messageFrame) (link, bool) {
	t := m.teams[f.Team]
	if m.live() && m.enabled(t) && t.Grant == f.ToGrant {
		for _, p := range t.Peers {
			if p.Device != m.device && p.Node == node && p.Grant == f.From {
				return link{t.Team, t.Grant, p}, true
			}
		}
	}
	return link{}, false
}

func (x *exchange) answerLookup(node string, f messageFrame) {
	req := frame("lookup", f.ID)
	req.Team, req.From, req.ToGrant, req.Work = f.Team, f.From, f.ToGrant, f.Work
	if _, ok := x.m.peer(node, f); !ok || !x.m.streams[x] || req != f || !messageID.MatchString(f.Work) {
		return
	}
	if id, ok := x.m.origin(f.Team, f.Work); ok {
		reply := frame("match", f.ID)
		reply.To = id
		x.write(reply)
	}
}
