package skills

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

const usage = `usage: om skill add SOURCE [--skill NAME]... [--all] [--yes [--version [NAME@]ID]...]
                                                a link, a folder, a SKILL.md or an archive
       om skill list                           the skills on this computer
       om skill view                           browse skills and their files in a terminal
       om skill show NAME[@VERSION] [FILE]     a skill's SKILL.md, or another of its files
       om skill update [NAME] [--yes [--version [NAME@]ID]... [--members [NAME@]PROJECTS]...]
                                                from its source, or keep an edit made here
       om skill rollback NAME [--to VERSION] [--yes [--from ID] [--members PROJECTS]]
       om skill remove NAME [--yes]            from this computer only
       om skill disable NAME                   take its links off; its files stay
       om skill enable NAME
       om skill sync                           make the links as skills.lock says
       om skill export NAME@sha256:ID          a version's files as a tar, for your other machines
       om skill recover                        enter skills again after skills.lock was lost
       om skill draft --file FILE [--workload W[,W...] | --update NAME [--reason TEXT]] [--asked [--from ID,ID...]] [--scope SCOPE]
                                                for an agent: save a skill written from memory
       om skill approve NAME --version ID --author PERSON [--scope SCOPE] [--members PROJECTS]
                                                after the person's yes: install a draft
       om skill reject (NAME | --workload W [--scope SCOPE]) --author PERSON [--reason R]
       om skill scope NAME SCOPE [--yes --version ID [--members PROJECTS]]
                                                where agents find a personal skill: SCOPE is
                                                project:KEY, group:NAME or all
       om skill share NAME [--confirm ID]      share your skill and its updates with your team`

// errUsage is a command line om skill does not have; errSaid, a failure it already printed.
var errUsage, errSaid = errors.New("usage"), errors.New("said")

// A System is what om skill takes from the computer it runs on.
type System struct {
	Git         string            // the git to run
	XcodeSelect string            // on a Mac, the xcode-select that says whether Git is installed; "" elsewhere
	Transport   http.RoundTripper // how a link is downloaded; nil is the default
	Now         func() time.Time
	View        *memory.Terminal
	Terminal    bool     // a person reads what is printed and answers
	Name        string   // Console name of this machine
	Device      string   // this machine's device ID, "" before it has one
	Env         []string // what tests set over this process's environment for Git

	Share func(ShareRequest) (ShareReply, error) // asks the account through the running daemon
}

// A command is one run of om skill. It fetches and checks with no lock held, and writes
// only through commit.
type command struct {
	*store
	self           string // how om was started, as one shell word
	dir            string // the folder om runs in: a draft is never made in a temporary one
	sys            System
	stdin          *bufio.Reader
	stdout, stderr io.Writer
	members        []string       // group membership shown by a previous run
	after          []func() error // what a commit does once the lock is written: the working copies it puts in place
	ssh            string         // the person's own ssh command for Git, read once a repository is fetched
	private        *private       // set where the daemon fetches, for the account and not for a person at a command line
}

// Main runs om skill on the store in home, and returns its exit status: 0; 1 with one line
// on stderr and nothing written, or after a skill is installed whose link could not be made;
// 2 with the usage for a command line it does not have; 3, with nothing printed, for an
// export of a version this machine does not hold or may not give. self is the name om was
// started by, which the commands it prints start with, and dir the folder it runs in.
func Main(self, home, dir string, args []string, sys System, stdin io.Reader, stdout, stderr io.Writer) int {
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	c := &command{store: newStore(home), self: word(self), dir: dir, sys: sys, stdin: bufio.NewReader(stdin), stdout: stdout, stderr: stderr}
	if len(args) == 0 || args[0] != "scope" && args[0] != "view" && args[0] != "share" {
		c.expire()
	}
	switch err := c.run(args); {
	case err == nil:
		return 0
	case err == errSaid:
		return 1
	case err == errNotHeld:
		return 3
	case err == errUsage:
		fmt.Fprintln(stderr, usage)
		return 2
	default:
		fmt.Fprintf(stderr, "om: %v\n", err)
		return 1
	}
}

