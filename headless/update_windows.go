package headless

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// mismatchLine refuses an installer that is not the release's.
const mismatchLine = "The downloaded installer does not match the release; nothing was installed."

// lastUpdate is updates\last.json: the release whose installer failed last.
type lastUpdate struct {
	Version string `json:"version"`
	Code    int    `json:"code"`
}

// Offered is the newer release the installed channel's signed pointer names,
// "" when there is none: the daemon's daily check.
func Offered() (string, error) {
	m, err := open(io.Discard, io.Discard)
	if err == nil {
		err = m.load()
	}
	if err == nil {
		err = m.installed()
	}
	if err != nil {
		return "", err
	}
	version, _, err := m.offered("windows-" + m.rec.Release.Channel)
	return version, err
}

// update is om update. Elevated, it verifies the release as on Linux,
// downloads its installer and checks its SHA-256, then runs it silently
// outside every job and waits; the installer's om install restarts om.
// Not elevated, or in a job it cannot leave, as an Open Machine session's,
// it asks the daemon, which runs elevated, to start it.
func (m *machine) update() error {
	if !elevated() || !canLeaveJob() {
		return m.askUpdate()
	}
	if err := m.take(); err != nil {
		return err
	}
	if err := m.installed(); err != nil {
		return err
	}
	current := m.rec.Release
	version, key, err := m.offered("windows-" + current.Channel)
	if err != nil {
		return err
	}
	if version == "" {
		fmt.Fprintf(m.out, "Open Machine %s is current.\n", current.Version)
		return nil
	}
	var list manifest
	if err := signed(key, current.Downloads+"/"+version+"/manifest.json", &list); err != nil {
		return fail("release %s could not be verified (%v). Run: om update", version, err)
	}
	setup := list.Artifacts["x86_64"]
	if list.Format != 1 || list.Product != "openmachine-windows" || list.Version != version || setup.File != "OpenMachine-Setup.exe" ||
		setup.Bytes < 1 || setup.Bytes > maxArchive {
		return fail("release %s has no installer for this PC. Nothing was changed.", version)
	}
	dir := m.path(`updates\` + version)
	defer os.RemoveAll(dir)
	installer := filepath.Join(dir, setup.File)
	held, err := download(current.Downloads+"/"+version+"/"+setup.File, setup.Bytes, setup.SHA256, installer)
	if errors.Is(err, errMismatch) {
		return whole(mismatchLine)
	}
	if err != nil {
		return fail("release %s could not be downloaded (%v). Nothing was changed. Run: om update", version, err)
	}
	defer held.Close()
	fmt.Fprintf(m.out, "Installing Open Machine %s. om restarts in a few seconds; running programs keep running.\n", version)
	m.lock.Close() // the installer's om install takes the installation
	m.lock = nil
	cmd := exec.Command(installer, "/S", "/NS", "/R")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
	err = cmd.Run()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		b, _ := json.Marshal(lastUpdate{Version: version, Code: exit.ExitCode()})
		replace(m.path(`updates\last.json`), b, 0o600)
		return whole(m.lastUpdate())
	}
	if err != nil {
		return fail("the installer of %s could not start (%v). Run: om update", version, err)
	}
	return removeIfAny(m.path(`updates\last.json`))
}

var errMismatch = errors.New("the installer is not the one its manifest names")

// download writes the file at url, of size bytes, to path, and returns it
// open so that no other program can change or replace it, once the SHA-256
// of what is there is digest: the file that runs is the file checked.
func download(url string, size int64, digest, path string) (*os.File, error) {
	os.RemoveAll(filepath.Dir(path))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	err = fetch(url, size, file)
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	name, _ := windows.UTF16PtrFromString(path)
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	held := os.NewFile(uintptr(h), path)
	sum := sha256.New()
	if _, err := io.Copy(sum, held); err != nil || hex.EncodeToString(sum.Sum(nil)) != digest {
		held.Close()
		return nil, cmp.Or(err, errMismatch)
	}
	return held, nil
}

// canLeaveJob reports whether om can start a program outside its job: it
// runs in none, or in one that allows it.
func canLeaveJob() bool {
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil) != nil {
		return true // in no job
	}
	return limits.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK != 0
}

// lastUpdate is the line for the last update while its installer failed, else "".
func (m *machine) lastUpdate() string {
	var last lastUpdate
	b, err := os.ReadFile(m.path(`updates\last.json`))
	if err != nil || json.Unmarshal(b, &last) != nil || !newer(last.Version, m.rec.Release.Version) {
		return "" // an installer since installed it, or a newer one
	}
	return fmt.Sprintf("Open Machine %s did not install (installer exit code %d); %s keeps running. Run om update again.",
		last.Version, last.Code, m.rec.Release.Version)
}

// askUpdate asks the daemon to start om update and prints the release the
// daemon offers as the one it installs.
func (m *machine) askUpdate() error {
	if err := m.load(); err != nil {
		return err
	}
	if err := m.installed(); err != nil {
		return err
	}
	reply, err := m.ask("update")
	if err != nil {
		return whole(m.notRunning())
	}
	if string(reply) != "ok\n" {
		return fail("om update could not start. Run: om update")
	}
	var status struct{ Update string }
	if b, err := m.ask("status"); err == nil && json.Unmarshal(b, &status) == nil && status.Update != "" {
		fmt.Fprintf(m.out, "Installing Open Machine %s. om restarts in a few seconds; running programs keep running.\n", status.Update)
	}
	return nil
}
