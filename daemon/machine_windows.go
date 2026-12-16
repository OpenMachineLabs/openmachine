package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"tailscale.com/net/tshttpproxy"
)

// Offered returns the newer release Cloud offers this machine, "" when there
// is none. cmd/om sets it to the headless product's, which verifies it.
var Offered func() (string, error)

// UpdateFailure supplies the same installer result om status prints.
var UpdateFailure func(state string) string

// offer is the newer release Offered last returned.
var offer struct {
	sync.Mutex
	version string
}

// watchMachine keeps keep online's record true to Windows' sleep setting and
// asks for the newer release once a minute after start and then daily, so
// that status names it also while auto-update is off.
func (d *daemon) watchMachine(ctx context.Context) {
	if err := host.WatchPower(ctx, d.state.Dir); err != nil {
		log.Printf("native: keep online: %v", err)
	}
	if Offered == nil {
		return
	}
	for wait := time.Minute; ; wait = 24 * time.Hour {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		v, err := Offered()
		if err != nil {
			log.Printf("native: update: %v", err)
			continue
		}
		offer.Lock()
		offer.version = v
		offer.Unlock()
	}
}

// addStatus adds Windows' fields to the status line's reply: keep online,
// the newer release, Smart App Control's state, the refusing proxy and the
// last blocked file, which is null until om reads Code Integrity's events.
func (d *daemon) addStatus(reply map[string]any) {
	offer.Lock()
	var update any
	if offer.version != "" {
		update = offer.version
	}
	offer.Unlock()
	var direct any
	if p := RefusingProxy(); p != "" {
		direct = p
	}
	reply["update"], reply["proxy_direct"] = update, direct
	if UpdateFailure != nil {
		if line := UpdateFailure(d.state.Dir); line != "" {
			reply["update_error"] = line
		}
	}
	reply["origin"] = d.id.Origin
	WindowsSettings(d.state.Dir, reply)
	reply["blocked"] = nil
	if line := LastBlock(); line != "" {
		reply["blocked"] = line
	}
}

// answer starts om update for "update", so an unelevated om update and the
// tray app update without an administrator prompt.
func (d *daemon) answer(request string) []byte {
	if request != "update" {
		return nil
	}
	if !d.Update() {
		return []byte("error om update could not start\n")
	}
	return []byte("ok\n")
}

// SmartAppControl is Smart App Control's state: 0 off, 1 on, 2 evaluating.
func SmartAppControl() int {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\CI\Policy`, registry.QUERY_VALUE)
	if err != nil {
		return 0
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("VerifiedAndReputablePolicyState")
	if err != nil || v > 2 {
		return 0
	}
	return int(v)
}

// WindowsSettings supplies the same local settings to the pipe and the CLI.
// Report the updater's actual preference, not the default for a new install.
func WindowsSettings(dir string, reply map[string]any) {
	reply["auto_update"] = autoUpdate(dir)
	reply["smart_app_control"] = SmartAppControl()
	host.PowerSettings(dir, reply)
}

// SetKeepOnline changes the plugged-in sleep setting.
func SetKeepOnline(dir string, on bool) (string, error) { return host.SetKeepOnline(dir, on) }

// KeepOnlineChanged describes a change of sleep setting that turned keep online off.
func KeepOnlineChanged(dir string) string { return host.KeepOnlineChanged(dir) }

// WriteFile replaces the file at path atomically with data, as the daemon
// writes its state, retrying a rename Windows briefly refuses.
func WriteFile(path string, data []byte) error {
	return state.Replace(filepath.Dir(path), filepath.Base(path), data, 0o600)
}

// RootOM is the om.exe on PATH, a link to the current version's, which every
// file om writes for another program names.
func RootOM() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return filepath.Join(dir, "OpenMachine", "om.exe"), err
}

// hookOM is the om that memory setup writes into agents' hooks: the root om.exe, with /.
func hookOM(string) string {
	om, err := omClient()
	if err != nil {
		log.Printf("native: memory sync: %v", err)
	}
	return om
}

// omClient is the om other programs run: the root om.exe, with /.
func omClient() (string, error) {
	exe, err := RootOM()
	return filepath.ToSlash(exe), err
}

// ProxyRetry is how long om goes direct after a proxy refused a connection before it tries the proxy
// again; tests shorten it.
var ProxyRetry = time.Minute

// OwnProxy selects the account proxy for om's requests.
func OwnProxy(req *http.Request) (*url.URL, error) { return deviceapi.OwnProxy(req, ProxyRetry) }

// RefusingProxy reports which proxy om most recently had to bypass.
func RefusingProxy() string { return deviceapi.RefusingProxy(ProxyRetry) }

// SessionProxy adds the account proxy to a session environment.
func SessionProxy(env []string) ([]string, string) { return deviceapi.SessionProxy(env, ProxyRetry) }

var sessionProxy = SessionProxy

// PtyHost runs the private console host used by om.
func PtyHost(args []string) int { return launch.PtyHost(args) }

// ReportBlock records a Windows Code Integrity event for the affected session.
func ReportBlock(event []byte) { launch.ReportBlock(event) }

// LastBlock returns the latest blocked-file line for status.
func LastBlock() string { return launch.LastBlock() }

// Screen runs om screen for this Windows session.
func Screen(args []string, stdout, stderr *os.File) int { return host.Screen(args, stdout, stderr) }

// ScreenStatus describes the screen and any waiting administrator prompt.
func ScreenStatus() (string, error) { return host.ScreenStatus() }

// ParseKeys translates a chord into Windows keyboard inputs.
func ParseKeys(name string) ([]host.KeyInput, error) { return host.ParseKeys(name) }

// RemoveInclude removes om's Include line from the user's SSH configuration.
func RemoveInclude(home, dir string) error { return local.RemoveInclude(home, dir) }

// useProxy sends t's requests through the proxy OwnProxy chooses. Through a proxy, t dials it with
// dial and makes the TLS handshake itself, with the roots and HTTP/1.1 that DialTLSContext uses when
// t goes direct; the proxy's user and password go as tailscale's do.
func useProxy(t *http.Transport, dial func(ctx context.Context, network, addr string) (net.Conn, error), roots *x509.CertPool) {
	t.Proxy = OwnProxy
	t.DialContext = dial
	t.TLSClientConfig = &tls.Config{RootCAs: roots, NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	tshttpproxy.SetTransportGetProxyConnectHeader(t)
	// net/http tags proxy dial failures, but strips the type from a rejected CONNECT.
	t.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, r *http.Response) error {
		if r.StatusCode != http.StatusOK {
			return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: fmt.Errorf("CONNECT returned HTTP %d", r.StatusCode)}
		}
		return nil
	}
}

// nodeProxy is the network node's proxy for control, DERP and log connections.
var nodeProxy = OwnProxy
