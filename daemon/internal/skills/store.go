package skills

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

// A store is the folders of one home: .openmachine/skills, where versions and working copies
// are kept, skills.lock beside it, and the folders agents read.
type store struct {
	home string // the account home
	base string // home/.openmachine
	root string // base/skills
}

func newStore(home string) *store {
	base := filepath.Join(home, ".openmachine")
	return &store{home: home, base: base, root: filepath.Join(base, "skills")}
}

func (s *store) lockFile() string { return filepath.Join(s.base, "skills.lock") }
func (s *store) scoped() string   { return filepath.Join(s.root, scope) }

// work is the working copy agents read through links.
func (s *store) work(name string) string { return filepath.Join(s.scoped(), name) }

// kept is where a version of name is kept, the one in use included.
func (s *store) kept(name, digest string) string {
	return filepath.Join(s.scoped(), ".versions", name, id(digest))
}

// staged is where a version of name waits: fetched and checked, not installed.
func (s *store) staged(name, digest string) string {
	return filepath.Join(s.scoped(), ".staged", id(digest), name)
}

// tilde is path as om prints it, from ~ when it is in the home.
func (s *store) tilde(path string) string {
	if rest, ok := strings.CutPrefix(path, s.home+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}

// agents are the folders skills are linked into: every agent's but Claude Code's; Claude
// Code's own, used only while ~/.claude exists; and, while ~/.omp/agent exists, Oh My Pi's
// own, which it reads also where the person turned its reading of ~/.agents off.
func (s *store) agents() []string {
	folders := []string{filepath.Join(s.home, ".agents", "skills"), filepath.Join(s.home, ".claude", "skills")}
	omp := filepath.Join(s.home, ".omp", "agent")
	if info, err := os.Stat(omp); err == nil && info.IsDir() {
		folders = append(folders, filepath.Join(omp, "skills"))
	}
	return folders
}

// within reports whether path is inside the store's folder.
func (s *store) within(path string) bool {
	return strings.HasPrefix(filepath.Clean(path), s.root+string(filepath.Separator))
}

// isDir reports whether path is a folder, itself and not a link to one.
func isDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// readTree reads the regular files under dir as a skill's files, by path from dir, leaving
// out what every skill leaves out. A file over a file's limit is listed unread, and reading
// stops once there are more files than a skill may hold. A link or a device is an error
// that names it.
func readTree(dir string) ([]file, error) {
	var files []file
	exec := executable(dir)
	err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(dir, at)
		name = filepath.ToSlash(name)
		if name == "." {
			return nil
		} else if ignored(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		} else if d.IsDir() {
			return nil
		} else if !d.Type().IsRegular() {
			return &irregular{name: name, link: d.Type()&fs.ModeSymlink != 0}
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f := file{path: name, exec: exec(name, info), over: info.Size() > maxFile}
		if !f.over {
			if f.data, err = os.ReadFile(at); err != nil {
				return err
			}
		}
		if files = append(files, f); len(files) > maxFiles {
			return filepath.SkipAll
		}
		return nil
	})
	return files, err
}

// An irregular is a link or a device where a skill's file would be.
type irregular struct {
	name string
	link bool
}

func (e *irregular) Error() string { return e.name + " is not a regular file" }

// writeTree writes files as the folder dir, which must not exist: under a temporary name
// first, so that the folder appears whole or not at all.
func writeTree(dir string, files []file) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"."+random()+".tmp")
	if err := os.Mkdir(temporary, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	for _, f := range files {
		if !filepath.IsLocal(filepath.FromSlash(f.path)) {
			// The check refuses such a path; nothing is ever written outside the folder.
			return errors.New("a file's path leaves its folder")
		}
		path := filepath.Join(temporary, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := fs.FileMode(0o644)
		if f.exec {
			mode = 0o755
		}
		if err := os.WriteFile(path, f.data, mode); err != nil {
			return err
		}
		// The mode is the version's whatever the umask, since it is part of the version's ID.
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	}
	if err := writeExec(temporary, files); err != nil {
		return err
	}
	return fsys.Rename(temporary, dir)
}

// replaceTree puts files in place of the folder dir, which may exist: an agent may find no
// folder for an instant, never a half-written one.
func replaceTree(dir string, files []file) error {
	fresh := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"."+random()+".new")
	if err := writeTree(fresh, files); err != nil {
		return err
	}
	old := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"."+random()+".old")
	if err := fsys.Rename(dir, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		os.RemoveAll(fresh)
		return err
	}
	if err := fsys.Rename(fresh, dir); err != nil {
		fsys.Rename(old, dir)
		os.RemoveAll(fresh)
		return err
	}
	return os.RemoveAll(old)
}

// load reads the version at dir and checks that its content is digest: a version that does
// not match its ID is never used.
func load(dir, digest string) ([]file, bool) {
	files, err := readTree(dir)
	if err != nil || len(files) > maxFiles || slices.ContainsFunc(files, func(f file) bool { return f.over }) {
		return nil, false
	}
	for i := range files {
		name, ok := portable(files[i].path)
		if !ok {
			return nil, false
		}
		files[i].path = name
	}
	return files, identify(files) == digest
}

