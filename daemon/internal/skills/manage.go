package skills

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// list is om skill list: one line a skill, with its state, version, source and approval.
// It changes nothing.
func (c *command) list() error {
	l, err := c.current()
	if err != nil {
		return err
	}
	var rows [][]string
	for _, k := range slices.Sorted(maps.Keys(l.Skills)) {
		name, _ := keyed(k)
		e := l.Skills[k]
		scope := c.scope(name, e)
		states := c.states(l, name, e, scope)
		if e.Digest != nil && (e.Source.Type == "promoted" || e.Scope != "") {
			states = slices.Insert(states, 1, "for "+memory.Audience(scope))
		}
		row := []string{name, strings.Join(states, "; "), "", "from " + shown(e.Source.label()), ""}
		if e.Source.Type == "git" && e.Source.Path != "" {
			row[3] += " (" + shown(e.Source.Path) + ")"
		}
		if e.Digest != nil {
			row[2] = "version " + short(*e.Digest, 7)
			if i := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == *e.Digest }); i >= 0 && e.Versions[i].Commit != nil {
				row[2] += " @ " + short(*e.Versions[i].Commit, 7)
			}
		}
		if e.Approved != nil {
			row[4] = "approved " + c.via(e.Approved) + " " + strings.Split(e.Approved.At, "T")[0]
		}
		rows = append(rows, row)
	}
	for _, name := range c.folders() {
		if l.Skills[key(name)] == nil {
			rows = append(rows, []string{name, "not entered: run " + c.self + " skill recover"})
		}
	}
	slices.SortFunc(rows, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	if d, err := c.pending(); err != nil {
		return err
	} else if d != nil {
		rows = append(rows, []string{d.name, "draft: waits for your answer; for " + audience(d.text), "version " + short(identify([]file{{path: skillFile, data: d.text}}), 7), "from " + source{Type: "promoted"}.label(), "saved " + strings.Split(d.At, "T")[0]})
	}
	if len(rows) == 0 {
		fmt.Fprintf(c.stdout, "No skills on this machine. Add one: %s skill add SOURCE\n", c.self)
		return nil
	}
	for _, row := range rows {
		row = slices.DeleteFunc(row, func(cell string) bool { return cell == "" })
		fmt.Fprintln(c.stdout, strings.Join(row, "  "))
	}
	return nil
}

// audience is who a skill from memory is for, as the SKILL.md data says.
func audience(data []byte) string {
	if f, wrong := frontMatter(data); wrong == "" {
		return memory.Audience(f.metadata[scopeKey])
	}
	return memory.Audience("unread")
}

// via is how an approval was given, as a person reads it.
func (c *command) via(a *approval) string {
	switch a.Via {
	case "local":
		if a.By != nil && *a.By != c.sys.Device {
			return "on another machine"
		}
		return "on this machine"
	case "web":
		return "in the Console"
	case "draft":
		return "from a draft"
	}
	return "by " + shown(a.Via)
}

