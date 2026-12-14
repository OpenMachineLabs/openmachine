package memory

import (
	"archive/tar"
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
)

// Beside the store in ~/.openmachine, where a sandboxed agent cannot write: the switch that
// says whether this machine shares its memory with the person's other machines that sync, and
// the IDs of the files it got from them, one a line.
const (
	switchName   = "memory-sync.json"
	receivedName = "memory-received"
)

// What one export may take and give: the asker's manifest, and the tar, its end included.
const (
	maxManifest = 16 << 20
	MaxExport   = 64 << 20
)

var (
	// syncPath is where a file that syncs lies in the store, relative to its root, with a name
	// a ustar header holds: at most 100 bytes after its last /.
	syncPath = regexp.MustCompile(`^([a-z0-9][a-z0-9-]{0,31})/(records|knowledge|events)/([A-Z]{1,64}-\d{8}T\d{6}\.\d{6}Z-[0-9a-f]{8})\.md$`)
	// manifestLine is one line of a manifest: a path and the SHA-256 of its file's bytes.
	manifestLine = regexp.MustCompile(`^([^\t\n]+)\t([0-9a-f]{64})$`)
	// errRefused is an export that holds what a pull never writes.
	errRefused = errors.New("the export holds what a pull does not take")
	// errStopped ends a pull that found the switch off.
	errStopped = errors.New("sync is off")
)

// A Switch is ~/.openmachine/memory-sync.json: whether this machine syncs; the account it was
// turned on in, "" until the daemon fills it in; whether stopping removed what it got; and the
// names of the machines the account last said Connections keep it from copying, while it is on.
type Switch struct {
	V       int      `json:"v"`
	On      bool     `json:"on"`
	Account string   `json:"account"`
	Removed bool     `json:"removed"`
	Blocked []string `json:"blocked,omitempty"`
}

// readSwitch reads the switch of the store in home: missing or unreadable is off.
func readSwitch(home string) Switch {
	var s Switch
	data, err := os.ReadFile(filepath.Join(home, ".openmachine", switchName))
	if err != nil || json.Unmarshal(data, &s) != nil || s.V != 1 {
		return Switch{V: 1}
	}
	return s
}

// Syncs reports whether the machine of the account home shares its memory: its switch is on.
func Syncs(home string) bool { return readSwitch(home).On }

// write writes the switch whole, kept on the disk: a temporary file, then a rename over it.
func (s Switch) write(home string) error {
	dir := filepath.Join(home, ".openmachine")
	path := filepath.Join(dir, switchName)
	data, _ := json.Marshal(s)
	f, err := os.CreateTemp(dir, "."+switchName+".*.tmp")
	if err != nil {
		return cannotWrite(path, err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = fsys.Rename(f.Name(), path)
	}
	if err == nil {
		err = syncDir(dir)
	}
	if err != nil {
		return cannotWrite(path, err)
	}
	return nil
}

// cannotWrite is om memory sync's failure: the path, and the system's reason.
func cannotWrite(path string, err error) error {
	return fmt.Errorf("cannot write %s: %s", oneLine(path), reason(err))
}

// locked runs f under the lock of the person's store root, which forget takes too, after
// making the root: the switch, the received list and a pull's writes change only under it.
func locked(home string, f func() error) error {
	root := filepath.Join(home, ".openmachine", "memory")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return cannotWrite(root, err)
	}
	lock, err := lockRoot(root)
	if err != nil {
		return cannotWrite(root, err)
	}
	defer lock.Close()
	return f()
}

// Bind reads the switch and binds it to the account of the lease held, given as "" without
// one: under the lock, it fills in a switch turned on since, under a person's account, turns
// off, written so, one of another account or under a team's, and drops the blocked names
// without a lease. started reports that it filled the account in, which is how the daemon
// knows sync was turned on. A switch that needs none of them is read without the lock, so a
// machine that never synced gets no store folder.
func Bind(home, account string, person bool) (s Switch, started bool, err error) {
	bound := func() bool { return !s.On || account == "" && len(s.Blocked) == 0 || person && s.Account == account }
	if s = readSwitch(home); bound() {
		return s, false, nil
	}
	err = locked(home, func() error {
		switch s = readSwitch(home); {
		case bound():
			return nil
		case account == "":
			s.Blocked = nil
		case person && s.Account == "":
			s.Account, started = account, true
		default:
			s.On, s.Blocked = false, nil
		}
		return s.write(home)
	})
	return s, started, err
}