// keep writes files as a kept version of name unless it is kept already, and intact.
func (s *store) keep(name, digest string, files []file) error {
	dir := s.kept(name, digest)
	if _, ok := load(dir, digest); ok {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return writeTree(dir, files)
}

// stage writes files as a staged version of name unless it is staged already, and intact;
// either way the version's folder is then the last staged.
func (s *store) stage(name, digest string, files []file) error {
	dir := s.staged(name, digest)
	if _, ok := load(dir, digest); ok {
		now := time.Now()
		return os.Chtimes(filepath.Dir(dir), now, now)
	}
	if err := os.RemoveAll(filepath.Dir(dir)); err != nil {
		return err
	}
	return writeTree(dir, files)
}

// held reads a version of name this machine holds, kept or staged.
func (s *store) held(name, digest string) ([]file, bool) {
	if files, ok := load(s.kept(name, digest), digest); ok {
		return files, true
	}
	return load(s.staged(name, digest), digest)
}

// edited reports whether the working copy at dir no longer has files as they are: one of
// them is changed or missing. Files added beside them, such as a script's output, are not
// an edit.
func edited(dir string, files []file) bool {
	exec := executable(dir)
	for _, f := range files {
		path := filepath.Join(dir, filepath.FromSlash(f.path))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(f.data)) || exec(f.path, info) != f.exec {
			return true
		}
		if !sameFile(path, f.data) {
			return true
		}
	}
	return false
}

// sameFile reports whether the file at path holds data.
func sameFile(path string, data []byte) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	held, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
	return err == nil && bytes.Equal(held, data)
}

// versions lists the versions of name in .versions whose content matches their ID, the
// folder written last first, each with when it was written and no approval.
func (s *store) versions(name string) []kept {
	dir := filepath.Join(s.scoped(), ".versions", name)
	entries, _ := os.ReadDir(dir)
	var all []kept
	written := map[string]time.Time{}
	for _, e := range entries {
		digest := "sha256:" + e.Name()
		if !digestForm.MatchString(digest) {
			continue
		}
		if _, ok := load(filepath.Join(dir, e.Name()), digest); ok {
			if info, err := e.Info(); err == nil {
				written[digest] = info.ModTime()
			}
			all = append(all, kept{Digest: digest, At: stamp(written[digest])})
		}
	}
	slices.SortStableFunc(all, func(a, b kept) int { return written[b.Digest].Compare(written[a.Digest]) })
	return all
}

// folders lists the skill folders under the scope: every folder there but the dot folders,
// which are never skills.
func (s *store) folders() []string {
	entries, _ := os.ReadDir(s.scoped())
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && isDir(filepath.Join(s.scoped(), e.Name())) {
			names = append(names, e.Name())
		}
	}
	return names
}

// prune removes what the store no longer keeps: of each skill, the versions past the ten
// last used, but never the one in use, this machine's own, the account's, one waiting for
// review or one the account says to keep; staged versions the lock does not hold, a day
// after they were written; and what an interrupted write left.
func (s *store) prune(l *lock, now time.Time) {
	stale := func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && now.Sub(info.ModTime()) > 24*time.Hour
	}
	waiting := map[string]bool{}
	for key, e := range l.Skills {
		name, _ := keyed(key)
		exempt := func(digest string) bool {
			return e.Digest != nil && digest == *e.Digest || e.Review != nil && digest == e.Review.Digest || e.Pin != nil && digest == e.Pin.Digest ||
				e.Cloud != nil && e.Cloud.Version != nil && digest == *e.Cloud.Version || slices.Contains(l.Keep, digest)
		}
		var held []kept
		for i, k := range e.Versions {
			if i < 10 || exempt(k.Digest) {
				held = append(held, k)
			}
		}
		e.Versions = held
		if e.Review != nil {
			waiting[id(e.Review.Digest)] = true
		}
		if e.Found != nil {
			waiting[id(e.Found.Digest)] = true
		}
		dir := filepath.Join(s.scoped(), ".versions", name)
		entries, _ := os.ReadDir(dir)
		for _, d := range entries {
			if !slices.ContainsFunc(held, func(k kept) bool { return id(k.Digest) == d.Name() }) {
				os.RemoveAll(filepath.Join(dir, d.Name()))
			}
		}
	}
	for _, digest := range l.Keep {
		waiting[id(digest)] = true
	}
	staged := filepath.Join(s.scoped(), ".staged")
	versions, _ := os.ReadDir(staged)
	for _, version := range versions {
		if !waiting[version.Name()] && stale(filepath.Join(staged, version.Name())) {
			os.RemoveAll(filepath.Join(staged, version.Name()))
		}
	}
	l.Staged = slices.DeleteFunc(l.Staged, func(digest string) bool { return !isDir(filepath.Join(staged, id(digest))) })
	left, _ := os.ReadDir(s.scoped())
	for _, d := range left {
		if name := d.Name(); strings.HasPrefix(name, ".") && (strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".new") || strings.HasSuffix(name, ".old")) && stale(filepath.Join(s.scoped(), name)) {
			os.RemoveAll(filepath.Join(s.scoped(), name))
		}
	}
}
