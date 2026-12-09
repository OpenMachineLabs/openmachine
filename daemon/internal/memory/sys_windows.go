package memory

import (
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// noFollow opens a file of the store itself, never what a reparse point names: the caller
// refuses one that is not a regular file.
const noFollow = windows.FILE_FLAG_OPEN_REPARSE_POINT

// stops are the signals from outside that end om memory view: Windows sends a console's
// close, a log off and a shut down as SIGTERM.
var stops = []os.Signal{os.Interrupt, syscall.SIGTERM}

// lockRoot takes the lock of the store's folder root, LockFileEx on its .lock, since a folder
// cannot be locked, held until the file it returns is closed.
func lockRoot(root string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped)); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// fileID is the volume serial number and file index of what path names, not following a
// last reparse point, and how many names it has.
func fileID(path string) (dev, ino, links uint64, err error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, 0, err
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0, 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &fi)
	return uint64(fi.VolumeSerialNumber), uint64(fi.FileIndexHigh)<<32 | uint64(fi.FileIndexLow), uint64(fi.NumberOfLinks), err
}

// syncDir does nothing: Windows cannot flush a folder.
func syncDir(string) error { return nil }

// tempRoot is %TEMP%, with its links resolved, when path is in it, or "": it counts as
// temporary as /tmp does, though it is inside the profile. A path in a home that is itself
// in %TEMP% is the home's, as one under /tmp is.
func tempRoot(path, home string) string {
	root, err := filepath.EvalSymlinks(os.Getenv("TEMP"))
	if err != nil || !within(path, root) || within(path, home) && !within(root, home) {
		return ""
	}
	return root
}
