package daemon

import (
	"context"
	"net"
	"net/http"
	"slices"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/sharing"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

type (
	SkillsMachine = sharing.Machine
	SkillsTimes   = sharing.Times
	SkillsSync    = sharing.SkillsSync
	MemorySync    = sharing.MemorySync
)

// NewMemorySync shares the person's memory with their other machines.
func NewMemorySync(home, deviceID string, m SkillsMachine, t SkillsTimes) *MemorySync {
	return sharing.NewMemorySync(home, deviceID, hookOM(home), m, t)
}

// NewSkillsSync connects this machine's skills store to its account.
func NewSkillsSync(home, deviceID string, host SkillsSystem, m SkillsMachine, t SkillsTimes) *SkillsSync {
	machine := skills.Machine{Device: deviceID, Public: host.Public, Resolve: host.Resolve}
	return sharing.NewSkillsSync(home, host.system(), machine, m, t)
}

// syncMachine is the device as both syncs see it.
type syncMachine struct{ d *daemon }

func (m syncMachine) Lease() *Lease {
	if m.d.id.Admission() != nil {
		return nil // this computer is offline
	}
	return m.d.authority.Held()
}

func (m syncMachine) Account() string { return m.d.authority.Principal() }

func (m syncMachine) Person() bool { return m.d.authority.Person() }

func (m syncMachine) Online(deviceID string) bool {
	return slices.ContainsFunc(m.d.authority.Devices(), func(device ViewDevice) bool { return device.DeviceID == deviceID && device.State == "online" })
}

func (m syncMachine) Name(deviceID string) string {
	for _, device := range m.d.authority.Devices() {
		if device.DeviceID == deviceID && device.Name != "" {
			return device.Name
		}
	}
	return deviceID
}

func (m syncMachine) Post(ctx context.Context, route, contentType string, body []byte, limit int64) (int, http.Header, []byte, error) {
	return m.d.id.api().Post(ctx, route, contentType, body, limit)
}

func (m syncMachine) Dial(alias, app string) (net.Conn, error) { return m.d.dialAs(alias, app) }

// Skills is told what a frame says of the account's skills and memory, and returns the ID of
// the import skills took from it.
func (d *daemon) Skills(f SkillsFrame) (taken string) {
	if d.skills != nil {
		taken = d.skills.Frame(f)
	}
	if d.memory != nil {
		d.memory.Frame(f)
	}
	return taken
}
