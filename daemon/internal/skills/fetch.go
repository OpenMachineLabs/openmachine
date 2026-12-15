package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// fetch asks for the version each holder the lease lets this machine reach, in order, or,
// for a key whose versions come from the team space, that space alone: an export's tar,
// whose content must be that ID, then this machine's checks. A holder that answered with a
// failure is asked for that version again once a day; one that only could not be reached, or
// does not hold it, on the next pass, and the team space once the daemon's waiting ends. A
// version the checks refuse is refused whoever sends it. With none left it returns why: the
// holder waited for, space, connections when the lease lists none of them, or the failure.
func (s *Sync) fetch(name, digest string, holders []string, space bool) (*version, *failure, string) {
	if space {
		holders = []string{"space"}
	} else if len(holders) == 0 {
		return nil, &failure{Code: "no_holder"}, ""
	}
	now := s.sys.Now()
	if was, ok := s.asked[digest]; ok && now.Sub(was.at) < 24*time.Hour {
		return nil, was.failed, "" // this machine's checks refused the version, whoever sends it
	}
	var last *failure
	waiting, reachable := "", false
	for _, holder := range holders {
		if !space && (!deviceForm.MatchString(holder) || !s.m.Reach(holder)) {
			continue
		}
		reachable = true
		mark := holder + " " + digest
		if was, ok := s.asked[mark]; ok && now.Sub(was.at) < 24*time.Hour {
			last = was.failed
			continue
		}
		fail := func(code, reason string) {
			last = &failure{Code: code, Reason: reason}
			if !space {
				h := holder
				last.Holder = &h
			}
			s.asked[mark] = holderFailure{at: now, failed: last}
		}
		wrong := func() {
			if space {
				fail("other", "the team space sent another version")
			} else {
				fail("wrong_version", "")
			}
		}
		var data []byte
		var exit int
		var err error
		if space {
			var given bool
			if data, given = s.m.Version(key(name), digest, s.tag); !given {
				exit = 3
			}
		} else {
			data, exit, err = s.m.Export(holder, name+"@"+digest)
		}
		switch {
		case err != nil || exit == 3:
			// Unreachable, or it holds no copy now: asked again later.
			if waiting == "" {
				waiting = holder
			}
		case exit == 126:
			fail("holder_blocked", "")
		case exit == 127 || exit == 2:
			fail("holder_old", "")
		case exit != 0:
			fail("other", "om skills export failed there")
		default:
			files, refused := exported(name, digest, data)
			if refused != nil {
				wrong()
				continue
			}
			v, refused := check(name, files)
			switch {
			case refused != nil:
				// This machine's checks refuse the version, whoever sends it: it is asked for again tomorrow.
				s.asked[digest] = holderFailure{at: now, failed: failureOf(refused)}
				return nil, s.asked[digest].failed, ""
			case v.digest != digest:
				wrong()
				continue
			}
			return v, nil, ""
		}
	}
	switch {
	case waiting != "":
		return nil, nil, waiting
	case !reachable:
		return nil, nil, "connections"
	}
	return nil, last, ""
}

// send gives the team space, one at a time, each version the account asks this machine for
// that it holds whole, kept or staged and hashed first, never the working copy: the tar
// export prints. One the space took or no longer wants is not sent again for that reply's
// tag, one it refused not that day. Once one gets another answer or none, or the minute's
// signed requests leave none, the rest wait with it for the daemon's retry. A team's machine
// sends only what holds lets it give Cloud, and only while its lease is the team r was made
// for, as it still is right before each store: nothing of a skill it had before joining the
// team.
func (s *Sync) send(r *Report, R *reply) {
	now := s.sys.Now()
	maps.DeleteFunc(s.stored, func(_, tag string) bool { return tag != R.Tag })
	team, known := s.m.Team()
	if !known || team != r.lock.Team {
		return
	}
	held := s.store.held
	if team != "" {
		held = s.store.holds(r.lock)
	}
	for _, asked := range R.Send {
		name, valid := keyed(asked.Key)
		mark := asked.Key + " " + asked.Version
		if !valid {
			continue
		} else if tag, took := s.stored[mark]; took && tag == R.Tag {
			continue
		} else if was, refused := s.asked["store "+mark]; refused && now.Sub(was.at) < 24*time.Hour {
			continue
		}
		files, ok := held(name, asked.Version)
		var tar bytes.Buffer
		if !ok || writeExport(&tar, name, files) != nil {
			continue
		} else if now, known := s.m.Team(); !known || now != team {
			return
		}
		switch s.m.Store(tar.Bytes()) {
		case 204, 409:
			s.stored[mark] = R.Tag
		case 400:
			s.asked["store "+mark] = holderFailure{at: now}
		default:
			return
		}
	}
}

