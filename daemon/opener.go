package daemon

import (
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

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
	b, err := d.state.Read("pages", state.MaxSize)
	if errors.Is(err, os.ErrNotExist) {
		return []Page{}, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &pages)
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
