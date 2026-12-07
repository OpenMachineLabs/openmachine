package memory

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// stays are the keys of each folder's files that a stub keeps, in its order: those that say
// how it stands and what it changes, so that forgetting a file changes how no other stands.
// A key of known values keeps only one of them.
var (
	stays = map[string][]string{
		"records":   {"kind", "status", "replaces", "baseline"},
		"knowledge": {"topic", "basis", "evidence", "supersedes"},
		"events":    {"type", "target", "by", "archives"},
	}
	known   = map[string]string{"kind": "experiment|note|task", "status": statuses, "basis": bases, "type": types}
	instant = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$`)
)

// forget is om memory forget: on the person's word, it rewrites one file as a stub that keeps
// its place but none of its text. Each step finishes what an interrupted forget left: an
// archive of a record or a conclusion, then the stub over the file, whole or not at all.
func (c *command) forget(id, author, why string) error {
	if err := plain("--author", author); err != nil {
		return err
	} else if err := plain("--reason", why); err != nil {
		return err
	}
	// Forgets run one at a time, so each reads what the one before it wrote.
	if root, err := os.Open(c.root); err == nil {
		defer root.Close()
		if err := syscall.Flock(int(root.Fd()), syscall.LOCK_EX); err != nil {
			return unwritable(c.root, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return unwritable(c.root, err)
	}
	c.load(func(string) bool { return true }, io.Discard) // the other files' text may mention id
	d := c.byID[id]
	if d == nil || d.later || d.standing == "unknown" {
		_, err := c.ref(id)
		return err
	}
	dir := filepath.Join(c.root, d.domain, d.folder)
	path := filepath.Join(dir, id+".md")
	if d.forgotten() {
		return fmt.Errorf("%s is forgotten already", id)
	} else if info, err := os.Lstat(path); err != nil {
		return unwritable(path, err)
	} else if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is a link, not a file of the store: om forgets only a file it wrote", id)
	}
	// The reason is kept in the stub, so it must not say again what the stub leaves out, as
	// written or as decoded.
	text, kept := strings.ToLower(d.text+"\n"+strings.Join(d.texts(), "\n")), strings.ToLower(d.kept())
	for _, w := range strings.Fields(why) {
		w = strings.TrimFunc(w, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if lower := strings.ToLower(w); utf8.RuneCountInString(w) >= 6 && strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsLetter(r) }) && !idForm.MatchString(w) && strings.Contains(text, lower) && !strings.Contains(kept, lower) {
			return errors.New("the reason repeats what the file held: give it in general words")
		}
	}
	// The archive is kept for good before the text goes, so an om that does not know a stub
	// still reads the file as archived.
	if events := filepath.Join(c.root, d.domain, "events"); d.folder != "events" && len(d.archives) == 0 {
		if _, err := c.write(d.domain, "EV", event("archive", id, "", "forgotten", author), ""); err != nil {
			return err
		} else if err := syncDir(events); err != nil {
			return unwritable(events, err)
		}
	}
	// A write stopped between its link and its cleanup leaves another name of the text.
	if err := os.Remove(filepath.Join(dir, "."+id+".tmp")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return unwritable(dir, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return unwritable(path, err)
	}
	others := uint64(info.Sys().(*syscall.Stat_t).Nlink) - 1
	if err := c.stub(d, dir, author, why); err != nil {
		return unwritable(path, err)
	}
	fmt.Fprintf(c.stdout, "%s\tforgotten\n", id)
	links, events := c.named(id)
	for _, line := range append(links, events...) {
		fmt.Fprintln(c.stdout, printable(line))
	}
	if others > 0 {
		fmt.Fprintf(c.stdout, "%d other names of the file still hold its old text, such as a backup that links files; om cannot find them.\n", others)
	}
	fmt.Fprintln(c.stdout, "Its text is gone from this store; the files above that name it are unchanged. om cannot reach other copies: your machines that do not sync memory, an open om memory view, backups such as Time Machine, a tool's transcript of a command that printed it, an editor's or Obsidian's history, or what a model already read. If it held a password, key or token, change it now.")
	return nil
}

// kept is what of d's front matter its stub keeps.
func (d *doc) kept() string {
	text := "---\nid: " + quote(d.id) + "\n"
	if instant.MatchString(d.str("created")) {
		text += "created: " + quote(d.str("created")) + "\n"
	}
	for _, key := range stays[d.folder] {
		switch list, isList := d.val[key].([]string); {
		case key == "topic":
			text += "topic: \"forgotten\"\n"
		case slices.Contains(naming, key) && !allIDs(d.names(key)), d.val[key] == nil, known[key] != "" && !oneOf(known[key], d.str(key)):
		case isList:
			text += key + ": " + quoteList(list) + "\n"
		default:
			text += key + ": " + quote(d.str(key)) + "\n"
		}
	}
	if toolName.MatchString(d.str("om_tool")) && release.MatchString(d.str("om_version")) {
		text += "om_tool: " + quote(d.str("om_tool")) + "\nom_version: " + quote(d.str("om_version")) + "\n"
	}
	// The machine's name may hold a person's name: only its device ID stays.
	if deviceID.MatchString(d.str("om_machine_id")) {
		text += "om_machine_id: " + quote(d.str("om_machine_id")) + "\n"
	}
	return text
}

// stub writes d's stub to a temporary file in dir and renames it over d's file, so the file is
// whole before and after.
func (c *command) stub(d *doc, dir, author, why string) error {
	_, now := newID("")
	text := d.kept() + "om_forgotten: " + quote(now) + "\nom_forgotten_by: " + quote(author) + "\nom_forgotten_reason: " + quote(why) + "\n---\n"
	f, err := os.CreateTemp(dir, "."+d.id+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, d.id+".md"))
	}
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

func allIDs(ids []string) bool {
	return len(ids) > 0 && !slices.ContainsFunc(ids, func(id string) bool { return !idForm.MatchString(id) })
}

// syncDir keeps what was linked or renamed in dir on the disk.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// restore is om memory restore: on the person's word, one event that has an archived record or
// conclusion stand as if the archives that count now did not.
func (c *command) restore(id, author, why string) error {
	if err := plain("--author", author); err != nil {
		return err
	} else if err := plain("--reason", why); err != nil {
		return err
	}
	c.load(nil, io.Discard)
	d, err := c.ref(id)
	switch {
	case err != nil:
		return err
	case d.folder == "events":
		return fmt.Errorf("%s is an event; only a record or a conclusion is restored", id)
	case d.forgotten():
		return fmt.Errorf("%s is forgotten: its text is gone for good, so it cannot be restored. Record what still holds again", id)
	case membership(d):
		return fmt.Errorf("%s says which groups %s is in; change groups with %s memory group, on the person's word", id, d.str("project"), c.self)
	case d.standing != "archived":
		return fmt.Errorf("%s is %s, not archived: only an archived file is restored", id, d.standing)
	}
	front := "type: \"restore\"\ntarget: " + quote(id) + "\narchives: " + quoteList(d.archives) + "\nreason: " + quote(why) + "\nauthor: " + quote(author) + "\n"
	written, err := c.write(d.domain, "EV", front, "")
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s\t%s\n", written.id, d.standing)
	return nil
}
