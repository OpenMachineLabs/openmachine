// Package communication delivers opt-in team messages between live AI sessions.
// It owns consent, routes and delivery. Code supplies the lease and network.
package communication

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

const (
	Port        = 47191
	consentFile = "communication.json"
)

type peerGrant struct {
	Member string `json:"member"`
	Name   string `json:"name"`
	Device string `json:"device"`
	Node   string `json:"node_key"`
	Grant  string `json:"grant"`
}

type teamGrant struct {
	Team       string      `json:"team"`
	Name       string      `json:"name"`
	Member     string      `json:"member"`
	Membership string      `json:"membership"`
	Enabled    bool        `json:"enabled"`
	Version    int64       `json:"version"`
	Grant      string      `json:"grant"`
	Peers      []peerGrant `json:"peers"`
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

// Machine shares the existing device and Connector without granting SSH.
// Only DialMessage may wait for the network. It runs outside the service lock.
type Machine interface {
	Admission() error
	RequestRenewal()
	Revalidate()
	DialMessage(ctx context.Context, nodeKey string) (net.Conn, error)
}

// Service owns a device's consent and live chats. Its lock orders
// invalidation against slot reservation, wake and both body handoffs.
type Service struct {
	machine           Machine
	device, principal string
	store             *state.Store
	nodes             atomic.Pointer[map[string]bool]

	mu                             sync.Mutex
	disabled, negotiated, applying bool
	until                          time.Time
	timer                          *time.Timer
	prefs                          preferences
	teams                          map[string]teamGrant
	pending                        *change

	clients  map[*chat]bool
	tasks    map[problem]*discussion
	routes   map[string]*route
	streams  map[*exchange]bool
	receipts map[receipt]time.Time
	wakes    map[devicePair][]time.Time
}

func New(machine Machine, store *state.Store, device, principal, owner string) *Service {
	m := &Service{
		machine: machine, store: store, device: device, principal: principal,
		tasks:   make(map[problem]*discussion),
		clients: make(map[*chat]bool), routes: make(map[string]*route), streams: make(map[*exchange]bool),
		receipts: make(map[receipt]time.Time), wakes: make(map[devicePair][]time.Time),
	}
	if err := store.ReadJSON(consentFile, 1<<20, &m.prefs); err != nil && !errors.Is(err, os.ErrNotExist) || m.prefs.Owner != owner || m.prefs.Teams == nil {
		m.prefs = preferences{owner, make(map[string]choice)}
	}
	return m
}

// Allows is the lock-free reachability check for Connector. It never
// authorizes a message on its own.
func (m *Service) Allows(key string) bool {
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

func (m *Service) current() bool {
	return !m.disabled && m.negotiated && !expired(m.until) && m.machine.Admission() == nil
}

func (m *Service) live() bool { return !m.applying && m.current() }

func (m *Service) enabled(t teamGrant) bool {
	c := m.prefs.Teams[t.Team]
	return t.Enabled && c.On && c.Membership == t.Membership && c.Grant == t.Grant
}

func (m *Service) refreshNodes() {
	keys := map[string]bool{}
	if m.current() {
		for _, t := range m.teams {
			if m.enabled(t) {
				for _, peer := range t.Peers {
					if !m.applying || m.Allows(peer.Node) {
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
	m.machine.Revalidate()
}

// Consent attaches at most one change to a renewal on this connection.
// Reconciliation only sends off. Enabling always needs a new local request.
func (m *Service) Consent(seq int64) *access.Consent {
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

func (m *Service) finishChange(ok bool) {
	if p := m.pending; p != nil && p.done != nil {
		p.done <- ok
	}
	m.pending = nil
}

func decodeTeams(raw json.RawMessage) (map[string]teamGrant, string) {
	var v struct {
		Teams  []teamGrant `json:"teams"`
		Result string      `json:"result"`
	}
	if jsonv2.Unmarshal(raw, &v, jsonv2.RejectUnknownMembers(true)) != nil || v.Teams == nil {
		return nil, ""
	}
	teams := make(map[string]teamGrant, len(v.Teams))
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
func (m *Service) Prepare(seq int64, raw, account json.RawMessage) {
	var owner struct {
		ID       string `json:"principal_id"`
		Provider string `json:"provider"`
	}
	signedIn := json.Unmarshal(account, &owner) == nil && owner.ID == m.principal && owner.Provider != "" && owner.Provider != "team"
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

func (m *Service) save() error {
	return m.store.WriteJSON(consentFile, m.prefs)
}

func (m *Service) Renew(seq int64, until time.Time) {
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
		m.machine.RequestRenewal()
	} else if m.negotiated && m.pending == nil {
		for _, c := range m.prefs.Teams {
			if !c.On {
				m.machine.RequestRenewal()
				break
			}
		}
	}
}

// Offline stops transfers on local disconnect. The lease can still arrive.
func (m *Service) Offline() {
	m.mu.Lock()
	defer m.mu.Unlock()
	nodes := m.nodes.Load()
	if len(m.streams) > 0 || nodes != nil && len(*nodes) != 0 {
		m.closeStreams()
		m.refreshNodes()
	}
}

// Suspend drops the lease on lost presence, retaining unexpired routes.
func (m *Service) Suspend() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.suspend()
}

func (m *Service) suspend() {
	if m.timer != nil {
		m.timer.Stop()
	}
	m.until = time.Time{}
	m.negotiated = false
	m.finishChange(false)
	m.closeStreams()
	m.refreshNodes()
}

func (m *Service) closeStreams() {
	for x := range m.streams {
		x.close()
	}
}

func (m *Service) Disable() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disabled = true
	m.suspend()
	clear(m.routes)
	clear(m.tasks)
}

func (m *Service) Close() {
	m.Disable()
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.clients {
		a.c.Close()
	}
}
