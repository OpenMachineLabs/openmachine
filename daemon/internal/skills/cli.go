// Package skills is om skills on one computer: it imports an Agent Skill from a file, a
// folder, an archive or a link, checks it, keeps it and its earlier versions in the
// person's own folder, and links it where agents read skills. It reaches no other
// computer but the source a person names.
package skills

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const usage = `usage: om skills add SOURCE [--skill NAME]... [--yes]     a file, folder, archive or link
       om skills list
       om skills show NAME
       om skills update [NAME] [--yes]
       om skills versions NAME
       om skills rollback NAME [--to DIGEST] [--yes]
       om skills remove NAME [--yes]
       om skills disable NAME
       om skills enable NAME
       om skills sync [--status]`

// errUsage is a command line om skills does not have; errSaid, a failure it already printed.
var errUsage, errSaid = errors.New("usage"), errors.New("said")

// A command is one run of om skills.
type command struct {
	self string // how om was started, as one shell word
	paths
	in             *bufio.Reader
	stdout, stderr io.Writer
	terminal       bool      // a person is at standard input and output, and can be asked
	lock           *lockFile // as this command last read it
}

// Main runs om skills on the store in home, and returns its exit status: 0; 1 with one line
// on stderr for what it did not do; 2 with the usage for a command line it does not have.
// self is the name om was started by. terminal says that a person is there to confirm a
// change; without one, a change needs --yes, which an agent passes on from them.
func Main(self, home string, args []string, stdin io.Reader, stdout, stderr io.Writer, terminal bool) int {
	c := &command{self: word(self), paths: place(home), in: bufio.NewReader(stdin), stdout: stdout, stderr: stderr, terminal: terminal}
	switch err := c.run(args); {
	case err == nil:
		return 0
	case err == errSaid:
		return 1
	case err == errUsage:
		fmt.Fprintln(stderr, usage)
		return 2
	default:
		fmt.Fprintf(stderr, "om: %v\n", err)
		return 1
	}
}

// many is a flag given any number of times.
type many []string

func (m *many) String() string         { return strings.Join(*m, ",") }
func (m *many) Set(value string) error { *m = append(*m, value); return nil }

func (c *command) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var picked many
	flags.Var(&picked, "skill", "")
	yes, status, to := flags.Bool("yes", false, ""), flags.Bool("status", false, ""), flags.String("to", "", "")
	// Flags and words may come in any order.
	var words []string
	for rest := args[1:]; ; {
		if flags.Parse(rest) != nil {
			return errUsage
		}
		if flags.NArg() == 0 {
			break
		}
		words, rest = append(words, flags.Arg(0)), flags.Args()[1:]
	}
	// has reports whether the command line holds n words, or at least -n, and no flag but these.
	has := func(n int, allowed ...string) bool {
		ok := len(words) == n || n < 0 && len(words) >= -n
		flags.Visit(func(f *flag.Flag) { ok = ok && slices.Contains(allowed, f.Name) })
		return ok
	}
	switch command := args[0]; {
	case command == "add" && has(-1, "skill", "yes"):
		return c.add(words, picked, *yes)
	case command == "list" && has(0):
		return c.list()
	case command == "show" && has(1):
		return c.show(words[0])
	case command == "update" && (has(0, "yes") || has(1, "yes")):
		return c.update(words, *yes)
	case command == "versions" && has(1):
		return c.versions(words[0])
	case command == "rollback" && has(1, "to", "yes"):
		return c.rollback(words[0], *to, *yes)
	case command == "remove" && has(1, "yes"):
		return c.remove(words[0], *yes)
	case (command == "disable" || command == "enable") && has(1):
		return c.enable(words[0], command == "enable")
	case command == "sync" && has(0, "status"):
		return c.sync(*status)
	}
	return errUsage
}

