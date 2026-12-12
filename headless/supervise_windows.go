package headless

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/connector"
	"golang.org/x/sys/windows"
)

// supervise is omw.exe supervise, which the task runs: one at a time, it
// removes older versions and keeps this version's daemon running in a job
// that ends with it, until headless.json is gone.
func (m *machine) supervise() error {
	if connector.CheckPrivate(m.state) != nil {
		return unsafeLine(m.state)
	}
	lock, err := os.OpenFile(m.path("supervise.lock"), os.O_RDWR|os.O_CREATE|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if windows.LockFileEx(windows.Handle(lock.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}) != nil {
		return nil // another supervisor runs
	}
	if err := ownJob(); err != nil {
		return err
	}
	m.removeOld()
	for wait := time.Second; ; wait = min(2*wait, 30*time.Second) {
		if err := m.load(); err != nil {
			return err
		}
		if _, err := os.Stat(m.path("headless.json")); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		start := time.Now()
		if err := m.runDaemon(); err != nil {
			return err
		}
		if time.Since(start) >= time.Minute {
			wait = time.Second
		}
		time.Sleep(wait)
	}
}

// ownJob puts the supervisor in a job that ends its processes when it ends
// and lets them break away.
func ownJob() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess()) // the job stays open until the supervisor exits
}

// runDaemon runs this version's daemon until it exits, keeping its stderr in
// daemon.crash only when it fails.
func (m *machine) runDaemon() error {
	version := filepath.Dir(m.bundle)
	crash, err := os.Create(m.path("daemon.crash"))
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(m.bundle, "om.exe"), "daemon", "-core-python", filepath.Join(version, "core", bundlePython),
		"-bash", filepath.Join(version, "bash"), "-login", m.rec.Login)
	cmd.Env = append(os.Environ(), "TS_DISABLE_FEATURE=useproxy")
	cmd.Stderr = crash
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	err = cmd.Run()
	crash.Close()
	if err == nil {
		os.Remove(crash.Name())
	}
	return nil
}

// removeOld removes each version older than this one that no program runs
// from: renamed to <version>.delete, which Windows refuses while it is in
// use, then deleted, with any .delete folder left before.
func (m *machine) removeOld() {
	versions := filepath.Dir(filepath.Dir(m.bundle))
	mine := filepath.Base(filepath.Dir(m.bundle))
	entries, _ := os.ReadDir(versions)
	for _, e := range entries {
		path := filepath.Join(versions, e.Name())
		if versionForm.MatchString(e.Name()) && newer(mine, e.Name()) && os.Rename(path, path+".delete") == nil {
			path += ".delete"
		}
		if strings.HasSuffix(path, ".delete") {
			os.RemoveAll(path)
		}
	}
}
