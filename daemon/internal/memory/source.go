package memory

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// Sharer is the public part of a live personal account and the devices it
// owns. A device on a team, even one the account can use, is never in Own.
type Sharer struct {
	Device, Name, Login string
	Own                 []string
}

// A nickname is private to this registration, outside the memory store.
// Only a GitHub profile supplies a public default.
func (c *command) sharing(nickname string) (Sharer, error) {
	s := c.sharer()
	if !deviceID.MatchString(s.Device) || !slices.Contains(s.Own, s.Device) {
		if nickname != "" {
			return Sharer{}, errors.New("connect a personal account to set a sharing nickname")
		}
		return Sharer{}, nil
	}
	store := s.nickname(c.home)
	if nickname != "" {
		if !shareName(nickname) {
			return Sharer{}, errors.New("use a nickname of at most 80 letters, numbers, spaces or . _ - '")
		}
		s.Name = nickname
	} else if data, err := store.Read("memory-name", 512); err == nil {
		s.Name = string(data)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Sharer{}, err
	} else if !shareName(s.Name) {
		s.Name = s.Login
	}
	if !shareName(s.Name) {
		s.Name = ""
	}
	return s, nil
}

func (s Sharer) nickname(home string) *state.Store {
	return &state.Store{Dir: filepath.Join(home, ".local", "state", "openmachine-om", "devices", s.Device)}
}

func shareName(name string) bool {
	return consoleName(name) && !strings.ContainsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && !strings.ContainsRune(" ._-’'", r)
	}) && secret.Found(name) == ""
}

// ZIP comments keep the archive readable by older versions. Only our tagged
// names have meaning. They identify a source, never a permission.
const nameTag = "om-memory-v1:"

func comment(name string) string {
	if shareName(name) {
		return nameTag + name
	}
	return ""
}

func sharedName(s string) string {
	if name, ok := strings.CutPrefix(s, nameTag); ok && shareName(name) {
		return name
	}
	return ""
}

type source struct{ by, from string }

// The same ID may have arrived with different bytes on another machine.
type sources map[string]map[string]source // ID, then digest

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Source attachments use the same immutable files and personal sync as the
// records they accompany. They never enter the index. Each line names the
// digest of the complete file (including its ID) and its original contributor.
func (s *store) sources() sources {
	names := sources{}
	if len(s.attachments) == 0 {
		return names
	}
	r, err := os.OpenRoot(s.root)
	if err != nil {
		return names
	}
	defer r.Close()
	for _, path := range s.attachments {
		b, err := readRegular(r, path)
		if err != nil {
			continue
		}
		d, unsafe, err := synced(path, b)
		if err != nil || unsafe || d.str("kind") != "sources" {
			continue
		}
		from := d.str("from")
		if from != "" && !shareName(from) {
			continue
		}
		for line := range strings.SplitSeq(d.body, "\n") {
			id, rest, _ := strings.Cut(line, " ")
			sum, by, ok := strings.Cut(rest, " ")
			if !ok || len(sum) != 64 || by != "" && !shareName(by) {
				continue
			}
			if names[id] == nil {
				names[id] = map[string]source{}
			}
			if _, exists := names[id][sum]; !exists {
				names[id][sum] = source{by, from}
			}
		}
	}
	return names
}

// Store the associations before the files, just as events precede their
// targets. Until the exact bytes arrive, including after an interrupted
// transfer or out-of-order sync, the association cannot match anything.
func (p *Pull) saveSources(docs []*doc, data map[string][]byte, by map[string]string, from string) error {
	if from == "" && !slices.ContainsFunc(docs, func(d *doc) bool { return by[d.id] != "" || d.str("source_record") != "" }) {
		return nil
	}
	for len(docs) > 0 {
		n := 1
		for n < len(docs) && n < 1024 && docs[n].domain == docs[0].domain {
			n++
		}
		chunk := docs[:n]
		docs = docs[n:]
		id, _ := newID("SRC")
		var b strings.Builder
		fmt.Fprintf(&b, "---\nid: %s\nkind: \"sources\"\nfrom: %s\n---\n", quote(id), quote(from))
		for _, d := range chunk {
			fmt.Fprintf(&b, "%s %s %s\n", d.id, digest(data[d.id]), by[d.id])
		}
		path := chunk[0].domain + "/records/" + id + ".md"
		if ok, err := p.write(path, []byte(b.String()), nil); err != nil {
			return err
		} else if !ok {
			return errors.New("cannot store memory sources")
		}
	}
	return nil
}

// Attach only at the requested read surface. In particular, query's
// free-text search uses the original keys and text, never these names.
func (s *store) attachSources(view bool) {
	names := s.sources()
	if len(names) == 0 {
		return
	}
	for _, d := range s.docs {
		if names[d.id] == nil || d.forgotten() {
			continue
		}
		src, ok := names[d.id][digest([]byte(d.text))]
		if !ok {
			continue
		}
		for _, k := range []string{"contributor", "from"} {
			v := src.by
			if k == "from" {
				v = src.from
			}
			if v == "" {
				continue
			}
			d.val[k] = v
			if view && !slices.Contains(d.keys, k) && (k != "from" || v != src.by) {
				d.keys = append(d.keys, k)
			}
		}
	}
}
