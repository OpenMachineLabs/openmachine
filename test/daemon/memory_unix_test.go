//go:build !windows

package daemon

import (
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"syscall"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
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

// The store is in the home the user database names, whatever $HOME says, as in a Read only or
// Workspace session, whose HOME is its sandbox home.
func TestMemoryAccountHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	if home, err := daemon.AccountHome(); err != nil || home != u.HomeDir || home == os.Getenv("HOME") {
		t.Errorf("the account's home is %q, %v; want %q", home, err, u.HomeDir)
	}
}