// Block keeps the names of the machines the account says Connections keep this one from
// copying, each one Console gives, while the switch is on in that account; it writes only a
// change.
func Block(home, account string, names []string) error {
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !consoleName(name) })
	keep := func(s Switch) bool { return s.On && s.Account == account && !slices.Equal(s.Blocked, names) }
	if !keep(readSwitch(home)) {
		return nil
	}
	return locked(home, func() error {
		s := readSwitch(home)
		if !keep(s) {
			return nil
		}
		s.Blocked = names
		return s.write(home)
	})
}

// sync is om memory sync: on; off, which with remove also deletes what this machine got from
// the person's other machines; with no word, how it stands, read without the lock, and the
// machines Connections keep it from copying, one a line.
func (c *command) sync(words []string, remove bool) error {
	if len(words) == 0 {
		s := readSwitch(c.home)
		fmt.Fprintln(c.stdout, map[bool]string{true: "on", false: "off"}[s.On])
		for _, name := range s.Blocked {
			fmt.Fprintln(c.stdout, "blocked "+name)
		}
		return nil
	}
	if words[0] == "on" {
		if err := locked(c.home, func() error { return Switch{V: 1, On: true}.write(c.home) }); err != nil {
			return err
		}
		fmt.Fprintln(c.stdout, "on")
		return nil
	}
	// Off is written first, so a removal that stops part way leaves it off, and running it
	// again removes the rest. It keeps removed: on writes it false.
	removed := 0
	err := locked(c.home, func() error {
		if err := (Switch{V: 1, Removed: readSwitch(c.home).Removed}).write(c.home); err != nil || !remove {
			return err
		}
		path := filepath.Join(c.home, ".openmachine", receivedName)
		ids, err := received(c.home)
		if err != nil {
			return cannotWrite(path, err)
		}
		if removed, err = unreceive(c.root, ids); err != nil {
			return err
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			return cannotWrite(path, err)
		}
		return Switch{V: 1, Removed: true}.write(c.home)
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, "off")
	if remove {
		fmt.Fprintf(c.stdout, "removed %d\n", removed)
	}
	return nil
}

// received reads the IDs of the files the store in home got from the person's other
// machines; a list that is absent holds none.
func received(home string) (map[string]bool, error) {
	data, err := os.ReadFile(filepath.Join(home, ".openmachine", receivedName))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	} else if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, id := range strings.Split(string(data), "\n") {
		if idForm.MatchString(id) {
			ids[id] = true
		}
	}
	return ids, nil
}

// receive adds id to the received list, kept on the disk before its file is written, so that
// no received file is ever unnamed.
func receive(home, id string) error {
	dir := filepath.Join(home, ".openmachine")
	f, err := os.OpenFile(filepath.Join(dir, receivedName), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(id + "\n")
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = syncDir(dir)
	}
	return err
}

// unreceive deletes each regular file of the store under root whose ID ids holds, in whatever
// folder it lies, through no link, and returns how many it deleted. A file or folder it cannot
// look at stops it, so the list keeps those IDs.
func unreceive(root string, ids map[string]bool) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return 0, cannotWrite(root, err)
	}
	defer r.Close()
	dirs, err := folderPaths(r)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, dir := range dirs {
		for id := range ids {
			path := dir + "/" + id + ".md"
			info, err := r.Lstat(path)
			if err == nil && info.Mode().IsRegular() {
				if err = r.Remove(path); err == nil {
					removed++
				}
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return removed, cannotWrite(filepath.Join(root, path), err)
			}
		}
	}
	return removed, nil
}

// folderPaths are the folders of the store under r that hold its files, each
// <folder>/<records|knowledge|events> and neither a link, in the order load reads them, but
// those it cannot look at: the error of the first is returned with them.
func folderPaths(r *os.Root) (dirs []string, bad error) {
	top, err := r.Open(".")
	if err != nil {
		return nil, cannotWrite(r.Name(), err)
	}
	names, err := top.Readdirnames(-1)
	top.Close()
	if err != nil {
		return nil, cannotWrite(r.Name(), err)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, folder := range []string{"records", "knowledge", "events"} {
			path := name + "/" + folder
			if domain, err := r.Lstat(name); err != nil || !domain.IsDir() || !domainName.MatchString(name) {
				break
			} else if info, err := r.Lstat(path); err == nil && info.IsDir() {
				dirs = append(dirs, path)
			} else if err != nil && !errors.Is(err, fs.ErrNotExist) && bad == nil {
				bad = cannotWrite(filepath.Join(r.Name(), path), err)
			}
		}
	}
	return dirs, bad
}

