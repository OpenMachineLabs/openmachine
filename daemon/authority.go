package daemon

import (
	"crypto/ed25519"
	"net/http"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/rules"
)

type (
	Authority   = access.Authority
	Device      = access.Device
	Refusal     = access.Refusal
	Lease       = access.Lease
	Target      = access.Target
	Source      = access.Source
	Host        = access.Host
	Machine     = access.Machine
	ViewDevice  = access.ViewDevice
	Approval    = access.Approval
	SkillsRead  = access.SkillsRead
	SkillsFrame = access.SkillsFrame
)

var (
	ErrNoAuthority = access.ErrNoAuthority
	ErrUnavailable = access.ErrUnavailable
)

// NewAuthority connects a registered device and its activity log to Cloud.
func NewAuthority(origin, deviceID string, key ed25519.PrivateKey, d Device, log *Log, client *http.Client) *Authority {
	return access.NewAuthority(origin, deviceID, key, d, log, client)
}

// A lease and the rule engine use the same types, including the error a
// session reports when a rule stops it.
type (
	Rules       = rules.Set
	CommandRule = rules.CommandRule
	FileRule    = rules.FileRule
	Pattern     = rules.Pattern
	Lock        = rules.Lock
	Stop        = rules.Stop
)

// SendsScript reports whether the command runs a script from standard input.
func SendsScript(line, home string) bool { return rules.SendsScript(line, home) }