func (c *command) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var names, versions []string
	flags.Func("skill", "", func(v string) error { names = append(names, v); return nil })
	flags.Func("version", "", func(v string) error { versions = append(versions, v); return nil })
	all, yes, to := flags.Bool("all", false, ""), flags.Bool("yes", false, ""), flags.String("to", "", "")
	path, workload, update, why := flags.String("file", "", ""), flags.String("workload", "", ""), flags.String("update", "", ""), flags.String("reason", "", "")
	asked, from, author := flags.Bool("asked", false, ""), flags.String("from", "", ""), flags.String("author", "", "")
	scope, confirm := flags.String("scope", "", ""), flags.String("confirm", "", "")
	flags.Func("members", "", func(v string) error {
		if v == "" {
			return errUsage
		}
		c.members = append(c.members, v)
		return nil
	})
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
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	// has reports whether the command line holds from least to most words and no flag but those allowed.
	has := func(least, most int, allowed ...string) bool {
		return len(words) >= least && len(words) <= most &&
			!slices.ContainsFunc(slices.Collect(maps.Keys(given)), func(name string) bool { return !slices.Contains(allowed, name) })
	}
	word := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	switch command := args[0]; {
	case command == "draft" && has(0, 0, "file", "workload", "update", "reason", "asked", "from", "scope") && *path != "" &&
		!(given["workload"] && given["update"]) && (!given["reason"] || given["update"]) && !(given["scope"] && (given["update"] || *scope == "")) && (!given["from"] || *asked) &&
		(*workload != "" || *update != "" || *asked && *from != ""):
		return c.draft(*path, listed(*workload), *update, *why, *scope, *asked, listed(*from))
	case command == "approve" && has(1, 1, "version", "author", "scope", "members") && len(versions) == 1 && *author != "" && given["scope"] == (*scope != "") &&
		(!given["members"] || len(c.members) == 1 && (*scope == "" || strings.HasPrefix(*scope, "group:"))):
		return c.approve(words[0], versions[0], *author, *scope)
	case command == "reject" && has(0, 1, "workload", "author", "reason", "scope") && (len(words) == 1) != (*workload != "") && *author != "" &&
		(!given["scope"] || *workload != "" && *scope != ""):
		return c.reject(word(0), *workload, *scope, *author, *why)
	case given["members"] && !*yes:
		return errUsage
	case command == "scope" && has(2, 2, "yes", "members", "version") && len(versions) <= 1 && (!given["version"] || *yes) && (!given["members"] || len(c.members) == 1 && strings.HasPrefix(words[1], "group:")):
		return c.rescope(words[0], words[1], *yes, strings.Join(versions, ""))
	case command == "share" && has(1, 1, "confirm") && (!given["confirm"] || confirmForm.MatchString(*confirm)):
		return c.share(words[0], *confirm)
	case given["version"] && !*yes, given["all"] && given["skill"]:
		return errUsage
	case command == "add" && has(1, 1, "skill", "all", "yes", "version"):
		return c.add(words[0], names, *all, *yes, versions)
	case command == "view" && len(args) == 1:
		return c.view()
	case command == "list" && has(0, 0):
		return c.list()
	case command == "show" && has(1, 2):
		return c.show(words[0], word(1))
	case command == "update" && has(0, 1, "yes", "version", "members"):
		return c.update(word(0), *yes, versions)
	case command == "rollback" && has(1, 1, "to", "yes", "members", "from") && len(c.members) <= 1 && (!given["from"] || *yes && *to != "" && *from != ""):
		return c.rollback(words[0], *to, *from, *yes)
	case command == "remove" && has(1, 1, "yes"):
		return c.remove(words[0], *yes)
	case (command == "disable" || command == "enable") && has(1, 1):
		return c.turn(words[0], command == "disable")
	case command == "sync" && has(0, 0):
		return c.sync()
	case command == "export" && has(1, 1):
		return c.export(words[0])
	case command == "recover" && has(0, 0):
		return c.recover()
	}
	return errUsage
}

var plainWord = regexp.MustCompile(`^[\w.,:/@%+=-]+$`)

