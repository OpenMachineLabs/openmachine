package skills

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

// drafts is where a draft waits for the person's answer, and where what they turned down is
// recorded. A draft is never in the store or in the lock.
func (s *store) drafts() string { return filepath.Join(s.base, "drafts") }

// errDrafts is a drafts folder this command cannot write, as in a Read only session.
var errDrafts = &refusal{text: "cannot write ~/.openmachine/drafts here"}

// errMoved is save finding that another command changed what waits since its draft was
// checked: the command reads again and decides again.
var errMoved = errors.New("the drafts changed")

// A waiting is a draft's draft.json: the skill it updates, whether the person asked for it
// and from which records, why it changes that skill, and when its 14 days began.
type waiting struct {
	Base    string   `json:"base,omitempty"`    // the installed version the draft was written against
	Members []string `json:"members,omitempty"` // the group shown for approval
	Update  *string  `json:"update"`
	Asked   bool     `json:"asked"`
	From    []string `json:"from"`
	Reason  string   `json:"reason"`
	At      string   `json:"at"`
}

// A draft is a skill written from memory that waits in drafts/<name>: its SKILL.md with the
// keys om set, and its draft.json.
type draft struct {
	name string
	text []byte
	waiting
	workloads []string // the workloads its SKILL.md names
	scope     string   // the scope it names, "" for every project
	given     string   // the --scope of a draft being made, "" for none
	broken    string   // why it cannot be read, or ""
}

// readDraft reads a saved pair, including a damaged draft the person can still reject.
func readDraft(dir, name string) *draft {
	data, err := os.ReadFile(filepath.Join(dir, "draft.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	d := &draft{name: name}
	if err != nil || json.Unmarshal(data, &d.waiting) != nil {
		d.broken = "its draft.json cannot be read"
	} else if _, err := time.Parse(time.RFC3339, d.At); err != nil {
		d.broken = "its draft.json says no time it was saved"
	}
	if d.text, err = readLimited(filepath.Join(dir, skillFile), maxFile); err != nil {
		d.broken = "its SKILL.md cannot be read"
	} else if f, wrong := frontMatter(d.text); wrong == "" {
		d.workloads, d.scope = listed(f.metadata[workloadKey]), f.metadata[scopeKey]
	}
	return d
}

const previousDraft = ".previous-"

// Neither publication nor recovery may overwrite an unrelated entry.
func moveDraft(from, to string) error {
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return errDrafts
	}
	return fsys.Rename(from, to)
}

// Retire the previous pair before deleting either file. An interrupted cleanup
// must never leave half a draft for the next reader.
func retireDraft(path string) error {
	trash := filepath.Join(filepath.Dir(path), "."+random()+".tmp")
	if err := moveDraft(path, trash); err != nil {
		return errDrafts
	}
	return os.RemoveAll(trash)
}

// waitingDraft reads the one draft under the drafts lock. During replacement the old
// directory waits under a private name until the new pair is published. Only a
// writer may finish an interrupted rename or clear the superseded copy.
func (s *store) waitingDraft(repair bool) (*draft, error) {
	entries, err := os.ReadDir(s.drafts())
	if errors.Is(err, fs.ErrNotExist) && !repair {
		return nil, nil
	}
	if err != nil {
		return nil, errDrafts
	}
	var current, previous *draft
	for _, e := range entries {
		name, old := strings.CutPrefix(e.Name(), previousDraft)
		if !named(name) || !e.IsDir() {
			continue
		}
		d := readDraft(filepath.Join(s.drafts(), e.Name()), name)
		switch {
		case old:
			if d == nil || previous != nil {
				return nil, errDrafts
			}
			previous = d
		case d != nil:
			if current != nil {
				return nil, errDrafts
			}
			current = d
		}
	}
	if previous == nil {
		return current, nil
	}
	path := filepath.Join(s.drafts(), previousDraft+previous.name)
	if current == nil {
		if repair && moveDraft(path, filepath.Join(s.drafts(), previous.name)) != nil {
			return nil, errDrafts
		}
		return previous, nil
	}
	workload, skill := current.target()
	if current.broken != "" || !previous.same(workload, skill, current.name) || previous.broken == "" && current.At != previous.At {
		return nil, errDrafts
	}
	if repair && retireDraft(path) != nil {
		return nil, errDrafts
	}
	return current, nil
}

// pending reads both files from the same revision without creating a lock
// or changing the drafts directory in a read-only session.
func (s *store) pending() (*draft, error) {
	unread := &refusal{text: "cannot read the waiting draft in ~/.openmachine/drafts"}
	path := filepath.Join(s.drafts(), ".lck")
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		// The first writer creates the lock. If it arrived while we read,
		// discard that snapshot and read again under its lock.
		d, readErr := s.waitingDraft(false)
		f, err = os.Open(path)
		if errors.Is(err, fs.ErrNotExist) && readErr == nil {
			return d, nil
		}
	}
	if err != nil {
		return nil, unread
	}
	defer f.Close()
	if lockFile(f) != nil {
		return nil, unread
	}
	d, err := s.waitingDraft(false)
	if err != nil {
		return nil, unread
	}
	return d, nil
}

