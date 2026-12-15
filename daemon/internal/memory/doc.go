// Package memory is om memory: what an agent tried and learned on this computer, kept as
// Markdown files the person owns under ~/.openmachine/memory, in a folder for each project, or
// for a folder in a temporary root in that folder's own store. A record says what happened, a
// conclusion what was learned, and an event, or a conclusion that supersedes another, changes
// how one of them stands. om creates files and never changes or deletes one: whether a file
// still stands is worked out, at each read, from the files that name it. Nothing here opens a
// connection or asks the daemon: machines' names come from the file the daemon keeps.
package memory

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// maxDoc is the most bytes a document holds.
const maxDoc = 1 << 20

var (
	keyName    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	domainName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	topicName  = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
	idForm     = regexp.MustCompile(`^([A-Z]+)-(\d{8}T\d{6}\.\d{6}Z-[0-9a-f]{8})$`)
	// folders names the folder that holds the IDs of each prefix this om knows.
	folders = map[string]string{"EXP": "records", "NOTE": "records", "TASK": "records", "K": "knowledge", "EV": "events"}
	// scopeKeys say where a conclusion holds; one it leaves out means anywhere.
	scopeKeys = []string{"gpu", "machine", "workload", "task", "project"}
	// naming are the keys whose values are the IDs of other files.
	naming = []string{"baseline", "evidence", "replaces", "supersedes", "target", "by", "archives"}
	// backName says what a file is to one that names it under a key.
	backName = map[string]string{"evidence": "evidence for", "replaces": "replaced by", "supersedes": "superseded by", "baseline": "baseline of", "target": "event", "by": "named by", "archives": "undone by"}
	// mentionForm finds an ID in a file's text.
	mentionForm = regexp.MustCompile(`\b[A-Z]+-\d{8}T\d{6}\.\d{6}Z-[0-9a-f]{8}\b`)
)

// workloadName is a note's workload, the kind of task that comes back, and skillName a
// skill's name, of at most 64 characters.
var (
	workloadName = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	skillName    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// A doc is one file of the store: front matter of one "key: JSON" a line between two
// lines of ---, then a Markdown body.
type doc struct {
	id, domain, folder string
	keys               []string          // its keys, in the order written
	raw                map[string]string // each key's JSON, as written
	val                map[string]any    // each key's value: a string, a float64, a bool or a []string
	front              string            // the front matter's lines, as written
	body               string            // what follows them, when it was read
	text               string            // the file as stored, when all of it was read
	later              bool              // a later om wrote it, so this om reads it in part
	bare               bool              // of a later om_format: only id, om_format, target and replaces are read
	standing           string            // how a record or a conclusion stands (standing.go)
	by                 string            // the newest record that replaces this one
	mark               string            // what became of a live conclusion's evidence: missing, forgotten, replaced or archived
	archives           []string          // the archives of a record or a conclusion that count: those no restore lists
}

// parse reads a document's text. A value is a string, a number, true, false or a list of
// strings; a document of a later om_format may hold any JSON.
func parse(text string) (*doc, error) {
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return nil, errors.New("line 1 is not ---")
	}
	d := &doc{raw: map[string]string{}, val: map[string]any{}}
	for n := 2; ; n++ {
		line, after, more := strings.Cut(rest, "\n")
		if line == "---" {
			d.front, d.body = text[4:len(text)-len(rest)], after
			break
		}
		key, raw, _ := strings.Cut(line, ": ")
		var v any
		switch _, twice := d.raw[key]; {
		case !more:
			return nil, errors.New("no line --- ends the front matter")
		case line == "":
			return nil, fmt.Errorf("line %d is blank: front matter is one \"key: JSON\" a line, with no blank line; remove it", n)
		case !keyName.MatchString(key) || raw != strings.TrimSpace(raw) || strings.ContainsAny(raw, "\t\r") || !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &v) != nil:
			return nil, fmt.Errorf(`line %d is not "key: JSON"`, n)
		case twice:
			return nil, fmt.Errorf("line %d holds %s a second time", n, key)
		}
		d.keys, d.raw[key], d.val[key], rest = append(d.keys, key), raw, v, after
	}
	_, d.bare = d.raw["om_format"]
	for n, key := range d.keys {
		list, isList := d.val[key].([]any)
		texts := make([]string, len(list))
		for i, element := range list {
			texts[i], ok = element.(string)
			isList = isList && ok
		}
		switch d.val[key].(type) {
		case string, float64, bool:
		default:
			if isList {
				d.val[key] = texts
			} else if !d.bare {
				return nil, fmt.Errorf("line %d: %s is not a string, a number, true, false or a list of strings", n+2, key)
			}
		}
	}
	return d, nil
}

