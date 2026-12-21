package headless

import (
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
// outside the supervisor's job and waits. The installer restarts om.
// A terminal may need to ask the daemon to start the update. Its worker
// has already left the supervisor's job, but Task Scheduler can still
// have it in an outer job that forbids breakaway. Never delegate twice.
func (m *machine) update(fromDaemon bool) error {
	if fromDaemon && !elevated() {
		return fail("the update worker needs administrator privileges.")
	}
	if !fromDaemon && (!elevated() || !canLeaveJob()) {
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
	// Only administrators can change the install folder, so the installer that runs is the one checked.
	dir, err := os.MkdirTemp(Folder(), "update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	installer := filepath.Join(dir, setup.File)
	if err := download(current.Downloads+"/"+version+"/"+setup.File, setup.Bytes, setup.SHA256, installer); err != nil {
		if errors.Is(err, errMismatch) {
			return whole(mismatchLine)
		}
		return fail("release %s could not be downloaded (%v). Nothing was changed. Run: om update", version, err)
	}
	fmt.Fprintf(m.out, "Installing Open Machine %s. om restarts in a few seconds; running programs keep running.\n", version)
	m.lock.Close() // the installer's om install takes the installation
	m.lock = nil
	cmd := exec.Command(installer, "/S", "/NS", "/R")
	cmd.Env = append(os.Environ(), "TMP="+dir, "TEMP="+dir) // what the installer unpacks stays where only administrators write
	if !fromDaemon {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
	}
	err = cmd.Run()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		b, _ := json.Marshal(lastUpdate{Version: version, Code: exit.ExitCode()})
		os.MkdirAll(m.path("updates"), 0o700)
		replace(m.path(`updates\last.json`), b, 0o600)
		return whole(UpdateFailure(m.state, current.Version))
	}
	if err != nil {
		return fail("the installer of %s could not start (%v). Run: om update", version, err)
	}
	return removeIfAny(m.path(`updates\last.json`))
}

var errMismatch = errors.New("the installer is not the one its manifest names")

// download writes the file at url, of size bytes, to path, and requires its SHA-256.
func download(url string, size int64, digest, path string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	sum := sha256.New()
	if err := fetch(url, size, io.MultiWriter(file, sum)); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != digest {
		return errMismatch
	}
	return file.Close()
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

// UpdateFailure reports the last failed installer while it is newer than current.
func UpdateFailure(state, current string) string {
	var last lastUpdate
	b, err := os.ReadFile(filepath.Join(state, `updates\last.json`))
	if err != nil || json.Unmarshal(b, &last) != nil || !newer(last.Version, current) {
		return "" // an installer since installed it, or a newer one
	}
	return fmt.Sprintf("Open Machine %s did not install (installer exit code %d); %s keeps running. Run om update again.",
		last.Version, last.Code, current)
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
