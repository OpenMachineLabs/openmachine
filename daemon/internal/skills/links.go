package skills

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

// A linked is how one skill stands in one of the agents' folders.
type linked struct {
	folder string // the agents' folder
	path   string // the skill's name there
	state  string // linked; conflict, another program has the name; none, the folder is not made; off; gone; failed
	err    error  // why a link could not be made, or taken off
	scope  string // of a scoped skill, which has no link
}

// The states of a skill in an agents' folder.
const (
	isLinked   = "linked"
	isConflict = "conflict"
	isNone     = "none"
	isOff      = "off" // disabled here
	isWaiting  = "waiting for review"
	isGone     = "gone"   // its files are gone
	isFailed   = "failed" // the link could not be written
	isScoped   = "scoped" // for some projects only: their prompts can find it, and no agents' folder does
)

// target is where the link at path points, as an absolute path, or "" when path is no link.
// A relative link starts at the folder that really holds it, which an agents' folder that is
// itself a link only names.
func target(path string) string {
	to, err := os.Readlink(path)
	if err != nil {
		return ""
	} else if !filepath.IsAbs(to) {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return ""
		}
		to = filepath.Join(dir, to)
	}
	return filepath.Clean(to)
}

// ours reports whether the link at path is om's: it points into the store, or the lock
// records it and what it pointed at is gone. Anything else at a skill's name is another
// program's, and is never replaced or removed.
func (s *store) ours(path string, recorded bool) bool {
	to := target(path)
	if to == "" {
		return false
	} else if s.within(to) {
		return true
	}
	_, err := os.Stat(to)
	return recorded && errors.Is(err, fs.ErrNotExist)
}

// link makes path a link to work, the skill's working copy.
func (s *store) link(path, work string, recorded bool) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return isFailed, err
	}
	if _, err := os.Lstat(path); err == nil {
		if target(path) == work {
			makePortable(path, work)
			return isLinked, nil
		} else if !s.ours(path, recorded) {
			return isConflict, nil
		} else if err := os.Remove(path); err != nil {
			return isFailed, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return isFailed, err
	}
	to, err := portableTarget(work, path)
	if err != nil {
		return isFailed, err
	} else if err := newLink(to, path); err != nil {
		return isFailed, err
	}
	return isLinked, nil
}

// makePortable replaces path, an absolute link to work an earlier om made, with the one link
// makes now, whole. Where it cannot, the link is left: it works as it is.
func makePortable(path, work string) {
	if was, err := os.Readlink(path); err != nil || !filepath.IsAbs(was) {
		return
	}
	to, err := portableTarget(work, path)
	if err != nil || filepath.IsAbs(to) {
		return
	}
	temporary := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+"."+random()+".tmp")
	if newLink(to, temporary) == nil && fsys.Rename(temporary, path) != nil {
		os.Remove(temporary)
	}
}

// cause is why a file operation failed, without the paths its error names or the period that
// ends a Windows system message.
func cause(err error) string {
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	return strings.TrimSuffix(err.Error(), ".")
}

// A stray is a link of om's in an agents' folder for a name the lock does not hold.
type stray struct {
	path, name string
	folder     string // the store's folder it points at
	there      bool   // whether that folder still exists
}

// strays lists om's links for names l does not hold.
func (s *store) strays(l *lock) []stray {
	var found []stray
	for _, folder := range s.agents() {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			path := filepath.Join(folder, e.Name())
			to := target(path)
			if to == "" || !s.within(to) || l.Skills[key(e.Name())] != nil {
				continue
			}
			found = append(found, stray{path: path, name: e.Name(), folder: to, there: isDir(to)})
		}
	}
	return found
}

// stopped reports whether the account stops e's skill on every machine: disabled there, or
// paused until the person reviews a new finding. Its links come off, offline too.
func (e *entry) stopped() bool {
	return e.Cloud != nil && e.Cloud.Device != "" && (e.Cloud.Status == "disabled" || e.Cloud.Status == "paused")
}

// linkedDir holds one link per active installed skill for every project, to its working copy: what a Read only
// or Workspace session's own agents' folders are linked to.
func (s *store) linkedDir() string { return filepath.Join(s.root, ".linked") }

