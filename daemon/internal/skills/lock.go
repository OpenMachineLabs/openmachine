package skills

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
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
	// Proposals are what this machine asks of the account and has no answer to yet, in the
	// order made.
	Proposals []pending `json:"proposals"`
	// Keep are the versions the account last said to keep, staged past their day or kept
	// past the ten last used; the daemon writes it, so that a command's prune keeps them too.
	Keep []string `json:"keep"`
	// Staged are the daemon's too: the versions it staged for the team it synced with then,
	// for the team's imports or kept of a skill the team left out, which that team's machine
	// may give Cloud while they are staged. Keep alone never lets it: the account names it.
	Staged []string `json:"staged,omitempty"`
	// Account is the daemon's: the device and time of its last answered report, whether the
	// device is active, and a code. It is absent until this machine syncs skills.
	Account *account `json:"account,omitempty"`
	// Team is the daemon's too: the team account this machine last synced with, absent on a
	// person's machine.
	Team      string  `json:"team,omitempty"`
	Recovered *string `json:"recovered"` // when recover made this lock; while set, nothing is pruned
}

// A pending is one thing this machine asks of the account: to review a version of its own,
// to set personal scope, or to take this machine off a skill.
type pending struct {
	ScopeTag string `json:"scope_tag,omitempty"`
	// UpdateTag is the account's update tag a version took when the person approved it: sent
	// with it unchanged until it is answered.
	UpdateTag string `json:"update_tag,omitempty"`

	ID     string `json:"id"`
	Kind   string `json:"kind"` // version, scope or remove
	Key    string `json:"key"`
	Digest string `json:"digest,omitempty"` // of a version
	At     string `json:"at"`
}

// An entry is one skill on this machine.
type entry struct {
	ScopeAt string `json:"scope_at,omitempty"` // when this machine last applied a choice
	Scope   string `json:"scope,omitempty"`    // personal choice, including explicit all. Empty keeps the default.

	Digest   *string   `json:"digest"`           // the version in use; null while its first waits for review, or to arrive
	Off      bool      `json:"off,omitempty"`    // disabled here: no links, files kept
	Review   *review   `json:"review,omitempty"` // a version of this machine's held until it is reviewed
	Found    *lacked   `json:"found,omitempty"`  // the account's version, staged here, with findings its approval lacks
	Source   source    `json:"source"`
	Approved *approval `json:"approved,omitempty"` // of the version in use
	Versions []kept    `json:"versions"`           // the versions kept, last used first
	Links    []string  `json:"links"`              // the links om made, by path
	Cloud    *cloud    `json:"cloud,omitempty"`    // what the account last said of this entry
	Pin      *pin      `json:"pin,omitempty"`      // the version in use is this machine's own
	Upstream *upstream `json:"upstream,omitempty"`
	Preview  *preview  `json:"preview,omitempty"` // the last update shown and not installed; never sent
	// Before are the versions it named while it was here before this machine joined its team,
	// recorded when a command makes it the team's: the team's machine never gives Cloud one,
	// nor names it, unless it is put in use again.
	Before []string `json:"before,omitempty"`
}

// A lacked is the account's version as this machine's checks see it: staged here and not
// installed, with the findings the account's approval lacks.
type lacked struct {
	Digest string    `json:"digest"`
	Flags  []finding `json:"flags"`
}

// A cloud is what the account last said of an entry. Confirmed for a device, it holds the
// account's version, the number raised each time that version is set, and its status there.
// Refused is the code of an offer the account did not take, or joined_team for an entry here
// before this machine joined its team, and Status beside it says the account has a skill of
// that name for this machine. Removed marks a copy edited here that the account left out.
// Failed and Waiting are why the account's version is not here yet.
type cloud struct {
	ScopeConflict bool   `json:"scope_conflict,omitempty"`
	ScopeTag      string `json:"scope_tag,omitempty"`
	Origin        string `json:"origin,omitempty"`
	// Only the source machine gets a tag for the current account version.
	UpdateTag string `json:"update_tag,omitempty"`

	Device  string   `json:"device,omitempty"`
	Version *string  `json:"version,omitempty"`
	Change  int64    `json:"change,omitempty"`
	Status  string   `json:"status,omitempty"` // active, disabled or paused
	Refused string   `json:"refused,omitempty"`
	Removed bool     `json:"removed,omitempty"`
	Failed  *failure `json:"failed,omitempty"`
	Waiting string   `json:"waiting,omitempty"` // the holder waited for, connections, or space for the team space
	Holder  string   `json:"holder,omitempty"`  // the name of the machine Failed or Waiting names
}