// check reads a skill's source for a version newer than the account's, as the day's pass
// does for the skills the account names: the head of its repository and ref, and only when
// that is not the account version's commit, the skill's folder; a download, whole. It
// returns what the lock then holds of the source, nil when the check failed, which leaves
// newer as it was.
func (s *Sync) check(c *command, st *step, sk *replySkill) *upstream {
	from := sk.Source.source()
	p, done, err := c.privately(s.m)
	if err != nil {
		return nil
	}
	defer done()
	checked := &upstream{CheckedAt: stamp(c.sys.Now())}
	var r *request
	switch from.Type {
	case "git":
		if !strings.HasPrefix(strings.ToLower(from.URL), "https://") || commitForm.MatchString(from.Ref) {
			return nil
		}
		if s.heads == nil {
			s.heads = map[string]string{}
		}
		mark := from.URL + " " + from.Ref
		head, known := s.heads[mark]
		if !known {
			if head, err = p.head(from.URL, from.Ref); err != nil {
				return nil
			}
			s.heads[mark] = head
		}
		if head == from.Commit {
			return checked
		}
		r = &request{given: from.URL, kind: "git", repository: from.URL, ref: from.Ref, folder: from.Path}
	case "url":
		r = &request{given: from.URL, kind: "url", link: from.URL}
	default:
		return nil
	}
	h, err := p.gather(r, []string{st.name})
	if err != nil {
		return nil
	}
	i := slices.IndexFunc(h.found, func(f found) bool { return f.name == st.name && f.version != nil })
	if i < 0 {
		return nil
	}
	if v := h.found[i].version; v.digest != *sk.Version {
		checked.Newer = &newer{Digest: v.digest}
		if v.source.Commit != "" {
			checked.Newer.Commit = &v.source.Commit
		}
	}
	return checked
}

// Take queues an import a notice gives this machine, for the next pass to run before its
// report, and returns its ID: "" for one that is not a link's or an upload's, one queued
// already, or while the lock's account is not this device's, active and with no code. It is
// called only while no pass runs.
func (s *Sync) Take(raw json.RawMessage) string {
	var j job
	if json.Unmarshal(raw, &j) != nil || j.Kind != "link" && j.Kind != "upload" || !importForm.MatchString(j.ID) ||
		slices.ContainsFunc(s.queued, func(q job) bool { return q.ID == j.ID }) {
		return ""
	}
	if l, state := readLock(s.store.lockFile()); state != lockFine || l.Account == nil || l.Account.Device != s.m.Device || !l.Account.Active || l.Account.Code != nil {
		return ""
	}
	s.queued = append(s.queued, j)
	return j.ID
}

