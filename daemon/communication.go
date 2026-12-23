package daemon

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
)

const (
	messagePort = 47191
	consentFile = "communication.json"
)

type messagePeer struct {
	Member string `json:"member"`
	Name   string `json:"name"`
	Device string `json:"device"`
	Node   string `json:"node_key"`
	Grant  string `json:"grant"`
}

type messageTeam struct {
	Team       string        `json:"team"`
	Name       string        `json:"name"`
	Member     string        `json:"member"`
	Membership string        `json:"membership"`
	Enabled    bool          `json:"enabled"`
	Version    int64         `json:"version"`
	Grant      string        `json:"grant"`
	Peers      []messagePeer `json:"peers"`
}

// Only confirmed choices and revocations awaiting acknowledgment survive a
// restart. No message, address, peer directory or client identifier does.
type choice struct {
	Name       string `json:"name"`
	Membership string `json:"membership"`
	Grant      string `json:"grant"`
	On         bool   `json:"on"` // false is a pending off, distinct from no entry
}
type preferences struct {
	Owner string            `json:"owner"`
	Teams map[string]choice `json:"teams"`
}

type change struct {
	access.Consent
	seq  int64
	done chan bool // only an interactive enable waits
}

// messages owns the optional service on the same node. Its lock orders
// invalidation against slot reservation, wake and the two body handoffs.
type messages struct {
	d                              *daemon
	nodes                          atomic.Pointer[map[string]bool]
	mu                             sync.Mutex
	disabled, negotiated, applying bool
	until                          time.Time
	timer                          *time.Timer
	prefs                          preferences
	teams                          map[string]messageTeam
	pending                        *change
	clients                        map[*chat]bool
	routes                         map[string]*messageRoute
	streams                        map[*exchange]bool
	receipts                       map[receipt]time.Time
	wakes                          map[devicePair][]time.Time
}

func newMessages(d *daemon, owner string) *messages {
	m := &messages{d: d, clients: make(map[*chat]bool), routes: make(map[string]*messageRoute),
		streams: make(map[*exchange]bool), receipts: make(map[receipt]time.Time), wakes: make(map[devicePair][]time.Time)}
	if err := d.device.ReadJSON(consentFile, 1<<20, &m.prefs); err != nil && !errors.Is(err, os.ErrNotExist) || m.prefs.Owner != owner || m.prefs.Teams == nil {
		m.prefs = preferences{owner, make(map[string]choice)}
	}
	return m
}

func (m *messages) allows(key string) bool {
	if m == nil {
		return false
	}
	keys := m.nodes.Load()
	return keys != nil && (*keys)[key]
}

func expired(t time.Time) bool {
	now := time.Now()
	return !now.Before(t) || !now.Round(0).Before(t.Round(0))
}

func (m *messages) current() bool {
	return !m.disabled && m.negotiated && !expired(m.until) && m.d.id.Admission() == nil
}

func (m *messages) live() bool { return !m.applying && m.current() }

func (m *messages) enabled(t messageTeam) bool {
	c := m.prefs.Teams[t.Team]
	return t.Enabled && c.On && c.Membership == t.Membership && c.Grant == t.Grant
}

func (m *messages) refreshNodes() {
	keys := map[string]bool{}
	if m.current() {
		for _, t := range m.teams {
			if m.enabled(t) {
				for _, peer := range t.Peers {
					if !m.applying || m.allows(peer.Node) {
						keys[peer.Node] = true
					}
				}
			}
		}
	}
	old := m.nodes.Swap(&keys)
	if old == nil && len(keys) == 0 || old != nil && maps.Equal(*old, keys) {
		return
	}
	if node := m.d.node.Load(); node != nil {
		go node.Revalidate()
	}
}

// Consent attaches at most one change to a renewal on this connection.
// Reconciliation only sends off. Enabling always needs a new local request.
func (m *messages) Consent(seq int64) *access.Consent {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.negotiated || m.applying {
		return nil
	}
	if m.pending == nil {
		for team, c := range m.prefs.Teams {
			if t, ok := m.teams[team]; ok && !c.On && c.Membership == t.Membership {
				m.pending = &change{Consent: access.Consent{Team: team, Membership: t.Membership, ExpectedVersion: t.Version}}
				break
			}
		}
	}
	p := m.pending
	if p == nil || p.seq != 0 {
		return nil
	}
	p.seq = seq
	c := p.Consent
	return &c
}

func (m *messages) finishChange(ok bool) {
	if p := m.pending; p != nil && p.done != nil {
		p.done <- ok
	}
	m.pending = nil
}