// A failure is why a machine could not install a version: a code, and what its sentence
// names of a path, a holder and a name. Reason is the cause of one that has no code of its own.
type failure struct {
	Code   string  `json:"code"`
	Path   *string `json:"path"`
	Holder *string `json:"holder"`
	Name   *string `json:"name"`
	Reason string  `json:"reason,omitempty"`
}

// sentence is why the account's version is not here, as list says it.
func (c *cloud) sentence() string {
	holder := shown(c.Holder)
	if c.Failed == nil {
		switch c.Waiting {
		case "":
			return "waiting for a machine that has it"
		case "connections":
			return "waiting: Connections does not let this machine reach one that has it."
		case "space":
			return "waiting: not in the team space yet"
		}
		return "waiting for " + holder
	}
	switch c.Failed.Code {
	case "holder_blocked":
		return "failed: A rule on " + holder + " stopped it."
	case "holder_old":
		return "failed: Open Machine on " + holder + " can't share skills yet."
	case "wrong_version":
		return "failed: " + holder + " sent something else."
	case "no_holder":
		return "failed: No machine has this skill's files."
	case "files_gone":
		return "failed: Its files are gone; it is fetched again."
	}
	return "failed: " + shown(c.Failed.Reason)
}

// A pin says the version in use is this machine's own: Base is the account version it last
// followed, null when it followed none, and Against the account's change when it was set.
// The machine follows the account again once that change moves.
type pin struct {
	UpdateTag string  `json:"update_tag,omitempty"`
	Digest    string  `json:"digest"`
	Base      *string `json:"base"`
	Against   int64   `json:"against"`
}

// A source is where a skill's content came from. A local path stays on this machine.
type source struct {
	Type   string `json:"type"` // dir, file, archive, git, url, upload, promoted, or a team's: team or shared
	URL    string `json:"url,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path,omitempty"` // a Git source's folder in its repository; else a local path
}

// wire is s as a version record carries it: a Git source's address, ref, commit and folder,
// a download's address, and of any other only its type. A local path stays on this machine,
// and so does what signs in to a link's host.
func (s source) wire() map[string]any {
	null := func(value string) any {
		if value == "" {
			return nil
		}
		return value
	}
	switch s.Type {
	case "git":
		return map[string]any{"type": "git", "url": bare(s.URL), "ref": null(s.Ref), "commit": null(s.Commit), "path": s.Path}
	case "url":
		return map[string]any{"type": "url", "url": bare(s.URL)}
	}
	return map[string]any{"type": s.Type}
}

// A wireSource is a source as the account sends it.
type wireSource struct {
	Type   string  `json:"type"`
	URL    string  `json:"url"`
	Ref    *string `json:"ref"`
	Commit *string `json:"commit"`
	Path   string  `json:"path"`
}

// source is w as the lock holds a source.
func (w *wireSource) source() source {
	s := source{Type: w.Type}
	switch w.Type {
	case "git":
		s.URL, s.Path = bare(w.URL), w.Path
		if w.Ref != nil {
			s.Ref = *w.Ref
		}
		if w.Commit != nil {
			s.Commit = *w.Commit
		}
	case "url":
		s.URL = bare(w.URL)
	}
	return s
}

// same reports whether s and other name one place: for Git and a URL, by address and
// folder; else by local path.
func (s source) same(other source) bool {
	return s.Type == other.Type && s.URL == other.URL && s.Path == other.Path && (s.URL != "" || s.Path != "")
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

// A preview is the version an update showed, and the version in use it was shown against.
type preview struct {
	Base   string `json:"base"`
	Digest string `json:"digest"`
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
	data, err := fsys.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return parseLock(nil)
	} else if err != nil {
		return nil, lockDamaged
	}
	return parseLock(data)
}