// reconcile makes the store and the agents' folders what l says: a missing working copy is
// made again from its kept version, each active installed skill for every project is linked,
// the links of the others come off, and what is no longer kept is pruned. Running it again changes nothing.
// It returns how each skill stands in each folder.
func (c *command) reconcile(l *lock) map[string][]linked {
	report := map[string][]linked{}
	active := map[string]bool{}
	_, claude := os.Stat(filepath.Join(c.home, ".claude"))
	for _, k := range slices.Sorted(maps.Keys(l.Skills)) {
		name, _ := keyed(k)
		e := l.Skills[k]
		if e.Review != nil && !isDir(c.staged(name, e.Review.Digest)) {
			e.Review = nil
			l.withdraw("version", k)
		}
		if e.Found != nil && !isDir(c.staged(name, e.Found.Digest)) {
			e.Found = nil
		}
		if e.Digest == nil && e.Review == nil && e.Cloud == nil {
			delete(l.Skills, k)
			continue
		}
		work := c.work(name)
		if e.Digest != nil && !isDir(work) {
			if files, ok := load(c.kept(name, *e.Digest), *e.Digest); ok {
				writeTree(work, files)
			} else if l.confirmed(e) {
				// Its files are gone: with no version in use, the account names the machines that have them.
				gone := *e.Digest
				e.Digest, e.Pin, e.Approved = nil, nil, nil
				e.Versions = slices.DeleteFunc(e.Versions, func(k kept) bool { return k.Digest == gone })
				e.Cloud.Failed, e.Cloud.Waiting = &failure{Code: "files_gone"}, ""
				l.withdraw("version", k)
			}
		}
		wanted := e.Digest != nil && !e.Off && !e.stopped() && isDir(work)
		scope := c.scope(name, e)
		if wanted && scope == "" {
			active[name] = true
		}
		links := []string{}
		for i, folder := range c.agents() {
			path := filepath.Join(folder, name)
			recorded := slices.Contains(e.Links, c.tilde(path))
			at := linked{folder: folder, path: path, state: isOff}
			switch {
			case e.Digest == nil && e.Review == nil:
				// The account's version has not arrived yet, or its files are gone: a link to them leads nowhere.
				if c.ours(path, recorded) {
					os.Remove(path)
				}
				at.state = isGone
			case e.Digest == nil && !e.Off:
				// A skill recover entered that waits for its first review keeps the links agents
				// already read, until the person disables it.
				if at.state = isWaiting; recorded && c.ours(path, true) {
					at.state = isLinked
				}
			case !wanted:
				if c.ours(path, recorded) {
					os.Remove(path)
				}
				if !e.Off && !e.stopped() {
					at.state = isGone
				}
			case scope != "":
				at.state, at.scope = isScoped, scope
				if c.ours(path, recorded) {
					if err := os.Remove(path); err != nil {
						at.state, at.err = isFailed, err
					}
				}
			case i == 1 && claude != nil:
				at.state = isNone
			default:
				at.state, at.err = c.link(path, work, recorded)
			}
			if at.state == isLinked {
				links = append(links, c.tilde(path))
			}
			report[name] = append(report[name], at)
		}
		e.Links = links
	}
	for _, stray := range c.strays(l) {
		if !stray.there {
			os.Remove(stray.path)
		}
	}
	c.relink(active, report)
	now := c.sys.Now()
	if l.Recovered != nil {
		// A lock recover made prunes nothing for 7 days: it no longer knows what the account keeps.
		if at, err := time.Parse(time.RFC3339, *l.Recovered); err != nil || now.Sub(at) >= 7*24*time.Hour {
			l.Recovered = nil
		}
	}
	if l.Recovered == nil {
		c.prune(l, now)
	}
	return report
}

