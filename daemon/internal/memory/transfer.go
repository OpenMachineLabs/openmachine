package memory

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// exportText follows the counts in an export's README.md, for the agent that receives it.
//
//go:embed export.md
var exportText string

// exportTo is om memory export PROJECT...: a zip, made at to only when nothing is there, of each
// file that syncs whose project is one of projects, case ignored; each file of no project, an
// event or a stub, that changes how one of those stands; and each stub such an event names in
// by; at its path in the store, then README.md. A file of them with a secret's shape is left
// out, named on stderr. It writes nothing when it fails.
func (c *command) exportTo(projects []string, to string) error {
	projects = unique(projects)
	l := &Listing{root: c.root}
	l.list()
	paths := slices.Sorted(maps.Keys(l.files))
	// By ID, the project of each file taken, and of each stub a taken event names in by: its
	// index in projects.
	of, by := map[string]int{}, map[string]int{}
	counts := make([][3]int, len(projects)) // each project's records, conclusions and events
	var picked, secrets []string
	var size int64
	for pass := range 3 {
		for _, path := range paths {
			f := l.files[path]
			if !f.loaded {
				continue
			}
			folder := slices.Index([]string{"records", "knowledge", "events"}, syncPath.FindStringSubmatch(path)[2])
			_, done := of[f.id]
			i, ok := of[f.changes]
			switch pass {
			case 0:
				i = slices.IndexFunc(projects, func(p string) bool { return strings.EqualFold(p, f.project) })
				ok = f.project != "" && i >= 0
			case 2:
				i, ok = by[f.id]
			}
			switch {
			case done || !ok || pass > 0 && (f.project != "" || folder != 2 && !f.forgotten):
			case f.secret:
				secrets = append(secrets, filepath.Join(c.root, path))
			case f.shared:
				of[f.id], by[f.by], picked, size = i, i, append(picked, path), size+f.size
				counts[i][folder]++
			}
		}
	}
	for i, p := range projects {
		if counts[i][0]+counts[i][1] == 0 {
			return fmt.Errorf("no memory of project %s here", oneLine(p))
		}
	}
	now := time.Now()
	readme := c.readme(projects, counts, now)
	if size += int64(len(readme)); size > MaxExport {
		return fmt.Errorf("these projects hold %.1f MiB; an export holds at most 64 MiB", float64(size)/(1<<20))
	}
	r, err := os.OpenRoot(c.root)
	if err != nil {
		return fmt.Errorf("cannot read %s: %s", oneLine(c.root), reason(err))
	}
	defer r.Close()
	var zipped bytes.Buffer
	w := zip.NewWriter(&zipped)
	add := func(name string, data []byte) error {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
		if err == nil {
			_, err = f.Write(data)
		}
		return err
	}
	for _, path := range picked {
		data, err := readRegular(r, path)
		if sum := sha256.Sum256(data); err != nil || hex.EncodeToString(sum[:]) != l.files[path].sum {
			return fmt.Errorf("%s changed as it was read: run again", oneLine(filepath.Join(c.root, path)))
		} else if err := add(path, data); err != nil {
			return err
		}
	}
	if err := add("README.md", []byte(readme)); err != nil {
		return err
	} else if err := w.Close(); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists", oneLine(to))
	} else if err != nil {
		return cannotWrite(to, err)
	}
	_, err = out.Write(zipped.Bytes())
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err != nil {
		os.Remove(to)
		return cannotWrite(to, err)
	}
	for _, path := range secrets {
		fmt.Fprintf(c.stderr, "om: left out %s: it holds what looks like a secret\n", oneLine(path))
	}
	fmt.Fprintf(c.stdout, "exported %s of %s to %s\n", plural(len(picked), "file"), oneLine(strings.Join(projects, ", ")), oneLine(to))
	return nil
}

// readme is an export's README.md: where it comes from and what it holds, with none of its
// files' text, and what the agent that receives it does.
func (c *command) readme(projects []string, counts [][3]int, now time.Time) string {
	var b strings.Builder
	from := ""
	if name := readComputer(c.home).name; name != "" {
		from = " from " + oneLine(name)
	}
	fmt.Fprintf(&b, "# om memory export\n\nExported%s by om %s on %s:\n\n", from, c.version, now.UTC().Format("2006-01-02 15:04 UTC"))
	for i, p := range projects {
		fmt.Fprintf(&b, "- %s: %s, %s, %s\n", oneLine(p), plural(counts[i][0], "record"), plural(counts[i][1], "conclusion"), plural(counts[i][2], "event"))
	}
	b.WriteString(exportText)
	for _, p := range projects {
		if codedName.MatchString(p) {
			fmt.Fprintf(&b, "- Project %s takes its name from the sharer's folder, so brief may not list it here: `om memory query records project=%s` and `om memory query knowledge project=%s` find it.\n", oneLine(p), word(p), word(p))
			break
		}
	}
	return b.String()
}