// parseLock reads a lock from its file's bytes, nil for a file that is not there.
func parseLock(data []byte) (*lock, int) {
	if data == nil {
		return &lock{Format: format, Skills: map[string]*entry{}, Proposals: []pending{}, Keep: []string{}}, lockFine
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
		if _, ok := keyed(key); !ok || e == nil || e.Scope != "" && !memory.ValidSkillScope(e.Scope) || e.Digest == nil && e.Review == nil && e.Cloud == nil ||
			e.Digest != nil && !digestForm.MatchString(*e.Digest) || e.Review != nil && !digestForm.MatchString(e.Review.Digest) {
			return nil, lockDamaged
		}
		for _, k := range e.Versions {
			if !digestForm.MatchString(k.Digest) {
				return nil, lockDamaged
			}
		}
	}
	if l.Proposals == nil {
		l.Proposals = []pending{}
	}
	if l.Keep == nil {
		l.Keep = []string{}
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
	return fsys.Rename(temporary, path)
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
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// An account is what the daemon last learned of this machine's place in its account: the
// device and the time of its last answered report, whether the device is active, and a
// code: null, or signed_out.
type account struct {
	Device string  `json:"device"`
	At     string  `json:"at"`
	Active bool    `json:"active"`
	Code   *string `json:"code"`
}

// Where a skill with findings stands, from the lock's account.
const (
	unsynced    = iota // this machine has never synced skills, or is signed out
	synced             // it syncs: the skill is reviewed in the Console
	deactivated        // the machine is deactivated
)

// standing reads where this machine stands from the lock's account.
func (l *lock) standing() int {
	a := l.Account
	switch {
	case a == nil, a.Code != nil:
		return unsynced
	case !a.Active:
		return deactivated
	}
	return synced
}

// confirmed reports whether the account took e as this device's: the daemon's last answered
// report was this device's, and the account confirmed the entry for it.
func (l *lock) confirmed(e *entry) bool {
	return e != nil && e.Cloud != nil && e.Cloud.Device != "" && l.Account != nil && e.Cloud.Device == l.Account.Device
}

// propose adds what this machine asks of the account for key, in place of an earlier ask of
// the same kind for it.
func (l *lock) propose(kind, key, digest string, now time.Time) *pending {
	l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return p.Key == key && p.Kind == kind })
	l.Proposals = append(l.Proposals, pending{ID: "p_" + random() + random(), Kind: kind, Key: key, Digest: digest, At: stamp(now)})
	return &l.Proposals[len(l.Proposals)-1]
}

// withdraw drops what this machine asked of the account for key, of kind or of any when kind is "".
func (l *lock) withdraw(kind, key string) {
	l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return p.Key == key && (kind == "" || p.Kind == kind) })
}

// reportLimit is how many skills one report carries.
const reportLimit = 100

// joined reports whether e was here before this machine joined its team.
func joined(e *entry) bool {
	return e != nil && e.Cloud != nil && e.Cloud.Refused == "joined_team"
}

// before reports whether digest is a version e named while it was here before this machine
// joined its team.
func (e *entry) before(digest string) bool {
	return slices.Contains(e.Before, digest)
}

// unjoin makes e, one a command changes, no longer refused: one here before this machine
// joined its team becomes the team's, its pin goes, and the versions it names then but
// digest, the one the command brings, are recorded as before.
func (e *entry) unjoin(digest string) {
	if joined(e) {
		named := versionsOf(e)
		if e.Pin != nil && e.Pin.Base != nil {
			// The person's account's version it followed then: the team's follows none yet.
			named = append(named, *e.Pin.Base)
		}
		for _, d := range named {
			if d != digest && !e.before(d) {
				e.Before = append(e.Before, d)
			}
		}
		e.Pin, e.Scope, e.ScopeAt = nil, "", ""
		if e.Upstream != nil {
			// A newer version its source had then was never the team's either.
			e.Upstream.Newer = nil
		}
	}
	e.Cloud = nil
}

// apart reports whether a team's machine keeps e on this machine only: one here before it
// joined the team, or one whose only versions, in use or held for review, are from then.
func apart(e *entry) bool {
	switch {
	case joined(e):
		return true
	case e == nil || e.Cloud != nil && e.Cloud.Device != "":
		// The team's account has it on a device: the team's, whatever version is in use.
		return false
	case e.Review != nil && !e.before(e.Review.Digest):
		return false
	case e.Digest != nil:
		return e.before(*e.Digest)
	}
	return e.Review != nil
}

// teamVersions are the versions of e the lock names that a team's machine may give Cloud:
// none of one here before it joined the team, and none from then of one a command made the
// team's since.
func teamVersions(e *entry) []string {
	if joined(e) {
		return nil
	}
	return slices.DeleteFunc(versionsOf(e), e.before)
}

// order is the lock's keys as a report takes them: the skills this machine's account has
// confirmed first, then the rest, each by name. A team's machine leaves out those here before
// it joined the team, but for one the team has a skill of the same name.
func (l *lock) order() []string {
	keys := slices.Sorted(maps.Keys(l.Skills))
	if l.Team != "" {
		keys = slices.DeleteFunc(keys, func(k string) bool {
			e := l.Skills[k]
			return apart(e) && (e.Cloud == nil || e.Cloud.Status == "")
		})
	}
	slices.SortStableFunc(keys, func(a, b string) int {
		switch x, y := l.confirmed(l.Skills[a]), l.confirmed(l.Skills[b]); {
		case x && !y:
			return -1
		case y && !x:
			return 1
		}
		return 0
	})
	return keys
}

// reported is whether a report has room for the skill.
func (l *lock) reported(key string) bool {
	i := slices.Index(l.order(), key)
	return i >= 0 && i < reportLimit
}
