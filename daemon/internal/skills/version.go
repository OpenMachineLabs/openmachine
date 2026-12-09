// Package skills is om skills: Agent Skills added once on this computer, checked, kept by
// version under the home's .openmachine/skills and linked into the folders coding agents
// read. It never edits a skill and never runs what one holds.
package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// What a skill may hold, and how deep a source is searched for skills.
const (
	maxFile     = 1 << 20   // a file's bytes
	maxSkill    = 16 << 20  // a skill's bytes
	maxFiles    = 512       // a skill's files
	maxRecord   = 150 << 10 // a version record's bytes, as encoded
	maxFindings = 100       // the findings a person can review
	maxPath     = 255       // a path's characters
	maxDepth    = 6         // how far below a source's top a skill's folder may be
)

// A file is one regular file of a skill: its path in the skill's folder, /-separated and
// NFC, whether it may be executed, and what it holds. One over a file's limit is not read:
// over says so.
type file struct {
	path string
	exec bool
	over bool
	data []byte
}

// A finding is something a check found for a person to review. Two are the same when their
// rule and path are.
type finding struct {
	Rule string `json:"rule"`
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// A version is one skill as it was imported: its files, sorted by path, and what the checks
// made of them.
type version struct {
	name, description string
	metadata          map[string]string
	files             []file
	size              int64
	digest            string // sha256: and 64 hex characters
	findings          []finding
	source            source
}

// execList is the file of a tree om writes on Windows that lists the files that may be
// executed, as Windows keeps no exec bit.
const execList = ".om-exec"

// ignored reports whether name is left out of every skill: it is in no version ID, is not
// installed and is never sent. Names compare as a Mac's file system compares them, so that a
// folder .GIT, which Git on a Mac opens as .git, is left out as .git is.
func ignored(name string) bool {
	parts := strings.Split(fold(name), "/")
	for _, part := range parts {
		if part == fold(".git") || part == fold("__MACOSX") || part == fold("__pycache__") {
			return true
		}
	}
	base := parts[len(parts)-1]
	return base == fold(".DS_Store") || base == fold(execList) || strings.HasSuffix(base, fold(".pyc"))
}

// portable returns name as a version holds it, NFC, and whether every machine can keep a
// file of that name: it is valid UTF-8 of at most 255 characters with no control character,
// and each part of it names a file or a folder, so it stays inside the skill. A Git tree can
// hold an entry named .., which no archive or folder gives.
func portable(name string) (string, bool) {
	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return name, false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return name, false
		}
	}
	name = norm.NFC.String(name)
	return name, utf8.RuneCountInString(name) <= maxPath
}

// device is a name Windows keeps for a device, with any extension.
var device = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(\.|$)`)

// storable reports whether Windows can store a file of name: no part of it holds < > : " \ |
// ? * or a control character, ends in a dot or a space, or names a device.
func storable(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if strings.ContainsFunc(part, func(r rune) bool { return r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"\|?*`, r) }) ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || device.MatchString(part) {
			return false
		}
	}
	return true
}

// fold is name as a file system that ignores case and Unicode form compares it.
func fold(name string) string {
	return norm.NFC.String(strings.Map(func(r rune) rune {
		// The smallest rune of r's case orbit stands for all of them.
		least := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			least = min(least, next)
		}
		return least
	}, norm.NFC.String(name)))
}

// collision returns the first of names, each NFC, that a Mac's file system would merge with
// another: it, or a folder above it, equals another's but for case or Unicode form.
func collision(names []string) string {
	seen := map[string]string{}
	for _, name := range names {
		for end := 0; end < len(name); {
			if next := strings.IndexByte(name[end:], '/'); next < 0 {
				end = len(name)
			} else {
				end += next
			}
			prefix := name[:end]
			if known, ok := seen[fold(prefix)]; ok && known != prefix {
				return name
			}
			seen[fold(prefix)] = prefix
			end++
		}
	}
	return ""
}

// identify sorts files by path and returns their version ID: sha256: and the SHA-256 of one
// line a file, "<mode> <hex SHA-256 of the file> <path>\n", the mode 755 for a file that may
// be executed and 644 for any other.
func identify(files []file) string {
	slices.SortFunc(files, func(a, b file) int { return strings.Compare(a.path, b.path) })
	lines := sha256.New()
	for _, f := range files {
		mode, sum := "644", sha256.Sum256(f.data)
		if f.exec {
			mode = "755"
		}
		lines.Write([]byte(mode + " " + hex.EncodeToString(sum[:]) + " " + f.path + "\n"))
	}
	return "sha256:" + hex.EncodeToString(lines.Sum(nil))
}

// id is digest without its sha256: prefix, as folders and command lines name a version.
func id(digest string) string { return strings.TrimPrefix(digest, "sha256:") }

// short is the first n characters of a version's ID.
func short(digest string, n int) string { return id(digest)[:min(n, len(id(digest)))] }

// A record is a version as another machine or the account is told of it: the same wherever
// it appears. om keeps none; it measures one, since a version whose record is over 150 KiB
// cannot be listed for review.
type record struct {
	Digest      string         `json:"digest"`
	Description string         `json:"description"`
	Source      map[string]any `json:"source"`
	Count       int            `json:"count"`
	Size        int64          `json:"size"`
	Files       [][2]any       `json:"files"`
	Flags       []finding      `json:"flags"`
	Changes     *changes       `json:"changes"`
}

// changes are a version's files against the version base names, each list every path, and a
// link to the two compared at their source's host, where it has such a page.
type changes struct {
	Base    *string  `json:"base"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	Compare *string  `json:"compare"`
}

// record returns v's version record against base, which may be nil. A source's local path
// stays on this machine.
func (v *version) record(base *version) record {
	r := record{Digest: v.digest, Description: v.description, Source: v.source.wire(), Count: len(v.files), Size: v.size,
		Files: [][2]any{}, Flags: append([]finding{}, v.findings...)}
	for _, f := range v.files {
		r.Files = append(r.Files, [2]any{f.path, len(f.data)})
	}
	if base != nil {
		added, removed, changed := v.against(base)
		r.Changes = &changes{Base: &base.digest, Added: added, Removed: removed, Changed: changed}
	}
	return r
}

// encoded is value as JSON without HTML escaping.
func encoded(value any) []byte {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.Encode(value)
	return []byte(strings.TrimSuffix(b.String(), "\n"))
}

// against returns the paths v adds to base, those it lacks, and those whose file differs.
func (v *version) against(base *version) (added, removed, changed []string) {
	added, removed, changed = []string{}, []string{}, []string{}
	old := map[string]file{}
	for _, f := range base.files {
		old[f.path] = f
	}
	for _, f := range v.files {
		was, ok := old[f.path]
		if !ok {
			added = append(added, f.path)
		} else if was.exec != f.exec || string(was.data) != string(f.data) {
			changed = append(changed, f.path)
		}
		delete(old, f.path)
	}
	for _, f := range base.files {
		if _, left := old[f.path]; left {
			removed = append(removed, f.path)
		}
	}
	return added, removed, changed
}

// file returns v's file at name, or nil.
func (v *version) file(name string) *file {
	for i := range v.files {
		if v.files[i].path == name {
			return &v.files[i]
		}
	}
	return nil
}

// clean returns an entry's name in a source as a relative /-separated path, and whether it
// stays inside the source.
func clean(name string) (string, bool) {
	if name == "" || strings.HasPrefix(name, "/") {
		return name, false
	}
	cleaned := path.Clean(name)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return name, false
	}
	return cleaned, true
}
