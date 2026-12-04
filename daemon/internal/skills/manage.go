package skills

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// list is om skills list: one line a skill, with its state, version, source and approval.
// It takes no lock and changes nothing.
func (c *command) list() error {
	l, err := c.current()
	if err != nil {
		return err
	}
	var rows [][]string
	for _, k := range slices.Sorted(maps.Keys(l.Skills)) {
		name, _ := keyed(k)
		e := l.Skills[k]
		row := []string{name, strings.Join(c.states(l, name, e), "; "), "", "from " + shown(e.Source.label()), ""}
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
			row[4] = "approved " + via(e.Approved.Via) + " " + strings.Split(e.Approved.At, "T")[0]
		}
		rows = append(rows, row)
	}
	for _, name := range c.folders() {
		if l.Skills[key(name)] == nil {
			rows = append(rows, []string{name, "not entered: run " + c.self + " skills recover"})
		}
	}
	slices.SortFunc(rows, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	if d := c.pending(); d != nil {
		// A draft is not installed: it waits for the person's answer.
		state := "draft, not installed: waits for your answer"
		if d.Update != nil {
			state = "draft of a new version, not installed: waits for your answer"
		}
		rows = append(rows, []string{d.name, state, "version " + short(identify([]file{{path: skillFile, data: d.text}}), 7), "from " + source{Type: "promoted"}.label(), "saved " + strings.Split(d.At, "T")[0]})
	}
	if len(rows) == 0 {
		fmt.Fprintf(c.stdout, "No skills on this machine. Add one: %s skills add SOURCE\n", c.self)
		return nil
	}
	for _, row := range rows {
		row = slices.DeleteFunc(row, func(cell string) bool { return cell == "" })
		fmt.Fprintln(c.stdout, strings.Join(row, "  "))
	}
	return nil
}

// via is how an approval was given, as a person reads it.
func via(how string) string {
	switch how {
	case "local":
		return "on this machine"
	case "web":
		return "in the Console"
	case "draft":
		return "from a draft"
	}
	return "by " + shown(how)
}

// states are what list says of a skill, as its files, its links and the lock stand now.
func (c *command) states(l *lock, name string, e *entry) []string {
	waiting := "waiting for review"
	switch l.standing() {
	case synced:
		waiting += " in the Console"
	case deactivated:
		waiting += ": this machine is deactivated"
	case teamMachine:
		waiting += ": not installable on a team's machine yet"
	default:
		waiting += ": this machine does not sync skills with your account yet"
	}
	if e.Digest == nil {
		return []string{waiting}
	}
	states := []string{"active"}
	if e.Off {
		states[0] = "off"
	}
	base := c.version(name, *e.Digest)
	switch {
	case !isDir(c.work(name)) && base == nil:
		states[0] = "failed: its files are gone"
	case !isDir(c.work(name)):
		states[0] = "failed: its folder is missing; " + c.self + " skills sync makes it again"
	case c.altered(name, *e.Digest):
		states = append(states, "edited")
	}
	if e.Review != nil {
		states = append(states, waiting)
	}
	if !e.Off && isDir(c.work(name)) {
		_, claude := os.Stat(filepath.Join(c.home, ".claude"))
		for i, folder := range c.agents() {
			path := filepath.Join(folder, name)
			if _, err := os.Lstat(path); err == nil && (i == 0 || claude == nil) && target(path) != c.work(name) && !c.ours(path, slices.Contains(e.Links, c.tilde(path))) {
				states = append(states, "conflict in "+c.tilde(folder)+" ("+shown(c.tilde(path))+")")
			}
		}
	}
	if e.Upstream != nil && e.Upstream.Newer != nil && e.Upstream.Newer.Digest != *e.Digest {
		states = append(states, "newer version available")
	}
	return states
}

