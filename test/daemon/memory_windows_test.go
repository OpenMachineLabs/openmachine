package daemon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// shortTemp is where a test makes a home of a short path, or a temporary folder.
var shortTemp = os.Getenv("TEMP")

// lockMemory takes the lock om memory takes on the store's folder root, LockFileEx on its
// .lock, until unlock.
func lockMemory(t *testing.T, root string) (unlock func()) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped)); err != nil {
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// fileIndex is the file index of the file at path.
func fileIndex(path string, _ fs.FileInfo) uint64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var fi windows.ByHandleFileInformation
	windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &fi)
	return uint64(fi.FileIndexHigh)<<32 | uint64(fi.FileIndexLow)
}

// %TEMP%, inside the profile, is temporary as /tmp is: a folder in it keeps a store of its
// own, and one beside it in the profile writes the person's.
func TestMemoryTempInProfile(t *testing.T) {
	m := memHome(t)
	temp := filepath.Join(m.home, "AppData", "Local", "Temp")
	if err := os.MkdirAll(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", temp)
	scratch := filepath.Join(m.home, ".openmachine", "scratch")
	m.new(memDoc(memNote), "record")
	if _, err := os.Stat(scratch); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a write in the profile made a store of its own: %v", err)
	}
	m.dir = filepath.Join(temp, "case")
	m.repo(m.dir, "")
	m.new(memDoc(memNote), "record")
	if stores, _ := os.ReadDir(scratch); len(stores) != 1 {
		t.Errorf("a write in %%TEMP%% made %d stores of its own; want 1", len(stores))
	}
}

// On Windows the store is in the profile folder of om's account, whatever HOME and USERPROFILE say.
func TestMemoryAccountHomeOnWindows(t *testing.T) {
	profile := os.Getenv("USERPROFILE")
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if home, err := daemon.AccountHome(); err != nil || profile == "" || !strings.EqualFold(home, profile) {
		t.Errorf("the account's home is %q, %v; want %q", home, err, profile)
	}
}