// damaged is the refusal of every command while the lock cannot be read: nothing was
// changed, these links name the store, and this starts again.
func (c *command) damaged(err error) error {
	var links []string
	for _, folder := range c.folders() {
		entries, _ := os.ReadDir(folder)
		for _, e := range entries {
			link := filepath.Join(folder, e.Name())
			if to, err := os.Readlink(link); err == nil && strings.HasPrefix(to, c.store+string(filepath.Separator)) {
				links = append(links, link)
			}
		}
	}
	if links == nil {
		links = []string{"none"}
	}
	return fmt.Errorf("skills.lock cannot be read: %v. Nothing changed. Links found: %s. To start again, move %s and %s aside, then run %s skills add on each skill's folder in the folder you moved",
		err, strings.Join(links, ", "), c.lockPath, c.store, c.self)
}

// changing runs change with skills.lock.lck held, on the lock as it reads then, and writes
// the lock when change changed it.
func (c *command) changing(wait time.Duration, change func() error) error {
	release, err := c.hold(wait)
	if err != nil {
		return err
	}
	defer release()
	if c.lock, err = c.readLock(); err != nil {
		return c.damaged(err)
	} else if err := c.writable(); err != nil {
		return err
	}
	before := c.lock.text()
	err = change()
	if !bytes.Equal(before, c.lock.text()) {
		if failed := c.writeLock(c.lock); err == nil {
			err = failed
		}
	}
	return err
}

// begin reads the lock and, where this command may write, brings what it records up to
// date: every skill's links, a newer commit at each Git source, looked for once a day, and
// what was staged a day ago gone. A command that changes skills waits for another's; one
// that only reads goes on with what it read when it cannot write, as in a Read only session.
func (c *command) begin(changes bool) (err error) {
	if c.lock, err = c.readLock(); err != nil {
		// A command in the middle of its first change may be what was read: read again after it.
		if release, held := c.hold(lockWait); held == nil {
			c.lock, err = c.readLock()
			release()
		}
		if err != nil {
			return c.damaged(err)
		}
	}
	wait := lockWait
	if !changes {
		wait = 0
	}
	release, err := c.hold(wait)
	if err == nil {
		release()
		found := c.look() // with the lock free: a source may take its time
		err = c.changing(wait, func() error {
			for key, n := range found {
				if e := c.lock.Skills[key]; e != nil && e.Source.Type == "git" {
					if e.Newer = n; n.Commit == e.Source.Commit {
						n.Commit = ""
					}
				}
			}
			for key, e := range c.lock.Skills {
				c.link(strings.TrimPrefix(key, e.Scope+"/"), e)
			}
			c.sweep()
			return nil
		})
	}
	if err != nil && !changes && c.lock != nil {
		return nil
	}
	return err
}

// look asks each Git source that was not asked in a day for its commit now: over https
// only, with no credential and none of the person's Git configuration.
func (c *command) look() map[string]*newer {
	found, asked := map[string]*newer{}, map[string]map[string]string{}
	for key, e := range c.lock.Skills {
		if e.Source.Type != "git" || !strings.HasPrefix(e.Source.URL, "https://") {
			continue
		} else if e.Newer != nil {
			if at, err := time.Parse(timeForm, e.Newer.CheckedAt); err == nil && time.Since(at) < 24*time.Hour {
				continue
			}
		}
		repo := e.Source.URL
		if asked[repo] == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			asked[repo], _ = c.lsRemote(ctx, false, repo)
			cancel()
		}
		n := &newer{CheckedAt: stamp(nil)}
		if e.Newer != nil {
			n.Commit = e.Newer.Commit
		}
		if len(asked[repo]) > 0 {
			n.Commit = head(asked[repo], e.Source.Ref)
		}
		found[key] = n
	}
	return found
}

// confirm asks the person at the terminal, and otherwise takes the yes an agent passes on.
// It returns how the change was approved.
func (c *command) confirm(question string, yes bool) (via string, err error) {
	switch {
	case c.terminal:
		fmt.Fprintf(c.stdout, "%s [y/N] ", question)
		line, _ := c.in.ReadString('\n')
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			return "", errors.New("nothing changed")
		}
		return "terminal", nil
	case yes:
		return "agent", nil
	}
	return "", errors.New("run again with --yes once the person says yes")
}

