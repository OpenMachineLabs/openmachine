//go:build !windows

package skills

import (
	"io/fs"
	"os"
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

// newLink makes path a symbolic link to the folder work.
func newLink(work, path string) error { return os.Symlink(work, path) }

// executable says whether a file of the tree dir may be executed: its mode says.
func executable(string) func(name string, info fs.FileInfo) bool {
	return func(_ string, info fs.FileInfo) bool { return info.Mode()&0o111 != 0 }
}

// writeExec does nothing: each file's mode holds its exec bit.
func writeExec(string, []file) error { return nil }

// keepable reports whether this machine can keep a file of a version's name: any name
// portable allows.
func keepable(string) bool { return true }
