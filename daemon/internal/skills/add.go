package skills

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// add is om skills add: it reads the skills SOURCE names, checks each, shows it, and puts
// it in use on the person's yes, or holds it for review when it has findings.
func (c *command) add(given string, names []string, all, yes bool, versions []string) error {
	if err := c.writable(); err != nil {
		return err
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	r, err := parse(given)
	if err != nil {
		return err
	}
	h, err := c.gather(r, names)
	if err != nil {
		return err
	}
	if h.plugin {
		fmt.Fprintln(c.stdout, "This is a plugin: only its skills are taken, not its hooks, commands or MCP servers.")
	}
	chosen, err := c.choose(h, r.given, names, all)
	if err != nil || chosen == nil {
		return err
	}
	var proposals []*proposal
	for _, v := range chosen {
		p, err := c.proposeAdd(l, v)
		if err != nil {
			return err
		} else if p == nil {
			fmt.Fprintf(c.stdout, "%s version %s is already added.\n", v.name, short(v.digest, 16))
			continue
		}
		proposals = append(proposals, p)
	}
	again := c.self + " skills add " + word(r.given)
	for _, name := range names {
		again += " --skill " + word(name)
	}
	if all {
		again += " --all"
	}
	return c.decide(l, proposals, yes, versions, again, all || len(names) > 0)
}

// choose returns the skills of h to add: the one it holds, those named, or with all every
// one that can be. Several with none named are listed, and nil returned: none is installed.
func (c *command) choose(h *haul, given string, names []string, all bool) ([]*version, error) {
	var fine []*version
	var refused []found
	for _, f := range h.found {
		if f.refusal == nil {
			fine = append(fine, f.version)
		} else {
			refused = append(refused, f)
		}
	}
	listRefused := func() {
		for _, f := range refused {
			fmt.Fprintf(c.stdout, "  cannot be added: %s: %s\n", shown(cmpName(f)), f.refusal.text)
		}
	}
	switch {
	case len(names) > 0:
		var chosen []*version
		for _, name := range names {
			i := slices.IndexFunc(h.found, func(f found) bool { return f.name == name })
			if i < 0 {
				return nil, &refusal{name: name, text: "No skill named " + shown(name) + " in " + h.source.from() + "."}
			} else if h.found[i].refusal != nil {
				return nil, h.found[i].refusal
			}
			chosen = append(chosen, h.found[i].version)
		}
		return chosen, nil
	case len(h.found) == 1 && len(refused) == 1:
		return nil, refused[0].refusal
	case len(h.found) == 1:
		return fine, nil
	case len(fine) == 0:
		fmt.Fprintf(c.stdout, "No skill in %s can be added:\n", h.source.from())
		listRefused()
		return nil, errSaid
	case all:
		listRefused()
		return fine, nil
	}
	fmt.Fprintf(c.stdout, "%s in %s. None installed; name the ones to add:\n", plural(len(fine), "skill"), h.source.from())
	line := " "
	for _, v := range fine {
		if len(line)+len(v.name) > 76 {
			fmt.Fprintln(c.stdout, line)
			line = " "
		}
		line += " " + v.name + " "
	}
	fmt.Fprintln(c.stdout, strings.TrimRight(line, " "))
	listRefused()
	example := c.self + " skills add " + word(given)
	for _, v := range fine[:min(2, len(fine))] {
		example += " --skill " + v.name
	}
	fmt.Fprintf(c.stdout, "  %s      or --all\n", example)
	return nil, nil
}

// cmpName is what a refused skill is listed as: its name, or its folder in the source.
func cmpName(f found) string {
	if f.name != "" {
		return f.name
	} else if f.dir != "" {
		return f.dir
	}
	return "the skill at the top"
}

// proposeAdd decides what adding v means for the skill of its name: nil when that version
// is in use already, an update when the skill came from the same source, and a refusal when
// the name is another source's or a folder the lock does not hold.
func (c *command) proposeAdd(l *lock, v *version) (*proposal, error) {
	e := l.Skills[key(v.name)]
	from := v.source
	p := &proposal{name: v.name, v: v, was: decided(e), source: &from, flags: []finding{}, heading: v.source.from(), review: len(v.findings) > 0, fresh: true}
	if from.Commit != "" {
		p.commit = &from.Commit
	}
	switch _, err := os.Lstat(c.work(v.name)); {
	case e == nil && err == nil:
		return nil, notEntered(v.name, c.self)
	case e == nil:
		return p, nil
	case e.Digest != nil && *e.Digest == v.digest:
		return nil, nil
	case e.Digest == nil && e.Review == nil && e.Cloud != nil && e.Cloud.Version != nil && *e.Cloud.Version == v.digest:
		// The account's version, not here yet, given from a folder or a file: it installs as
		// that entry, whose source stays the account's.
		p.source = nil
		return p, nil
	case !e.Source.same(v.source):
		return nil, nameTaken(v.name, shown(e.Source.label()))
	case e.Digest == nil:
		return p, nil
	}
	// The same skill from the same source at another version: shown and installed as update would.
	if c.altered(v.name, *e.Digest) {
		return nil, editedHere(v.name, c.self, short(*e.Digest, 7))
	} else if p.base = c.version(v.name, *e.Digest); p.base != nil {
		if !v.fits(p.base) {
			return nil, recordTooLarge
		}
		p.before = []finding{}
		if e.Approved != nil {
			p.before = append(p.before, e.Approved.Flags...)
		}
	}
	return p, nil
}
