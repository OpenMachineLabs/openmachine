package memory

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const usage = `usage: om memory record --domain DOMAIN [--file FILE]                            one record, in FILE or on standard input
       om memory query records|knowledge [KEY=VALUE]... [--text WORDS] [--history]
       om memory get ID
       om memory view
       om memory propose --domain DOMAIN [--file FILE] [--supersede ID --reason TEXT | --dispute]   one conclusion, the same
       om memory mark supersede ID --by ID --author NAME --reason TEXT
       om memory mark confirm|archive ID --author NAME --reason TEXT
       om memory brief
       om memory guide
       om memory setup [--remove | --status]`

// errUsage is a command line om memory does not have; errSaid, a failure it already printed.
var errUsage, errSaid = errors.New("usage"), errors.New("said")

// A command is one run of om memory: it reads the store once, decides with no further
// file access, and writes only through the store's write. setup alone leaves the store
// unread, and writes the agents' files.
type command struct {
	self, root     string // how om was started, as one shell word, and the store's folder
	started, home  string // how om was started, as it was given, and the home, for setup
	stdin          io.Reader
	stdout, stderr io.Writer
	tty            *Terminal // standard input and output, when they are a terminal, for view
	*store
}

// Main runs om memory on the store in home, and returns its exit status: 0; 1 with one line
// on stderr and nothing written; 2 with the usage for a command line it does not have. self
// is the name om was started by, which the commands it prints start with, as one shell word.
// setup alone writes outside the store, in the agents' folders in home, and exits 1 after
// one line for each file it could not write. tty is the terminal view draws on, or nil.
func Main(self, home string, args []string, stdin io.Reader, stdout, stderr io.Writer, tty *Terminal) int {
	// The store's folder is chosen here and nowhere else.
	c := &command{self: word(self), root: filepath.Join(home, ".openmachine", "memory"), started: self, home: home, stdin: stdin, stdout: stdout, stderr: stderr, tty: tty}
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

func (c *command) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	domain, supersede, why := flags.String("domain", "", ""), flags.String("supersede", "", ""), flags.String("reason", "", "")
	by, author, text, file := flags.String("by", "", ""), flags.String("author", "", ""), flags.String("text", "", ""), flags.String("file", "", "")
	dispute, history := flags.Bool("dispute", false, ""), flags.Bool("history", false, "")
	remove, status := flags.Bool("remove", false, ""), flags.Bool("status", false, "")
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
	// has reports whether the command line holds n words and only this command's flags, each of them unless optional.
	has := func(n int, needed []string, optional ...string) bool {
		ok := len(words) == n || n < 0 && len(words) >= -n
		given := map[string]bool{}
		flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
		flags.VisitAll(func(f *flag.Flag) {
			ok = ok && (given[f.Name] && slices.Contains(optional, f.Name) || given[f.Name] == slices.Contains(needed, f.Name))
		})
		return ok
	}
	switch command := args[0]; {
	case command == "record" && has(0, []string{"domain"}, "file"), command == "propose" && has(0, []string{"domain"}, "file", "supersede", "reason", "dispute") && (*supersede == "") == (*why == "") && !(*dispute && *supersede != ""):
		if !domainName.MatchString(*domain) {
			return errors.New("a domain is 1 to 32 of a-z, 0-9 and -, not starting with -")
		}
		// The document is the file --file names, so the command is plain words: one with
		// < is asked about, or kept in the sandbox, by an agent that allows om memory.
		named := false
		flags.Visit(func(f *flag.Flag) { named = named || f.Name == "file" })
		if named {
			from, err := os.Open(*file)
			if err != nil {
				return fmt.Errorf("cannot read %s: %s", oneLine(*file), reason(err))
			}
			defer from.Close()
			c.stdin = from
		}
		if command == "record" {
			return c.record(*domain)
		}
		return c.propose(*domain, *supersede, *why, *dispute)
	case command == "mark" && len(words) > 0 && *author != "" && *why != "" &&
		(words[0] == "supersede" && *by != "" && has(2, []string{"by", "author", "reason"}) || oneOf("confirm|archive", words[0]) && has(2, []string{"author", "reason"})):
		return c.mark(words[0], words[1], *by, *author, *why)
	case command == "query" && has(-1, nil, "text", "history") && oneOf("records|knowledge", words[0]):
		var filters []filter
		for _, word := range words[1:] {
			key, values, ok := strings.Cut(word, "=")
			if !ok || !keyName.MatchString(key) {
				return errUsage
			}
			filters = append(filters, filter{key, strings.Split(values, ",")})
		}
		return c.query(words[0], filters, *text, *history)
	case command == "get" && has(1, nil):
		return c.get(words[0])
	case command == "view" && has(0, nil):
		return c.view()
	case command == "brief" && has(0, nil):
		return c.brief()
	case command == "guide" && has(0, nil):
		return c.guide()
	case command == "setup" && has(0, nil, "remove", "status") && !(*remove && *status):
		return c.setup(*remove, *status)
	}
	return errUsage
}

// load reads the store for this command.
func (c *command) load(whole func(name string) bool, warn io.Writer) {
	c.store = load(c.root, whole, warn)
}

// how says how to update Open Machine on this computer.
func (c *command) how() string {
	if runtime.GOOS == "darwin" {
		return "in the app, Settings, About, Check for Updates"
	}
	return "run " + c.self + " update"
}

// updates says, after a read, that a later om wrote some of what it read.
func (c *command) updates() {
	if c.later > 0 {
		fmt.Fprintf(c.stderr, "om: a later om wrote %d files here; this om reads them in part. To read them in full, update Open Machine: %s\n", c.later, c.how())
	}
}
