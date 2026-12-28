package skills

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// A personal choice takes precedence over every version. Only skills
// grown from this person's memory inherit a default from the file.
func (e *entry) audience(f *front) string {
	switch {
	case e.Scope == "all":
		return ""
	case e.Scope != "" || e.Source.Type != "promoted":
		return e.Scope
	case f == nil:
		return "unread"
	default:
		return f.metadata[scopeKey]
	}
}

func (s *store) scope(name string, e *entry) string {
	if e == nil || e.Digest == nil {
		return ""
	}
	if e.Scope == "" && e.Source.Type == "promoted" {
		return e.audience(s.promoted(name, *e.Digest))
	}
	return e.audience(nil)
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
	p.group = scope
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
	if e == nil || e.Digest == nil || e.Scope != "" || e.Source.Type != "promoted" {
		return nil
	}
	was, now := c.scope(p.name, e), p.v.metadata[scopeKey]
	if was == now {
		return nil
	}
	return c.confirmScope(p, was, now, bound, named)
}

func (c *command) confirmScope(p *proposal, was, now string, bound, named bool) error {
	// A move resets the threshold for automatic updates. Do not strand
	// an existing draft by removing its reason to be proposed.
	if d, err := c.pending(); err != nil {
		return err
	} else if d != nil && !d.Asked && d.Update != nil && *d.Update == p.name {
		if _, expired := d.expired(c.sys.Now()); !expired {
			return &refusal{name: p.name, text: "approve or reject the pending update of " + p.name + " before changing its scope"}
		}
	}
	if was == now {
		fmt.Fprintf(c.stdout, "  keep this skill for %s through updates and rollbacks\n", memory.Audience(now))
	} else {
		fmt.Fprintf(c.stdout, "  its scope changes: from %s to %s\n", memory.Audience(was), memory.Audience(now))
	}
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

// Bind confirmation to the version, personal choice and the requested change.
// A scope change leaves the content digest alone.
func (e *entry) confirmation(name, target string) string {
	tag := ""
	if e.Cloud != nil {
		tag = e.Cloud.Device + "/" + e.Cloud.ScopeTag
	}
	return fmt.Sprintf("%x", sha256.Sum256(encoded([]string{name, *e.Digest, e.Source.Type, e.Scope, tag, target})))
}

func personalScope(source string) bool {
	return source == "promoted" || source == "dir" || source == "team"
}

func (c *command) rescope(name, to string, yes bool, version string) error {
	l, err := c.current()
	if err != nil {
		return err
	} else if err := c.known(l, name); err != nil {
		return err
	}
	e := l.Skills[key(name)]
	switch {
	case e.Digest == nil:
		return notHereYet(name)
	case l.Team != "" || joined(e) || !personalScope(e.Source.Type):
		return &refusal{name: name, text: "scope is for personal skills from memory, a folder or a team"}
	case l.confirmed(e) && e.Cloud.ScopeTag == "":
		return &refusal{name: name, text: "wait for this machine to sync skills before changing scope"}
	case e.Review != nil || e.Found != nil:
		return &refusal{name: name, text: "finish the pending review of " + name + " before changing its scope"}
	case c.altered(name, *e.Digest):
		return editedHere(name, c.self, short(*e.Digest, 7))
	case c.version(name, *e.Digest) == nil:
		return &refusal{name: name, text: "The files of " + name + " are gone from this machine."}
	}
	scope, err := memory.Read(c.home, c.dir, memory.Grown{}).Scope(to)
	if err != nil {
		return err
	}
	if scope != "" {
		to = scope
	}
	if e.Scope == to && (e.Cloud == nil || !e.Cloud.ScopeConflict) {
		// Retrying after a failed link change only repairs links.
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
	token := e.confirmation(name, to)
	if yes && (!versionForm.MatchString(version) || !strings.HasPrefix(token, version)) {
		return &refusal{name: name, text: "preview the current version of " + name + " without --yes and confirm it again"}
	}
	p := &proposal{name: name, was: decided(e)}
	if err := c.confirmScope(p, c.scope(name, e), scope, yes, false); err != nil {
		return err
	}
	if e.Off || e.stopped() {
		fmt.Fprintln(c.stdout, "  This will not enable the skill.")
	} else if scope == "" {
		for _, conflict := range c.conflicts(name, e) {
			fmt.Fprintln(c.stdout, "  "+conflict+". That entry will stay unchanged.")
		}
	}
	again := c.self + " skill scope " + name + " " + word(to) + " --yes --version " + token[:16] + p.memberFlag(false)
	if !c.agreed(yes, "Make "+name+" a skill for "+memory.Audience(scope)+"?", "Not changed", again) {
		return nil
	}
	if err := c.writable(); err != nil {
		return err
	}
	report, err := c.commit(func(l *lock) error {
		current, err := c.still(l, p)
		if err != nil {
			return err
		}
		if c.altered(name, *current.Digest) {
			return editedHere(name, c.self, short(*current.Digest, 7))
		}
		if l.Team != "" || l.Account != nil && l.Account.Device != c.sys.Device {
			return &refusal{name: name, text: "sync this machine's skills before changing scope"}
		}
		ask := l.propose("scope", key(name), "", c.sys.Now())
		current.Scope, current.ScopeAt = to, ask.At
		if l.confirmed(current) {
			ask.ScopeTag = current.Cloud.ScopeTag
			current.Cloud.ScopeConflict = false
		}
		return nil
	})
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
