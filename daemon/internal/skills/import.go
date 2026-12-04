package skills

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What one source may make om read, however many skills it holds: 20 skills' worth.
const (
	maxSourceFiles = 20 * maxFiles
	maxSourceBytes = 20 * maxSkill
)

// What a download may take.
const (
	maxDownload  = maxSkill
	maxRedirects = 5
	downloadTime = 30 * time.Second
)

// A found is one skill a source holds: its version, or why it is refused. A refused one
// is listed with its sentence, and cannot be chosen.
type found struct {
	name    string // the skill's name; for a refused one, its folder's, or "" when it has neither
	dir     string // its folder in the source, "" at the source's top
	version *version
	refusal *refusal
}

// A haul is what a source gave: its skills, and whether it is a plugin, of which only the
// skills are taken.
type haul struct {
	source source // the source as a whole: for Git, the repository, commit and folder read
	found  []found
	plugin bool
}

// judge checks one skill's files. folder is the name of the folder they came in, "" where
// the skill's own name makes the folder; dir, that folder's path in the source.
func judge(folder, dir string, files []file, from source) found {
	f := found{name: folder, dir: dir}
	v, refused := check(folder, files)
	if refused != nil {
		if f.name == "" {
			if i := slices.IndexFunc(files, func(f file) bool { return f.path == skillFile }); i >= 0 {
				if front, wrong := frontMatter(files[i].data); wrong == "" && named(front.name) {
					f.name = front.name
				}
			}
		}
		f.refusal = refused.under(dir)
		return f
	}
	v.source, f.name = from, v.name
	if !v.fits(nil) {
		f.refusal = recordTooLarge
		return f
	}
	f.version = v
	return f
}

// roots returns the folders among paths that hold a SKILL.md, at most maxDepth levels down:
// "" for one at the top. A SKILL.md below another's folder is that skill's own, and makes no
// skill.
func roots(paths []string) []string {
	var dirs []string
	for _, name := range paths {
		if dir := parent(name); path.Base(name) == skillFile && !ignored(name) && (dir == "" || strings.Count(dir, "/") < maxDepth) {
			dirs = append(dirs, dir)
		}
	}
	depth := func(dir string) int { return len(strings.FieldsFunc(dir, func(r rune) bool { return r == '/' })) }
	slices.SortFunc(dirs, func(a, b string) int { return cmp.Or(depth(a)-depth(b), strings.Compare(a, b)) })
	var outer []string
	for _, dir := range dirs {
		if !slices.ContainsFunc(outer, func(o string) bool { return inside(dir, o) }) {
			outer = append(outer, dir)
		}
	}
	slices.Sort(outer)
	return outer
}

// plugin reports whether paths are a plugin's: one has a .claude-plugin folder or a
// .mcp.json.
func plugin(paths []string) bool {
	return slices.ContainsFunc(paths, func(name string) bool {
		return path.Base(name) == ".mcp.json" || slices.Contains(strings.Split(name, "/"), ".claude-plugin")
	})
}

// gather reads the skills r names and checks each. names are the skills asked for, which
// lets a repository give only their folders; with none, every skill is read.
func (c *command) gather(r *request, names []string) (*haul, error) {
	var h *haul
	var err error
	switch r.kind {
	case "file":
		var data []byte
		if data, err = readLimited(r.local, maxFile); err == nil {
			h = single(data, source{Type: "file", Path: r.local})
		}
	case "archive":
		var data []byte
		if data, err = readLimited(r.local, maxSourceBytes); err == nil {
			if files, refused := unpack(data); refused != nil {
				err = refused
			} else if files == nil {
				err = notArchive(r.given)
			} else {
				h = packed(files, source{Type: "archive", Path: r.local})
			}
		}
	case "dir":
		h, err = folder(r.local)
	case "url":
		h, err = c.download(r)
	default:
		h, err = c.repository(r, func(dir string) bool {
			return len(names) == 0 || dir == "" || slices.Contains(names, path.Base(dir))
		})
	}
	if err != nil {
		return nil, err
	} else if len(h.found) == 0 {
		return nil, noSkill
	}
	// Two skills of one name in a source: the first by path is that name's.
	for i := range h.found {
		f := &h.found[i]
		if j := slices.IndexFunc(h.found[:i], func(o found) bool { return o.name == f.name && o.name != "" }); j >= 0 && f.refusal == nil {
			f.version, f.refusal = nil, &refusal{name: f.name, text: shown(f.dir) + " holds a second skill named " + f.name + "; add it by its own folder."}
		}
	}
	return h, nil
}

