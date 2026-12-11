//go:build !windows

package daemon

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// shortTemp is where a test makes a home of a short path, or a temporary folder.
const shortTemp = "/tmp"

// memOM is the om the memory tests start by its full path, and memWord the shell word a line names it by.
const (
	memOM   = "/x/bin/om"
	memWord = memOM
)

// memOnPath puts an om in bin, for PATH to hold, and returns the name to start it by and the
// full path setup finds it at.
func memOnPath(t *testing.T, bin string) (self, om string) {
	t.Helper()
	om = filepath.Join(bin, "om")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(om, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return "om", om
}

// memShut keeps this account from reading the file or folder at path, by its mode, until reopen.
func memShut(t *testing.T, path string) (reopen func()) {
	t.Helper()
	info, err := os.Stat(path)
	if err == nil {
		err = os.Chmod(path, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() { os.Chmod(path, info.Mode().Perm()) }
}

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

// A folder of records the store cannot look at may hold any ID, so a pull writes no new file
// while it is shut, and never a second file of an ID that folder holds. Windows has no folder
// one may list and not look in.
func TestMemorySyncHeldInAShutFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root looks in any folder")
	}
	t.Parallel()
	n := memNet(t, "dev_1", "dev_2")
	a, b := n.machines[0], n.machines[1]
	n.converge("both reported", func() bool { return n.alike(a, b) })
	id := memNoteID(time.Now().Add(-time.Hour), 1)
	b.write(".openmachine/memory/aaa/records/"+id+".md", memNoteText(id))
	shut := b.path(".openmachine/memory/aaa/records")
	os.Chmod(shut, 0o600)
	t.Cleanup(func() { os.Chmod(shut, 0o700) })
	a.write(".openmachine/memory/app/records/"+id+".md", memNoteText(id))
	first := a.mem().new(memDoc(memNote), "record")
	asked := len(a.memExports())
	n.converge("B asked A", func() bool { return len(a.memExports()) > asked })
	if got := b.stored(); len(got) != 1 {
		t.Errorf("B wrote beside a folder it cannot look in: %v", got)
	}
	os.Chmod(shut, 0o700)
	second := a.mem().new(memDoc(memNote, `title: "Second"`), "record")
	n.converge("A's records on B", func() bool {
		got := b.stored()
		_, one := got["app/records/"+first+".md"]
		_, two := got["app/records/"+second+".md"]
		return one && two
	})
	if _, ok := b.stored()["app/records/"+id+".md"]; ok || strings.Contains(b.read(".openmachine/memory-received"), id) {
		t.Errorf("B took a second file of an ID it holds: %v", b.stored())
	}
}