// report prints what a person has to see about a change that was made, and fails with it.
func (c *command) report(problems []string) error {
	for _, problem := range problems {
		fmt.Fprintf(c.stderr, "om: %s\n", problem)
	}
	if len(problems) > 0 {
		return errSaid
	}
	return nil
}

// each runs one for every name, and goes on after one fails when there are several.
func (c *command) each(names []string, one func(i int) error) error {
	failed := false
	for i := range names {
		switch err := one(i); {
		case err != nil && len(names) == 1:
			return err
		case err != nil:
			if failed = true; err != errSaid {
				fmt.Fprintf(c.stderr, "om: %v\n", err)
			}
		}
	}
	if failed {
		return errSaid
	}
	return nil
}

// A skill is one found in a source, read and checked.
type skill struct {
	root        string // its folder in the source
	tree        *tree
	name        string // its name; its folder's, or the source's, while its SKILL.md gives none
	description string
	found       []finding
}

func (s *skill) at(level int) []string {
	var lines []string
	for _, f := range s.found {
		if f.level == level {
			lines = append(lines, f.String())
		}
	}
	return lines
}

// unfit is why the skill is not installed by a yes here: a refusal, or findings that need
// the person's approval on their own device.
func (s *skill) unfit() error {
	if refused := s.at(toRefuse); len(refused) > 0 {
		return fmt.Errorf("%s cannot be installed: %s", s.name, refused[0])
	} else if flagged := s.at(toFlag); len(flagged) > 0 {
		return fmt.Errorf("%s needs your approval on your own device: %s", s.name, strings.Join(flagged, "; "))
	}
	return nil
}

func (c *command) checked(got *fetched, root string) *skill {
	s := &skill{root: root, tree: got.read(root)}
	if s.name, s.description, s.found = check(s.tree); s.name == "" {
		if s.name = oneLine(s.tree.folder); s.name == "" {
			s.name = got.label
		}
	}
	return s
}

// choose finds the skills of a source and returns those to add: the one a link named,
// the only one there is, or those picked by name. Several with none picked are listed.
func (c *command) choose(got *fetched, picked []string) ([]*skill, error) {
	if got.only != nil {
		return []*skill{c.checked(got, *got.only)}, nil
	}
	roots, plugin, err := got.roots()
	if err == nil && len(roots) == 0 {
		err = errors.New("there is no SKILL.md in it; it may not be a skill")
	}
	if err != nil {
		return nil, fmt.Errorf("%s is not a skill: %v", got.label, err)
	}
	if plugin {
		fmt.Fprintln(c.stdout, "this is a plugin: only its skills are imported, not its hooks, MCP servers or commands")
	}
	var all, chosen []*skill
	for _, root := range roots {
		all = append(all, c.checked(got, root))
	}
	for _, name := range picked {
		named := slices.DeleteFunc(slices.Clone(all), func(s *skill) bool { return s.name != name && s.tree.folder != name })
		if len(named) == 0 {
			return nil, fmt.Errorf("%s has no skill named %s", got.label, oneLine(name))
		} else if len(named) > 1 {
			return nil, fmt.Errorf("%s has %d skills named %s: give a link to the folder of one", got.label, len(named), oneLine(name))
		} else if !slices.Contains(chosen, named[0]) {
			chosen = append(chosen, named[0])
		}
	}
	if len(picked) == 0 && len(all) > 1 {
		for _, s := range all {
			about := s.description
			if refused := s.at(toRefuse); len(refused) > 0 {
				about = "cannot be installed: " + refused[0]
			}
			fmt.Fprintf(c.stdout, "%s\t%s\n", s.name, oneLine(about))
		}
		return nil, fmt.Errorf("%s holds %d skills: name each one to add with --skill NAME", got.label, len(all))
	} else if len(picked) == 0 {
		chosen = all
	}
	return chosen, nil
}

