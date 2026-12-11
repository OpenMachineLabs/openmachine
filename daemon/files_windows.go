package daemon

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/OpenMachineLabs/openmachine/connector"
	"golang.org/x/sys/windows"
)

// private creates dir if missing and requires a directory no other account
// can change.
func private(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if connector.CheckPrivate(dir) != nil {
		return fmt.Errorf("%w: %s", errRecovery, unsafeText(dir))
	}
	return nil
}

// unsafeText says that path can be changed by other accounts.
func unsafeText(path string) string {
	return path + " can be changed by other accounts, so om stopped. Download Open Machine from openmachine.app and run its installer to repair it."
}

// tryLock takes f's exclusive lock without waiting.
func tryLock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}

// ownLock does nothing: nothing on Windows reads the state lock's process ID.
func ownLock(*os.File) error { return nil }

// openFile is os.OpenFile that refuses a link, a junction or a directory.
func openFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, flag|windows.FILE_FLAG_OPEN_REPARSE_POINT, perm)
	if err != nil {
		return nil, err
	}
	if _, err := regular(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// truncate cuts f to size through a handle of its own: Go opens a file to
// append without the right to truncate it on Windows.
func truncate(f *os.File, size int64) error {
	w, err := openFile(f.Name(), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer w.Close()
	return w.Truncate(size)
}

// regular returns f's information when it is a regular file.
func regular(f *os.File) (windows.ByHandleFileInformation, error) {
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &fi); err != nil {
		return fi, err
	}
	if fi.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return fi, fmt.Errorf("%s is not a regular file", f.Name())
	}
	return fi, nil
}

// syncDir does nothing: Windows has no directory fsync.
func syncDir(string) error { return nil }

// readPrivate reads a bounded regular file that no other account can change
// from a directory that no other account can change.
func readPrivate(dir, name string, max int64) ([]byte, error) {
	return readChecked(filepath.Join(dir, name), max, 0)
}

// intentFile reads the intent file at path, an exact absolute path, as the
// Connector's remote_access.read_intent does: a private parent and a private,
// single-link file.
func intentFile(path string) ([]byte, error) {
	return readChecked(path, 4096, 1)
}

// readChecked reads path, a bounded regular file with links links (any when
// 0), when neither it nor its folder can be changed by another account.
func readChecked(path string, max int64, links uint32) ([]byte, error) {
	for _, p := range []string{filepath.Dir(path), path} {
		if err := connector.CheckPrivate(p); errors.As(err, new(*os.PathError)) {
			return nil, err
		} else if err != nil {
			return nil, errors.New(unsafeText(p))
		}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := regular(f)
	if err != nil || int64(fi.FileSizeHigh)<<32|int64(fi.FileSizeLow) > max || links != 0 && fi.NumberOfLinks != links {
		return nil, errors.New("not a bounded private file")
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errors.New("unreadable")
	}
	return b, nil
}

// stderrDiscarded is true: on Windows the daemon always logs to daemon.log,
// and its supervisor keeps standard error only for a crash.
func stderrDiscarded() bool { return true }

// nodeDir checks the network node's folder as private does, before the connector
// checks it, so an unsafe one stops om with the line that says how to repair it.
func nodeDir(dir string) error { return private(dir) }

// logDir checks the log's folder as private does, but an unsafe one leaves om
// running with an empty log, so its error is the connector's, not the line
// that says om stopped.
func logDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return connector.CheckPrivate(dir)
}

// WriteFile replaces the file at path atomically with data, as the daemon
// writes its state, retrying a rename Windows briefly refuses.
func WriteFile(path string, data []byte) error {
	return replace(filepath.Dir(path), filepath.Base(path), data, 0o600)
}
