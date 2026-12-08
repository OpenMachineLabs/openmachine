package skills

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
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

// maxAnswer is the most a read's answer may hold, as encoded.
const maxAnswer = 3 << 20

// Files is the answer to the Console's read id of the file name in the version digest of the
// skill key, from the machine of home: the version's files, name first, then the others by
// path, each while the answer stays within 3 MiB, one that does not fit left out. A file is
// its text, with what it was before where the version base is held and the file changed
// there, in bytes or mode; or binary when either is not UTF-8. It reads only the versions'
// own copies in .versions or .staged, by ID, never the working copy, following no link. Its
// code is not_held or not_file when it cannot.
func Files(home, id, key, digest, name, base string) []byte {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	s := newStore(home)
	answer := map[string]any{"v": 1, "id": id}
	skill, ok := keyed(key)
	files, held := []file(nil), false
	if ok && digestForm.MatchString(digest) {
		files, held = s.held(skill, digest)
	}
	at := slices.IndexFunc(files, func(f file) bool { return f.path == name })
	switch {
	case !held:
		answer["code"] = "not_held"
	case at < 0:
		answer["code"] = "not_file"
	}
	if answer["code"] != nil {
		raw, _ := json.Marshal(answer)
		return raw
	}
	before := map[string]file{}
	if digestForm.MatchString(base) {
		if old, held := s.held(skill, base); held {
			for _, f := range old {
				before[f.path] = f
			}
		}
	}
	entries := []json.RawMessage{}
	answer["files"] = entries
	raw, _ := json.Marshal(answer)
	size := len(raw)
	for _, f := range slices.Concat(files[at:at+1], files[:at], files[at+1:]) {
		entry := map[string]any{"path": f.path}
		was, changed := before[f.path]
		changed = changed && (was.exec != f.exec || !bytes.Equal(was.data, f.data))
		if !utf8.Valid(f.data) || changed && !utf8.Valid(was.data) {
			entry["binary"] = true
		} else if entry["text"] = base64.StdEncoding.EncodeToString(f.data); changed {
			entry["before"] = base64.StdEncoding.EncodeToString(was.data)
		}
		raw, _ := json.Marshal(entry)
		if grown := size + len(raw) + min(len(entries), 1); grown <= maxAnswer {
			entries, size = append(entries, raw), grown
		}
	}
	answer["files"] = entries
	raw, _ = json.Marshal(answer)
	return raw
}