// show is om skills show: what the lock holds of a skill, and the text of its SKILL.md or
// of another of its files, from the version in use, the one that waits when none is, or the
// one @VERSION names among those kept and staged.
func (c *command) show(which, name string) error {
	l, err := c.current()
	if err != nil {
		return err
	}
	skill, prefix, versioned := strings.Cut(which, "@")
	if d := c.saved(skill); d != nil && !versioned && name == "" {
		return c.showDraft(d, l)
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
		if e.Approved != nil {
			found = &e.Approved.Flags
		}
	case e.Review != nil && digest == e.Review.Digest:
		state, found = "waiting for review", &e.Review.Flags
	case k >= 0:
		found = e.Versions[k].Flags
	}
	fmt.Fprintf(c.stdout, "%s version %s, %s\n", skill, short(digest, 16), state)
	from := e.Source
	if k := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == digest }); k >= 0 {
		from.Commit = ""
		if e.Versions[k].Commit != nil {
			from.Commit = *e.Versions[k].Commit
		}
	} else if e.Review != nil && digest == e.Review.Digest {
		from.Commit = e.Review.Commit
	}
	fmt.Fprintf(c.stdout, "source: %s\n", from.from())
	if e.Approved != nil && e.Digest != nil {
		by := ""
		if e.Approved.By != nil {
			by = " by " + shown(*e.Approved.By)
		}
		fmt.Fprintf(c.stdout, "approved: version %s %s%s at %s\n", short(*e.Digest, 7), via(e.Approved.Via), by, shown(e.Approved.At))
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

// remove is om skills remove: the skill's links, working copy and versions deleted from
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
	switch {
	case e == nil:
		fmt.Fprintf(c.stdout, "%s is a folder skills.lock does not hold: the folder and om's links to it go from this machine.\n", name)
	case e.Digest == nil:
		fmt.Fprintf(c.stdout, "%s waits for its first review: it goes from this machine.\n", name)
	default:
		if c.altered(name, *e.Digest) {
			fmt.Fprintf(c.stdout, "%s was edited here: the edit goes too.\n", name)
		}
		fmt.Fprintf(c.stdout, "%s version %s from %s: its links, its files and its versions go from this machine.\n", name, short(*e.Digest, 7), e.Source.from())
	}
	if !c.agreed(yes, "Remove it?", "Not removed", c.self+" skills remove "+name+" --yes") {
		return nil
	}
	// A skill from memory that leaves this machine is a rejection of its workloads.
	var turned []rejection
	if e != nil && e.Digest != nil && e.Source.Type == "promoted" {
		data, _ := readFile(filepath.Join(c.kept(name, *e.Digest), skillFile))
		if f, wrong := frontMatter(data); wrong == "" {
			for _, w := range listed(f.metadata[workloadKey]) {
				turned = append(turned, rejection{Workload: w, Name: name, Reason: "removed", At: stamp(c.sys.Now())})
			}
		}
	}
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
		c.after = append(c.after, func() error {
			for _, folder := range c.agents() {
				if path := filepath.Join(folder, name); c.ours(path, slices.Contains(recorded, c.tilde(path))) {
					if err := os.Remove(path); err != nil {
						return &refusal{name: name, text: "Its link " + shown(c.tilde(path)) + " cannot be deleted: " + cause(err) + "."}
					}
				}
			}
			staged, _ := filepath.Glob(filepath.Join(c.scoped(), ".staged", "*", name))
			for _, dir := range append(staged, c.work(name), filepath.Join(c.scoped(), ".versions", name)) {
				if err := os.RemoveAll(dir); err != nil {
					return err
				}
			}
			return nil
		})
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "removed %s from this machine\n", name)
	failed := c.complain(report)
	if len(turned) > 0 {
		// With it goes a draft of its new version.
		gone := c.pending()
		if gone != nil && (gone.Update == nil || *gone.Update != name) {
			gone = nil
		}
		if err := c.turnDown(gone, turned...); err != nil {
			fmt.Fprintf(c.stderr, "om: %v\n", err)
			failed = true
		}
	}
	return c.said(failed)
}

// turn is om skills disable and enable: this machine's links off or on. The files stay.
func (c *command) turn(name string, off bool) error {
	if err := c.writable(); err != nil {
		return err
	}
	report, err := c.commit(func(l *lock) error {
		if err := c.known(l, name); err != nil {
			return err
		}
		l.Skills[key(name)].Off = off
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

// sync is om skills sync: the store and the agents' folders made what skills.lock says, now,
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
			case isFailed:
				state = "failed: " + cause(at.err)
			}
			fmt.Fprintf(c.stdout, "  %s  %s\n", c.tilde(at.folder), state)
		}
	}
	return c.said(c.complain(report))
}
