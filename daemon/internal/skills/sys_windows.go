package skills

import (
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// lockFile waits for f's exclusive lock.
func lockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))
}

// newLink makes path a directory junction to the folder work: unlike a symbolic link, it
// needs no elevation.
func newLink(work, path string) error {
	if err := os.Mkdir(path, 0o755); err != nil {
		return err
	}
	if err := junction(work, path); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// portableTarget is what a link at path to the folder work holds: work, as a junction holds
// only an absolute path.
func portableTarget(work, _ string) (string, error) { return work, nil }

// junction makes the empty folder path a mount point to the absolute folder work.
func junction(work, path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	substitute, err := windows.UTF16FromString(`\??\` + work)
	if err != nil {
		return err
	}
	printed, _ := windows.UTF16FromString(work)
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	// A mount point's REPARSE_DATA_BUFFER: its tag; the length of what follows these 8 bytes;
	// the offset and length in bytes of each name, which leave out its NUL; then both names.
	b := binary.LittleEndian.AppendUint32(nil, windows.IO_REPARSE_TAG_MOUNT_POINT)
	for _, n := range []int{8 + 2*(len(substitute)+len(printed)), 0, 0, 2 * (len(substitute) - 1), 2 * len(substitute), 2 * (len(printed) - 1)} {
		b = binary.LittleEndian.AppendUint16(b, uint16(n))
	}
	for _, c := range append(substitute, printed...) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	var returned uint32
	return windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &b[0], uint32(len(b)), nil, 0, &returned, nil)
}

// executable says whether a file of the tree dir may be executed. Windows keeps no exec bit,
// so the tree's .om-exec lists those that may; one it does not list, as a file the person
// added, may not.
func executable(dir string) func(name string, info fs.FileInfo) bool {
	data, _ := os.ReadFile(filepath.Join(dir, execList))
	listed := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		listed[strings.TrimSuffix(line, "\n")] = true
	}
	return func(name string, _ fs.FileInfo) bool { return listed[name] }
}

// writeExec writes the tree dir's .om-exec, the paths of files that may be executed, one a
// line, when one may.
func writeExec(dir string, files []file) error {
	var list strings.Builder
	for _, f := range files {
		if f.exec {
			list.WriteString(f.path + "\n")
		}
	}
	if list.Len() == 0 {
		return nil
	}
	return os.WriteFile(filepath.Join(dir, execList), []byte(list.String()), 0o644)
}

// keepable reports whether this machine can keep a file of a version's name: one Windows can
// store.
func keepable(name string) bool { return storable(name) }