// describe prints what a person confirms: the skill, where it is from, its files and what
// the checks found.
func (c *command) describe(s *skill, label string) {
	fmt.Fprintf(c.stdout, "%s from %s\n", s.name, label)
	if s.description != "" {
		fmt.Fprintf(c.stdout, "  %s\n", oneLine(s.description))
	}
	c.contents(s)
}

func (c *command) contents(s *skill) {
	others, total, scripts, line := 0, 0, 0, ""
	for _, f := range s.tree.files {
		if f.path == "SKILL.md" {
			line = "SKILL.md " + size(len(f.data)) + ", "
		} else {
			others, total = others+1, total+len(f.data)
		}
		if script(f) {
			scripts++
		}
	}
	if others > 0 {
		line += fmt.Sprintf("%s %s, ", count(others, "more file"), size(total))
	}
	fmt.Fprintf(c.stdout, "  %s%s\n", line, map[bool]string{true: "no scripts", false: count(scripts, "script")}[scripts == 0])
	refused, flagged := s.at(toRefuse), s.at(toFlag)
	format, rules := "format ok", "nothing flagged"
	if len(refused) > 0 {
		format = strconv.Itoa(len(refused)) + " refused"
	}
	if len(flagged) > 0 {
		rules = strconv.Itoa(len(flagged)) + " flagged"
	}
	fmt.Fprintf(c.stdout, "  checks: %s, %s (checks catch obvious problems only)\n", format, rules)
	for _, line := range append(refused, flagged...) {
		fmt.Fprintf(c.stdout, "    %s\n", line)
	}
}

// taken says how a name stands in the lock for a skill of this digest from this source:
// installed already, free, or held, which is the error.
func (c *command) taken(name, digest string, from source) (installed bool, err error) {
	e := c.lock.Skills[personal+"/"+name]
	same := e != nil && e.Source.Type == from.Type && e.Source.URL == from.URL && e.Source.Ref == from.Ref && e.Source.Path == from.Path
	switch {
	case e == nil:
		return false, nil
	case e.Digest == digest:
		return true, nil
	case same:
		return false, fmt.Errorf("%s is already installed from this source: use %s skills update %s", name, c.self, name)
	}
	return false, fmt.Errorf("%s is already installed from %s: remove it first", name, origin(e.Source))
}

// origin is a source as a list names it.
func origin(s source) string {
	switch {
	case s.Type == "git" && s.Path != "":
		return brief(s.URL) + " (" + s.Path + ")"
	case s.Type == "git":
		return brief(s.URL)
	case s.URL != "":
		return s.URL
	}
	return s.Path
}

// approved is the person's yes, now, to a new version of e.
func approved(via string, e *entry) approval {
	by := "uid " + strconv.Itoa(os.Getuid())
	if u, err := user.LookupId(strconv.Itoa(os.Getuid())); err == nil && u.Username != "" {
		by = u.Username
	}
	return approval{By: by, At: stamp(e), Via: via, Checks: checks, Flags: []string{}}
}

// add is om skills add: recognize, fetch, find, check, confirm, store, link.
func (c *command) add(words, picked []string, yes bool) error {
	if err := c.begin(true); err != nil {
		return err
	}
	got, err := c.fetch(words)
	if err != nil {
		return err
	}
	defer got.done()
	chosen, err := c.choose(got, picked)
	if err != nil {
		return err
	}
	return c.each(make([]string, len(chosen)), func(i int) error {
		s, from, label := chosen[i], got.from, got.label
		switch from.Type {
		case "git":
			if from.Path = s.root; s.root != "" {
				label += " (" + s.root + ")"
			}
		case "dir":
			from.Path = filepath.Join(from.Path, filepath.FromSlash(s.root))
		}
		c.describe(s, label)
		if err := s.unfit(); err != nil {
			return err
		}
		digest, key := s.tree.digest(), personal+"/"+s.name
		installed, err := c.taken(s.name, digest, from)
		if err != nil {
			return err
		}
		var problems []string
		if !installed {
			via, err := c.confirm("Install it for every agent on this computer?", yes)
			if err != nil {
				return err
			}
			err = c.changing(lockWait, func() (err error) {
				if installed, err = c.taken(s.name, digest, from); installed || err != nil {
					return err
				} else if err := c.install(c.lock, s.name, s.tree, from, approved(via, nil)); err != nil {
					return err
				}
				problems = c.link(s.name, c.lock.Skills[key])
				return nil
			})
			if err != nil {
				return err
			}
		}
		if installed {
			fmt.Fprintf(c.stdout, "%s is already installed\n", s.name)
			return nil
		}
		fmt.Fprintf(c.stdout, "installed %s\n", s.name)
		return c.report(problems)
	})
}

