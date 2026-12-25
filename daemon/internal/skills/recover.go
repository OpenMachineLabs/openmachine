package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// A candidate is a skill recover found in the store that the lock does not hold: what would
// be entered, and om's links that name its folder.
type candidate struct {
	v     *version
	links []string
}

// scoped reports whether the skill's scope leaves it without links, so that none says nothing
// of whether it was in use: it is entered in use.
func (each candidate) scoped() bool {
	return each.v.source.Type == "promoted" && each.v.metadata[scopeKey] != ""
}

// recover is om skills recover: it enters again, one yes each, the skills whose folders and
// links a damaged or lost skills.lock left. It deletes no file and changes no link; a damaged
// lock is kept aside, and the new one takes its place once, after the last answer, so recover
// ends with a lock that can be read, or, where it cannot write, with skills.lock as it was.
// With a lock that can be read it only asks about the folders the lock does not hold.
func (c *command) recover() error {
	if err := c.writable(); err != nil {
		return err
	}
	l, state := readLock(c.lockFile())
	if state == lockNewer {
		return lockLater
	} else if state == lockDamaged {
		l = &lock{Format: format, Skills: map[string]*entry{}}
	}
	links := map[string][]string{}
	for _, s := range c.strays(l) {
		name := filepath.Base(s.folder)
		if !s.there {
			fmt.Fprintf(c.stdout, "%s points to a folder that is gone; it is left.\n", shown(c.tilde(s.path)))
		} else if s.folder == c.work(name) {
			links[name] = append(links[name], c.tilde(s.path))
		}
	}
	var found, chosen []candidate
	for _, name := range c.folders() {
		if l.Skills[key(name)] != nil {
			continue
		}
		v, refused := c.candidate(name)
		if refused != nil {
			fmt.Fprintf(c.stdout, "%s: %s It is left as it is.\n", shown(name), refused.text)
			continue
		}
		each := candidate{v: v, links: links[name]}
		if each.scoped() && len(each.links) > 0 {
			// Linked copies are normally shared. A stale link can look the same.
			v.source = source{Type: "dir", Path: c.work(name)}
		}
		found = append(found, each)
		c.describe(v, v.source.from(), nil)
		if v.source.Type != "promoted" && v.metadata[scopeKey] != "" {
			fmt.Fprintln(c.stdout, "  linked copy for every agent on this computer, ignoring its saved scope")
		} else if v.source.Type == "promoted" {
			// The folder may have lost the scope the skill had: the yes is to this one.
			fmt.Fprintf(c.stdout, "  for %s\n", memory.Audience(v.metadata[scopeKey]))
		}
		if len(each.links) > 0 {
			fmt.Fprintf(c.stdout, "  linked: %s\n", shown(strings.Join(each.links, ", ")))
		} else if each.scoped() {
			fmt.Fprintln(c.stdout, "  previous enabled state unknown. It is entered in use unless held for review.")
		} else {
			fmt.Fprintln(c.stdout, "  no link names it: it is entered off")
		}
		if !c.sys.Terminal {
			continue
		} else if c.ask("Enter it in skills.lock again?") {
			chosen = append(chosen, each)
		} else {
			fmt.Fprintln(c.stdout, "Left as it is.")
		}
	}
	if len(found) > 0 && !c.sys.Terminal {
		fmt.Fprintf(c.stdout, "None entered. A person answers for each: run %s skills recover in a terminal.\n", c.self)
	}

	release, err := exclusive(c.lockFile() + ".lck")
	if err != nil {
		return errUnwritable
	}
	defer release()
	l, state = readLock(c.lockFile())
	damaged := false
	switch state {
	case lockNewer:
		return lockLater
	case lockDamaged:
		l, damaged = &lock{Format: format, Skills: map[string]*entry{}}, true
	}
	remade := damaged || c.lost(l)
	if remade {
		// The new lock no longer knows what the account keeps, so for 7 days it prunes nothing.
		now := stamp(c.sys.Now())
		l.Recovered = &now
	}
	// What is entered is said once the lock that holds it is written: until then a failure
	// leaves skills.lock as it was, damaged too, for recover to be run again.
	var said []func()
	for _, each := range chosen {
		if l.Skills[key(each.v.name)] != nil {
			continue
		}
		e, err := c.enter(each)
		if err != nil {
			return err
		}
		if l.Team != "" {
			// A folder outside the lock has no record of which versions belong to the team.
			e.Cloud = &cloud{Refused: "joined_team"}
		}
		l.Skills[key(each.v.name)] = e
		v := each.v
		if e.Digest == nil {
			said = append(said, func() {
				fmt.Fprintf(c.stdout, "entered %s: version %s is held for review\n", v.name, short(v.digest, 7))
				c.waits(l)
			})
		} else {
			said = append(said, func() { fmt.Fprintf(c.stdout, "entered %s at version %s\n", v.name, short(v.digest, 7)) })
		}
	}
	if remade || len(chosen) > 0 {
		if damaged {
			// The damaged lock is kept beside the new one, which then takes its place whole.
			aside := c.lockFile() + ".damaged-" + c.sys.Now().UTC().Format("20060102T150405Z")
			for i, at := 2, aside; ; i++ {
				// A lock damaged again within the second keeps the one set aside before it.
				if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
					break
				}
				aside = at + "-" + strconv.Itoa(i)
			}
			// A lock that is no file, such as a folder, has no link: it is moved aside.
			if os.Link(c.lockFile(), aside) != nil && fsys.Rename(c.lockFile(), aside) != nil {
				return errUnwritable
			}
			said = slices.Insert(said, 0, func() {
				fmt.Fprintf(c.stdout, "The skills.lock that could not be read is kept as %s.\n", c.tilde(aside))
			})
		}
		if err := writeLock(c.lockFile(), l); err != nil {
			return errUnwritable
		}
	}
	for _, say := range said {
		say()
	}
	if len(found) == 0 && !remade {
		fmt.Fprintln(c.stdout, "Nothing to recover: skills.lock holds every skill here.")
	}
	return nil
}

