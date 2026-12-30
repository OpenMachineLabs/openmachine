package skills

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// ViewSource uses the calling command's resolved home. Never reconcile links,
// expire a draft or fetch missing files in a view.
func (sys System) ViewSource(self, home string) (func() ([]memory.SkillPage, error), []string) {
	c := &command{store: newStore(home), self: self, sys: sys}
	return c.inventory, []string{c.lockFile(), c.drafts()}
}

func (c *command) view() error {
	if c.sys.View == nil {
		return fmt.Errorf("view needs a terminal; use %s skill list and %s skill show NAME", c.self, c.self)
	}
	return memory.ViewSkills(c.self, c.home, c.sys.View, c.stdin, c.stdout, c.stderr)
}

func (c *command) inventory() ([]memory.SkillPage, error) {
	l, err := c.current()
	if err != nil {
		return nil, err
	}
	var pages []memory.SkillPage
	for _, key := range slices.Sorted(maps.Keys(l.Skills)) {
		name, _ := keyed(key)
		pages = append(pages, c.page(l, name, l.Skills[key]))
	}
	for _, name := range c.folders() {
		if l.Skills[key(name)] == nil {
			pages = append(pages, memory.SkillPage{Name: name, Scope: "unread", Status: "not entered", Detail: notEntered(name, c.self).Error()})
		}
	}
	d, err := c.pending()
	if err != nil {
		return nil, err
	}
	if d == nil {
		return pages, nil
	}
	if _, expired := d.expired(c.sys.Now()); expired {
		return pages, nil
	}
	p := memory.SkillPage{Name: d.name, Status: "draft", Scope: d.scope, Date: d.At, Source: "Memory"}
	f, wrong := frontMatter(d.text)
	if problem := cmp.Or(d.broken, wrong); problem != "" {
		p.Scope, p.Detail = "unread", "Cannot read draft: "+problem
	} else {
		p.Description, p.Workload = f.description, f.metadata[workloadKey]
		p.Files = []memory.SkillFile{{Path: skillFile, Text: string(d.text)}}
	}
	return append(pages, p), nil
}

// page shows the same version as show NAME SKILL.md, never an unverified edit.
// A draft with the same name gets its own row.
func (c *command) page(l *lock, name string, e *entry) memory.SkillPage {
	p := memory.SkillPage{Name: name, Scope: "unread", Status: "unavailable"}
	digest := ""
	switch {
	case e.Digest != nil:
		digest = *e.Digest
	case e.Review != nil:
		digest = e.Review.Digest
	default:
		p.Detail = strings.Join(c.states(l, name, e, ""), "; ")
		return p
	}
	files, ok := c.held(name, digest)
	if !ok && e.Digest != nil {
		files, ok = load(c.work(name), digest)
	}
	if !ok {
		p.Detail = "Cannot read version " + short(digest, 7) + " on this machine."
		return p
	}
	i := slices.IndexFunc(files, func(f file) bool { return f.path == skillFile })
	if i < 0 {
		p.Detail = "Missing SKILL.md"
		return p
	}
	f, wrong := frontMatter(files[i].data)
	if wrong != "" {
		p.Detail = "Cannot read SKILL.md: " + wrong
		return p
	}
	p.Description, p.Source = f.description, e.sourceAt(digest)
	p.Scope = e.audience(f)
	if e.Source.Type == "promoted" {
		p.Workload, p.Source = f.metadata[workloadKey], "Memory"
	}
	if l.confirmed(e) && e.Cloud.Device == c.sys.Device && e.Cloud.Origin != "" {
		p.Source = shown(e.Cloud.Origin)
	} else if e.Cloud == nil && c.sys.Name != "" && (e.Source.Type == "dir" && e.Source.Path != "" && e.Source.Path != c.work(name) ||
		e.Source.Type == "promoted" && e.Approved != nil && e.Approved.Via == "draft") {
		p.Source = shown(c.sys.Name)
	}
	states := c.states(l, name, e, p.Scope)
	p.Status, p.Detail = states[0], strings.Join(states[1:], "; ")
	switch {
	case e.Digest == nil:
		p.Status, p.Detail = "waiting", strings.Join(states, "; ")
		if joined(e) {
			p.Status = "not synced"
		}
	case p.Status == "off" && e.stopped():
		p.Status = e.Cloud.Status
	case strings.HasPrefix(p.Status, "failed:"):
		p.Status, p.Detail = "failed", strings.Join(states, "; ")
	}
	p.Version = short(digest, 16)
	if e.Approved != nil && e.Digest != nil {
		p.Date = e.Approved.At
		p.Via = map[string]string{"web": "Console", "draft": "Draft", "local": "Terminal"}[e.Approved.Via]
		if by := e.Approved.By; e.Approved.Via == "local" && by != nil && *by != c.sys.Device {
			p.Via = "Another machine"
		}
	}
	// The account counts assignments, including rollbacks. Kept versions
	// are deduplicated, pruned and may include local-only versions.
	if a := e.Cloud; e.Digest != nil && l.standing() == synced && l.confirmed(e) && a.Device == c.sys.Device &&
		a.Refused == "" && !a.Removed && a.Version != nil && *a.Version == digest && l.reported(key(name)) {
		p.Revision = a.Change
	}
	for _, k := range e.Versions {
		p.History = append(p.History, memory.SkillVersion{ID: short(k.Digest, 7), At: k.At, Current: e.Digest != nil && k.Digest == digest})
	}
	for _, f := range files {
		body := "Binary file"
		if utf8.Valid(f.data) && !slices.Contains(f.data, byte(0)) {
			body = string(f.data)
		}
		p.Files = append(p.Files, memory.SkillFile{Path: f.path, Text: body})
	}
	return p
}