// A rejection is one entry of drafts/rejected.json: a draft, a candidate or a skill from
// memory the person turned down.
type rejection struct {
	Workload string `json:"workload,omitempty"`
	Skill    string `json:"skill,omitempty"`
	Scope    string `json:"scope,omitempty"` // of the workload: "" everywhere
	Name     string `json:"name"`
	Reason   string `json:"reason"`
	Author   string `json:"author"`
	At       string `json:"at"`
}

// rejections reads drafts/rejected.json, and reports whether it could: a missing one is empty.
func (s *store) rejections() ([]rejection, bool) {
	data, err := os.ReadFile(filepath.Join(s.drafts(), "rejected.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	var all []rejection
	if err != nil || json.Unmarshal(data, &all) != nil {
		return nil, false
	}
	for _, r := range all {
		if _, err := time.Parse(time.RFC3339, r.At); err != nil {
			return nil, false
		}
	}
	return all, true
}

// drafting runs change with the drafts folder made and its writers' lock held.
func (s *store) drafting(change func(*draft) error) error {
	if err := os.MkdirAll(s.drafts(), 0o700); err != nil {
		return errDrafts
	}
	release, err := exclusive(filepath.Join(s.drafts(), ".lck"))
	if err != nil {
		return errDrafts
	}
	defer release()
	now, err := s.waitingDraft(true)
	if err != nil {
		return err
	}
	return change(now)
}

// turnDown records rejections and deletes the draft gone, if any. It writes only drafts/.
func (s *store) turnDown(gone *draft, rejected ...rejection) error {
	return s.drafting(func(now *draft) error {
		if gone != nil && !reflect.DeepEqual(now, gone) {
			return &refusal{name: gone.name, text: "the draft " + gone.name + " changed meanwhile: ~/.openmachine/drafts is left as it was"}
		}
		all, ok := s.rejections()
		if !ok {
			return &refusal{text: "~/.openmachine/drafts/rejected.json cannot be read; nothing was changed"}
		}
		data, _ := json.MarshalIndent(append(all, rejected...), "", "  ")
		if err := writeWhole(filepath.Join(s.drafts(), "rejected.json"), append(data, '\n')); err != nil {
			return errDrafts
		}
		if gone != nil && retireDraft(filepath.Join(s.drafts(), gone.name)) != nil {
			return errDrafts
		}
		return nil
	})
}

// save writes d as drafts/<name>, whole, in place of the draft it replaces: the one that
// waited when d was checked, nil for none. Where what waits has changed since, it writes
// nothing and returns errMoved.
func (s *store) save(d, replaced *draft) error {
	return s.drafting(func(now *draft) error {
		if !reflect.DeepEqual(now, replaced) {
			return errMoved
		}
		temporary := filepath.Join(s.drafts(), "."+d.name+"."+random()+".tmp")
		if err := os.Mkdir(temporary, 0o700); err != nil {
			return errDrafts
		}
		defer os.RemoveAll(temporary)
		record, _ := json.MarshalIndent(d.waiting, "", "  ")
		if os.WriteFile(filepath.Join(temporary, skillFile), d.text, 0o600) != nil || os.WriteFile(filepath.Join(temporary, "draft.json"), append(record, '\n'), 0o600) != nil {
			return errDrafts
		}
		dest := filepath.Join(s.drafts(), d.name)
		var old, previous string
		if replaced != nil {
			old = filepath.Join(s.drafts(), replaced.name)
			previous = filepath.Join(s.drafts(), previousDraft+replaced.name)
			if moveDraft(old, previous) != nil {
				return errDrafts
			}
		}
		if moveDraft(temporary, dest) != nil {
			if replaced != nil {
				moveDraft(previous, old) // If this fails, pending still finds the original.
			}
			return errDrafts
		}
		if replaced != nil {
			retireDraft(previous) // A failed rename leaves the old pair for the next writer.
		}
		return nil
	})
}

// A draft saved since approve read this one is a new question: it stays.
func (s *store) clearDraft(d *draft) error {
	return s.drafting(func(now *draft) error {
		if !reflect.DeepEqual(now, d) {
			return nil
		} else if retireDraft(filepath.Join(s.drafts(), d.name)) != nil {
			return errDrafts
		}
		return nil
	})
}
