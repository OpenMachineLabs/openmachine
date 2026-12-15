package access

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/rules"
)

// Lease is this device's Code authority from Cloud.
type Lease struct {
	Epoch    int64    `json:"epoch"`    // the Code presence it was issued to
	Revision string   `json:"revision"` // identifies Target, Sources and Hosts
	Target   *Target  `json:"target"`   // nil: the device has no Code authority, and all its Code connections close
	Sources  []Source `json:"sources"`  // the devices that may connect to this one
	Hosts    []Host   `json:"hosts"`    // the devices this one may connect to
	Machine  *Machine `json:"machine"`  // display data outside Revision; nil from a Cloud without it, or one om cannot read
}

// Machine is what the lease says about this machine for people who open a
// terminal on it: display data, which admits and closes nothing.
type Machine struct {
	Name  string  `json:"name"`
	Team  *string `json:"team"` // of a team's machine; nil for a personal one
	Links struct {
		Machine string `json:"machine"` // its Console page
		Logs    string `json:"logs"`    // its Activity
	} `json:"links"`
}

// Target is this device's own authority. Code connections admitted under
// another grant revision or policy close; a change of Rules closes nothing,
// and the next session is checked under the lease current then.
type Target struct {
	GrantID       string          `json:"grant_id"`
	GrantRevision int64           `json:"grant_revision"`
	Policy        json.RawMessage `json:"policy"` // Cloud's device policy, or null when unreadable
	Rules         *rules.Set      `json:"rules"`  // what the account blocks here; nil from a Cloud without rules
	// Record is null, or {"notice": …} where the account records the commands
	// run here; a Cloud without logs sends none.
	Record json.RawMessage `json:"record,omitempty"`
}

// Notice returns what a session is told where the account records commands,
// "" where it records none, or an error for a record om cannot read.
func Notice(t *Target) (string, error) {
	var r *struct {
		Notice string `json:"notice"`
	}
	if len(t.Record) == 0 {
		return "", nil
	}
	if err := strict(t.Record, &r); err != nil || r == nil {
		return "", err
	}
	return r.Notice, nil
}

// Source is a device that may connect to this one. Its Code connections
// admitted under another grant revision or limit close, as do those of a
// source no longer listed.
type Source struct {
	DeviceID      string   `json:"device_id"`
	NodeKey       string   `json:"node_key"`
	GrantRevision int64    `json:"grant_revision"`
	Allow         []string `json:"allow"`           // what it gets besides its sessions: github, their GitHub routing; huggingface, their Hugging Face broker
	Limit         string   `json:"limit,omitempty"` // read_only: its sessions run Read only, whatever the target's policy
	Home          string   `json:"home,omitempty"`  // the key of its owner's sandbox home here, for Core; "" for the machine's own
}

// Host is a device this one may connect to, at its registered SSH host.
type Host struct {
	DeviceID string   `json:"device_id"`
	NodeKey  string   `json:"node_key"`
	Key      string   `json:"key"`     // OpenSSH public key
	User     string   `json:"user"`    // the OS user that runs Open Machine there
	Aliases  []string `json:"aliases"` // the first is canonical
}

// ViewDevice is a device as the account view lists it: one of the account, or
// a team's machine this device's owner reaches. It is display data: nothing is
// admitted or closed by it.
type ViewDevice struct {
	DeviceID    string  `json:"device_id"`
	Name        string  `json:"name"`
	Mode        *string `json:"mode"`
	Alias       *string `json:"alias"` // its display alias, else its canonical one, else nil
	State       string  `json:"state"`
	LastSeenAt  *int64  `json:"last_seen_at"`
	CoreVersion *string `json:"core_version"`
	Team        *struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"team,omitempty"` // of a team's machine
}

// Approval is a team that has not approved this computer, so that its
// machines refuse it. It only says why: admission never reads it.
type Approval struct {
	Team struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"team"`
	State string `json:"state"`
}

// reason says why the team's machines refuse this computer: "" without an
// approval or in a state om does not know.
func (p *Approval) reason() string {
	if p == nil {
		return ""
	}
	switch p.State {
	case "waiting":
		return p.Team.Name + " hasn’t approved this computer yet. A team admin can approve it in the Console, under Team › Personal machines."
	case "blocked":
		return p.Team.Name + " blocked this computer. Ask a team admin."
	}
	return ""
}

// ReasonFor returns the refusal reason when alias names one of the team's machines, else "".
func ReasonFor(p *Approval, alias string) string {
	if p == nil || !strings.HasSuffix(alias, "."+p.Team.Slug) {
		return ""
	}
	return p.reason()
}

// lease reads m's lease, taking nothing it does not understand as permission:
// a source or host with an unknown field, or a source with an unknown limit, is
// dropped, and a target with an unknown field, or rules it cannot read, is one
// whose policy Cloud could not read, which admits nothing new and closes
// nothing, as is one whose record it cannot read. Unknown names in a source's
// allow stay unused. The machine is display data: one it cannot read, or whose
// name is empty once cleaned, is none, and any field it does not know is ignored.
func (m message) lease() (Lease, error) {
	l := Lease{Epoch: m.Epoch, Revision: m.Revision}
	if json.Unmarshal(m.Machine, &l.Machine) != nil || l.Machine != nil && host.PlainText(l.Machine.Name) == "" {
		l.Machine = nil
	}
	if len(m.Target) > 0 {
		unreadable := strict(m.Target, &l.Target) != nil
		if l.Target != nil && !unreadable {
			_, err := Notice(l.Target)
			unreadable = err != nil || !rules.Readable(l.Target.Rules)
		}
		if unreadable {
			if err := json.Unmarshal(m.Target, &l.Target); err != nil {
				return l, err
			}
			l.Target.Policy = nil
		}
	}
	for _, raw := range m.Sources {
		var s Source
		if strict(raw, &s) == nil && (s.Limit == "" || s.Limit == "read_only") {
			l.Sources = append(l.Sources, s)
		}
	}
	for _, raw := range m.Hosts {
		var h Host
		if strict(raw, &h) == nil {
			l.Hosts = append(l.Hosts, h)
		}
	}
	return l, nil
}

// strict decodes raw into v, refusing a field v does not have.
func strict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