// forgotten reports whether d is a stub that forget left in place of a file.
func (d *doc) forgotten() bool {
	_, ok := d.val["om_forgotten"]
	return ok
}

func (d *doc) str(key string) string {
	s, _ := d.val[key].(string)
	return s
}

func (d *doc) list(key string) []string {
	l, _ := d.val[key].([]string)
	return l
}

func (d *doc) num(key string) (float64, bool) {
	n, ok := d.val[key].(float64)
	return n, ok
}

// texts are the strings d's values hold, as a reader decodes them.
func (d *doc) texts() []string {
	var texts []string
	for _, key := range d.keys {
		texts = append(append(texts, d.str(key)), d.list(key)...)
	}
	return texts
}

// holds reports whether each of words, in lower case, is in one of d's values, as decoded or as
// written, or in its body: a number, a boolean and a later om's value too, never a key's name.
func (d *doc) holds(words []string) bool {
	text := append(d.texts(), d.body)
	for _, line := range strings.Split(d.front, "\n") {
		_, value, _ := strings.Cut(line, ": ")
		text = append(text, value)
	}
	lower := strings.ToLower(strings.Join(text, "\n"))
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(lower, w) })
}

// names returns the IDs d holds under key, one of naming.
func (d *doc) names(key string) []string {
	if id := d.str(key); id != "" {
		return []string{id}
	}
	return d.list(key)
}

// mentions returns the IDs d's body names, each once: not its own, nor one it names under a
// key of naming.
func (d *doc) mentions() []string {
	if d.bare || d.forgotten() {
		return nil
	}
	var ids []string
	seen := map[string]bool{d.id: true}
	for _, key := range naming {
		for _, id := range d.names(key) {
			seen[id] = true
		}
	}
	// An ID holds no _, which \b takes for a letter, as in _ID_.
	for _, id := range mentionForm.FindAllString(strings.ReplaceAll(d.body, "_", " "), -1) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// stamp is the instant and the random part of d's ID: a later document's is greater, unless
// two were written in one microsecond.
func (d *doc) stamp() string {
	_, stamp, _ := strings.Cut(d.id, "-") // admit already checked idForm
	return stamp
}

// scope is a conclusion's topic and where it holds. Two conclusions with one scope say
// what holds for the same thing.
func (d *doc) scope() string {
	scope := d.str("topic")
	for _, key := range scopeKeys {
		scope += "\x00" + d.str(key)
	}
	return scope
}

// control reports whether s holds a control character or a line separator, which would
// print a value on more than its one line.
func control(s string) bool { return strings.ContainsFunc(s, controlRune) }

// controlRune reports whether r is a control character or a line separator.
func controlRune(r rune) bool {
	return r < 0x20 || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029
}

// controlled names a key of d whose value holds a control character, or "".
func (d *doc) controlled() string {
	for _, key := range d.keys {
		if control(d.str(key)) || slices.ContainsFunc(d.list(key), control) {
			return key
		}
	}
	return ""
}

// quote writes s as the JSON of one front matter line.
func quote(s string) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}

// newID returns a new ID of prefix, and the instant in it, to the microsecond, as created holds it.
func newID(prefix string) (id, created string) {
	now, random := time.Now().UTC(), make([]byte, 4)
	rand.Read(random)
	return prefix + "-" + now.Format("20060102T150405.000000Z") + "-" + hex.EncodeToString(random), now.Format("2006-01-02T15:04:05.000000Z")
}
