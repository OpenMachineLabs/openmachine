//go:build !windows

package memory

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
)

// noFollow opens a file of the store itself, never what a link names, and never waits on a fifo.
const noFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// stops are the signals from outside that end om memory view.
var stops = []os.Signal{os.Interrupt, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTERM}

var macTemp = regexp.MustCompile(`(?i)^/private/var/folders/[^/]+/[^/]+/T(/|$)`)

// lockRoot takes the lock of the store's folder root, a flock of the folder itself, held
// until the file it returns is closed.
func lockRoot(root string) (*os.File, error) {
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// fileID is the device and inode of what path names, not following a last link, and how
// many names it has.
func fileID(path string) (dev, ino, links uint64, err error) {
	var st syscall.Stat_t
	err = syscall.Lstat(path, &st)
	return uint64(st.Dev), st.Ino, uint64(st.Nlink), err
}

// syncDir keeps what was linked or renamed in dir on the disk.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// tempRoot is the temporary root path is in, or "" when it is in none or in the home: /tmp,
// /var/tmp, /dev/shm and a Mac's per-user temporary folder, with their links resolved.
func tempRoot(path, home string) string {
	if within(path, home) {
		return ""
	}
	if m := macTemp.FindString(path); runtime.GOOS == "darwin" && m != "" {
		return strings.TrimSuffix(m, "/")
	}
	for _, name := range []string{"/tmp", "/var/tmp", "/dev/shm"} {
		if root, err := filepath.EvalSymlinks(name); err == nil && within(path, root) {
			return root
		}
	}
	return ""
}
