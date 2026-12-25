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

// scopeChange prints how the scope of v differs from that of the version of name in use, so
// that a yes to v is one to its scope too.
func (c *command) scopeChange(name string, v *version) {
	l, err := c.current()
	if err != nil {
		return
	}
	e := l.Skills[key(name)]
	if e == nil || e.Digest == nil || e.Source.Type != "promoted" {
		return
	}
	if was, now := c.scope(name, e), v.metadata[scopeKey]; was != now {
		fmt.Fprintf(c.stdout, "  its scope changes: from %s to %s\n", memory.Audience(was), memory.Audience(now))
	}
}

// rescope is om skills scope: the skill from memory name made one for the scope to, after a
// yes, as a new version of this machine's own.
func (c *command) rescope(name, to string, yes bool, expected string) error {
	if err := c.writable(); err != nil {
		return err
	}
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
	records := memory.Read(c.home, c.dir, memory.Grown{})
	scope, err := records.Scope(to)
	if err != nil {
		return err
	} else if scope == c.scope(name, e) {
		// The previous attempt may have saved the scope but failed to update a link.
		if yes {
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
	base := c.version(name, *e.Digest)
	if base == nil {
		return &refusal{name: name, text: "The files of " + name + " are gone from this machine."}
	}
	v, err := scoped(base, scope)
	if err != nil {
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
	again := c.self + " skills scope " + name + " " + word(to) + " --yes"
	members := records.Members(scope)
	stale := &refusal{name: name, text: "run scope without --yes and confirm the current group members"}
	if strings.HasPrefix(scope, "group:") {
		if len(members) == 0 || yes && expected != strings.Join(members, ",") {
			return stale
		}
		fmt.Fprintln(c.stdout, "  group members: "+shown(strings.Join(members, ", ")))
		again += " --members " + word(strings.Join(members, ","))
	}
	c.scopeChange(name, v)
	if !c.agreed(yes, "Make "+name+" a skill for "+memory.Audience(scope)+"?", "Not changed", again) {
		return nil
	}
	if !yes && len(members) > 0 && !slices.Equal(members, memory.Read(c.home, c.dir, memory.Grown{}).Members(scope)) {
		return stale
	}
	p := &proposal{name: name, v: v, was: decided(e), flags: flags}
	if e.Approved != nil {
		p.at = e.Approved.At
	}
	report, err := c.install(p)
	if err != nil {
		return err
	}
	c.outcome("made", name, report)
	return c.said(c.complain(report))
}
