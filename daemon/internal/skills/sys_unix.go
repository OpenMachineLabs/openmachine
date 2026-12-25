//go:build !windows

package skills

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// lockFile waits for f's exclusive lock.
func lockFile(f *os.File) error {
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != syscall.EINTR {
			return err
		}
	}
}

// newLink makes path a symbolic link to to.
func newLink(to, path string) error { return os.Symlink(to, path) }

// portableTarget is what a link at path to the folder work holds: work from the folder that
// really holds path, so that the link works under another home and names no account.
func portableTarget(work, path string) (string, error) {
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Rel(dir, work)
}

// executable says whether a file of the tree dir may be executed: its mode says.
func executable(string) func(name string, info fs.FileInfo) bool {
	return func(_ string, info fs.FileInfo) bool { return info.Mode()&0o111 != 0 }
}

// writeExec does nothing: each file's mode holds its exec bit.
func writeExec(string, []file) error { return nil }

// keepable reports whether this machine can keep a file of a version's name: any name
// portable allows.
func keepable(string) bool { return true }