// installed is the lock's entry for a name.
func (c *command) installed(name string) (*entry, error) {
	if e := c.lock.Skills[personal+"/"+name]; e != nil {
		return e, nil
	}
	return nil, fmt.Errorf("%s is not installed", oneLine(name))
}

func (c *command) names() []string {
	names := each(slices.Collect(maps.Keys(c.lock.Skills)), func(key string) string { return key[strings.Index(key, "/")+1:] })
	slices.Sort(names)
	return names
}

// conflicts are the paths in the agents' folders where an active skill's link belongs and
// something not om's is.
func (c *command) conflicts(name string, e *entry) (paths []string) {
	for _, folder := range c.folders() {
		if link := filepath.Join(folder, name); e.Status == "active" && at(link, c.dir(e.Scope, name)) == theirs {
			paths = append(paths, link)
		}
	}
	return paths
}

// list is om skills list: a line for each skill, and what there is to do about it.
func (c *command) list() error {
	if err := c.begin(false); err != nil {
		return err
	}
	for _, name := range c.names() {
		e := c.lock.Skills[personal+"/"+name]
		line := []string{name, e.Status, oneLine(origin(e.Source))}
		if e.Newer != nil && e.Newer.Commit != "" {
			line = append(line, "newer version")
		}
		for _, path := range c.conflicts(name, e) {
			line = append(line, "conflict "+path)
		}
		fmt.Fprintln(c.stdout, strings.Join(line, "\t"))
	}
	return nil
}

// show is om skills show: the skill's text, then what the lock holds of it.
func (c *command) show(name string) error {
	if err := c.begin(false); err != nil {
		return err
	}
	e, err := c.installed(name)
	if err != nil {
		return err
	}
	text, err := os.ReadFile(filepath.Join(c.dir(e.Scope, name), "SKILL.md"))
	if err != nil {
		return fmt.Errorf("cannot read %s: %s", filepath.Join(c.dir(e.Scope, name), "SKILL.md"), reason(err))
	}
	fmt.Fprintf(c.stdout, "%s\n\n", strings.TrimRight(printable(string(text)), "\n"))
	from := origin(e.Source)
	if e.Source.Commit != "" {
		from += " @ " + e.Source.Commit
	}
	if e.Source.Download != "" {
		from += " " + e.Source.Download
	}
	found := "nothing flagged"
	if len(e.Approved.Flags) > 0 {
		found = strings.Join(e.Approved.Flags, "; ")
	}
	fmt.Fprintf(c.stdout, "status\t%s\nsource\t%s\t%s\ndigest\t%s\napproved\t%s\t%s\t%s\tchecks %d\t%s\n",
		e.Status, e.Source.Type, oneLine(from), e.Digest, oneLine(e.Approved.By), e.Approved.At, e.Approved.Via, e.Approved.Checks, oneLine(found))
	for _, v := range e.Versions {
		fmt.Fprintf(c.stdout, "version\t%s\t%s\t%s\n", short(v.Digest), v.At, v.Commit)
	}
	for _, link := range e.Links {
		fmt.Fprintf(c.stdout, "link\t%s\n", link)
	}
	for _, path := range c.conflicts(name, e) {
		fmt.Fprintf(c.stdout, "conflict\t%s\n", path)
	}
	return nil
}

