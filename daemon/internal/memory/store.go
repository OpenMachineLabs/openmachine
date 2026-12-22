package memory

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
)

func realHome(home string) string {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		return real
	}
	return home
}

func storeRoot(home string) string { return filepath.Join(home, ".openmachine", "memory") }

func cannotWrite(path string, err error) error {
	return fmt.Errorf("cannot write %s: %s", oneLine(path), reason(err))
}

// A store is what one command read of the folder: <domain>/records, knowledge and events.
type store struct {
	root    string
	domains []string
	docs    []*doc
	byID    map[string]*doc
	skipped map[string]bool // the names, less .md, of files this om could not read
	hidden  []string        // the knowledge folders and <id>.md files in them this om could not read
	unread  bool            // an I/O error may have hidden part of the history
	later   int             // how many files a later om wrote

	attachments []string // source files, read only for attribution
}

// load reads the store under root once: each document's front matter, and all of a file
// whose name whole, when given, chooses. A file it cannot read is skipped with one line on warn, so
// one damaged file does not hide the rest.
func load(root string, whole func(name string) bool, warn io.Writer) *store {
	s := &store{root: root, byID: map[string]*doc{}, skipped: map[string]bool{}}
	// A file's name is whatever was put in the folder: it is printed on one line, its control characters escaped.
	skip := func(path string, err error) {
		fmt.Fprintf(warn, "om: skipped %s: %s; it is left as it is\n", shownPath(path), reason(err))
	}
	domains, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.unread = true
		skip(root, err)
	}
	for _, domain := range domains {
		if !domainName.MatchString(domain.Name()) {
			continue
		} else if info, err := os.Stat(filepath.Join(root, domain.Name())); err != nil {
			s.unread = true
			skip(filepath.Join(root, domain.Name()), err)
			continue
		} else if !info.IsDir() {
			continue
		}
		s.domains = append(s.domains, domain.Name())
		for _, folder := range []string{"records", "knowledge", "events"} {
			dir := filepath.Join(root, domain.Name(), folder)
			files, err := os.ReadDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				s.unread = true
				if folder == "knowledge" {
					s.hidden = append(s.hidden, dir)
				}
				skip(dir, err)
			}
			for _, file := range files {
				name, ok := strings.CutSuffix(file.Name(), ".md")
				if !ok || strings.HasPrefix(name, ".") {
					continue
				}
				if folder == "records" && strings.HasPrefix(name, "SRC-") && idForm.MatchString(name) {
					s.attachments = append(s.attachments, domain.Name()+"/records/"+file.Name())
					continue
				}
				path := filepath.Join(dir, file.Name())
				d, err := read(path, whole != nil && whole(name))
				if err == nil {
					d.domain, d.folder = domain.Name(), folder
					err = s.admit(d, name)
				}
				if err != nil {
					if _, failed := err.(*fs.PathError); failed && idForm.MatchString(name) {
						s.unread = true
					}
					s.skipped[name] = true
					if folder == "knowledge" && idForm.MatchString(name) {
						s.hidden = append(s.hidden, path)
					}
					skip(path, err)
				}
			}
		}
	}
	s.judge()
	return s
}

// shownPath is path as om prints it, on one line, its control characters escaped.
func shownPath(path string) string {
	return printable(strings.NewReplacer("\n", `\n`, "\t", `\t`).Replace(path))
}

// read returns the document in the file at path: its front matter, and the rest too when whole.
func read(path string, whole bool) (*doc, error) {
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() || info.Size() > maxDoc {
		return nil, errors.New("it is not a file of at most 1 MiB")
	}
	f, err := fsys.Open(path) // on Windows, forget may be renaming it
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var text strings.Builder
	if lines := bufio.NewReader(io.LimitReader(f, maxDoc)); whole {
		_, err = io.Copy(&text, lines)
	} else {
		for n, line := 0, ""; err == nil && (n < 2 || line != "---\n"); n++ {
			line, err = lines.ReadString('\n')
			text.WriteString(line)
		}
	}
	if err != nil && err != io.EOF {
		return nil, err
	}
	d, err := parse(text.String())
	if err == nil && whole {
		d.text = text.String()
	}
	return d, err
}

