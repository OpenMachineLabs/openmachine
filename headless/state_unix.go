//go:build !windows

package headless

import (
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/unix"
)

// What om reads of the machine it runs on; tests replace them.
var (
	// User is the OS user om runs as.
	User = user.Current
	// Root prefixes the system's own paths: /run, /etc/systemd/system and /usr/local/bin.
	Root = ""
)

// open finds the installation of the user om runs as; load or take reads it.
func open(stdout, stderr io.Writer) (*machine, error) {
	u, err := User()
	if err != nil {
		return nil, fail("this OS user cannot be read (%v).", err)
	}
	uid, err := strconv.Atoi(u.Uid)
	home, _ := os.UserHomeDir()
	self, serr := Executable()
	if serr == nil {
		self, serr = filepath.EvalSymlinks(self)
	}
	if err != nil || serr != nil || !filepath.IsAbs(home) {
		return nil, fail("this user's HOME or om's own path cannot be read.")
	}
	// Open Machine runs from HOME: in another user's, that user could replace what this one runs.
	if fi, err := os.Stat(home); err != nil || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fail("HOME (%s) is not %s's own directory. Run this as the user Open Machine is for, with that user's HOME.", home, u.Username)
	}
	return &machine{home: home, account: u.HomeDir, user: u.Username, uid: uid, state: daemon.StateDir(home), bundle: filepath.Dir(self),
		out: stdout, err: stderr}, nil
}

// take takes the installation for this command, since one changes it at a time, and reads it.
func (m *machine) take() error {
	if err := os.MkdirAll(m.state, 0o700); err != nil {
		return fail("%s cannot be created (%v).", m.state, err)
	}
	// As the daemon requires. Root reads any directory, and what this state records is run.
	if fi, err := os.Stat(m.state); err != nil || fi.Mode().Perm()&0o077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fail("%s must be this user's own directory with mode 700.", m.state)
	}
	f, err := os.OpenFile(m.path("headless.lock"), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err == nil {
		if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			f.Close()
			return fail("another om command is running. Run this one again when it ends.")
		}
	}
	if err != nil {
		return fail("%s cannot be opened (%v).", m.path("headless.lock"), err)
	}
	m.lock = f
	return m.load()
}

// replace replaces path atomically and durably with data and mode perm.
func replace(path string, data []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		if err = f.Chmod(perm); err == nil {
			err = f.Sync()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	// Durable before it returns: an operation ID is recorded before its effect is sent.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
