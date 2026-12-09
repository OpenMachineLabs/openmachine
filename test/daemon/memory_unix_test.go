//go:build !windows

package daemon

import (
	"io/fs"
	"os"
	"syscall"
	"testing"
)

// shortTemp is where a test makes a home of a short path, or a temporary folder.
const shortTemp = "/tmp"

// lockMemory takes the lock om memory takes on the store's folder root, a flock of the
// folder, until unlock.
func lockMemory(t *testing.T, root string) (unlock func()) {
	t.Helper()
	f, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// fileIndex is the inode of the file at path, which info describes.
func fileIndex(_ string, info fs.FileInfo) uint64 { return info.Sys().(*syscall.Stat_t).Ino }
