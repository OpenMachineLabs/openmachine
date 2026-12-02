package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	lockFormat = 1
	personal   = "personal" // the one scope this om writes
	kept       = 10         // the earlier versions of a skill that stay
	lockWait   = 10 * time.Second
	timeForm   = "2006-01-02T15:04:05.000Z"
)

// A lockFile is skills.lock: every skill om installed here, by "<scope>/<name>".
type lockFile struct {
	Format int               `json:"format"`
	Skills map[string]*entry `json:"skills"`
}

// An entry is one skill: the version in use, with the approval of its digest, the earlier
// versions the store keeps, newest first, and the links om made, the only ones it removes.
type entry struct {
	Scope    string    `json:"scope"`
	Status   string    `json:"status"` // active, or disabled: installed and linked nowhere
	Source   source    `json:"source"`
	Digest   string    `json:"digest"`
	Approved approval  `json:"approved"`
	Newer    *newer    `json:"newer,omitempty"`
	Versions []version `json:"versions"`
	Links    []string  `json:"links"`
}

// A source is where a skill came from: a dir, file or archive at path; a git repository at
// url, with the ref asked for, the commit read and the skill's path in it; or a url, with
// the digest of what it served.
type source struct {
	Type     string `json:"type"`
	URL      string `json:"url,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Path     string `json:"path,omitempty"`
	Download string `json:"download,omitempty"`
}

// An approval is the person's yes to one digest: in a terminal, or passed on by an agent.
type approval struct {
	By     string   `json:"by"`
	At     string   `json:"at"`
	Via    string   `json:"via"`
	Checks int      `json:"checks"`
	Flags  []string `json:"flags"`
}

// newer is the last look at a git source: when, and the commit found there if it is another.
type newer struct {
	Commit    string `json:"commit,omitempty"`
	CheckedAt string `json:"checked_at"`
}

type version struct {
	Digest   string   `json:"digest"`
	At       string   `json:"at"`
	Commit   string   `json:"commit,omitempty"`
	Approved approval `json:"approved"`
}

var (
	skillName  = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// The places of the store in one home.
type paths struct{ home, base, store, lockPath string }

func place(home string) paths {
	base := filepath.Join(home, ".openmachine")
	return paths{home, base, filepath.Join(base, "skills"), filepath.Join(base, "skills.lock")}
}

// dir is the folder of the version in use, which the links name.
func (p paths) dir(scope, name string) string { return filepath.Join(p.store, scope, name) }

// earlier is the folder of a version kept, and staged that of one checked and not installed.
func (p paths) earlier(scope, name, digest string) string {
	return filepath.Join(p.store, scope, ".versions", name, hex(digest))
}

func (p paths) staged(scope, digest string) string {
	return filepath.Join(p.store, scope, ".staged", hex(digest))
}

func hex(digest string) string { return strings.TrimPrefix(digest, "sha256:") }

// holds reports whether the store has a skill's folder.
func (p paths) holds() bool {
	scopes, _ := os.ReadDir(p.store)
	for _, scope := range scopes {
		skills, _ := os.ReadDir(filepath.Join(p.store, scope.Name()))
		if slices.ContainsFunc(skills, func(e fs.DirEntry) bool { return e.IsDir() && !strings.HasPrefix(e.Name(), ".") }) {
			return true
		}
	}
	return false
}

// readLock returns the lock, empty before the first skill. One it cannot read in full, or
// none beside a store that holds skills, is an error: the caller then changes nothing.
func (p paths) readLock() (*lockFile, error) {
	text, err := os.ReadFile(p.lockPath)
	if errors.Is(err, fs.ErrNotExist) {
		if p.holds() {
			return nil, fmt.Errorf("it is missing, and %s holds skills", p.store)
		}
		return &lockFile{Format: lockFormat, Skills: map[string]*entry{}}, nil
	} else if err != nil {
		return nil, errors.New(reason(err))
	}
	l := &lockFile{}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(l); err != nil {
		return nil, fmt.Errorf("this om cannot read it (%v)", err)
	} else if l.Format != lockFormat {
		return nil, fmt.Errorf("its format is %d, and this om reads %d", l.Format, lockFormat)
	}
	if l.Skills == nil {
		l.Skills = map[string]*entry{}
	}
	for key, e := range l.Skills {
		scope, name, _ := strings.Cut(key, "/")
		ok := e != nil && e.Scope == scope && skillName.MatchString(scope) && skillName.MatchString(name) && len(name) <= 64 &&
			(e.Status == "active" || e.Status == "disabled") && digestForm.MatchString(e.Digest) &&
			!slices.ContainsFunc(e.Versions, func(v version) bool { return !digestForm.MatchString(v.Digest) })
		if !ok {
			return nil, fmt.Errorf("its entry %s is not one this om wrote", oneLine(key))
		}
	}
	return l, nil
}

// text is the lock as it is written.
func (l *lockFile) text() []byte {
	for _, e := range l.Skills {
		// A list with nothing in it is written as one, never as null.
		e.Versions, e.Links, e.Approved.Flags = slices.Clip(append([]version{}, e.Versions...)), append([]string{}, e.Links...), append([]string{}, e.Approved.Flags...)
		for i := range e.Versions {
			e.Versions[i].Approved.Flags = append([]string{}, e.Versions[i].Approved.Flags...)
		}
	}
	text, _ := json.MarshalIndent(l, "", "  ")
	return append(text, '\n')
}

// writeLock replaces the lock, whole or not at all.
func (p paths) writeLock(l *lockFile) error {
	temporary := p.lockPath + ".tmp"
	f, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return unwritable(p.lockPath, err)
	}
	defer os.Remove(temporary)
	_, err = f.Write(l.text())
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(temporary, p.lockPath)
	}
	if err != nil {
		return unwritable(p.lockPath, err)
	}
	return nil
}

var errHeld = errors.New("another om skills command is running")

// writable reports, before a change begins, that the lock can be replaced once it is made.
func (p paths) writable() error {
	f, err := os.OpenFile(p.lockPath+".tmp", os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return unwritable(p.lockPath, err)
	}
	f.Close()
	os.Remove(p.lockPath + ".tmp")
	return nil
}

// hold takes skills.lock.lck, which every change holds, waiting up to wait for the command
// that has it, and returns what gives it back.
func (p paths) hold(wait time.Duration) (release func(), err error) {
	if err := os.MkdirAll(p.base, 0o700); err != nil {
		return nil, unwritable(p.base, err)
	}
	f, err := os.OpenFile(p.lockPath+".lck", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, unwritable(p.lockPath+".lck", err)
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
		case err == nil:
			return func() { f.Close() }, nil
		case err != syscall.EWOULDBLOCK && err != syscall.EINTR:
			f.Close()
			return nil, unwritable(p.lockPath+".lck", err)
		case !time.Now().Before(deadline):
			f.Close()
			return nil, errHeld
		}
	}
}

// unwritable is the refusal of a write the system refused, as om memory words it: a Read
// only or Workspace session reads the store and cannot write it.
func unwritable(path string, err error) error {
	return fmt.Errorf("cannot write %s: %s. If you run in a sandbox, ask the person to allow writes to ~/.openmachine", path, reason(err))
}

// reason is the system's own words for err, without the path.
func reason(err error) string {
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	return err.Error()
}

// stamp is the time of a new version of e, later than every version e has, so that their
// order is the order they came in.
func stamp(e *entry) string {
	now := time.Now().UTC().Truncate(time.Millisecond)
	if e != nil {
		for _, at := range append([]string{e.Approved.At}, each(e.Versions, func(v version) string { return v.At })...) {
			if last, err := time.Parse(timeForm, at); err == nil && !now.After(last) {
				now = last.Add(time.Millisecond)
			}
		}
	}
	return now.Format(timeForm)
}

func each[T, U any](list []T, of func(T) U) []U {
	out := make([]U, 0, len(list))
	for _, item := range list {
		out = append(out, of(item))
	}
	return out
}
