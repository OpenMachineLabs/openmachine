package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/host"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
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
	if err := watchPower(ctx, d.state.Dir); err != nil {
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

// power is power.json in om's state: keep online and the plugged-in sleep
// timeout it replaced.
type power struct {
	State   string `json:"state"`             // on or off
	Scheme  string `json:"scheme,omitempty"`  // the power scheme keep online changed
	Timeout uint32 `json:"timeout"`           // that scheme's plugged-in sleep timeout before, in seconds
	Changed *int64 `json:"changed,omitempty"` // the timeout someone set, which turned keep online off
}

var (
	sleepGroup   = windows.GUID{Data1: 0x238c9fa8, Data2: 0x0aad, Data3: 0x41ed, Data4: [8]byte{0x83, 0xf4, 0x97, 0xbe, 0x24, 0x2c, 0x8f, 0x20}}
	sleepTimeout = windows.GUID{Data1: 0x29f6c1db, Data2: 0x86da, Data3: 0x48c5, Data4: [8]byte{0x9f, 0xdb, 0xf2, 0xb6, 0x7b, 0x1f, 0x44, 0xda}}
	activeScheme = windows.GUID{Data1: 0x31f9f286, Data2: 0x5084, Data3: 0x42fe, Data4: [8]byte{0xb7, 0x20, 0x2b, 0x02, 0x64, 0x99, 0x37, 0x63}}

	powrprof          = windows.NewLazySystemDLL("powrprof.dll")
	getActiveScheme   = powrprof.NewProc("PowerGetActiveScheme")
	setActiveScheme   = powrprof.NewProc("PowerSetActiveScheme")
	readACValue       = powrprof.NewProc("PowerReadACValueIndex")
	writeACValue      = powrprof.NewProc("PowerWriteACValueIndex")
	registerPowerNote = powrprof.NewProc("PowerSettingRegisterNotification")
)

// powerCall calls a powrprof function, which returns a Windows error code.
func powerCall(p *windows.LazyProc, args ...uintptr) error {
	if r, _, _ := p.Call(args...); r != 0 {
		return windows.Errno(r)
	}
	return nil
}

// plugged reads the active power scheme and its plugged-in sleep timeout.
func plugged() (windows.GUID, uint32, error) {
	var scheme *windows.GUID
	if err := powerCall(getActiveScheme, 0, uintptr(unsafe.Pointer(&scheme))); err != nil {
		return windows.GUID{}, 0, err
	}
	g := *scheme
	windows.LocalFree(windows.Handle(unsafe.Pointer(scheme)))
	var timeout uint32
	err := powerCall(readACValue, 0, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&sleepGroup)), uintptr(unsafe.Pointer(&sleepTimeout)), uintptr(unsafe.Pointer(&timeout)))
	return g, timeout, err
}

// setPlugged writes scheme's plugged-in sleep timeout and applies the scheme.
func setPlugged(scheme windows.GUID, timeout uint32) error {
	if err := powerCall(writeACValue, 0, uintptr(unsafe.Pointer(&scheme)), uintptr(unsafe.Pointer(&sleepGroup)), uintptr(unsafe.Pointer(&sleepTimeout)), uintptr(timeout)); err != nil {
		return err
	}
	return powerCall(setActiveScheme, 0, uintptr(unsafe.Pointer(&scheme)))
}

