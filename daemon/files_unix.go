//go:build !windows

package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// private creates dir owner-only if missing and requires an owner-only directory of this user.
func private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st := fi.Sys().(*syscall.Stat_t); !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 || st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%w: Code state %s must be an owner-only directory of this user", errRecovery, dir)
	}
	return nil
}

// tryLock takes f's exclusive lock without waiting.
func tryLock(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

// ownLock writes this process's ID into the state lock f, for om to end it.
func ownLock(f *os.File) error {
	err := f.Truncate(0)
	if err == nil {
		_, err = f.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
	}
	return err
}

// openFile is os.OpenFile that follows no link and never waits on a FIFO.
func openFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	return os.OpenFile(path, flag|unix.O_NOFOLLOW|unix.O_NONBLOCK, perm)
}

// truncate cuts f to size.
func truncate(f *os.File, size int64) error { return f.Truncate(size) }

// syncDir makes dir's entries durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// readPrivate reads a bounded, owner-only regular file from an owner-only
// directory, following no link.
func readPrivate(dir, name string, max int64) ([]byte, error) {
	d, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(d)
	if mode, _, err := owned(d, unix.S_IFDIR); err != nil || mode&0o077 != 0 {
		return nil, errors.New("not an owner-only directory")
	}
	return readAt(d, name, max, func(mode uint32, links uint64) bool { return mode&0o077 == 0 })
}

// owned stats fd, which must be of type kind and owned by this user, and
// returns its permission bits.
func owned(fd int, kind uint32) (uint32, unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, st, err
	}
	if uint32(st.Mode)&unix.S_IFMT != kind || st.Uid != uint32(os.Getuid()) {
		return 0, st, errors.New("not owned")
	}
	return uint32(st.Mode) & 0o7777, st, nil
}

// readAt reads name in dir: a bounded regular file of this user, whose mode and link count ok accepts.
func readAt(dir int, name string, max int64, ok func(mode uint32, links uint64) bool) ([]byte, error) {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	mode, st, err := owned(fd, unix.S_IFREG)
	if err != nil || st.Size > max || !ok(mode, uint64(st.Nlink)) {
		return nil, errors.New("not a bounded private file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errors.New("unreadable")
	}
	return b, nil
}

// intentFile reads the intent file at path, an exact absolute path, as the
// Connector's remote_access.read_intent does: walked without following
// links, from an owner-only parent, a single-link 0600 file.
func intentFile(path string) ([]byte, error) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	for _, part := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	defer unix.Close(fd)
	if mode, _, err := owned(fd, unix.S_IFDIR); err != nil || mode != 0o700 {
		return nil, errors.New("intent parent is not owner-only")
	}
	return readAt(fd, parts[len(parts)-1], 4096, func(mode uint32, links uint64) bool { return mode == 0o600 && links == 1 })
}

// stderrDiscarded reports whether standard error is closed or /dev/null, as
// launchd leaves a Mac's agent.
func stderrDiscarded() bool {
	var stderr, null unix.Stat_t
	if err := unix.Fstat(2, &stderr); err == nil {
		if unix.Stat(os.DevNull, &null) != nil || stderr.Mode&unix.S_IFMT != unix.S_IFCHR || stderr.Rdev != null.Rdev {
			return false
		}
	}
	return true
}

// nodeDir leaves the network node's folder to the connector's own check.
func nodeDir(string) error { return nil }

// logDir is private: an unsafe log folder leaves om running with an empty log.
func logDir(dir string) error { return private(dir) }
