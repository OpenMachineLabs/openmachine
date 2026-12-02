package skills

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The limits of a skill, counted as it is read, unpacked or downloaded.
const (
	maxFile  = 1 << 20
	maxSkill = 16 << 20
	maxFiles = 512
)

// A file is one regular file of a skill.
type file struct {
	path string // in the skill's folder, /-separated, NFC
	data []byte
	exec bool // any execute bit
}

// A tree is a skill as it was read: its regular files in path order, and whatever else its
// folder held, which no skill may.
type tree struct {
	folder  string // the folder's name, or "" when the skill came with none
	files   []file
	refused []finding
	size    int
}

func (t *tree) refuse(text, file string) {
	t.refused = append(t.refused, finding{toRefuse, text, file, 0})
}

// ignored reports whether an entry at path is no part of a skill: a repository's own
// folder, or what a Mac leaves beside files.
func ignored(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), func(name string) bool {
		return name == ".git" || name == "__MACOSX" || name == ".DS_Store"
	})
}

// other says what an entry is that is neither a file nor a folder.
func other(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "a symbolic link"
	case mode&fs.ModeNamedPipe != 0:
		return "a pipe"
	}
	return "a device"
}

// put adds the regular file at path, read from r, and reports whether more may follow: a
// limit passed ends the reading.
func (t *tree) put(name string, exec bool, r io.Reader) bool {
	spelled := norm.NFC.String(name)
	switch {
	case !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl):
		t.refuse("a file whose name is not plain text", oneLine(strings.ToValidUTF8(name, "?")))
		return true
	case slices.ContainsFunc(t.files, func(f file) bool { return f.path == spelled }):
		t.refuse("two files of one name", spelled)
		return true
	case len(t.files) == maxFiles:
		t.refuse("more than 512 files", "")
		return false
	}
	data, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	switch t.size += len(data); {
	case err != nil:
		t.refuse("a file that cannot be read: "+reason(err), spelled)
	case len(data) > maxFile:
		t.refuse("a file over 1 MiB", spelled)
	case t.size > maxSkill:
		t.refuse("more than 16 MiB", "")
	default:
		t.files = append(t.files, file{spelled, data, exec})
		return true
	}
	return false
}

func (t *tree) sort() {
	slices.SortFunc(t.files, func(a, b file) int { return strings.Compare(a.path, b.path) })
}

func (t *tree) file(path string) *file {
	if i := slices.IndexFunc(t.files, func(f file) bool { return f.path == path }); i >= 0 {
		return &t.files[i]
	}
	return nil
}

// digest names the skill's content: the SHA-256 of one line for each file, "<the file's
// SHA-256> <644, or 755 with an execute bit> <path>", in the order of the paths' bytes. Folders
// are not counted, so every computer computes the same one.
func (t *tree) digest() string {
	var lines bytes.Buffer
	for _, f := range t.files {
		mode := "644"
		if f.exec {
			mode = "755"
		}
		fmt.Fprintf(&lines, "%x %s %s\n", sha256.Sum256(f.data), mode, f.path)
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(lines.Bytes()))
}

// readDir reads the skill in dir, a folder named folder.
func readDir(dir, folder string) *tree {
	t := &tree{folder: folder}
	err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, at)
		switch rel = filepath.ToSlash(rel); {
		case rel == ".":
		case ignored(rel):
			if d.IsDir() {
				return fs.SkipDir
			}
		case d.IsDir():
		case !d.Type().IsRegular():
			t.refuse(other(d.Type()), rel)
		default:
			f, err := os.Open(at)
			if err != nil {
				return err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return err
			} else if !info.Mode().IsRegular() {
				t.refuse(other(info.Mode()), rel)
			} else if !t.put(rel, info.Mode()&0o111 != 0, f) {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		t.refuse("a folder that cannot be read: "+reason(err), "")
	}
	t.sort()
	return t
}