// candidate reads the folder of the skill name as recover would enter it: at the kept
// version whose files the folder has unchanged, else at the folder's own content. Its source
// is that folder, or this machine's memory when its SKILL.md names the records it came from.
func (c *command) candidate(name string) (*version, *refusal) {
	files, err := readTree(c.work(name))
	var odd *irregular
	switch {
	case errors.As(err, &odd) && odd.link:
		return nil, treeLink(odd.name)
	case errors.As(err, &odd):
		return nil, notRegular(odd.name)
	case err != nil:
		return nil, &refusal{text: "It cannot be read: " + err.Error() + "."}
	}
	v, refused := check(name, files)
	if refused != nil {
		return nil, refused
	}
	// The folder may hold files beside its version's, which are no edit: of the kept versions
	// whose files it has unchanged, the one that accounts for most of it.
	others := c.versions(name)
	if own := v.digest; !slices.ContainsFunc(others, func(k kept) bool { return k.Digest == own }) {
		most := 0
		for _, k := range others {
			if held := c.version(name, k.Digest); held != nil && len(held.files) > most && !edited(c.work(name), held.files) {
				if checked, refused := check(name, held.files); refused == nil {
					v, most = checked, len(held.files)
				}
			}
		}
		if most == 0 { // the folder's own files are a new version
			if v, refused = fresh(name, files); refused != nil {
				return nil, refused
			}
		}
	}
	v.source = source{Type: "dir", Path: c.work(name)}
	if _, ok := v.metadata["openmachine-sources"]; ok {
		v.source = source{Type: "promoted"}
	}
	return v, nil
}

// enter makes the lock's entry of a skill recover found, approved on this machine now: off
// when no link names it though its scope has them, with its other kept versions recorded with no approval, so that a
// rollback to one with findings is held. One with findings is entered held for review, with
// its links recorded: agents already read it.
func (c *command) enter(each candidate) (*entry, error) {
	v, now := each.v, stamp(c.sys.Now())
	e := &entry{Source: v.source, Versions: []kept{}, Links: append([]string{}, each.links...), Off: len(each.links) == 0 && !each.scoped()}
	others := c.versions(v.name)
	if len(v.findings) > 0 {
		if err := c.stage(v.name, v.digest, v.files); err != nil {
			return nil, errUnwritable
		}
		e.Review = &review{Digest: v.digest, Flags: v.findings, At: now}
		e.Versions = append(e.Versions, others...)
		return e, nil
	}
	if err := c.keep(v.name, v.digest, v.files); err != nil {
		return nil, errUnwritable
	}
	e.Digest = &v.digest
	e.Approved = &approval{Via: "local", By: c.by(), At: now, Flags: []finding{}}
	e.Versions = append(e.Versions, kept{Digest: v.digest, At: now, Flags: &[]finding{}})
	e.Versions = append(e.Versions, slices.DeleteFunc(others, func(k kept) bool { return k.Digest == v.digest })...)
	return e, nil
}
