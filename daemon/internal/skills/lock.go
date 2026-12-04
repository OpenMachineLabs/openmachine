package skills

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// format is the skills.lock this om writes. A later one refuses every write.
const format = 1

// scope is the one scope written: a skill's key in the lock is <scope>/<name>.
const scope = "personal"

// A lock is skills.lock: what this machine has of each skill. It is written whole, through
// a temporary file and a rename.
type lock struct {
	Format int               `json:"format"`
	Skills map[string]*entry `json:"skills"`
	// Account is the daemon's: the device and time of its last answered report, whether the
	// device is active, and a code. It is absent until this machine syncs skills. Commands
	// read it and write it back as it was.
	Account   json.RawMessage `json:"account,omitempty"`
	Recovered *string         `json:"recovered"` // when recover made this lock; while set, nothing is pruned
}

// An entry is one skill on this machine.
type entry struct {
	Digest   *string   `json:"digest"`           // the version in use; null while its first waits for review
	Off      bool      `json:"off,omitempty"`    // disabled here: no links, files kept
	Review   *review   `json:"review,omitempty"` // a version of this machine's held until it is reviewed
	Source   source    `json:"source"`
	Approved *approval `json:"approved,omitempty"` // of the version in use
	Versions []kept    `json:"versions"`           // the versions kept, last used first
	Links    []string  `json:"links"`              // the links om made, by path
	Upstream *upstream `json:"upstream,omitempty"`
}

// A source is where a skill's content came from. A local path stays on this machine.
type source struct {
	Type   string `json:"type"` // dir, file, archive, git, url or promoted
	URL    string `json:"url,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path,omitempty"` // a Git source's folder in its repository; else a local path
}

// public is s without what stays on this machine.
func (s source) public() source {
	if s.Type != "git" {
		s.Path = ""
	}
	return s
}

// same reports whether s and other name one place: for Git and a URL, by address, whatever
// user and password it holds, and folder; else by local path.
func (s source) same(other source) bool {
	return s.Type == other.Type && withoutUser(s.URL) == withoutUser(other.URL) && s.Path == other.Path && (s.URL != "" || s.Path != "")
}

// An approval is who said yes to the version in use, where, when and with which findings.
type approval struct {
	Via   string    `json:"via"` // local, web or draft
	By    *string   `json:"by"`  // for local, this machine's device ID, null before it has one
	At    string    `json:"at"`
	Flags []finding `json:"flags"`
}

// A kept version is one in .versions: when it was last used, and the findings approved with
// it, null for one recover entered.
type kept struct {
	Digest string     `json:"digest"`
	At     string     `json:"at"`
	Commit *string    `json:"commit"`
	Flags  *[]finding `json:"flags"`
}

// A review is a version held in .staged until the person reviews it.
type review struct {
	Digest string    `json:"digest"`
	Flags  []finding `json:"flags"`
	At     string    `json:"at"`
	Commit string    `json:"commit,omitempty"`
}

// An upstream is when the source was last read, and a newer version found there.
type upstream struct {
	CheckedAt string `json:"checked_at"`
	Newer     *newer `json:"newer"`
}

// A newer is a version the source has that this machine did not take: its commit, null where
// the source has none, and its ID.
type newer struct {
	Commit *string `json:"commit"`
	Digest string  `json:"digest"`
}

// key is name's key in the lock, and named the name of a key.
func key(name string) string { return scope + "/" + name }

func keyed(key string) (string, bool) {
	name, ok := strings.CutPrefix(key, scope+"/")
	return name, ok && named(name)
}

// stamp is t as the lock holds a time.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// The states of the lock's file.
const (
	lockFine    = iota // read, or absent with nothing lost
	lockDamaged        // there, and not a lock this om can read
	lockNewer          // of a later format
)

// readLock reads the lock at path. A missing one is an empty lock; whether its skills were
// lost with it is its caller's to find.
func readLock(path string) (*lock, int) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &lock{Format: format, Skills: map[string]*entry{}}, lockFine
	} else if err != nil {
		return nil, lockDamaged
	}
	var head struct {
		Format int `json:"format"`
	}
	if json.Unmarshal(data, &head) != nil || head.Format < 1 {
		return nil, lockDamaged
	} else if head.Format > format {
		return nil, lockNewer
	}
	l := &lock{}
	if json.Unmarshal(data, l) != nil || l.Skills == nil {
		return nil, lockDamaged
	}
	for key, e := range l.Skills {
		if _, ok := keyed(key); !ok || e == nil || e.Digest == nil && e.Review == nil ||
			e.Digest != nil && !digestForm.MatchString(*e.Digest) || e.Review != nil && !digestForm.MatchString(e.Review.Digest) {
			return nil, lockDamaged
		}
		for _, k := range e.Versions {
			if !digestForm.MatchString(k.Digest) {
				return nil, lockDamaged
			}
		}
	}
	return l, lockFine
}

// bytes is l as its file holds it.
func (l *lock) bytes() []byte {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	encoder.Encode(l)
	return b.Bytes()
}

// writeLock writes l to path whole: a reader finds the old lock or the new one.
func writeLock(path string, l *lock) error { return writeWhole(path, l.bytes()) }

// writeWhole writes data to path whole, readable by its owner only.
func writeWhole(path string, data []byte) error {
	temporary := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+"."+random()+".tmp")
	f, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(temporary)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// random is a few random characters for a temporary name.
func random() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// exclusive takes the exclusive lock a writer commits under, and returns what releases it.
func exclusive(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// An account is what the daemon last learned of this machine's place in the person's
// account, as far as a command reads it.
type account struct {
	Active *bool   `json:"active"`
	Code   *string `json:"code"`
}

// Where a skill with findings stands, from the lock's account.
const (
	unsynced    = iota // this machine has never synced skills, or is signed out
	synced             // it syncs: the person reviews the skill in the Console
	deactivated        // the machine is deactivated
	teamMachine        // it is a team's machine
)

// standing reads where this machine stands from the lock's account.
func (l *lock) standing() int {
	var a account
	if len(l.Account) == 0 || json.Unmarshal(l.Account, &a) != nil {
		return unsynced
	}
	switch {
	case a.Code != nil && *a.Code == "skills_person_required":
		return teamMachine
	case a.Code != nil && *a.Code == "signed_out":
		return unsynced
	case a.Active != nil && !*a.Active:
		return deactivated
	}
	return synced
}