// versions is om skills versions: the one in use and those kept, newest first.
func (c *command) versions(name string) error {
	if err := c.begin(false); err != nil {
		return err
	}
	e, err := c.installed(name)
	if err != nil {
		return err
	}
	all := append([]version{{e.Digest, e.Approved.At, e.Source.Commit, e.Approved}}, e.Versions...)
	slices.SortStableFunc(all, func(a, b version) int { return strings.Compare(b.At, a.At) })
	for _, v := range all {
		line := []string{short(v.Digest), v.At, v.Commit}
		if v.Digest == e.Digest {
			line = append(line, "in use")
		}
		fmt.Fprintln(c.stdout, strings.Join(line, "\t"))
	}
	return nil
}

// update is om skills update: the recorded source fetched again, what changed shown, and
// the person's yes before the new version is in use. With no name, each skill whose
// source has a newer commit.
func (c *command) update(names []string, yes bool) error {
	if err := c.begin(true); err != nil {
		return err
	}
	if len(names) == 0 {
		for _, name := range c.names() {
			if e := c.lock.Skills[personal+"/"+name]; e.Newer != nil && e.Newer.Commit != "" {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			fmt.Fprintln(c.stdout, "no skill has a newer version")
		}
	}
	return c.each(names, func(i int) error {
		name, key := names[i], personal+"/"+names[i]
		e, err := c.installed(name)
		if err != nil {
			return err
		}
		was := *e
		var got *fetched
		if was.Source.Type == "git" {
			got, err = c.clone(was.Source.URL, was.Source.Ref, was.Source.Path)
		} else if got, err = c.fetch([]string{was.Source.URL + was.Source.Path}); err == nil && got.from.Type != was.Source.Type {
			got.done()
			err = fmt.Errorf("%s is no longer what %s was added from", oneLine(origin(was.Source)), name)
		}
		if err != nil {
			return err
		}
		defer got.done()
		// The skill is where it was in a repository or a folder, and the one of its name in an archive.
		roots := []string{was.Source.Path}
		if was.Source.Type == "dir" {
			roots = []string{""}
		} else if was.Source.Type != "git" {
			roots, _, _ = got.roots()
		}
		var s *skill
		for _, root := range roots {
			if found := c.checked(got, root); found.name == name || len(roots) == 1 && s == nil {
				s = found
			}
		}
		from := got.from
		if from.Path = was.Source.Path; s == nil || s.name != name && s.at(toRefuse) == nil {
			return fmt.Errorf("%s no longer holds a skill named %s", oneLine(origin(was.Source)), name)
		}
		s.name = name
		digest, changed := s.tree.digest(), false
		if digest != was.Digest {
			label := got.label
			if from.Type == "git" && from.Path != "" {
				label += " (" + from.Path + ")"
			}
			fmt.Fprintf(c.stdout, "%s from %s\n", name, label)
			c.difference(readDir(c.dir(was.Scope, name), name), s.tree)
			c.contents(s)
			if err := s.unfit(); err != nil {
				return err
			}
		}
		via := was.Approved.Via
		if digest != was.Digest {
			if via, err = c.confirm("Update it for every agent on this computer?", yes); err != nil {
				return err
			}
		}
		var problems []string
		err = c.changing(lockWait, func() error {
			e := c.lock.Skills[key]
			switch {
			case e == nil || e.Digest != was.Digest:
				return fmt.Errorf("%s changed while this command ran: run it again", name)
			case digest == e.Digest:
				// The source moved on and the skill did not: only where it stands is new.
				if e.Source = from; from.Type == "git" {
					e.Newer = &newer{CheckedAt: stamp(nil)}
				}
				return nil
			}
			if err := c.install(c.lock, name, s.tree, from, approved(via, e)); err != nil {
				return err
			}
			changed, problems = true, c.link(name, e)
			return nil
		})
		if err != nil {
			return err
		} else if !changed {
			fmt.Fprintf(c.stdout, "%s is up to date\n", name)
			return nil
		}
		fmt.Fprintf(c.stdout, "updated %s\n", name)
		return c.report(problems)
	})
}

// difference prints what an update changes: the files added, removed and changed, and
// the lines of SKILL.md that differ.
func (c *command) difference(old, new *tree) {
	var added, removed, changed []string
	for _, f := range new.files {
		if was := old.file(f.path); was == nil {
			added = append(added, f.path)
		} else if !bytes.Equal(was.data, f.data) || was.exec != f.exec {
			changed = append(changed, f.path)
		}
	}
	for _, f := range old.files {
		if new.file(f.path) == nil {
			removed = append(removed, f.path)
		}
	}
	for _, list := range []struct {
		name  string
		paths []string
	}{{"added", added}, {"removed", removed}, {"changed", changed}} {
		if len(list.paths) > 0 {
			fmt.Fprintf(c.stdout, "  %s: %s\n", list.name, oneLine(strings.Join(list.paths, ", ")))
		}
	}
	if was, now := old.file("SKILL.md"), new.file("SKILL.md"); was != nil && now != nil && !bytes.Equal(was.data, now.data) {
		for _, line := range lines(string(was.data), string(now.data)) {
			fmt.Fprintf(c.stdout, "    %s\n", line)
		}
	}
}

// lines are the lines two texts differ by, each run under the line numbers it begins at:
// "-" for one only the old text has, "+" for one only the new.
func lines(old, new string) (out []string) {
	a, b := strings.Split(old, "\n"), strings.Split(new, "\n")
	first := 0
	for first < len(a) && first < len(b) && a[first] == b[first] {
		first++
	}
	a, b = a[first:], b[first:]
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	// common[i][j] is how many lines a[i:] and b[j:] have in common, in order.
	common := make([][]int32, len(a)+1)
	for i := range common {
		common[i] = make([]int32, len(b)+1)
	}
	if len(a)*len(b) <= 4<<20 {
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					common[i][j] = common[i+1][j+1] + 1
				} else {
					common[i][j] = max(common[i+1][j], common[i][j+1])
				}
			}
		}
	}
	run := false
	emit := func(sign string, line string, i, j int) {
		if !run {
			out = append(out, fmt.Sprintf("@@ -%d +%d @@", first+i+1, first+j+1))
		}
		run, out = true, append(out, sign+" "+printable(line))
	}
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j] && common[i][j] > 0:
			i, j, run = i+1, j+1, false
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			emit("-", a[i], i, j)
			i++
		default:
			emit("+", b[j], i, j)
			j++
		}
	}
	if len(out) > 200 {
		out = append(out[:200], fmt.Sprintf("and %d more lines", len(out)-200))
	}
	return out
}

