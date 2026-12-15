package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// nameFile is names.json in the daemon's state, which om memory reads to name machines and never
// asks the daemon for: this device, its alias and its name in the authority view, and the
// aliases of each host the applied lease reaches, the canonical one first. A reader ignores a
// field it does not know; a change of meaning takes a new file name.
type nameFile struct {
	DeviceID string     `json:"device_id"`
	Self     string     `json:"self"`
	Name     string     `json:"name,omitempty"`
	Hosts    [][]string `json:"hosts"`
}

// keepNames writes names.json at start and on each change of the authority view, until ctx
// ends. What a view or a lease does not say stays as it was, through restarts, going offline
// and signing out; another device's file starts again.
func (d *daemon) keepNames(ctx context.Context) {
	for {
		_, changed := d.authority.View()
		if err := d.writeNames(); err != nil {
			log.Printf("native: names: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// writeNames writes names.json when what it would hold changed.
func (d *daemon) writeNames() error {
	old, _ := d.state.Read("names.json", state.MaxSize)
	var n nameFile
	if json.Unmarshal(old, &n) != nil || n.DeviceID != d.id.DeviceID || n.Hosts == nil {
		n = nameFile{DeviceID: d.id.DeviceID, Hosts: [][]string{}}
	}
	view := d.authority.Devices()
	i := slices.IndexFunc(view, func(v ViewDevice) bool { return v.DeviceID == d.id.DeviceID })
	if i >= 0 && view[i].Alias != nil && display.MatchString(*view[i].Alias) {
		n.Self = *view[i].Alias
	}
	if i >= 0 && view[i].Name != "" {
		n.Name = view[i].Name
	}
	d.mu.Lock()
	if d.applied != nil {
		n.Hosts = [][]string{}
		for _, h := range d.applied.Hosts {
			if aliases := slices.DeleteFunc(slices.Clone(h.Aliases), func(a string) bool { return !display.MatchString(a) }); len(aliases) > 0 {
				n.Hosts = append(n.Hosts, aliases)
			}
		}
	}
	d.mu.Unlock()
	if b, _ := json.Marshal(n); bytes.Equal(old, append(b, '\n')) {
		return nil
	}
	return d.state.WriteJSON("names.json", n)
}
