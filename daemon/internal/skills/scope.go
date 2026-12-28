package skills

import (
	"fmt"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// scope is where agents learn of the skill name, as the version in use says: "" for every
// project. Only a skill from this person's memory has another: one from a team names a project
// or group of whoever made it. One whose SKILL.md cannot be read is linked nowhere.
func (s *store) scope(name string, e *entry) string {
	if e == nil || e.Digest == nil || e.Source.Type != "promoted" {
		return ""
	}
	if f := s.promoted(name, *e.Digest); f != nil {
		return f.metadata[scopeKey]
	}
	return "unread"
}

// Only the approved bytes establish scope. A working copy that has lost
// its metadata must not turn a damaged project skill into a global link.
func (s *store) promoted(name, digest string) *front {
	for _, dir := range []string{s.kept(name, digest), s.work(name)} {
		files, ok := load(dir, digest)
		if !ok {
			continue
		}
		for _, file := range files {
			if file.path == skillFile {
				if f, wrong := frontMatter(file.data); wrong == "" {
					return f
				}
			}
		}
	}
	return nil
}

// scoped is v with its scope set to scope, as a new version.
func scoped(v *version, scope string) (*version, error) {
	files := slices.Clone(v.files)
	i := slices.IndexFunc(files, func(f file) bool { return f.path == skillFile })
	text, ok := stamped(files[i].data, [2]string{scopeKey, scope})
	if !ok {
		return nil, &refusal{name: v.name, text: "om cannot set the metadata of this SKILL.md: write metadata as key: value lines"}
	}
	files[i].data = text
	changed, refused := check(v.name, files)
	if refused != nil {
		return nil, refused
	}
	return changed, nil
}

// Collect members before a bulk update asks for any approvals. An unreadable
// group then fails just that item, like an unreadable source.
func (c *command) groupMembers(p *proposal, scope string) error {
	p.members = memory.Read(c.home, c.dir, memory.Grown{}).Members(scope)
	if len(p.members) == 0 {
		return &refusal{name: p.name, text: "cannot verify the group members. Check om memory groups"}
	}
	return nil
}

// For every command that changes a skill's audience, bind a group
// confirmation to the members the person was shown. Bulk updates name
// each skill just as they do for --version.
func (c *command) scopeChange(p *proposal, e *entry, bound, named bool) error {
	if e == nil || e.Digest == nil || e.Source.Type != "promoted" {
		return nil
	}
	was, now := c.scope(p.name, e), p.v.metadata[scopeKey]
	if was == now {
		return nil
	}
	// A move resets the threshold for automatic updates. Do not strand
	// an existing draft by removing its reason to be proposed.
	if d, err := c.pending(); err != nil {
		return err
	} else if d != nil && !d.Asked && d.Update != nil && *d.Update == p.name {
		if _, expired := d.expired(c.sys.Now()); !expired {
			return &refusal{name: p.name, text: "approve or reject the pending update of " + p.name + " before changing its scope"}
		}
	}
	fmt.Fprintf(c.stdout, "  its scope changes: from %s to %s\n", memory.Audience(was), memory.Audience(now))
	if !strings.HasPrefix(now, "group:") {
		return nil
	}
	if len(p.members) == 0 {
		if err := c.groupMembers(p, now); err != nil {
			return err
		}
	}
	fmt.Fprintln(c.stdout, "  group members: "+shown(strings.Join(p.members, ", "))+". Future members will also get this skill.")
	if bound && !p.review && !slices.Contains(c.members, p.memberList(named)) {
		return staleGroup(p.name)
	}
	return nil
}

func staleGroup(name string) error {
	return &refusal{name: name, text: "run the command without --yes and confirm the current group members"}
}

func (p *proposal) memberList(named bool) string {
	list := strings.Join(p.members, ",")
	if named {
		return p.name + "@" + list
	}
	return list
}

func (p *proposal) memberFlag(named bool) string {
	if len(p.members) == 0 {
		return ""
	}
	return " --members " + word(p.memberList(named))
}

// rescope is om skill scope: the skill from memory name made one for the scope to, after a
// yes, as a new version of this machine's own.
func (c *command) rescope(name, to string, yes bool, version string) error {
	l, err := c.current()
	if err != nil {
		return err
	} else if err := c.known(l, name); err != nil {
		return err
	}
	e := l.Skills[key(name)]
	if e.Digest == nil {
		return notHereYet(name)
	} else if e.Source.Type != "promoted" {
		return &refusal{name: name, text: name + " is not a skill from memory: only one of those has a scope"}
	} else if c.altered(name, *e.Digest) {
		return editedHere(name, c.self, short(*e.Digest, 7))
	}
	// A retry can repair links after the new version was saved. Bind
	// --yes to the proposed version, including its target scope.
	confirm := func(digest string) error {
		if yes && (!versionForm.MatchString(version) || !strings.HasPrefix(id(digest), version)) {
			return &refusal{name: name, text: "preview the current version of " + name + " without --yes and confirm it again"}
		}
		return nil
	}
	scope, err := memory.Read(c.home, c.dir, memory.Grown{}).Scope(to)
	if err != nil {
		return err
	} else if scope == c.scope(name, e) {
		// The previous attempt may have saved the scope but failed to update a link.
		if yes {
			if err := confirm(*e.Digest); err != nil {
				return err
			}
			if err := c.writable(); err != nil {
				return err
			}
			report, err := c.commit(nil)
			if err != nil {
				return err
			}
			if c.complain(report) {
				return errSaid
			}
		}
		fmt.Fprintf(c.stdout, "%s is for %s already.\n", name, memory.Audience(scope))
		return nil
	}
	if e.Review != nil {
		return &refusal{name: name, text: "finish the pending review of " + name + " before changing its scope"}
	}
	base := c.version(name, *e.Digest)
	if base == nil {
		return &refusal{name: name, text: "The files of " + name + " are gone from this machine."}
	}
	v, err := scoped(base, scope)
	if err != nil {
		return err
	}
	if err := confirm(v.digest); err != nil {
		return err
	}
	v.source = e.Source
	flags := []finding{}
	if e.Approved != nil {
		flags = append(flags, e.Approved.Flags...)
	}
	if !covers(flags, v.findings) {
		return &refusal{name: name, text: name + " has findings nobody approved: review it first"}
	} else if !v.fits(base) {
		return recordTooLarge
	}
	p := &proposal{name: name, v: v, was: decided(e), flags: flags}
	if err := c.scopeChange(p, e, yes, false); err != nil {
		return err
	}
	if e.Off || e.stopped() {
		fmt.Fprintln(c.stdout, "  This will not enable the skill.")
	} else if scope == "" {
		for _, conflict := range c.conflicts(name, e) {
			fmt.Fprintln(c.stdout, "  "+conflict+". That entry will stay unchanged.")
		}
	}
	if scope != "" {
		to = scope
	}
	again := c.self + " skill scope " + name + " " + word(to) + " --yes --version " + short(v.digest, 16) + p.memberFlag(false)
	if !c.agreed(yes, "Make "+name+" a skill for "+memory.Audience(scope)+"?", "Not changed", again) {
		return nil
	}
	if err := c.writable(); err != nil {
		return err
	}
	if e.Approved != nil {
		p.at = e.Approved.At
	}
	report, err := c.install(p)
	if err != nil {
		return err
	}
	if e.Off || e.stopped() {
		fmt.Fprintf(c.stdout, "%s is now for %s, still disabled.\n", name, memory.Audience(scope))
	} else {
		c.outcome("made", name, report)
	}
	return c.said(c.complain(report))
}
