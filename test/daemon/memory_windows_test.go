package daemon

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// shortTemp is where a test makes a home of a short path, or a temporary folder.
var shortTemp = os.Getenv("TEMP")

// memOM is the om the memory tests start by its full path, as om names the root om.exe, and
// memWord the shell word a line names it by.
const (
	memOM   = "C:/x/bin/om.exe"
	memWord = "'" + memOM + "'"
)

// memOnPath returns memOM: om on Windows starts as the root om.exe by its full path, never by
// a name PATH holds.
func memOnPath(*testing.T, string) (self, om string) { return memOM, memOM }

// memShut keeps om from listing the folder at path until reopen, or the test's end: it holds
// the one handle Windows then lets open it.
func memShut(t *testing.T, path string) (reopen func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	reopen = sync.OnceFunc(func() { windows.CloseHandle(h) })
	t.Cleanup(reopen)
	return reopen
}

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
	m.new(memDoc(memNote), "record", "--for", "none")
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

// A file another program holds open for a moment, which Windows lets no rename replace, still
// takes the stub forget wrote on another machine: the pull waits for it.
func TestMemorySyncStubOverOpenFile(t *testing.T) {
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	id := a.mem().new(memDoc(memNote), "record")
	n.converge("the file on both machines", func() bool { return len(b.stored()) == 1 && n.alike(a, b) })
	path := slices.Collect(maps.Keys(a.stored()))[0]
	f, err := os.Open(a.path(".openmachine/memory/" + path))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(1500*time.Millisecond, func() { f.Close() })
	if code, _, errs := b.mem().run("", "forget", id, "--author", "bella", "--reason", "asked to"); code != 0 {
		t.Fatalf("forget: %s", errs)
	}
	n.converge("the stub on A", func() bool { return n.alike(a, b) })
	if slices.ContainsFunc(n.cloud.memReports("dev_1"), func(r *scMemReport) bool { return r.Failed["dev_2"] != "" }) {
		t.Errorf("A's copy of the stub failed while its file was open")
	}
}
