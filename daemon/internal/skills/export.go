package skills

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// errNotHeld is an export of a version this machine holds no copy of, or may not give: exit
// 3, nothing printed.
var errNotHeld = &refusal{}

// export is om skills export NAME@sha256:HEX: a tar of that version on stdout, for another
// of the person's machines to install. It is read from .versions or .staged, never the
// working copy, and hashed first, so what it prints is that ID's content or nothing. A team's
// machine exports only what holds lets it give Cloud. Until this device has synced, the
// lock may belong to another account. It writes nothing, even in a Read only session.
func (c *command) export(spec string) error {
	name, digest, ok := strings.Cut(spec, "@")
	if !ok || !named(name) || !digestForm.MatchString(digest) {
		return errUsage
	}
	held := c.held
	l, state := readLock(c.lockFile())
	if state != lockFine || l.standing() == unsynced || c.sys.Device == "" || l.Account.Device != c.sys.Device {
		return errNotHeld
	}
	if l.Team != "" {
		held = c.holds(l)
	}
	files, ok := held(name, digest)
	if !ok {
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

// Files answers the Console's read as files does from this machine's store. A machine
// whose lease is not a person's reads only what holds lets it give Cloud, under a lock its
// team's pass has marked: nothing of a skill it had before joining the team, as the version
// asked for or as what a file was before.
func (s *Sync) Files(id, key, digest, name, base string) []byte {
	held := func(string, string) ([]file, bool) { return nil, false }
	if team, known := s.m.Team(); known && team == "" {
		held = s.store.held
	} else if l, state := readLock(s.store.lockFile()); known && state == lockFine && l.Team == team {
		held = s.store.holds(l)
	}
	return files(held, id, key, digest, name, base)
}

// holds reads, as store.held does, only what a team's machine may give Cloud of l: a version
// teamVersions gives of the entry of its name, or one waiting in .staged that teamStaged
// allows. Never another the store holds, nor one from before the machine joined the team.
func (s *store) holds(l *lock) func(name, digest string) ([]file, bool) {
	allowed := teamStaged(l)
	return func(name, digest string) ([]file, bool) {
		e := l.Skills[key(name)]
		switch {
		case e != nil && slices.Contains(teamVersions(e), digest):
			return s.held(name, digest)
		case !digestForm.MatchString(digest) || !allowed[digest]:
			return nil, false
		}
		return load(s.staged(name, digest), digest)
	}
}

// teamStaged are the versions in .staged a team's machine may give Cloud and list as staged:
// those teamVersions gives of its entries, and those it staged for the team. Not what the
// person's account left, nor a version a skill here before the team no longer names, even
// when the reply's keep names it.
func teamStaged(l *lock) map[string]bool {
	allowed := map[string]bool{}
	for _, e := range l.Skills {
		for _, digest := range teamVersions(e) {
			allowed[digest] = true
		}
	}
	for _, digest := range l.Staged {
		allowed[digest] = true
	}
	return allowed
}

// maxAnswer is the most a read's answer may hold, as encoded.
const maxAnswer = 3 << 20

// files is the answer to the Console's read id of the file name in the version digest of the
// skill key, as held reads the versions: the version's files, name first, then the others by
// path, each while the answer stays within 3 MiB, one that does not fit left out. A file is
// its text, with what it was before where the version base is held and the file changed
// there, in bytes or mode; or binary when either is not UTF-8. It reads only the versions'
// own copies in .versions or .staged, by ID, never the working copy, following no link. Its
// code is not_held or not_file when it cannot.
func files(held func(name, digest string) ([]file, bool), id, key, digest, name, base string) []byte {
	answer := map[string]any{"v": 1, "id": id}
	skill, ok := keyed(key)
	got, ok := []file(nil), ok && digestForm.MatchString(digest)
	if ok {
		got, ok = held(skill, digest)
	}
	at := slices.IndexFunc(got, func(f file) bool { return f.path == name })
	switch {
	case !ok:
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
		if old, ok := held(skill, base); ok {
			for _, f := range old {
				before[f.path] = f
			}
		}
	}
	entries := []json.RawMessage{}
	answer["files"] = entries
	raw, _ := json.Marshal(answer)
	size := len(raw)
	for _, f := range slices.Concat(got[at:at+1], got[:at], got[at+1:]) {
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
