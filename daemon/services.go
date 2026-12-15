package daemon

import (
	"context"
	"io/fs"
	"log"
	"net/netip"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
)

type (
	Service   = host.Service
	Listener  = host.Listener
	Socket    = host.Socket
	Discovery = host.Discovery
)

// Listening returns this machine's TCP listeners and ephemeral port range.
func Listening(ctx context.Context) ([]Listener, int, int, error) { return host.Listening(ctx) }

// Listed selects the listeners to report, one per port.
func Listed(ls []Listener, first, last int) []Listener { return host.Listed(ls, first, last) }

// ProcNet reads listening sockets from Linux's /proc/net/tcp or tcp6.
func ProcNet(b []byte) map[string]Socket { return host.ProcNet(b) }

// Owners names the processes of each owner in proc.
func Owners(proc fs.FS) map[uint32]string { return host.Owners(proc) }

// Lsof reads listeners from macOS lsof output.
func Lsof(b []byte) []Listener { return host.Lsof(b) }

// Probe checks whether a listener speaks HTTP and has a page title.
func Probe(addr netip.AddrPort) (web bool, title string, again bool) { return host.Probe(addr) }

// Clean makes a service name safe to display.
func Clean(s string) string { return host.Clean(s) }

// Process reads a process's parent, name and command line.
func Process(pid int) (parent int, name string, args []string) { return host.Process(pid) }

// discover reports this machine's services to Cloud: a pass at once and then
// every 10 seconds. A pass whose list the OS does not give is skipped, and
// logged once until it fails otherwise.
func (d *daemon) discover(ctx context.Context) {
	var found Discovery
	var failed string
	for {
		ls, first, last, err := Listening(ctx)
		if err != nil && err.Error() != failed {
			log.Printf("native: listing listening programs: %v", err)
		} else if err == nil {
			d.authority.Services(found.Pass(Listed(ls, first, last)))
		}
		if failed = ""; err != nil {
			failed = err.Error()
		}
		if deviceapi.Sleep(ctx, 10*time.Second); ctx.Err() != nil {
			return
		}
	}
}
