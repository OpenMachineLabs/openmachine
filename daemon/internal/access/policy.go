package access

import (
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Binding is the authority one piece of Code work was admitted under: its
// source's grant revision and limit, and this target's grant and policy
// revisions. The Code epoch is not
// part of it, since every Cloud reconnect takes a new one.
type Binding struct {
	Source              string `json:"source"`
	SourceGrantRevision int64  `json:"source_grant_revision"`
	Limit               string `json:"limit,omitempty"` // the source's
	TargetGrant         string `json:"target_grant_id"`
	TargetGrantRevision int64  `json:"target_grant_revision"`
	PolicyRevision      int64  `json:"policy_revision"`
}

// Policy is this target's Cloud device policy.
type Policy struct {
	Revision int64    `json:"revision"`
	Mode     string   `json:"mode"`
	Folders  []string `json:"folders"`
}

// ParsePolicy reads a policy whose folders are 1-32 for workspace and none otherwise;
// Core checks the folders themselves.
func ParsePolicy(raw json.RawMessage) (*Policy, error) {
	var p Policy
	if json.Unmarshal(raw, &p) != nil || p.Revision < 1 ||
		(p.Mode != "read_only" && p.Mode != "workspace" && p.Mode != "full_access") ||
		(p.Mode == "workspace") != (len(p.Folders) > 0) || len(p.Folders) > 32 {
		return nil, errors.New("Cloud's policy for the target is unavailable")
	}
	return &p, nil
}

// BindingOf returns the binding that a current lease l gives new work from
// source s, and the policy its sessions run under: the target's, or Read only
// for a source limited to it.
func BindingOf(l *Lease, s Source) (Binding, *Policy, error) {
	p, err := ParsePolicy(l.Target.Policy)
	if err != nil {
		return Binding{}, nil, err
	}
	b := Binding{s.DeviceID, s.GrantRevision, s.Limit, l.Target.GrantID, l.Target.GrantRevision, p.Revision}
	if s.Limit == "read_only" {
		p = &Policy{Revision: p.Revision, Mode: "read_only"}
	}
	return b, p, nil
}

// Permits reports whether l still permits work bound to b.
func Permits(l *Lease, b Binding) bool {
	if l.Target == nil || l.Target.GrantID != b.TargetGrant || l.Target.GrantRevision != b.TargetGrantRevision {
		return false
	}
	// A policy Cloud could not read admits nothing new but closes nothing: existing sessions only.
	if p, err := ParsePolicy(l.Target.Policy); err == nil && p.Revision != b.PolicyRevision {
		return false
	}
	i := slices.IndexFunc(l.Sources, func(s Source) bool { return s.DeviceID == b.Source })
	return i >= 0 && l.Sources[i].GrantRevision == b.SourceGrantRevision && l.Sources[i].Limit == b.Limit
}

// Allows reports whether a source may use a plugin under this lease.
func Allows(l *Lease, source, plugin string) bool {
	if l == nil {
		return false
	}
	i := slices.IndexFunc(l.Sources, func(s Source) bool { return s.DeviceID == source })
	return i >= 0 && slices.Contains(l.Sources[i].Allow, plugin)
}

// Both SSH ends use the same handshake bound and forwarding refusals.
const (
	HandshakeTimeout = 20 * time.Second
	NeedsFull        = "om: ports need Full access on this machine"
	Reconnect        = "Code authority changed; reconnect"
)
