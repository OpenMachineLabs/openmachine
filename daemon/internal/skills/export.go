package skills

import (
	"archive/tar"
	"bufio"
	"io"
	"path/filepath"
	"strings"
)

// errNotHeld is an export of a version this machine holds no copy of: exit 3, nothing printed.
var errNotHeld = &refusal{}

// export is om skills export NAME@sha256:HEX: a tar of that version on stdout, for another
// of the person's machines to install. It is read from .versions or .staged, never the
// working copy, and hashed first, so what it prints is that ID's content or nothing. It
// writes nothing, and so runs in Read only and Workspace sessions.
func (c *command) export(spec string) error {
	name, digest, ok := strings.Cut(spec, "@")
	if !ok || !named(name) || !digestForm.MatchString(digest) {
		return errUsage
	}
	files, held := c.held(name, digest)
	if !held {
		return errNotHeld
	}
	out := bufio.NewWriter(c.stdout)
	if err := writeExport(out, name, files); err != nil {
		return err
	}
	return out.Flush()
}

// writeExport writes a version's files as export prints them, and the team space keeps them:
// a tar of <name>/<path> regular files, sorted by path as the ID has them, mode 644 or 755,
// with no owner and no time.
func writeExport(out io.Writer, name string, files []file) error {
	w := tar.NewWriter(out)
	for _, f := range files {
		mode := int64(0o644)
		if f.exec {
			mode = 0o755
		}
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name + "/" + f.path, Mode: mode, Size: int64(len(f.data))}); err != nil {
			return err
		}
		if _, err := w.Write(f.data); err != nil {
			return err
		}
	}
	return w.Close()
}

// exported reads what a holder's export printed as the version digest of name: a tar of
// <name>/…, by the rules of any archive, whose content is that ID. It returns the files, or
// why they are not that version.
func exported(name, digest string, data []byte) ([]file, *refusal) {
	files, refused := unpack(data)
	if refused != nil {
		return nil, refused
	}
	for i := range files {
		// Each path as an export writes it, one that the ID's lines cannot be read across: a
		// path with a newline could make other files hash to the ID asked for.
		rest, ok := strings.CutPrefix(files[i].path, name+"/")
		if path, portable := portable(rest); !ok || !portable || path != rest || files[i].over {
			return nil, wrongVersion
		}
		files[i].path = rest
	}
	if len(files) == 0 || len(files) > maxFiles || identify(files) != digest {
		return nil, wrongVersion
	}
	return files, nil
}

// wrongVersion is a holder that sent other than the version asked for.
var wrongVersion = &refusal{code: "wrong_version", text: "It sent something else."}

// File reads one file of a version the machine of home holds, for the person who opens it in
// the Console: text from the version digest of the skill key names, and before from the
// version base names, nil when base is "" or not held. It reads only that version's own
// copy in .versions or .staged, by ID, never the working copy: a regular file the version's
// file list names, following no link. code is not_held or not_file when it cannot.
func File(home, key, digest, name, base string) (text, before []byte, code string) {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	s := newStore(home)
	skill, ok := keyed(key)
	if !ok || !digestForm.MatchString(digest) {
		return nil, nil, "not_held"
	}
	files, held := s.held(skill, digest)
	if !held {
		return nil, nil, "not_held"
	}
	read := func(files []file) []byte {
		for _, f := range files {
			if f.path == name {
				return append([]byte{}, f.data...)
			}
		}
		return nil
	}
	if text = read(files); text == nil {
		return nil, nil, "not_file"
	}
	if digestForm.MatchString(base) {
		if old, held := s.held(skill, base); held {
			before = read(old)
		}
	}
	return text, before, ""
}