// managed reports whether a policy sets the plugged-in sleep timeout.
func managed() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Policies\Microsoft\Power\PowerSettings\29F6C1DB-86DA-48C5-9FDB-F2B67B1F44DA`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetIntegerValue("ACSettingIndex")
	return err == nil
}

func readPower(dir string) (power, error) {
	p := power{State: "off"}
	b, err := state.ReadPrivate(dir, "power.json", state.MaxSize)
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	return p, err
}

func writePower(dir string, p power) error {
	b, _ := json.Marshal(p)
	return state.Replace(dir, "power.json", b, 0o600)
}

// sleepText names a plugged-in sleep timeout.
func sleepText(seconds uint32) string {
	switch n := (seconds + 30) / 60; {
	case seconds == 0:
		return "Never"
	case n <= 1:
		return "1 minute"
	default:
		return fmt.Sprintf("%d minutes", n)
	}
}

var (
	errManaged = errors.New("This PC's sleep settings are managed by its organization, so Open Machine cannot keep it online.")
	errRefused = errors.New("Windows refused the new sleep setting, so keep online is off.")
)

// SetKeepOnline turns keep online on or off for the om state in dir, and
// returns the line that says so, or an error whose line says why not.
// On saves the active scheme and its plugged-in sleep timeout, then sets
// that timeout to Never; off restores it while it is still Never.
func SetKeepOnline(dir string, on bool) (string, error) {
	p, err := readPower(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the saved sleep setting cannot be read (%v)", err)
	}
	scheme, timeout, err := plugged()
	if err != nil {
		return "", fmt.Errorf("the power scheme cannot be read (%v)", err)
	}
	restore := p.Scheme == scheme.String() && timeout == 0
	if (on || restore) && managed() {
		return "", errManaged
	}
	if !on {
		if restore {
			// Stop the watcher first, but retain the saved value until the restore succeeds.
			p.State = "off"
			if err := writePower(dir, p); err != nil {
				return "", err
			}
			if err := setPlugged(scheme, p.Timeout); err != nil {
				return "", fmt.Errorf("plugged-in sleep could not be restored (%v). Run om set keep-online off again.", err)
			}
			timeout = p.Timeout
		}
		if err := writePower(dir, power{State: "off"}); err != nil {
			return "", err
		}
		return "Plugged-in sleep is back to " + sleepText(timeout) + ".", nil
	}
	if !restore {
		p = power{Scheme: scheme.String(), Timeout: timeout}
	}
	p.State, p.Changed = "on", nil
	if err := writePower(dir, p); err != nil {
		return "", err
	}
	if setPlugged(scheme, 0) != nil {
		p.State = "off"
		return "", errors.Join(errRefused, writePower(dir, p))
	}
	return "This PC stays online while plugged in: its plugged-in sleep is now Never.", nil
}

// WindowsSettings supplies the same local settings to the pipe and the CLI.
// Report the updater's actual preference, not the default for a new install.
func WindowsSettings(dir string, reply map[string]any) {
	reply["auto_update"] = autoUpdate(dir)
	reply["smart_app_control"] = SmartAppControl()
	p, err := readPower(dir)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		reply["keep_online"] = p.State == "on"
		if p.Changed != nil {
			reply["power_changed"] = p.changedLine()
		}
	}
	reply["power_managed"] = managed()
}

// KeepOnlineChanged is the line while someone's change of the
// plugged-in sleep timeout turned keep online off, else "".
func KeepOnlineChanged(dir string) string {
	p, _ := readPower(dir)
	return p.changedLine()
}

func (p power) changedLine() string {
	if p.Changed == nil {
		return ""
	}
	return "Plugged-in sleep was changed to " + sleepText(uint32(*p.Changed)) + ", so keep online is off."
}

// watchPower turns keep online off, keeping the person's setting, each time
// the active scheme or its plugged-in sleep timeout changes away from it.
func watchPower(ctx context.Context, dir string) error {
	check := func() {
		p, err := readPower(dir)
		if err != nil || p.State != "on" {
			return
		}
		scheme, timeout, err := plugged()
		if err != nil || scheme.String() == p.Scheme && timeout == 0 {
			return
		}
		changed := int64(timeout)
		if err := writePower(dir, power{State: "off", Changed: &changed}); err != nil {
			log.Printf("native: keep online: %v", err)
		}
	}
	callback := windows.NewCallback(func(context, kind, setting uintptr) uintptr {
		if kind == 0x8013 { // PBT_POWERSETTINGCHANGE
			go check()
		}
		return 0
	})
	type subscribe struct{ callback, context uintptr }
	params := &subscribe{callback: callback}
	var handles []uintptr
	for _, setting := range []*windows.GUID{&sleepTimeout, &activeScheme} {
		var h uintptr
		if err := powerCall(registerPowerNote, uintptr(unsafe.Pointer(setting)), 2, uintptr(unsafe.Pointer(params)), uintptr(unsafe.Pointer(&h))); err != nil { // DEVICE_NOTIFY_CALLBACK
			return err
		}
		handles = append(handles, h)
	}
	check() // a change while om was not running
	go func() {
		<-ctx.Done()
		unregister := powrprof.NewProc("PowerSettingUnregisterNotification")
		for _, h := range handles {
			unregister.Call(h)
		}
		runtime.KeepAlive(params) // Windows holds its address until then
	}()
	return nil
}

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