// states are what list says of a skill, as its files, its links and the lock stand now.
func (c *command) states(l *lock, name string, e *entry, scope string) []string {
	waiting := "waiting for review"
	switch l.standing() {
	case synced:
		waiting += " in the Console"
	case deactivated:
		waiting += ": this machine is deactivated"
	default:
		waiting += ": this machine does not sync skills with your account yet"
	}
	// What the account and this machine's place in it say of the skill.
	var said []string
	switch cloud := e.Cloud; {
	case cloud != nil && cloud.Removed:
		said = append(said, "edited, not in your account")
	case cloud != nil && cloud.Device == "" && cloud.Refused == "skill_limit":
		said = append(said, "here only: your account has 100 skills")
	case cloud != nil && cloud.Device == "" && cloud.Refused != "" && cloud.Status != "":
		said = append(said, "conflict: a skill named "+name+" from "+shown(e.Source.label())+" is already here; remove it first")
	case cloud != nil && cloud.Refused == "joined_team":
		said = append(said, "not synced: here before this machine joined the team")
	case cloud != nil && cloud.Device == "" && cloud.Refused != "":
		said = append(said, "here only: your account has another skill named "+name)
	case l.Account == nil, e.Digest == nil && e.Review != nil:
		// A first version that waits for review says where it stands itself.
	case l.Account.Code != nil:
		said = append(said, "not synced: this machine is signed out")
	case !l.Account.Active:
		said = append(said, "this machine is deactivated")
	case !l.reported(key(name)):
		said = append(said, "not synced: over 100 skills on this machine")
	case !l.confirmed(e):
		said = append(said, "not synced yet")
	case cloud.Status == "disabled":
		said = append(said, "disabled in your account")
	case cloud.Status == "paused":
		said = append(said, "paused until you review it in the Console")
	}
	if l.confirmed(e) && e.Cloud.ScopeConflict {
		said = append(said, "scope changed elsewhere: using the account choice")
	} else if l.confirmed(e) && slices.ContainsFunc(l.Proposals, func(p pending) bool { return p.Kind == "scope" && p.Key == key(name) }) {
		said = append(said, "scope waiting to sync")
	}
	arriving := l.confirmed(e) && e.Pin == nil && e.Found == nil && e.Cloud.Version != nil && (e.Digest == nil || *e.Digest != *e.Cloud.Version)
	// One here before this machine joined its team is never offered: nothing reviews it.
	if e.Digest == nil && e.Review != nil && joined(e) {
		return said
	} else if e.Digest == nil && e.Review != nil {
		return append([]string{waiting}, said...)
	} else if e.Digest == nil {
		return append([]string{e.Cloud.sentence()}, said...)
	}
	states := []string{"active"}
	if e.Off || e.stopped() {
		states[0] = "off"
	}
	if e.Pin != nil {
		said = append([]string{"own version"}, said...)
	}
	if e.Found != nil && !joined(e) {
		said = append(said, "its new version waits for review in the Console")
	}
	present := isDir(c.work(name))
	switch {
	case !present && c.version(name, *e.Digest) == nil:
		states[0] = "failed: its files are gone"
	case !present:
		states[0] = "failed: its folder is missing; " + c.self + " skill sync makes it again"
	case c.altered(name, *e.Digest):
		states = append(states, "edited")
		arriving = false
	}
	if arriving {
		said = append(said, "new version: "+e.Cloud.sentence())
	}
	if e.Review != nil && !joined(e) {
		states = append(states, waiting)
	}
	if !e.Off && scope == "" && present {
		states = append(states, c.conflicts(name, e)...)
	}
	// While this machine syncs a skill with the account, the Console offers its updates.
	if e.Upstream != nil && e.Upstream.Newer != nil && e.Upstream.Newer.Digest != *e.Digest && (l.standing() != synced || !l.confirmed(e)) {
		states = append(states, "newer version available")
	}
	return append(states, said...)
}

// conflicts lists native entries that linking this skill would leave untouched.
func (c *command) conflicts(name string, e *entry) []string {
	var conflicts []string
	_, claude := os.Stat(filepath.Join(c.home, ".claude"))
	for i, folder := range c.agents() {
		path := filepath.Join(folder, name)
		if _, err := os.Lstat(path); err == nil && (i == 0 || claude == nil) && target(path) != c.work(name) && !c.ours(path, slices.Contains(e.Links, c.tilde(path))) {
			conflicts = append(conflicts, "conflict in "+c.tilde(folder)+" ("+shown(c.tilde(path))+")")
		}
	}
	return conflicts
}

// sourceAt names the commit of the version being read.
func (e *entry) sourceAt(digest string) string {
	from := e.Source
	if k := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == digest }); k >= 0 {
		from.Commit = ""
		if e.Versions[k].Commit != nil {
			from.Commit = *e.Versions[k].Commit
		}
	} else if e.Review != nil && digest == e.Review.Digest {
		from.Commit = e.Review.Commit
	}
	return from.from()
}