// readLimited reads the file at name, which may hold at most limit bytes.
func readLimited(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	} else if int64(len(data)) > limit {
		if limit == maxFile {
			return nil, fileTooLarge(filepath.Base(name))
		}
		return nil, skillTooLarge
	}
	return data, nil
}

// single is a SKILL.md given alone: its skill, in a folder its name makes.
func single(data []byte, from source) *haul {
	return &haul{source: from, found: []found{judge("", "", []file{{path: skillFile, data: data}}, from)}}
}

// folder reads the skills of a folder on this machine: the folder itself when it holds a
// SKILL.md, else each folder below it that does.
func folder(top string) (*haul, error) {
	if real, err := filepath.EvalSymlinks(top); err == nil {
		top = real
	}
	h := &haul{source: source{Type: "dir", Path: top}}
	var paths []string
	err := filepath.WalkDir(top, func(at string, d fs.DirEntry, err error) error {
		name, _ := filepath.Rel(top, at)
		name = filepath.ToSlash(name)
		switch {
		case err != nil && d != nil && d.IsDir() && name != ".":
			return filepath.SkipDir // a folder this user cannot read holds no skill for them
		case err != nil:
			return err
		case d.IsDir():
			if name != "." && (ignored(name) || strings.Count(name, "/") >= maxDepth) {
				return filepath.SkipDir
			}
		case d.Name() == skillFile || d.Name() == ".mcp.json" || strings.Contains(name, ".claude-plugin/"):
			paths = append(paths, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	h.plugin = plugin(paths)
	for _, root := range roots(paths) {
		dir := filepath.Join(top, filepath.FromSlash(root))
		from := source{Type: "dir", Path: dir}
		files, err := readTree(dir)
		var odd *irregular
		switch {
		case errors.As(err, &odd) && odd.link:
			h.found = append(h.found, found{name: filepath.Base(dir), dir: root, refusal: treeLink(odd.name).under(root)})
		case errors.As(err, &odd):
			h.found = append(h.found, found{name: filepath.Base(dir), dir: root, refusal: notRegular(odd.name).under(root)})
		case err != nil:
			return nil, err
		default:
			h.found = append(h.found, judge(filepath.Base(dir), root, files, from))
		}
	}
	return h, nil
}

// packed is the skills among an archive's files.
func packed(files []file, from source) *haul {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	h := &haul{source: from, plugin: plugin(paths)}
	for _, root := range roots(paths) {
		var own []file
		for _, f := range files {
			if inside(f.path, root) && f.path != root {
				f.path = strings.TrimPrefix(strings.TrimPrefix(f.path, root), "/")
				own = append(own, f)
			}
		}
		folder := path.Base(root)
		if root == "" {
			folder = ""
		}
		h.found = append(h.found, judge(folder, root, own, from))
	}
	return h
}

// unpack returns the regular files of an archive, a zip or a tar that may be gzipped, told
// by its first bytes: nil when data is no archive it reads. The archive is refused whole for
// an entry outside it, a link or a device, and for more than a source may hold.
func unpack(data []byte) ([]file, *refusal) {
	var files []file
	var total int64
	// take adds one entry: its name, its kind, the size the archive gives for it and its
	// content. An entry over a file's limit is listed unread, and the sizes are counted
	// before anything is read, so an archive cannot make om unpack more than a source may hold.
	take := func(name string, regular, dir bool, exec bool, size int64, content io.Reader) *refusal {
		cleaned, ok := clean(strings.TrimSuffix(name, "/"))
		switch {
		case !ok || slices.Contains(strings.Split(name, "/"), ".."):
			return archiveEntry(name)
		case dir:
			return nil
		}
		// An entry every skill leaves out is counted too: a tar is read through it.
		if total += min(max(size, 0), maxSourceBytes+1); total > maxSourceBytes {
			return skillTooLarge
		}
		switch {
		case ignored(cleaned):
			return nil
		case !regular:
			return archiveEntry(name)
		case len(files) >= maxSourceFiles:
			return tooManyFiles
		}
		f := file{path: cleaned, exec: exec, over: size < 0 || size > maxFile}
		if !f.over {
			held, err := io.ReadAll(io.LimitReader(content, maxFile+1))
			if err != nil {
				return archiveEntry(name)
			} else if f.over = len(held) > maxFile; !f.over {
				f.data = held
			}
		}
		files = append(files, f)
		return nil
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) || bytes.HasPrefix(data, []byte("PK\x05\x06")) {
		reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, nil
		}
		for _, entry := range reader.File {
			mode := entry.Mode()
			content, err := entry.Open()
			if err != nil {
				return nil, nil
			}
			refused := take(entry.Name, mode.IsRegular(), mode.IsDir(), mode&0o111 != 0, int64(min(entry.UncompressedSize64, maxSourceBytes+1)), content)
			content.Close()
			if refused != nil {
				return nil, refused
			}
		}
		return append([]file{}, files...), nil
	}
	var stream io.Reader = bytes.NewReader(data)
	if bytes.HasPrefix(data, []byte("\x1f\x8b")) {
		unzipped, err := gzip.NewReader(stream)
		if err != nil {
			return nil, nil
		}
		stream = unzipped
	} else if len(data) < 263 || string(data[257:262]) != "ustar" {
		return nil, nil
	}
	for reader := tar.NewReader(stream); ; {
		header, err := reader.Next()
		if err == io.EOF {
			return append([]file{}, files...), nil
		} else if err != nil {
			return nil, nil
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			// What git archive writes first, as a host's tarball of a repository has it: no entry.
			continue
		}
		regular := header.Typeflag == tar.TypeReg || header.Typeflag == tar.TypeRegA
		if refused := take(header.Name, regular, header.Typeflag == tar.TypeDir, header.Mode&0o111 != 0, header.Size, reader); refused != nil {
			return nil, refused
		}
	}
}

// download fetches a link that names no repository, over https only, and reads it as an
// archive by its first bytes or as a SKILL.md by its front matter.
func (c *command) download(r *request) (*haul, error) {
	ctx, cancel := context.WithTimeout(context.Background(), downloadTime)
	defer cancel()
	client := &http.Client{Transport: c.sys.Transport, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return tooManyRedirects(r.given)
		} else if next.URL.Scheme != "https" {
			return linkUnreadable(r.given, "it redirects to a link that is not https")
		}
		return nil
	}}
	if c.private != nil {
		pin, refused := c.private.pin(r.link)
		if refused != nil {
			return nil, refused
		}
		client = c.private.client(c.sys.Transport, pin)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.link, nil)
	if err != nil {
		return nil, linkUnreadable(r.given, "it is not a link")
	}
	reply, err := client.Do(request)
	var refused *refusal
	switch {
	case errors.As(err, &refused):
		return nil, refused
	case ctx.Err() != nil:
		return nil, linkUnreadable(r.given, "it took over 30 seconds")
	case err != nil:
		var failed interface{ Unwrap() error }
		if errors.As(err, &failed) && failed.Unwrap() != nil {
			err = failed.Unwrap()
		}
		return nil, linkUnreadable(r.given, err.Error())
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusOK {
		return nil, linkUnreadable(r.given, "the server answered "+reply.Status)
	}
	data, err := io.ReadAll(io.LimitReader(reply.Body, maxDownload+1))
	switch {
	case ctx.Err() != nil:
		return nil, linkUnreadable(r.given, "it took over 30 seconds")
	case err != nil:
		return nil, linkUnreadable(r.given, err.Error())
	case len(data) > maxDownload:
		return nil, skillTooLarge
	}
	from := source{Type: "url", URL: r.link}
	switch files, refused := unpack(data); {
	case refused != nil:
		return nil, refused
	case files != nil:
		return packed(files, from), nil
	case !bytes.HasPrefix(data, []byte("---\n")) && !bytes.HasPrefix(data, []byte("---\r\n")):
		return nil, notArchive(r.given)
	case len(data) > maxFile:
		return nil, fileTooLarge(skillFile)
	}
	return single(data, from), nil
}