// relink makes .linked hold one link per skill reconcile links, to its working copy, and
// nothing else. Only failures in this private folder belong in the agents' link report.
func (c *command) relink(active map[string]bool, report map[string][]linked) {
	dir := c.linkedDir()
	failed := func(name string, err error) {
		report[name] = append(report[name], linked{folder: dir, path: filepath.Join(dir, name), state: isFailed, err: err})
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		for name := range report {
			failed(name, err)
		}
		return
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		if active[name] && target(path) == c.work(name) {
			delete(active, name)
		} else if err := os.RemoveAll(path); err != nil {
			failed(name, err)
			delete(active, name)
		}
	}
	for name := range active {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			failed(name, err)
		} else if err := newLink(c.work(name), filepath.Join(dir, name)); err != nil {
			failed(name, err)
		}
	}
}

// current reads the lock for a command, and refuses one this om cannot read, one of a later
// format, and a lost one.
func (c *command) current() (*lock, error) {
	l, state := readLock(c.lockFile())
	switch {
	case state == lockNewer:
		return nil, lockLater
	case state == lockDamaged || c.lost(l):
		return nil, lockUnreadable(c.self)
	}
	return l, nil
}

// lost reports whether the lock's file is missing while a link of om's names a folder the
// store still has, or the store has the folder of a skill whose scope leaves it without one.
func (s *store) lost(l *lock) bool {
	if _, err := os.Lstat(s.lockFile()); !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return slices.ContainsFunc(s.strays(l), func(st stray) bool { return st.there }) || slices.ContainsFunc(s.folders(), func(name string) bool {
		if isDir(filepath.Join(s.scoped(), ".versions", name)) {
			return true
		}
		data, err := readLimited(filepath.Join(s.work(name), skillFile), maxFile)
		f, wrong := frontMatter(data)
		return err == nil && wrong == "" && f.metadata[scopeKey] != ""
	})
}

// commit is how every command writes: it takes the writers' lock, reads skills.lock again,
// applies change if it still holds and writes the lock, which is the commit; then it puts
// the working copies in place, reconciles the store with the lock and writes what that
// changed. When a working copy cannot be put in place the lock is put back as it was, so
// that it never names a version the store does not hold. A writer fetches and checks before
// it calls commit, so the lock is never held for the network or for the person's answer.
func (c *command) commit(change func(l *lock) error) (map[string][]linked, error) {
	if err := os.MkdirAll(c.root, 0o700); err != nil {
		return nil, errUnwritable
	}
	release, err := exclusive(c.lockFile() + ".lck")
	if err != nil {
		return nil, errUnwritable
	}
	defer release()
	l, err := c.current()
	if err != nil {
		return nil, err
	}
	was, err := os.ReadFile(c.lockFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errUnwritable
	}
	existed := err == nil
	held := l.bytes()
	save := func() error {
		if now := l.bytes(); !bytes.Equal(held, now) {
			if err := writeLock(c.lockFile(), l); err != nil {
				return errUnwritable
			}
			held = now
		}
		return nil
	}
	c.after = nil
	if change != nil {
		if err := change(l); err != nil {
			return nil, err
		}
	}
	if err := save(); err != nil {
		return nil, err
	}
	for _, do := range c.after {
		if err := do(); err != nil {
			if !existed {
				os.Remove(c.lockFile())
			} else if writeWhole(c.lockFile(), was) != nil {
				return nil, errUnwritable
			}
			var r *refusal
			if errors.As(err, &r) {
				return nil, err
			}
			return nil, errUnwritable
		}
	}
	report := c.reconcile(l)
	return report, save()
}

// writable checks, before a command fetches anything or asks the person, that it can write
// the store here: in an agent's sandbox or a Read only session it cannot.
func (c *command) writable() error {
	if err := os.MkdirAll(c.root, 0o700); err != nil {
		return errUnwritable
	}
	f, err := os.OpenFile(c.lockFile()+".lck", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return errUnwritable
	}
	f.Close()
	// What a commit writes: a folder in the store and among its skills, and a file beside
	// skills.lock to rename over it.
	probes := []string{filepath.Join(c.root, "."+random()+".tmp"), c.lockFile() + "." + random() + ".tmp"}
	if isDir(c.scoped()) {
		probes = append(probes, filepath.Join(c.scoped(), "."+random()+".tmp"))
	}
	for _, probe := range probes {
		if err := os.Mkdir(probe, 0o700); err != nil {
			return errUnwritable
		}
		os.Remove(probe)
	}
	return nil
}