// importFrom is om memory import FILE [PROJECT...]: the files of projects in the export at file,
// all when none is named, but those an export's README.md says it leaves out, any with a
// secret's shape, and any of an ID not held here that would change how a file here stands. It first reads every entry: README.md, or a file that load reads at a path
// where one syncs, of an ID no other entry has, at most 64 MiB in all; any other refuses the
// zip, which then writes nothing. The rest it judges together, as load does a store. Then,
// under the store's lock, it writes each file it takes as a pull does, but never a stub, and
// adds no ID to the received list.
func (c *command) importFrom(file string, projects []string) error {
	z, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("cannot read %s: %s", oneLine(file), reason(err))
	}
	defer z.Close()
	zipped := &store{byID: map[string]*doc{}}
	data, secret := map[string][]byte{}, map[string]bool{}
	size := 0
	for _, f := range z.File {
		refused := fmt.Errorf("%s is not an om memory export: %s", oneLine(file), oneLine(f.Name))
		if !f.Mode().IsRegular() || f.UncompressedSize64 > maxDoc {
			return refused
		}
		r, err := f.Open()
		if err != nil {
			return refused
		}
		b, err := io.ReadAll(io.LimitReader(r, maxDoc+1))
		r.Close()
		if size += len(b); err != nil || len(b) > maxDoc || size > MaxExport {
			return refused
		} else if f.Name == "README.md" {
			continue
		}
		d, secretShape, err := synced(f.Name, b)
		if err != nil || zipped.admit(d, d.id) != nil {
			return refused
		}
		data[d.id], secret[d.id] = b, secretShape
	}
	zipped.judge()
	if len(projects) == 0 {
		for _, d := range zipped.docs {
			if p := d.str("project"); p != "" && d.folder != "events" {
				projects = append(projects, p)
			}
		}
		slices.Sort(projects)
	}
	if projects = unique(projects); len(projects) == 0 {
		return fmt.Errorf("no memory of a project in %s", oneLine(file))
	}
	ours := func(d *doc) bool {
		p := d.str("project")
		return d.folder != "events" && p != "" && slices.ContainsFunc(projects, func(w string) bool { return strings.EqualFold(w, p) })
	}
	for _, p := range projects {
		if !slices.ContainsFunc(zipped.docs, func(d *doc) bool { return ours(d) && strings.EqualFold(d.str("project"), p) }) {
			return fmt.Errorf("no memory of project %s in %s", oneLine(p), oneLine(file))
		}
	}
	wrote, unwritten, left := 0, 0, 0
	err = locked(c.home, func() error {
		c.load(nil, io.Discard)
		live := map[string]bool{} // the scope of each live conclusion here
		for _, d := range c.docs {
			if d.folder == "knowledge" && oneOf("current|disputed", d.standing) {
				live[d.scope()] = true
			}
		}
		// The files of the projects: their records and conclusions, then the events that name one.
		// One of an ID held here is not written; one of another may change how none here stands.
		of, taken := map[string]bool{}, map[string]bool{}
		var files []*doc
		for _, events := range []bool{false, true} {
			for _, d := range zipped.docs {
				if events && (d.folder != "events" || !of[d.str("target")]) || !events && !ours(d) {
					continue
				}
				of[d.id] = true
				switch held := c.byID[d.id] != nil; {
				case d.later, d.forgotten(), secret[d.id], events && !taken[d.str("target")],
					d.folder == "knowledge" && (!oneOf("current|pending|disputed", d.standing) || d.str("basis") == "user_stated" || !held && live[d.scope()]),
					!held && slices.ContainsFunc([]string{d.str("target"), d.str("supersedes"), d.str("replaces")}, c.exists):
					left++
				default:
					taken[d.id], files = true, append(files, d)
				}
			}
		}
		// Events first, so that no record is ever seen here without its archive.
		pull := &Pull{home: c.home}
		for _, d := range slices.Backward(files) {
			path := d.domain + "/" + d.folder + "/" + d.id + ".md"
			if ok, err := pull.write(path, data[d.id], nil); err != nil {
				return unwritable(filepath.Join(c.root, path), err)
			} else if ok {
				wrote++
			} else {
				unwritten++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "imported %s of %s; %d not written; %d left out (see README.md in %s)\n", plural(wrote, "file"), oneLine(strings.Join(projects, ", ")), unwritten, left, oneLine(file))
	return nil
}

// unique is projects with each name once, case ignored, as first spelled.
func unique(projects []string) []string {
	var kept []string
	for _, p := range projects {
		if !slices.ContainsFunc(kept, func(q string) bool { return strings.EqualFold(p, q) }) {
			kept = append(kept, p)
		}
	}
	return kept
}