// synced reads the bytes of a file at path, relative to the store root, as load does: its
// document, or why load would skip it, and whether it holds a secret's shape, as record checks
// a document.
func synced(path string, data []byte) (d *doc, secretShape bool, err error) {
	form := syncPath.FindStringSubmatch(path)
	if form == nil {
		return nil, false, errors.New("it is not <folder>/<records|knowledge|events>/<id>.md")
	} else if len(data) > maxDoc {
		return nil, false, errors.New("it is not a file of at most 1 MiB")
	}
	if d, err = parse(string(data)); err != nil {
		return nil, false, err
	}
	secretShape = secret.Found(string(data)+"\n"+strings.Join(d.texts(), "\n")) != ""
	d.domain, d.folder = form[1], form[2]
	return d, secretShape, (&store{byID: map[string]*doc{}}).admit(d, form[3])
}

// A Listing is the files of the store in home that sync, read again only when the store's
// stamp changed, each file's hash and checks kept by its path, size and modification time.
type Listing struct {
	root     string
	stamp    string
	files    map[string]syncFile
	Manifest []byte // a line <path>\t<sha256 of its bytes> for each file that syncs, sorted
	Digest   string // the SHA-256 of Manifest, in hex
}

// A syncFile is one file as a listing read it.
type syncFile struct {
	size              int64
	mod               time.Time
	sum, id           string
	loaded, forgotten bool // load reads it; it is a stub
	secret            bool // it holds a secret's shape
	shared            bool // it syncs: load reads it, of no ID read before it, with no secret
	// For an export to a person: its project; the ID whose standing it changes, as its target,
	// supersedes or replaces; and an event's by.
	project, changes, by string
}

// NewListing returns the listing of the person's store in home, not yet read.
func NewListing(home string) *Listing {
	return &Listing{root: filepath.Join(home, ".openmachine", "memory"), files: map[string]syncFile{}}
}

// Read lists the store again when its stamp changed, and reports whether a file that synced
// before is gone.
func (l *Listing) Read() (gone bool) {
	if now := stamp(l.root); now != l.stamp || l.Digest == "" {
		before := l.files
		l.list()
		l.stamp = now
		for path, f := range before {
			gone = gone || f.shared && !l.files[path].shared
		}
	}
	return gone
}

// list reads every level with lstat, so that it follows no link: a file of the store that
// load reads, of no ID read before it, with no secret's shape, syncs.
func (l *Listing) list() {
	files, ids := map[string]syncFile{}, map[string]bool{}
	var lines []string
	if r, err := os.OpenRoot(l.root); err == nil {
		dirs, _ := folderPaths(r) // what it can look at
		for _, dir := range dirs {
			f, err := r.Open(dir)
			if err != nil {
				continue
			}
			names, _ := f.Readdirnames(-1)
			f.Close()
			slices.Sort(names)
			for _, name := range names {
				path := dir + "/" + name
				info, err := r.Lstat(path)
				if !strings.HasSuffix(name, ".md") || strings.HasPrefix(name, ".") || err != nil || !info.Mode().IsRegular() {
					continue
				}
				file, cached := l.files[path]
				if !cached || file.size != info.Size() || !file.mod.Equal(info.ModTime()) {
					file = syncFile{size: info.Size(), mod: info.ModTime()}
					if data, err := readRegular(r, path); err == nil {
						sum := sha256.Sum256(data)
						d, secretShape, err := synced(path, data)
						file.sum, file.loaded, file.secret = hex.EncodeToString(sum[:]), err == nil, secretShape
						if err == nil {
							file.id, file.forgotten = d.id, d.forgotten()
							file.project, file.changes, file.by = d.str("project"), cmp.Or(d.str("target"), d.str("supersedes"), d.str("replaces")), d.str("by")
						}
					}
				}
				// load skips a second file of an ID it read: judged at each listing.
				file.shared = file.loaded && !file.secret && !ids[file.id]
				ids[file.id] = ids[file.id] || file.loaded
				files[path] = file
				if file.shared {
					lines = append(lines, path+"\t"+file.sum+"\n")
				}
			}
		}
		r.Close()
	}
	slices.Sort(lines)
	l.files, l.Manifest = files, []byte(strings.Join(lines, ""))
	sum := sha256.Sum256(l.Manifest)
	l.Digest = hex.EncodeToString(sum[:])
}