// admit takes d, read from the file name.md, into the store, or says why this om cannot read it.
func (s *store) admit(d *doc, name string) error {
	form := idForm.FindStringSubmatch(name)
	switch known := s.byID[name]; {
	case form == nil || d.str("id") != name:
		return errors.New("its name is not <id>.md for the id inside it")
	case folders[form[1]] != "" && folders[form[1]] != d.folder:
		return fmt.Errorf("a file of prefix %s belongs in %s", form[1], folders[form[1]])
	case known != nil:
		return fmt.Errorf("its id is also in %s", known.domain)
	}
	d.id = name
	if d.bare {
		for key, value := range d.val {
			if _, text := value.(string); key != "om_format" && !(text && oneOf("id|target|replaces|supersedes", key)) {
				delete(d.val, key)
				delete(d.raw, key)
			}
		}
	} else if key := d.controlled(); key != "" {
		return fmt.Errorf("%s holds a control character", key)
	}
	// needs: it holds the keys its folder is read by. known: none of them says what this om does not know.
	needs, known := true, true
	switch kind := d.str("kind"); d.folder {
	case "records":
		needs = kind != "" && (kind != "experiment" || d.str("status") != "")
		known = !needs || oneOf("note|task", kind) || kind == "experiment" && oneOf(statuses, d.str("status"))
	case "knowledge":
		needs = d.str("topic") != "" && d.str("basis") != ""
		known = !needs || oneOf(bases, d.str("basis"))
	case "events":
		needs = d.str("type") != "" && d.str("target") != "" && (d.str("type") != "supersede" || d.str("by") != "") && (d.str("type") != "restore" || len(d.list("archives")) > 0)
		known = d.str("type") == "" || oneOf(types, d.str("type"))
	}
	if d.later = d.bare || folders[form[1]] == "" || !known; d.later {
		s.later++
	} else if !needs {
		return errors.New("it lacks a key its folder needs")
	}
	s.docs, s.byID[name] = append(s.docs, d), d
	return nil
}

// exists reports whether id names a file: one read, one skipped, or one that a later om
// may have written or a folder this om could not list may hold, which it never calls missing.
func (s *store) exists(id string) bool {
	form := idForm.FindStringSubmatch(id)
	return s.byID[id] != nil || s.skipped[id] || form != nil && (folders[form[1]] == "" || s.unread)
}

// write creates one file of the store under a new ID of prefix, whole or not at all, and
// never replaces one. front is its front matter after id and created, which write sets.
// It returns the document as a reader finds it.
func (s *store) write(domain, prefix, front, body string, ready func() error) (*doc, error) {
	for {
		id, created := newID(prefix)
		if d, err := s.put(domain, id, created, front, body, ready); !errors.Is(err, fs.ErrExist) {
			return d, err
		}
	}
}

// put is write under an ID its caller made, and fails when a file has that ID already. ready
// runs once nothing refuses the file, just before it is created.
func (s *store) put(domain, id, created, front, body string, ready func() error) (*doc, error) {
	folder := folders[idForm.FindStringSubmatch(id)[1]]
	dir := filepath.Join(s.root, domain, folder)
	text := "---\nid: " + quote(id) + "\ncreated: " + quote(created) + "\n" + front + "---\n" + body
	d, err := parse(text)
	if len(text) > maxDoc {
		return nil, errors.New("the input is not a document: it is over 1 MiB")
	} else if err != nil {
		return nil, err
	} else if err := ready(); err != nil {
		return nil, errors.New(err.Error()) // never a taken ID, which write would try again
	} else if err := create(dir, id, text); err != nil {
		return nil, unwritable(filepath.Join(dir, id+".md"), err)
	}
	d.id, d.domain, d.folder = id, domain, folder
	s.docs, s.byID[id] = append(s.docs, d), d
	s.judge()
	return d, nil
}

// create writes text to a temporary name in dir and links it to <id>.md, so the file
// appears whole or not at all, and an existing one stays as it was.
func create(dir, id, text string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.New(reason(err)) // not a name that is taken, even when a link to nothing has the folder's
	}
	temporary := filepath.Join(dir, "."+id+".tmp")
	f, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(temporary)
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Link(temporary, filepath.Join(dir, id+".md"))
}

// unwritable says that path could not be written, and how a sandbox may allow it; it wraps the
// system's error.
func unwritable(path string, err error) error {
	return refusal{"cannot write " + path + ": " + reason(err) + ". If you run in a sandbox, ask the person to allow writes to ~/.openmachine/memory and ~/.openmachine/scratch", cause(err)}
}

// A refusal has its own text and wraps the system's error.
type refusal struct {
	text string
	err  error
}

func (r refusal) Error() string { return r.text }
func (r refusal) Unwrap() error { return r.err }

// cause is the error under err, whose text is the system's own words without the path.
func cause(err error) error {
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	return err
}

// reason is cause's text, without the period that ends a Windows system message.
func reason(err error) string { return strings.TrimSuffix(cause(err).Error(), ".") }

// stamp says when the store's folders last changed: a file written, renamed or removed in one
// changes its time, and a new project the store's. A folder whose time is within a second of
// now may change again within the same tick of its clock, so its stamp matches no other.
func stamp(root string) string {
	return folderStamp(root, "records", "knowledge", "events")
}

func folderStamp(root string, folders ...string) string {
	dirs := []string{root}
	domains, _ := os.ReadDir(root)
	for _, domain := range domains {
		for _, folder := range folders {
			dirs = append(dirs, filepath.Join(root, domain.Name(), folder))
		}
	}
	var b strings.Builder
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil {
			fmt.Fprintln(&b, dir, info.ModTime().UnixNano())
			if time.Since(info.ModTime()).Abs() < time.Second {
				fmt.Fprintln(&b, time.Now().UnixNano())
			}
		}
	}
	return b.String()
}
