package daemon

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/netip"
	"os"
	"slices"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

type (
	Opener = local.Opener
	Page   = local.Page
	Local  = local.Local
)

// NewLocal opens the entry to this machine's local pages.
func NewLocal(o Opener, deviceID, port string) *Local { return local.New(o, deviceID, port) }

// PeerUID finds the owner of a peer socket in a Linux TCP table.
func PeerUID(proc []byte, peer, addr netip.AddrPort) (uint32, bool) {
	return local.PeerUID(proc, peer, addr)
}

// Include adds the generated hosts to OpenSSH's configuration once.
func Include(home, dir string) error { return local.Include(home, dir) }

// writeConfig keeps the OM-owned SSH configuration and known hosts current
// with the hosts of the lease applied last: one exact
// block per alias, under its device's canonical HostKeyAlias, strict host
// checking against Cloud's binding, no credentials offered or forwarded, and
// no ControlMaster unless asked for. Blocks are
// Match host, which OpenSSH compares lowercased, so no spelling of a .om name
// escapes to DNS. It is included, once, from ~/.ssh/config at the first applied
// lease that has a host, so the SSH configuration of a device with none, as a
// team's machine, is never touched.
func (d *daemon) writeConfig() {
	d.configMu.Lock()
	defer d.configMu.Unlock()
	d.mu.Lock()
	l := d.applied
	d.mu.Unlock()
	exe, err := omClient()
	if err == nil {
		err = local.WriteConfig(d.state, d.core.Home, exe, l.Hosts)
	}
	if err != nil {
		log.Printf("native: SSH configuration: %v", err)
	}
}

// Lease is the lease a page opens under: the current one, once this computer
// has joined the private network.
func (d *daemon) Lease() (*Lease, error) {
	l, err := d.lease("this computer")
	if err == nil && d.node.Load() == nil {
		err = errors.New("the Code service is still joining the private network")
	}
	return l, err
}

// Devices returns the machines of the last lease's view.
func (d *daemon) Devices() []ViewDevice { return d.authority.Devices() }

// Approval returns the last lease's approval, if any.
func (d *daemon) Approval() *Approval { return d.authority.Approval() }

// Dial opens an OM SSH stream to a machine for its pages, as serveProxy does
// for ssh: named for the Browser and held in d.streams, so that going offline
// closes it.
func (d *daemon) Dial(alias string) (net.Conn, error) { return d.dialAs(alias, "Browser") }

// Key returns the key confirmed pages' cookies are made with: 32 bytes in the
// state file open_key, made on first use. Deleting the file asks again for
// every page.
func (d *daemon) Key() ([]byte, error) {
	d.keyMu.Lock()
	defer d.keyMu.Unlock()
	key, err := d.state.Read("open_key", 32)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		crand.Read(key)
		err = d.state.Write("open_key", key)
	}
	return key, err
}

// Pages returns the pages given a port on this computer, from the state file
// pages; none before the first.
func (d *daemon) Pages() ([]Page, error) {
	var pages []Page
	err := d.state.ReadJSON("pages", state.MaxSize, &pages)
	if errors.Is(err, os.ErrNotExist) {
		return []Page{}, nil
	}
	return pages, err
}

// SavePages keeps the pages' ports for Pages.
func (d *daemon) SavePages(pages []Page) error {
	b, err := json.Marshal(pages)
	if err == nil {
		err = d.state.Write("pages", b)
	}
	return err
}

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
	if i >= 0 && view[i].Alias != nil && local.ValidAlias(*view[i].Alias) {
		n.Self = *view[i].Alias
	}
	if i >= 0 && view[i].Name != "" {
		n.Name = view[i].Name
	}
	d.mu.Lock()
	if d.applied != nil {
		n.Hosts = [][]string{}
		for _, h := range d.applied.Hosts {
			if aliases := slices.DeleteFunc(slices.Clone(h.Aliases), func(a string) bool { return !local.ValidAlias(a) }); len(aliases) > 0 {
				n.Hosts = append(n.Hosts, aliases)
			}
		}
	}
	d.mu.Unlock()
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if bytes.Equal(old, b) {
		return nil
	}
	return d.state.Write("names.json", b)
}
