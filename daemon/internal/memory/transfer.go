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
// file that syncs whose project is one of projects, case ignored, and each event that names one,
// at its path in the store, then README.md. It leaves out a file with a secret's shape, named
// on stderr, and any that would stand otherwise in the zip than here. It writes nothing when it
// fails.
func (c *command) exportTo(projects []string, to string) error {
	projects = unique(projects)
	c.load(nil, io.Discard)
	l := &Listing{root: c.root}
	l.list()
	// project is the index in projects of d's project or, for an event, of its file's; -1 for none.
	project := func(d *doc) int {
		if d.folder == "events" {
			d = c.byID[d.str("target")]
		}
		return slices.IndexFunc(projects, func(p string) bool { return d.str("project") != "" && strings.EqualFold(p, d.str("project")) })
	}
	picked := map[string]bool{}
	var docs []*doc
	var secrets []string
	for _, events := range []bool{false, true} {
		for _, path := range slices.Sorted(maps.Keys(l.files)) {
			f, d := l.files[path], c.byID[l.files[path].id]
			switch {
			case !f.loaded || d == nil || docPath(d) != path || events != (d.folder == "events"),
				events && !picked[d.str("target")] || !events && project(d) < 0:
			case f.secret:
				secrets = append(secrets, filepath.Join(c.root, path))
			case f.shared:
				picked[d.id], docs = !events, append(docs, d)
			}
		}
	}
	docs = settle(&store{byID: map[string]*doc{}}, docs)
	counts := make([][3]int, len(projects)) // each project's records, conclusions and events
	var size int64
	for _, d := range docs {
		counts[project(d)][slices.Index([]string{"records", "knowledge", "events"}, d.folder)]++
		size += l.files[docPath(d)].size
	}
	for i, p := range projects {
		if counts[i][0]+counts[i][1] == 0 {
			return fmt.Errorf("no memory of project %s here", oneLine(p))
		}
	}
	now := time.Now()
	readme := c.readme(projects, counts, now)
	if size += int64(len(readme)); size > MaxExport {
		return fmt.Errorf("the export would be %.1f MiB; the limit is 64 MiB", float64(size)/(1<<20))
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
	for _, d := range docs {
		path := docPath(d)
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
	fmt.Fprintf(c.stdout, "exported %s of %s to %s\n", plural(len(docs), "file"), oneLine(strings.Join(projects, ", ")), oneLine(to))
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
			fmt.Fprintf(&b, "- `om memory brief` may not list project %s, named after the sharer's folder: `om memory query records project=%s` and `om memory query knowledge project=%s` find it.\n", oneLine(p), word(p), word(p))
		}
	}
	return b.String()
}

// importFrom is om memory import FILE [PROJECT...]: the files of projects in the export at
// file, all when none is named, but those it leaves out. It first reads every entry: README.md,
// or a file that load reads at a path where one syncs, of an ID no other entry has, each at
// most 1 MiB and 64 MiB in all; any other refuses the zip, which then writes nothing. It judges
// the files together, as load does a store. Then, under the store's lock, it writes each file
// it takes as a pull does, but never a stub, and adds no ID to the received list.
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
		if !f.Mode().IsRegular() {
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
		// One with a new ID must not change how a file here stands.
		of := map[string]bool{}
		var files []*doc
		for _, events := range []bool{false, true} {
			for _, d := range zipped.docs {
				if events && (d.folder != "events" || !of[d.str("target")]) || !events && !ours(d) {
					continue
				}
				of[d.id] = true
				switch held := c.byID[d.id] != nil; {
				case d.later, d.forgotten(), secret[d.id], membership(d),
					d.folder == "knowledge" && (!oneOf("current|pending|disputed", d.standing) || d.str("basis") == "user_stated" || !held && live[d.scope()]),
					!held && slices.ContainsFunc([]string{d.str("target"), d.str("supersedes"), d.str("replaces")}, c.exists):
					left++
				case held:
					unwritten++
				default:
					files = append(files, d)
				}
			}
		}
		kept := settle(c.store, files)
		left += len(files) - len(kept)
		// Events first, so that no file is ever seen here without the events that name it.
		pull := &Pull{home: c.home}
		for _, d := range slices.Backward(kept) {
			if ok, err := pull.write(docPath(d), data[d.id], nil); err != nil {
				return unwritable(filepath.Join(c.root, docPath(d)), err)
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
	// The sharer's decisions that hold, which the person may want: the agent shows them now.
	decisions := 0
	for _, d := range zipped.docs {
		if ours(d) && d.folder == "knowledge" && !d.later && live(d) && d.str("basis") == "user_stated" && !membership(d) {
			decisions++
		}
	}
	if decisions > 0 {
		fmt.Fprintf(c.stdout, "The sharer's decisions left out: %d. List each for the person by its topic and claim, and ask which they want to keep (README.md in %s says how).\n", decisions, oneLine(file))
	}
	return nil
}

// settle is docs but each that would stand otherwise, judged with them and the files of base,
// than it stands now, and each event whose file is not among them or in base: those left out
// may change how others stand, so it leaves out until none does.
func settle(base *store, docs []*doc) []*doc {
	was := map[*doc]string{}
	for _, d := range docs {
		was[d] = d.standing
	}
	for {
		s := &store{docs: slices.Concat(base.docs, docs), byID: maps.Clone(base.byID), skipped: base.skipped, unread: base.unread}
		for _, d := range docs {
			s.byID[d.id] = d
		}
		s.judge()
		kept := slices.DeleteFunc(slices.Clone(docs), func(d *doc) bool {
			return d.standing != was[d] || d.folder == "events" && s.byID[d.str("target")] == nil
		})
		if len(kept) == len(docs) {
			return docs
		}
		docs = kept
	}
}

// docPath is d's path in the store, as sync and an export give it.
func docPath(d *doc) string { return d.domain + "/" + d.folder + "/" + d.id + ".md" }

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
