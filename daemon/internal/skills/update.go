package skills

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
)

// update is om skill update: each skill, or the one named, read again from its source, or
// for a skill edited here the edit kept as a version. What changed is shown against the
// version in use, and then it asks as add does.
func (c *command) update(name string, yes bool, versions []string) error {
	if err := c.writable(); err != nil {
		return err
	}
	l, err := c.current()
	if err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(l.Skills))
	for i, k := range names {
		names[i], _ = keyed(k)
	}
	if name != "" {
		if err := c.known(l, name); err != nil {
			return err
		}
		names = []string{name}
	}
	var proposals []*proposal
	failed := false
	for _, each := range names {
		p, err := c.proposeUpdate(l, each)
		switch {
		case err != nil && name != "":
			return err
		case err != nil && err.Error() == noUpdate(each).Error():
			// With no skill named, one that has no source to read is passed by.
			fmt.Fprintln(c.stdout, err)
		case err != nil:
			fmt.Fprintf(c.stderr, "om: %s: %v\n", each, err)
			failed = true
		case p == nil:
			fmt.Fprintf(c.stdout, "%s is up to date: version %s.\n", each, short(*l.Skills[key(each)].Digest, 7))
		default:
			proposals = append(proposals, p)
		}
	}
	again := c.self + " skill update"
	if name != "" {
		again += " " + name
	}
	if err := c.decide(l, proposals, yes, versions, again, name == ""); err != nil {
		return err
	} else if failed {
		return errSaid
	}
	return nil
}

// known reports a name the lock does not hold: a folder not entered, or no skill at all.
func (c *command) known(l *lock, name string) error {
	if l.Skills[key(name)] != nil {
		return nil
	} else if _, err := os.Lstat(c.work(name)); named(name) && err == nil {
		return notEntered(name, c.self)
	}
	return &refusal{name: name, text: "No skill named " + shown(name) + " is on this machine."}
}