// show is om skill show: what the lock holds of a skill, and the text of its SKILL.md or
// of another of its files, from the version in use, the one that waits when none is, or the
// one @VERSION names among those kept and staged.
func (c *command) show(which, name string) error {
	l, err := c.current()
	if err != nil {
		return err
	}
	skill, prefix, versioned := strings.Cut(which, "@")
	if !versioned && name == "" {
		if d, err := c.pending(); err != nil {
			return err
		} else if d != nil && d.name == skill {
			return c.showDraft(d, l)
		}
	}
	if err := c.known(l, skill); err != nil {
		return err
	}
	e := l.Skills[key(skill)]
	digests := []string{}
	if e.Digest != nil {
		digests = append(digests, *e.Digest)
	}
	if e.Review != nil {
		digests = append(digests, e.Review.Digest)
	}
	digest := ""
	if len(digests) > 0 {
		digest = digests[0]
	}
	if versioned {
		for _, k := range e.Versions {
			digests = append(digests, k.Digest)
		}
		if digest, err = pick(skill, prefix, digests); err != nil {
			return err
		}
	}
	files, ok := c.held(skill, digest)
	if !ok {
		return &refusal{name: skill, text: "The files of version " + short(digest, 7) + " of " + skill + " are gone from this machine."}
	}
	if name == "" {
		name = skillFile
	}
	i := slices.IndexFunc(files, func(f file) bool { return f.path == name })
	if i < 0 {
		return &refusal{name: skill, text: "Version " + short(digest, 7) + " of " + skill + " has no file " + shown(name) + "."}
	}
	// The findings shown are those recorded for this version: approved with it, or held for review.
	var found *[]finding
	state := "kept"
	switch k := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == digest }); {
	case e.Digest != nil && digest == *e.Digest:
		state = "in use"
		if e.Off {
			state = "disabled"
		} else if e.stopped() {
			state = e.Cloud.Status
		}
		if e.Approved != nil {
			found = &e.Approved.Flags
		}
	case e.Review != nil && digest == e.Review.Digest:
		state, found = "waiting for review", &e.Review.Flags
	case k >= 0:
		found = e.Versions[k].Flags
	}
	fmt.Fprintf(c.stdout, "%s version %s, %s\n", skill, short(digest, 16), state)
	fmt.Fprintf(c.stdout, "source: %s\n", e.sourceAt(digest))
	if e.Approved != nil && e.Digest != nil {
		by := ""
		if e.Approved.By != nil {
			by = " by " + shown(*e.Approved.By)
		}
		fmt.Fprintf(c.stdout, "approved: version %s %s%s at %s\n", short(*e.Digest, 7), c.via(e.Approved), by, shown(e.Approved.At))
	}
	if e.Scope != "" {
		fmt.Fprintf(c.stdout, "scope: %s\n", memory.Audience(e.audience(nil)))
	} else if e.Source.Type == "promoted" {
		// The scope is the shown version's, whichever of its files is printed.
		for _, f := range files {
			if f.path == skillFile {
				fmt.Fprintf(c.stdout, "scope: %s\n", audience(f.data))
			}
		}
	}
	switch {
	case found == nil:
		fmt.Fprintln(c.stdout, "findings: none recorded for this version. Checks catch obvious problems only.")
	case len(*found) == 0:
		fmt.Fprintln(c.stdout, "findings: none. Checks catch obvious problems only.")
	default:
		fmt.Fprintln(c.stdout, "findings (checks catch obvious problems only):")
		c.findings(*found, nil)
	}
	var versions []string
	for _, k := range e.Versions {
		versions = append(versions, short(k.Digest, 7)+" ("+strings.Split(k.At, "T")[0]+")")
	}
	if len(versions) > 0 {
		fmt.Fprintf(c.stdout, "versions: %s\n", strings.Join(versions, ", "))
	}
	if len(e.Links) > 0 {
		fmt.Fprintf(c.stdout, "links: %s\n", shown(strings.Join(e.Links, ", ")))
	}
	fmt.Fprintf(c.stdout, "\n%s", text(files[i].data))
	if len(files[i].data) > 0 && files[i].data[len(files[i].data)-1] != '\n' {
		fmt.Fprintln(c.stdout)
	}
	return nil
}