// readRegular reads the file at path in r, which must still be a regular file of at most 1 MiB.
func readRegular(r *os.Root, path string) ([]byte, error) {
	f, err := r.OpenFile(path, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > maxDoc {
		return nil, errors.New("it is not a file of at most 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDoc+1))
	if err == nil && len(data) > maxDoc {
		err = errors.New("it is not a file of at most 1 MiB")
	}
	return data, err
}

// export is om memory export, which another of the person's machines runs over OM SSH: for
// the manifest of what that machine holds, on standard input, a tar of each file that syncs
// here whose path it lacks, and of each stub here whose path it lists with no line of the
// stub's hash. It stops at a file's end so that the tar stays within 64 MiB, and then ends
// with an empty .more. It writes nothing, and answers only while this machine's sync is on.
func (c *command) export() error {
	if !readSwitch(c.home).On {
		return errSaid
	}
	data, err := io.ReadAll(io.LimitReader(c.stdin, maxManifest+1))
	if err != nil || len(data) > maxManifest || len(data) > 0 && data[len(data)-1] != '\n' {
		return errSaid
	}
	asked := map[string][]string{}
	for _, line := range strings.SplitAfter(string(data), "\n") {
		m := manifestLine.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if line != "" && (m == nil || !syncPath.MatchString(m[1])) {
			return errSaid
		} else if m != nil {
			asked[m[1]] = append(asked[m[1]], m[2])
		}
	}
	l := &Listing{root: c.root}
	l.list()
	var paths []string
	for path, f := range l.files {
		if sums, held := asked[path]; f.shared && (!held || f.forgotten && !slices.Contains(sums, f.sum)) {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	r, err := os.OpenRoot(c.root)
	if err != nil {
		paths = nil
	} else {
		defer r.Close()
	}
	out := bufio.NewWriter(c.stdout)
	w := tar.NewWriter(out)
	// Each entry is a header and its bytes in blocks of 512; the tar ends with two blocks.
	entry := func(size int) int { return 512 + (size+511)/512*512 }
	left := MaxExport - 1024
	for i, path := range paths {
		data, err := readRegular(r, path)
		if sum := sha256.Sum256(data); err != nil || hex.EncodeToString(sum[:]) != l.files[path].sum {
			continue // it changed since it was listed: the next export brings it
		}
		if i < len(paths)-1 && entry(len(data))+entry(0) > left || entry(len(data)) > left {
			paths = append(paths[:i], ".more")
			break
		}
		left -= entry(len(data))
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		} else if _, err := w.Write(data); err != nil {
			return err
		}
	}
	if len(paths) > 0 && paths[len(paths)-1] == ".more" {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: ".more", Mode: 0o644}); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	return out.Flush()
}

// A Pull is what one pass takes from one of the person's other machines that sync, export by
// export: what it wrote or left, so that the next export is asked for only what is new.
type Pull struct {
	home  string
	lease func() (account string, person bool) // the lease held now, "" without one
	taken map[string]bool                      // <path>\t<sum> of each entry written or left
	left  []byte                               // a manifest line for each entry left
}

// NewPull starts a pull into the person's store in home, under the lease that lease reads.
func NewPull(home string, lease func() (string, bool)) *Pull {
	return &Pull{home: home, lease: lease, taken: map[string]bool{}}
}

// Manifest is what the next export is asked with: this store's listing, and a line for each
// entry the pull left, so that no export brings one again.
func (p *Pull) Manifest(listing []byte) []byte { return slices.Concat(listing, p.left) }

// Take writes into the store what the tar of one export at path brings. It first reads every
// entry: a file that load reads at a path where one syncs, or the empty .more last; any other
// entry refuses the whole tar, which then writes nothing. Then, each under its own hold of the
// lock, with the switch read again there, it writes a new path, or a stub over the file it is
// the stub of, and leaves anything else. more reports the .more; brought, an entry not written
// or left before; stopped, that the switch was found off, or not bound to the person's lease
// held now, which the daemon's next read turns off. A write that fails ends it.
func (p *Pull) Take(path string) (more, brought, stopped bool, err error) {
	type entry struct {
		path, sum string
		skip      bool // it holds a secret's shape, and is written nowhere
	}
	var entries []entry
	err = p.each(path, func(h *tar.Header, data []byte) error {
		if more || h.Typeflag != tar.TypeReg {
			return errRefused
		} else if h.Name == ".more" && h.Size == 0 {
			more = true
			return nil
		}
		_, secretShape, err := synced(h.Name, data)
		if err != nil {
			return errRefused
		}
		sum := sha256.Sum256(data)
		entries = append(entries, entry{h.Name, hex.EncodeToString(sum[:]), secretShape})
		return nil
	})
	if err != nil {
		return false, false, false, err
	}
	i := 0
	err = p.each(path, func(h *tar.Header, data []byte) error {
		if h.Name == ".more" {
			return nil
		}
		e := entries[i]
		i++
		key := e.path + "\t" + e.sum
		if p.taken[key] {
			return nil
		}
		brought = true
		var wrote bool
		if !e.skip {
			err := locked(p.home, func() error {
				s := readSwitch(p.home)
				account, person := p.lease()
				if stopped = !s.On || !person || s.Account != account; stopped {
					return nil
				}
				var err error
				wrote, err = p.write(e.path, data, receive)
				return err
			})
			if err != nil {
				return err
			} else if stopped {
				return errStopped
			}
		}
		p.taken[key] = true
		if !wrote {
			p.left = append(p.left, key+"\n"...)
		}
		return nil
	})
	if err == errStopped {
		err = nil
	}
	return more, brought, stopped, err
}

// each calls f for each entry of the tar at path, with its bytes, at most 1 MiB of each.
func (p *Pull) each(path string, f func(*tar.Header, []byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	r := tar.NewReader(file)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		} else if err != nil || h.Size > maxDoc {
			return errRefused
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return errRefused
		} else if err := f(h, data); err != nil {
			return err
		}
	}
}

// write writes the received file data at path, under the lock: at a new path, under folders
// none of which is a link, when its ID is nowhere else in the store, once receive, when given,
// keeps its ID; or as the stub forget would write over the file there. It reports whether it
// wrote. Every folder it makes and every file it opens, links or renames goes through the
// store root, so a folder swapped for a link after its check cannot lead outside the store.
func (p *Pull) write(path string, data []byte, receive func(home, id string) error) (bool, error) {
	root := filepath.Join(p.home, ".openmachine", "memory")
	r, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer r.Close()
	form := syncPath.FindStringSubmatch(path)
	dirs, id := []string{form[1], form[1] + "/" + form[2]}, form[3]
	var made []string // the folders to make
	for _, dir := range dirs {
		if info, err := r.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			made = append(made, dir)
		} else if err != nil || !info.IsDir() || len(made) > 0 {
			return false, nil
		}
	}
	info, err := r.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		folders, err := folderPaths(r)
		if err != nil {
			return false, nil // a folder it cannot look at may hold the ID
		}
		for _, dir := range folders {
			if _, err := r.Lstat(dir + "/" + id + ".md"); !errors.Is(err, fs.ErrNotExist) {
				return false, nil // there, or in a folder it cannot look in
			}
		}
		if receive != nil {
			if err := receive(p.home, id); err != nil {
				return false, err
			}
		}
		for _, dir := range made {
			if err := r.Mkdir(dir, 0o700); err != nil {
				return false, err
			}
		}
		// A write stopped between its link and its cleanup leaves this name, as forget knows.
		temporary := dirs[1] + "/." + id + ".tmp"
		if err := r.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		if err := put(r, temporary, data); err != nil {
			return false, err
		}
		defer r.Remove(temporary)
		if err := r.Link(temporary, path); errors.Is(err, fs.ErrExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		return true, nil
	case err != nil || !info.Mode().IsRegular():
		return false, nil
	}
	// A stub replaces only the file it is the stub of: that file's kept front matter, then
	// exactly the three keys forget adds, and no body.
	current, err := readRegular(r, path)
	if err != nil {
		return false, nil
	}
	d, _, err := synced(path, current)
	got, _, _ := synced(path, data)
	if err != nil || d.forgotten() || !got.forgotten() {
		return false, nil
	}
	rest, ok := strings.CutPrefix(string(data), d.kept())
	lines := strings.SplitAfter(rest, "\n")
	for i, key := range []string{"om_forgotten", "om_forgotten_by", "om_forgotten_reason"} {
		_, text := got.val[key].(string)
		ok = ok && len(lines) == 5 && strings.HasPrefix(lines[i], key+": ") && text
	}
	if !ok || lines[3] != "---\n" || lines[4] != "" {
		return false, nil
	}
	temporary := fmt.Sprintf("%s/.%s.%d.tmp", dirs[1], id, time.Now().UnixNano())
	if err := put(r, temporary, data); err != nil {
		return false, err
	}
	defer r.Remove(temporary)
	if err := fsys.RenameIn(r, temporary, path); err != nil {
		return false, err
	} else if runtime.GOOS == "windows" {
		return true, nil // Windows cannot flush a folder
	}
	dir, err := r.Open(dirs[1])
	if err == nil {
		err = dir.Sync()
		dir.Close()
	}
	return true, err
}

// put writes data to a new file at path in r, kept on the disk, as create writes a file.
func put(r *os.Root, path string, data []byte) error {
	f, err := r.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	return err
}