// write makes dir, which must not be there, and the skill's files in it.
func (t *tree) write(dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for _, f := range t.files {
		at := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if f.exec {
			mode = 0o755
		}
		out, err := os.OpenFile(at, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = out.Write(f.data)
		if closed := out.Close(); err == nil {
			err = closed
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// stage writes the checked skill t to its staged folder and returns it. A copy that does
// not read back under t's digest is no copy: a file system that folds two names into one
// would make it.
func (p paths) stage(scope, name string, t *tree) (string, error) {
	digest := t.digest()
	staged := p.staged(scope, digest)
	if err := os.RemoveAll(staged); err != nil {
		return "", unwritable(staged, err)
	} else if err := os.MkdirAll(staged, 0o700); err != nil {
		return "", unwritable(staged, err)
	} else if err := t.write(filepath.Join(staged, name)); err != nil {
		os.RemoveAll(staged)
		return "", unwritable(staged, err)
	} else if readDir(filepath.Join(staged, name), name).digest() != digest {
		os.RemoveAll(staged)
		return "", fmt.Errorf("%s cannot be installed: its files do not read back from this computer's disk as they were written", name)
	}
	return filepath.Join(staged, name), nil
}

// install puts the staged skill t in use as name, under the approval given, with the lock
// held. The version it replaces moves to the versions kept, where the one now in use never
// is; past the limit the oldest goes. It changes e only once the files are in place.
func (p paths) install(l *lockFile, name string, t *tree, from source, by approval) error {
	key, digest := personal+"/"+name, t.digest()
	e := l.Skills[key]
	staged, err := p.stage(personal, name, t)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Dir(staged))
	dir := p.dir(personal, name)
	if e == nil {
		// A folder the lock does not name is what a command that was stopped left.
		if err := os.RemoveAll(dir); err != nil {
			return unwritable(dir, err)
		}
		e = &entry{Scope: personal, Status: "active"}
	} else if err := p.retire(name, e); err != nil {
		return err
	}
	if err := os.Rename(staged, dir); err != nil {
		return unwritable(dir, err)
	}
	e.Source, e.Digest, e.Approved = from, digest, by
	e.Newer = nil
	if from.Type == "git" {
		e.Newer = &newer{CheckedAt: by.At}
	}
	l.Skills[key] = e
	return p.prune(name, e)
}

// retire moves the version of e in use to the versions kept.
func (p paths) retire(name string, e *entry) error {
	to := p.earlier(e.Scope, name, e.Digest)
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return unwritable(to, err)
	} else if err := os.RemoveAll(to); err != nil {
		return unwritable(to, err)
	} else if err := os.Rename(p.dir(e.Scope, name), to); err != nil {
		return unwritable(to, err)
	}
	e.Versions = append(e.Versions, version{e.Digest, e.Approved.At, e.Source.Commit, e.Approved})
	return nil
}

// prune keeps of e's earlier versions one for each digest, never the one in use, and the
// newest ten.
func (p paths) prune(name string, e *entry) error {
	slices.SortStableFunc(e.Versions, func(a, b version) int { return strings.Compare(b.At, a.At) })
	var keep []version
	for _, v := range e.Versions {
		same := func(k version) bool { return k.Digest == v.Digest }
		if v.Digest != e.Digest && !slices.ContainsFunc(keep, same) && len(keep) < kept {
			keep = append(keep, v)
		} else if !slices.ContainsFunc(keep, same) {
			if err := os.RemoveAll(p.earlier(e.Scope, name, v.Digest)); err != nil {
				return unwritable(p.earlier(e.Scope, name, v.Digest), err)
			}
		}
	}
	e.Versions = keep
	return nil
}

// restore puts the kept version v of e back in use, with the lock held, and keeps the one
// it replaces. A kept copy that no longer reads under its digest is not restored.
func (p paths) restore(name string, e *entry, v version) error {
	from := p.earlier(e.Scope, name, v.Digest)
	if readDir(from, name).digest() != v.Digest {
		return fmt.Errorf("the copy of %s kept as %s no longer matches its digest: nothing changed", name, short(v.Digest))
	} else if err := p.retire(name, e); err != nil {
		return err
	} else if err := os.Rename(from, p.dir(e.Scope, name)); err != nil {
		return unwritable(p.dir(e.Scope, name), err)
	}
	e.Digest, e.Approved, e.Source.Commit, e.Newer = v.Digest, v.Approved, v.Commit, nil
	return p.prune(name, e)
}

// sweep deletes what was staged a day ago and never installed.
func (p paths) sweep() {
	scopes, _ := os.ReadDir(p.store)
	for _, scope := range scopes {
		dir := filepath.Join(p.store, scope.Name(), ".staged")
		staged, _ := os.ReadDir(dir)
		for _, s := range staged {
			if info, err := s.Info(); err == nil && time.Since(info.ModTime()) > 24*time.Hour {
				os.RemoveAll(filepath.Join(dir, s.Name()))
			}
		}
	}
}

// short is a digest's first 12, as a person reads and types it.
func short(digest string) string { return hex(digest)[:min(12, len(hex(digest)))] }

// inside returns an archive entry's path, cleaned, or an error for one that would leave
// the folder the archive is unpacked in.
func inside(name string) (string, error) {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '\\' })
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) || slices.Contains(parts, "..") ||
		len(name) > 1 && name[1] == ':' && unicode.IsLetter(rune(name[0])) {
		return "", errors.New("an entry outside the folder")
	}
	if name = path.Clean(name); name == "." {
		return "", nil
	}
	return name, nil
}