// rollback is om skills rollback: a kept version back in use, the one before unless
// --to names another by the start of its digest.
func (c *command) rollback(name, to string, yes bool) error {
	if err := c.begin(true); err != nil {
		return err
	}
	e, err := c.installed(name)
	if err != nil {
		return err
	}
	was := e.Digest
	pick := func(e *entry) (version, error) {
		prefix := strings.TrimPrefix(to, "sha256:")
		var named []version
		for _, v := range e.Versions {
			if to == "" && v.At < e.Approved.At {
				return v, nil
			} else if to != "" && strings.HasPrefix(hex(v.Digest), prefix) {
				named = append(named, v)
			}
		}
		switch {
		case to == "":
			return version{}, fmt.Errorf("%s keeps no earlier version", name)
		case !regexp.MustCompile(`^[0-9a-f]{8,64}$`).MatchString(prefix):
			return version{}, errors.New("--to takes the first 8 or more of a digest that om skills versions lists")
		case len(named) != 1:
			return version{}, fmt.Errorf("%s keeps %d versions that begin %s", name, len(named), prefix)
		}
		return named[0], nil
	}
	v, err := pick(e)
	if err != nil {
		return err
	} else if _, err = c.confirm(fmt.Sprintf("Roll %s back to %s, of %s, for every agent on this computer?", name, short(v.Digest), v.At), yes); err != nil {
		return err
	}
	err = c.changing(lockWait, func() error {
		e := c.lock.Skills[personal+"/"+name]
		if e == nil || e.Digest != was || !slices.ContainsFunc(e.Versions, func(k version) bool { return k.Digest == v.Digest }) {
			return fmt.Errorf("%s changed while this command ran: run it again", name)
		}
		return c.restore(name, e, v)
	})
	if err == nil {
		fmt.Fprintf(c.stdout, "rolled %s back to %s\n", name, short(v.Digest))
	}
	return err
}