// proposeUpdate decides what update means for the skill name: its edit kept as a version,
// the version its source now gives, or nil when that is the one in use.
func (c *command) proposeUpdate(l *lock, name string) (*proposal, error) {
	e := l.Skills[key(name)]
	if e.Digest == nil && e.Review == nil {
		return nil, notHereYet(name)
	}
	p := &proposal{name: name, was: decided(e), flags: []finding{}}
	if e.Digest != nil {
		if p.base = c.version(name, *e.Digest); p.base != nil {
			p.before = []finding{}
			if e.Approved != nil {
				p.before = append(p.before, e.Approved.Flags...)
			}
		}
	}
	if e.Digest != nil && c.altered(name, *e.Digest) {
		files, err := readTree(c.work(name))
		var odd *irregular
		if errors.As(err, &odd) && odd.link {
			return nil, treeLink(odd.name)
		} else if errors.As(err, &odd) {
			return nil, notRegular(odd.name)
		} else if err != nil {
			return nil, err
		}
		v, refused := fresh(name, files)
		if refused != nil {
			return nil, refused
		}
		v.source = e.Source
		p.v, p.inPlace, p.heading = v, true, "the copy edited on this machine"
	} else {
		v, err := c.reread(name, e.Source)
		if err != nil {
			return nil, err
		} else if e.Digest != nil && v.digest == *e.Digest {
			return nil, c.checked(name)
		}
		from := v.source
		p.v, p.source, p.heading, p.fresh = v, &from, from.from(), true
		if from.Commit != "" {
			p.commit = &from.Commit
		}
	}
	if !p.v.fits(p.base) {
		return nil, recordTooLarge
	}
	p.review = len(p.v.findings) > 0
	if to := p.v.metadata[scopeKey]; e.Source.Type == "promoted" && e.Scope == "" && strings.HasPrefix(to, "group:") && to != c.scope(name, e) {
		if err := c.groupMembers(p, to); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// checked records that the source of the skill name was read and gives the version in use.
func (c *command) checked(name string) error {
	_, err := c.commit(func(l *lock) error {
		if e := l.Skills[key(name)]; e != nil {
			e.Upstream = &upstream{CheckedAt: stamp(c.sys.Now())}
		}
		return nil
	})
	return err
}

// reread reads the skill name again from where it came: its repository at the same ref and
// folder, its link, or the same path on this machine. A skill with none of these to read is
// refused.
func (c *command) reread(name string, from source) (*version, error) {
	none := noUpdate(name)
	var r *request
	switch from.Type {
	case "git":
		r = &request{given: from.URL, kind: "git", repository: from.URL, ref: from.Ref, folder: from.Path}
		if commitForm.MatchString(from.Ref) {
			r.ref, r.commit = "", from.Ref
		}
	case "url":
		r = &request{given: from.URL, kind: "url", link: from.URL}
	case "dir", "file", "archive":
		if info, err := os.Stat(from.Path); err != nil || info.IsDir() != (from.Type == "dir") {
			return nil, none
		}
		r = &request{given: from.Path, kind: from.Type, local: from.Path}
	default:
		return nil, none
	}
	h, err := c.gather(r, []string{name})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(h.found, func(f found) bool { return f.name == name })
	if i < 0 {
		return nil, &refusal{name: name, text: "The source of " + name + " no longer holds a skill of that name. Remove it, then add it from its new source."}
	} else if h.found[i].refusal != nil {
		return nil, h.found[i].refusal
	}
	return h.found[i].version, nil
}

var prefixForm = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// pick returns the one of digests whose ID starts with prefix, 7 characters or more.
func pick(name, prefix string, digests []string) (string, error) {
	if !prefixForm.MatchString(prefix) {
		return "", &refusal{text: "Give the version by the first 7 characters of its ID, or more."}
	}
	var matches []string
	for _, digest := range digests {
		if strings.HasPrefix(id(digest), prefix) && !slices.Contains(matches, digest) {
			matches = append(matches, digest)
		}
	}
	switch len(matches) {
	case 0:
		return "", &refusal{name: name, text: "No version " + prefix + " of " + name + " is kept on this machine."}
	case 1:
		return matches[0], nil
	}
	return "", &refusal{name: name, text: "More than one version of " + name + " starts with " + prefix + "; give more of its ID."}
}

// rollback is om skill rollback: an earlier version kept here put in use again, the one
// before by default. --to the version in use only restores a copy edited here, and drops a
// version of this machine's that waits for review. Over an edited copy no other version is
// put: the edit is kept or dropped first.
func (c *command) rollback(name, to, current string, yes bool) error {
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
	none := &refusal{name: name, text: name + " has no earlier version on this machine."}
	if e.Digest == nil && e.Review == nil {
		return notHereYet(name)
	} else if e.Digest == nil {
		return none
	}
	var target *kept
	if to == "" {
		i := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest != *e.Digest })
		if i < 0 {
			return none
		}
		target = &e.Versions[i]
	} else {
		digests := []string{*e.Digest}
		for _, k := range e.Versions {
			digests = append(digests, k.Digest)
		}
		digest, err := pick(name, to, digests)
		if err != nil {
			return err
		}
		target = &kept{Digest: digest}
		if i := slices.IndexFunc(e.Versions, func(k kept) bool { return k.Digest == digest }); i >= 0 {
			target = &e.Versions[i]
		}
	}
	inUse := target.Digest == *e.Digest
	changed := c.altered(name, *e.Digest)
	if changed && !inUse {
		return editedHere(name, c.self, short(*e.Digest, 7))
	}
	kept := c.version(name, target.Digest)
	if kept == nil {
		return &refusal{name: name, text: "The files of version " + short(target.Digest, 7) + " of " + name + " are gone from this machine."}
	}
	v, refused := check(name, kept.files)
	if refused != nil {
		return refused
	}
	v.source = e.Source
	v.source.Commit = ""
	if target.Commit != nil {
		v.source.Commit = *target.Commit
	}
	again := fmt.Sprintf("%s skill rollback %s --yes --to %s", c.self, name, short(v.digest, 7))
	// Another session can narrow a skill between preview and confirmation.
	// A rollback to the same bytes could now widen its audience.
	if e.Source.Type == "promoted" {
		from := id(*e.Digest)
		if e.Scope != "" {
			from = e.confirmation(name, v.digest)
		}
		again += " --from " + short(from, 16)
		if yes && to != "" && (!versionForm.MatchString(current) || !strings.HasPrefix(from, current)) {
			return &refusal{name: name, text: "preview the current version of " + name + " without --yes and confirm it again"}
		}
	} else if current != "" {
		return errUsage
	}
	if inUse {
		if !changed && e.Review == nil {
			fmt.Fprintf(c.stdout, "%s is at version %s, and was not edited.\n", name, short(v.digest, 7))
			return nil
		}
		c.describe(v, v.source.from(), nil)
		if !c.agreed(yes && to != "", "Put "+name+" back as version "+short(v.digest, 7)+" has it?", "Not rolled back", again) {
			return nil
		}
		was := decided(e)
		report, err := c.commit(func(l *lock) error {
			now, err := c.still(l, &proposal{name: name, was: was})
			if err != nil {
				return err
			}
			if now.Review != nil {
				// The version that waited is dropped: nothing asks the account to review it.
				dropped := now.Review.Digest
				l.Proposals = slices.DeleteFunc(l.Proposals, func(p pending) bool { return p.Key == key(name) && p.Digest == dropped })
			}
			now.Review = nil
			c.after = append(c.after, func() error { return replaceTree(c.work(name), v.files) })
			return nil
		})
		if err != nil {
			return err
		}
		c.outcome("restored", name, report)
		return c.said(c.complain(report))
	}
	// A version whose recorded findings cover those found now needs no review.
	recorded := []finding{}
	if target.Flags != nil {
		recorded = *target.Flags
	}
	from := v.source
	p := &proposal{name: name, v: v, was: decided(e), source: &from, commit: target.Commit, flags: recorded, review: !covers(recorded, v.findings)}
	c.describe(v, from.from(), recorded)
	if err := c.scopeChange(p, e, yes && to != "", false); err != nil {
		return err
	}
	again += p.memberFlag(false)
	if p.review {
		if err := c.hold(p); err != nil {
			return err
		}
		c.waits(l)
		return nil
	}
	if !c.agreed(yes && to != "", "Roll "+name+" back to this version?", "Not rolled back", again) {
		return nil
	}
	report, err := c.install(p)
	if err != nil {
		return err
	}
	c.outcome("rolled back", name, report)
	return c.said(c.complain(report))
}

// agreed reports whether the person said yes to what a command is about to do: on a
// terminal by answering question, unless the command line already says yes; off one only by
// a command line that says all of it, bound. Without a yes it prints that nothing was done,
// and off a terminal the command to run after the person's yes.
func (c *command) agreed(bound bool, question, not, again string) bool {
	switch {
	case bound, c.sys.Terminal && c.ask(question):
		return true
	case c.sys.Terminal:
		fmt.Fprintln(c.stdout, not+".")
	default:
		fmt.Fprintf(c.stdout, "%s. Show the person the lines above; after their yes:\n  %s\n", not, again)
	}
	return false
}

// said is errSaid when a command already printed that part of it failed.
func (c *command) said(failed bool) error {
	if failed {
		return errSaid
	}
	return nil
}