// run checks one import the account asks of this machine, once: a link or an uploaded file
// with the skills it holds, or a skill's source for its newer version. What it finds is
// staged, never installed, and its result waits for the next report. Asked of a team's
// machine while its lease is still that team's, what it stages is the team's to give Cloud.
func (s *Sync) run(c *command, l *lock, j job, skills map[string]*replySkill) {
	if !importForm.MatchString(j.ID) || s.ran[j.ID] {
		return
	}
	failed := func(err error) {
		var refused *refusal
		if !errors.As(err, &refused) {
			refused = &refusal{code: "other", text: err.Error()}
		}
		result := map[string]any{"id": j.ID, "state": "failed", "code": refused.code, "path": nil, "name": nil}
		if refused.code == "" {
			result["code"] = "other"
		}
		if refused.path != "" && len([]rune(refused.path)) <= maxPath {
			result["path"] = refused.path
		}
		if refused.name != "" {
			result["name"] = refused.name
		}
		s.results = append(s.results, importResult{body: result})
	}
	p, done, err := c.privately(s.m)
	if err != nil {
		return
	}
	defer done()
	var h *haul
	only := ""
	switch j.Kind {
	case "link":
		var r *request
		if r, err = remote(j.Link); err == nil {
			r.hintRef, r.hintCommit = j.Ref, j.Commit
			h, err = p.gather(r, nil)
		}
	case "upload":
		data, name, gone, failure := s.m.Upload(j.ID)
		if gone {
			// Cancelled, or past its time: the account has failed it already.
			s.ran[j.ID] = true
			return
		} else if failure != nil {
			return // asked again with the next reply that names it
		}
		from := source{Type: "upload"}
		switch files, refused := unpack(data); {
		case strings.EqualFold(filepath.Ext(name), ".md"):
			if len(data) > maxFile {
				err = fileTooLarge(skillFile)
			} else {
				h = single(data, from)
			}
		case refused != nil:
			err = refused
		case files == nil:
			err = fileUnread
		default:
			h = packed(files, from)
		}
		if err == nil && len(h.found) == 0 {
			err = noSkill
		}
	case "update":
		name, ok := keyed(j.Key)
		if !ok || j.Source == nil {
			return
		}
		only = name
		from := j.Source.source()
		var r *request
		switch {
		case from.Type == "git" && strings.HasPrefix(strings.ToLower(from.URL), "https://"):
			r = &request{given: from.URL, kind: "git", repository: from.URL, ref: from.Ref, folder: from.Path}
		case from.Type == "url":
			r = &request{given: from.URL, kind: "url", link: from.URL}
		default:
			err = notHTTPS
		}
		if err == nil {
			h, err = p.gather(r, []string{name})
		}
		if err == nil {
			h.found = slices.DeleteFunc(h.found, func(f found) bool { return f.name != name })
			if len(h.found) == 0 {
				err = noSkill
			}
		}
	default:
		return
	}
	s.ran[j.ID] = true
	if err != nil {
		failed(err)
		return
	} else if len(h.found) > maxFound {
		failed(tooManySkills)
		return
	}
	list := []any{}
	var stage []*version
	held := c.held
	if l.Team != "" {
		held = s.store.holds(l)
	}
	for _, f := range h.found {
		if f.refusal != nil {
			item := map[string]any{"name": f.name, "code": f.refusal.code, "path": nil}
			if f.refusal.code == "" {
				item["code"] = "other"
			}
			if f.refusal.path != "" && len([]rune(f.refusal.path)) <= maxPath {
				item["path"] = f.refusal.path
			}
			if len(f.name) > 255 {
				item["name"] = ""
			}
			list = append(list, item)
			continue
		}
		v := f.version
		rec := v.record(nil)
		// Shown against what the skill is now: for an update, the account's version, which a
		// holder has; for a link or an upload, this machine's version of a skill of that name,
		// but for one here before the machine joined its team. A team's machine shows neither
		// against a version from before it joined: of the account's, it reads only what holds
		// lets it give Cloud.
		e := l.Skills[key(v.name)]
		var base *version
		old := ""
		switch {
		case j.Kind == "update":
			if sk := skills[j.Key]; sk != nil && sk.Version != nil && *sk.Version != v.digest {
				if files, held := held(v.name, *sk.Version); held {
					base = &version{name: v.name, files: files, digest: *sk.Version}
				} else if sk.Holders != nil {
					base, _, _ = s.fetch(v.name, *sk.Version, *sk.Holders, sk.Space)
				}
			}
			if j.Source.Commit != nil {
				old = *j.Source.Commit
			}
		case e != nil && e.Digest != nil && *e.Digest != v.digest && (l.Team == "" || !joined(e) && !e.before(*e.Digest)):
			base, old = c.version(v.name, *e.Digest), commitOf(e, *e.Digest)
		}
		if base != nil {
			rec = v.record(base)
			rec.Changes.Compare = compare(v.source, old, v.source.Commit)
			if len(encoded(rec)) > maxRecord {
				list = append(list, map[string]any{"name": v.name, "code": recordTooLarge.code, "path": nil})
				continue
			}
		}
		list = append(list, map[string]any{"name": v.name, "version": rec})
		stage = append(stage, v)
	}
	result := map[string]any{"id": j.ID, "state": "ready", "found": list}
	if only == "" && len(encoded(result)) > maxReport-reportLimit*(maxEntry+256) {
		// A result that would not fit beside the entries.
		failed(tooManySkills)
		return
	} else if only != "" && len(stage) == 0 {
		refusal := h.found[0].refusal
		if refusal == nil {
			refusal = recordTooLarge
		}
		failed(refusal)
		return
	}
	// Nothing staged is installed until the account names it.
	asked := l.Team
	if _, err := c.commit(func(l *lock) error {
		for _, v := range stage {
			if c.stage(v.name, v.digest, v.files) != nil {
				return errUnwritable
			}
		}
		if team, known := s.m.Team(); known && team != "" && team == asked && team == l.Team {
			for _, v := range stage {
				if !slices.Contains(l.Staged, v.digest) {
					l.Staged = append(l.Staged, v.digest)
				}
			}
		}
		return nil
	}); err != nil {
		failed(err)
		return
	}
	ready := importResult{body: result}
	for _, v := range stage {
		ready.staged = append(ready.staged, v.digest)
	}
	s.results = append(s.results, ready)
}