func decodeTeams(raw json.RawMessage) (map[string]messageTeam, string) {
	var v struct {
		Teams  []messageTeam `json:"teams"`
		Result string        `json:"result"`
	}
	if jsonv2.Unmarshal(raw, &v, jsonv2.RejectUnknownMembers(true)) != nil || v.Teams == nil {
		return nil, ""
	}
	teams := make(map[string]messageTeam, len(v.Teams))
	for _, t := range v.Teams {
		if t.Team == "" || t.Member == "" || t.Membership == "" || t.Grant == "" || t.Version < 0 || teams[t.Team].Team != "" || !t.Enabled && len(t.Peers) != 0 {
			return nil, ""
		}
		nodes, devices := map[string]bool{}, map[string]bool{}
		for _, p := range t.Peers {
			if p.Member == "" || p.Grant == "" || p.Node == "" || p.Device == "" || nodes[p.Node] || devices[p.Device] {
				return nil, ""
			}
			nodes[p.Node], devices[p.Device] = true, true
		}
		teams[t.Team] = t
	}
	return teams, v.Result
}

// Prepare runs for every full lease, including a messaging-only change. Do not
// touch the SSH revision, its folder checks or its applied acknowledgment.
func (m *messages) Prepare(seq int64, raw, account json.RawMessage) {
	var owner struct {
		ID       string `json:"principal_id"`
		Provider string `json:"provider"`
	}
	signedIn := json.Unmarshal(account, &owner) == nil && owner.ID == m.d.id.PrincipalID && owner.Provider != "" && owner.Provider != "team"
	teams, result := decodeTeams(raw)
	if !signedIn {
		teams = nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applying = true
	m.negotiated = teams != nil
	m.teams = teams
	before := maps.Clone(m.prefs.Teams)
	if !signedIn {
		clear(m.prefs.Teams)
	}
	if teams != nil {
		for key, c := range m.prefs.Teams {
			if t, ok := teams[key]; !ok || t.Membership != c.Membership || c.On && !m.enabled(t) {
				delete(m.prefs.Teams, key)
			}
		}
	}
	p := m.pending
	confirmed := false
	answered := p != nil && (p.seq != 0 && seq >= p.seq || !m.negotiated)
	if answered {
		t := teams[p.Team]
		confirmed = p.seq == seq && result == "applied" && t.Membership == p.Membership && t.Version == p.ExpectedVersion+1 && t.Enabled == p.Enabled
		if confirmed {
			if p.Enabled && p.done != nil {
				m.prefs.Teams[p.Team] = choice{t.Name, t.Membership, t.Grant, true}
			} else if !p.Enabled {
				delete(m.prefs.Teams, p.Team)
			}
		}
	}
	// Never accept a remote on without this installation's matching consent.
	for k, t := range teams {
		if t.Enabled && !m.enabled(t) {
			m.prefs.Teams[k] = choice{t.Name, t.Membership, t.Grant, false}
		}
	}
	if !maps.Equal(before, m.prefs.Teams) && m.save() != nil {
		if confirmed && p.Enabled {
			t := teams[p.Team]
			m.prefs.Teams[p.Team] = choice{t.Name, t.Membership, t.Grant, false}
			confirmed = false
		}
	}
	if answered && !confirmed {
		m.finishChange(false)
	}
	m.prune()
	m.refreshNodes()
}

func (m *messages) save() error {
	return m.d.device.WriteJSON(consentFile, m.prefs)
}

func (m *messages) Renew(seq int64, until time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applying = false
	m.until = until
	// Reply only after applying the lease. A later short renewal can
	// supersede a lost confirmation but cannot itself confirm an opt-in.
	if p := m.pending; p != nil && p.seq != 0 && p.seq <= seq {
		m.finishChange(p.seq == seq && m.enabled(m.teams[p.Team]))
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	if m.negotiated {
		m.timer = time.AfterFunc(time.Until(until), func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.until == until {
				m.closeStreams()
				m.refreshNodes()
			}
		})
	}
	m.refreshNodes()
	if m.negotiated && m.pending != nil && m.pending.seq == 0 {
		m.d.authority.RequestRenewal()
	} else if m.negotiated && m.pending == nil {
		for _, c := range m.prefs.Teams {
			if !c.On {
				m.d.authority.RequestRenewal()
				break
			}
		}
	}
}

func (m *messages) Suspend() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.suspend()
}

func (m *messages) suspend() {
	if m.timer != nil {
		m.timer.Stop()
	}
	m.until = time.Time{}
	m.negotiated = false
	m.finishChange(false)
	m.closeStreams()
	m.refreshNodes()
}

func (m *messages) closeStreams() {
	for x := range m.streams {
		x.close()
	}
}

func (m *messages) disable() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = true
	m.suspend()
	clear(m.routes)
}

func (m *messages) close() {
	m.disable()
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.clients {
		a.c.Close()
	}
}