// word writes s as one word of a shell command.
func word(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ask puts a question to the person at the terminal, and reports whether they said yes.
func (c *command) ask(question string) bool {
	fmt.Fprintf(c.stdout, "%s [y/N] ", question)
	line, _ := c.stdin.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// by is who a yes on this machine is recorded as: its device ID, nil before it has one.
func (c *command) by() *string {
	if c.sys.Device == "" {
		return nil
	}
	return &c.sys.Device
}

// size is n bytes as a person reads them.
func size(n int64) string {
	switch {
	case n < 1<<10:
		return plural(int(n), "byte")
	case n < 1<<20:
		return fmt.Sprintf("%d KB", (n+512)>>10)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// plural is n of what one names.
func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// describe prints what add shows of a version: its name and where it is from, then its
// files, size, version and findings. A finding approved lists none of those is marked new.
func (c *command) describe(v *version, from string, approved []finding) {
	fmt.Fprintf(c.stdout, "%s from %s\n", v.name, from)
	fmt.Fprintf(c.stdout, "  %s, %s, version %s. ", plural(len(v.files), "file"), size(v.size), short(v.digest, 16))
	if len(v.findings) == 0 {
		fmt.Fprintln(c.stdout, "No findings. Checks catch obvious problems only.")
		return
	}
	fmt.Fprintln(c.stdout, "Findings (checks catch obvious problems only):")
	c.findings(v.findings, approved)
}

// findings prints one line a finding: its rule, its file and its line.
func (c *command) findings(found, approved []finding) {
	width := 0
	for _, f := range found {
		width = max(width, len(f.Rule))
	}
	for _, f := range found {
		at := shown(f.Path)
		if f.Line > 0 {
			at += fmt.Sprintf(":%d", f.Line)
		}
		if approved != nil && !covers(approved, []finding{f}) {
			at += "   (new)"
		}
		fmt.Fprintf(c.stdout, "    %-*s   %s\n", width, f.Rule, at)
	}
}

// waits prints where a version with findings stands: no command or flag installs it, and
// the lock's account says who can.
func (c *command) waits(l *lock) {
	switch l.standing() {
	case synced:
		fmt.Fprintln(c.stdout, "Not installed: a skill with findings is installed only after it is reviewed in the Console,\nunder Knowledge › Review. --yes does not apply to it.")
	case deactivated:
		fmt.Fprintln(c.stdout, "This machine is deactivated, so it waits here until it is turned on again.")
	default:
		fmt.Fprintln(c.stdout, "This machine does not sync skills with your account yet, so it waits here until it does.")
	}
}

// outcome prints what a command did to the skill name and the agents' folders it is linked
// into, with a line for each folder where another program holds its name.
func (c *command) outcome(did, name string, report map[string][]linked) {
	var folders, conflicts []string
	for _, at := range report[name] {
		if at.scope != "" {
			fmt.Fprintf(c.stdout, "%s %s for %s\n", did, name, memory.Audience(at.scope))
			return
		}
		switch at.state {
		case isLinked:
			folders = append(folders, c.tilde(at.folder))
		case isConflict:
			conflicts = append(conflicts, c.tilde(at.path))
		}
	}
	if len(folders) == 0 {
		fmt.Fprintf(c.stdout, "%s %s, linked into no agent's folder\n", did, name)
	} else {
		fmt.Fprintf(c.stdout, "%s %s: %s\n", did, name, strings.Join(folders, ", "))
	}
	for _, path := range conflicts {
		fmt.Fprintf(c.stdout, "  conflict: %s is not om's, and is left as it is\n", shown(path))
	}
}

// complain reports link failures after a commit. Sync retries them.
func (c *command) complain(report map[string][]linked) bool {
	failed := false
	for _, name := range slices.Sorted(maps.Keys(report)) {
		for _, at := range report[name] {
			if at.state != isFailed {
				continue
			}
			failed = true
			switch {
			case at.folder == c.linkedDir():
				fmt.Fprintf(c.stderr, "om: cannot update the sandbox link %s: %s. %s skill sync tries again.\n", shown(c.tilde(at.path)), cause(at.err), c.self)
			case at.scope != "":
				fmt.Fprintf(c.stderr, "om: cannot take off the link %s: %s. %s skill sync tries again.\n", shown(c.tilde(at.path)), cause(at.err), c.self)
			default:
				fmt.Fprintf(c.stderr, "om: cannot link %s: %s. %s skill sync makes it once it can.\n", shown(c.tilde(at.path)), cause(at.err), c.self)
			}
		}
	}
	return failed
}