// remove is om skills remove: this computer's links, the skill, its versions and its entry.
func (c *command) remove(name string, yes bool) error {
	if err := c.begin(true); err != nil {
		return err
	} else if _, err := c.installed(name); err != nil {
		return err
	} else if _, err := c.confirm(fmt.Sprintf("Remove %s, and the versions kept of it, from this computer?", name), yes); err != nil {
		return err
	}
	err := c.changing(lockWait, func() error {
		e, err := c.installed(name)
		if err != nil {
			return err
		}
		c.unlink(name, e)
		for _, dir := range []string{c.dir(e.Scope, name), filepath.Dir(c.earlier(e.Scope, name, e.Digest))} {
			if err := os.RemoveAll(dir); err != nil {
				return unwritable(dir, err)
			}
		}
		delete(c.lock.Skills, personal+"/"+name)
		return nil
	})
	if err == nil {
		fmt.Fprintf(c.stdout, "removed %s\n", name)
	}
	return err
}

// enable is om skills enable and disable: the links only; the files stay.
func (c *command) enable(name string, on bool) error {
	if err := c.begin(true); err != nil {
		return err
	}
	var problems []string
	err := c.changing(lockWait, func() error {
		e, err := c.installed(name)
		if err != nil {
			return err
		}
		if e.Status = "disabled"; on {
			e.Status = "active"
		}
		problems = c.link(name, e)
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "%s %s\n", map[bool]string{true: "enabled", false: "disabled"}[on], name)
	return c.report(problems)
}

// sync is om skills sync: every link made right, then each skill's state and each
// link's. With --status it only reports.
func (c *command) sync(status bool) error {
	var problems []string
	if err := c.begin(!status); err != nil {
		return err
	} else if !status {
		err := c.changing(lockWait, func() error {
			for _, name := range c.names() {
				problems = append(problems, c.link(name, c.lock.Skills[personal+"/"+name])...)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, name := range c.names() {
		e := c.lock.Skills[personal+"/"+name]
		state := map[bool]string{true: "installed", false: "disabled"}[e.Status == "active"]
		if len(c.conflicts(name, e)) > 0 {
			state = "conflict"
		}
		fmt.Fprintf(c.stdout, "%s\t%s\n", name, state)
		var links []string
		for _, folder := range c.folders() {
			if e.Status == "active" {
				links = append(links, filepath.Join(folder, name))
			}
		}
		for _, link := range e.Links {
			if !slices.Contains(links, link) {
				links = append(links, link)
			}
		}
		for _, link := range links {
			fmt.Fprintf(c.stdout, "%s\t%s\t%s\n", name, link, [...]string{"missing", "linked", "conflict"}[at(link, c.dir(e.Scope, name))])
		}
	}
	return c.report(problems)
}

// count is n things, as a person reads it.
func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return strconv.Itoa(n) + " " + thing + "s"
}

// printable is s with every character that could drive a terminal, or hide in it, spelled
// out: a skill's text is its author's.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// oneLine is s on one line of a message.
func oneLine(s string) string {
	return printable(strings.Join(strings.Fields(s), " "))
}

var plainWord = regexp.MustCompile(`^[\w./-]+$`)

// word is s as one word of a shell command.
func word(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