// remove is om skill remove: the skill's links, working copy and versions deleted from
// this machine, after a yes; for a folder the lock does not hold, that folder and om's
// links to it.
func (c *command) remove(name string, yes bool) error {
	if err := c.writable(); err != nil {
		return err
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	e := l.Skills[key(name)]
	if _, err := os.Lstat(c.work(name)); e == nil && (!named(name) || err != nil) {
		return &refusal{name: name, text: "No skill named " + shown(name) + " is on this machine."}
	}
	// On a machine that has synced, signed out now too, the account may have the skill here: it is
	// asked to take this machine off it, or its next reply would bring the skill back.
	asks := e != nil && l.Account != nil && (e.Cloud == nil || e.Cloud.Refused == "" && !e.Cloud.Removed)
	switch {
	case e == nil:
		fmt.Fprintf(c.stdout, "%s is a folder skills.lock does not hold: the folder and om's links to it go from this machine.\n", name)
	case e.Digest == nil && e.Review == nil:
		fmt.Fprintf(c.stdout, "%s is in your account and not on this machine yet: it will not be fetched here.\n", name)
	case e.Digest == nil:
		fmt.Fprintf(c.stdout, "%s waits for its first review: it goes from this machine.\n", name)
		if asks {
			fmt.Fprintln(c.stdout, "If it is on no other machine, it leaves your account too.")
		}
	default:
		if c.altered(name, *e.Digest) {
			fmt.Fprintf(c.stdout, "%s was edited here: the edit goes too.\n", name)
		}
		fmt.Fprintf(c.stdout, "%s version %s from %s: its links, its files and its versions go from this machine.\n", name, short(*e.Digest, 7), e.Source.from())
	}
	if asks && (e.Digest != nil || e.Review == nil) {
		fmt.Fprintln(c.stdout, "It stays in your account and on your other machines; if no other machine holds its files, none will have them.\nThe Console removes it everywhere.")
	}
	if !c.agreed(yes, "Remove it?", "Not removed", c.self+" skill remove "+name+" --yes") {
		return nil
	}
	turned := c.turned(name, e)
	was := decided(e)
	report, err := c.commit(func(l *lock) error {
		e, err := c.still(l, &proposal{name: name, was: was})
		if err != nil {
			return err
		}
		recorded := []string{}
		if e != nil {
			recorded = e.Links
		}
		delete(l.Skills, key(name))
		l.withdraw("", key(name))
		if asks {
			// The account takes this machine off the skill, and keeps the skill.
			l.propose("remove", key(name), "", c.sys.Now())
		}
		c.after = append(c.after, func() error { return c.forget(name, recorded, nil) })
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "removed %s from this machine\n", name)
	failed := c.complain(report)
	if err := c.left(name, turned); err != nil {
		fmt.Fprintf(c.stderr, "om: %v\n", err)
		failed = true
	}
	return c.said(failed)
}

// turned is, for a skill from memory, a rejection of each workload its version in use names:
// what its leaving this machine records, read before its files go.
func (c *command) turned(name string, e *entry) []rejection {
	var turned []rejection
	if e != nil && e.Digest != nil && e.Source.Type == "promoted" {
		if f := c.promoted(name, *e.Digest); f != nil {
			scope := e.audience(f)
			var members []string
			if strings.HasPrefix(scope, "group:") {
				members = memory.Read(c.home, c.dir, memory.Grown{}).Members(scope)
			}
			for _, w := range listed(f.metadata[workloadKey]) {
				r := rejection{Workload: w, Scope: scope, Name: name, Reason: "removed", At: stamp(c.sys.Now())}
				turned = append(turned, r.projects(members)...)
			}
		}
	}
	return turned
}

// left records that a skill left this machine: the rejections turned, and the draft of its
// new version, if one waits, deleted.
func (c *command) left(name string, turned []rejection) error {
	gone, err := c.pending()
	if err != nil {
		return err
	}
	if gone != nil && (gone.Update == nil || *gone.Update != name) {
		gone = nil
	}
	if gone == nil && len(turned) == 0 {
		return nil
	}
	return c.turnDown(gone, turned...)
}

// turn is om skill disable and enable: this machine's links off or on. The files stay.
func (c *command) turn(name string, off bool) error {
	if err := c.writable(); err != nil {
		return err
	}
	report, err := c.commit(func(l *lock) error {
		if err := c.known(l, name); err != nil {
			return err
		}
		e := l.Skills[key(name)]
		e.Off = off
		if !off && e.Cloud != nil && e.Cloud.Removed {
			// A copy the account left out is offered again once the person enables it.
			e.Cloud = nil
		}
		return nil
	})
	if err != nil {
		return err
	}
	if off {
		fmt.Fprintf(c.stdout, "disabled %s on this machine: its links are off, its files stay\n", name)
	} else {
		c.outcome("enabled", name, report)
	}
	return c.said(c.complain(report))
}

// sync is om skill sync: the store and the agents' folders made what skills.lock says, now,
// and each skill printed with how it stands in each folder. It reaches no other machine.
func (c *command) sync() error {
	if err := c.writable(); err != nil {
		return err
	}
	report, err := c.commit(nil)
	if err != nil {
		return err
	}
	if len(report) == 0 {
		fmt.Fprintln(c.stdout, "No skills on this machine.")
	}
	for _, name := range slices.Sorted(maps.Keys(report)) {
		fmt.Fprintln(c.stdout, name)
		for _, at := range report[name] {
			state := at.state
			switch at.state {
			case isConflict:
				state = "conflict: " + shown(c.tilde(at.path)) + " is not om's, and is left as it is"
			case isNone:
				state = "not made (no ~/.claude)"
			case isGone:
				state = "not linked: its files are gone"
			case isScoped:
				state = "not linked: for " + memory.Audience(at.scope)
			case isFailed:
				state = "failed: " + cause(at.err)
			}
			fmt.Fprintf(c.stdout, "  %s  %s\n", c.tilde(at.folder), state)
		}
	}
	return c.said(c.complain(report))
}

// forget deletes what a skill the lock no longer holds left: om's links to it, its working
// copy, its kept versions, and its staged ones but those keep names.
func (c *command) forget(name string, recorded, keep []string) error {
	for _, folder := range c.agents() {
		if path := filepath.Join(folder, name); c.ours(path, slices.Contains(recorded, c.tilde(path))) {
			if err := os.Remove(path); err != nil {
				return &refusal{name: name, text: "Its link " + shown(c.tilde(path)) + " cannot be deleted: " + cause(err) + "."}
			}
		}
	}
	staged, _ := filepath.Glob(filepath.Join(c.scoped(), ".staged", "*", name))
	staged = slices.DeleteFunc(staged, func(dir string) bool { return slices.Contains(keep, "sha256:"+filepath.Base(filepath.Dir(dir))) })
	for _, dir := range append(staged, c.work(name), filepath.Join(c.scoped(), ".versions", name)) {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}
