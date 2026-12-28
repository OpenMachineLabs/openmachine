package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const usage = `usage: om memory brief [--for TARGET] [--skill [--text WORDS] | [--workload NAME] [--more TOKEN]]
       om memory project create|link|unlink NAME FOLDER   only on explicit request
       om memory guide [experiment|skill]                 how to keep what a task learned
       om memory record [--global | --for TARGET [--binding REV]] [--new-name NAME]... [--file FILE]
       om memory propose [--global | --for TARGET [--binding REV]] [--new-name NAME]... [--file FILE] [--supersede ID --reason TEXT | --dispute]
       om memory mark confirm|archive ID --author NAME --reason TEXT
       om memory mark supersede ID --by ID --author NAME --reason TEXT
       om memory get ID
       om memory query records|knowledge [KEY=VALUE]... [--text WORDS] [--history]
       om memory groups [--history]
       om memory group GROUP|alone PROJECT... [--also] [--new-name GROUP] [--author NAME] [--reason TEXT]
       om memory group --undo CHANGE [--author NAME]
       om memory forget ID --author NAME --reason TEXT    only when the person asks: erase a file's text for good
       om memory restore ID --author NAME --reason TEXT   only when the person asks: bring back an archived file
       om memory sync [on | off [--remove]]               for a person: share memory with your other machines
       om memory export                                   run by your other machines over Open Machine
       om memory export PROJECT... [--to FILE] [--nickname NAME]
       om memory import FILE [PROJECT...] [--preview] [--pick FILE]
       om memory view                                     for a person, in a terminal
       om memory setup [--remove | --status]              for a person
       om memory hook start|codex|claude-1..4|codex-refresh|refresh|prompt|antigravity            run by an agent's hooks`

// promptLine is what hook prompt prints, around om's name: an agent's program adds it to
// each message.
const promptLine = "om memory: reuse the current brief. If missing or stale, run %s memory brief. Check relevant project knowledge and records before deciding.\n"

// errUsage is a command line om memory does not have; errSaid, a failure it already printed.
var errUsage, errSaid = errors.New("usage"), errors.New("said")

// A command is one run of om memory: it reads the store once, decides with no further
// file access, and writes only through its write. setup alone leaves the store unread, and
// writes the agents' files.
type command struct {
	self, root     string // how om was started, as one shell word, and the store's folder
	started, home  string // how om was started, as it was given, and the home
	tool, by       string // the tool that runs om, and the lines that say in a file what wrote it
	version        string // om's release
	args           []string
	hook           string // native startup or refresh handler, empty for a CLI read
	place          *place
	project        string   // selected project for this operation, or ""
	names          computer // this computer's names, as the daemon keeps them
	stdin          io.Reader
	stdout, stderr io.Writer
	tty            *Terminal // standard input and output, when they are a terminal, for view
	sharer         func() (Sharer, error)
	grown          func() Grown // what om skill holds, for brief's lines on skills
	suggestion     string       // only for a matching user prompt
	rollbackLink   func() error
	groupHint      string       // shown only after a successful association
	ready          func() error // validated first write, immediately before commit
	*store
}

var (
	toolName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	release  = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)
)

// Main runs om memory in the folder dir on the store in home, and returns its exit status: 0;
// 1 with one line on stderr and nothing written; 2 with the usage for a command line it does
// not have. self is the name om was started by, which the commands it prints start with, as
// one shell word; tool and version say what writes, in each file written. setup writes
// outside the store, in the agents' folders in home, and exits 1 after one line for each file
// it could not write; sync writes beside the store; group may stop part way, and says how to
// finish; export exits 1 with nothing printed when it does not answer; hook always exits 0.
// tty is the terminal view draws on, or nil; grown reads what om skill holds, which brief
// counts candidates against.
func Main(self, home, dir, tool, version string, args []string, stdin io.Reader, stdout, stderr io.Writer, tty *Terminal, grown func() Grown, sharer func() (Sharer, error)) int {
	// om memory hook is run by an agent's program at the start of a session, after a compaction
	// and on each message, and by no agent: start prints what brief prints here, prompt one
	// line reading no file, and antigravity reads the workspace from stdin JSON and wraps brief
	// in Antigravity's injectSteps JSON. It never fails its caller, which would refuse a message.
	var hook string
	if len(args) == 2 && args[0] == "hook" && slices.Contains(nativeHooks, args[1]) {
		hook = args[1]
	}
	if hook == "" && len(args) > 0 && args[0] == "hook" {
		switch {
		case slices.Equal(args[1:], []string{"start"}):
			Main(self, home, dir, tool, version, []string{"brief"}, stdin, stdout, stderr, tty, grown, sharer)
		case slices.Equal(args[1:], []string{"prompt"}):
			fmt.Fprintf(stdout, promptLine, word(self))
		case slices.Equal(args[1:], []string{"antigravity"}):
			var in *struct {
				Cwd            string   `json:"cwd"`
				WorkspacePaths []string `json:"workspacePaths"`
			}
			if stdin == nil {
				stdin = bytes.NewReader(nil)
			}
			const maxInput = 1 << 20
			data, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
			if err != nil || len(data) > maxInput || json.Unmarshal(data, &in) != nil || in == nil {
				fmt.Fprintln(stdout, "{}")
				return 0
			}
			target := ""
			switch {
			case filepath.IsAbs(in.Cwd):
				target = in.Cwd
			case len(in.WorkspacePaths) > 0 && filepath.IsAbs(in.WorkspacePaths[0]):
				target = in.WorkspacePaths[0]
			}
			var out bytes.Buffer
			Main(self, home, target, tool, version, []string{"brief"}, bytes.NewReader(nil), &out, stderr, nil, grown, sharer)
			if out.Len() == 0 {
				fmt.Fprintln(stdout, "{}")
			} else {
				fmt.Fprintf(stdout, "{\"injectSteps\":[{\"systemMessage\":{\"systemMessage\":%s}}]}\n", quote(out.String()))
			}
		default:
			fmt.Fprintln(stderr, "om: usage: om memory hook start|codex|claude-1..4|codex-refresh|refresh|prompt|antigravity")
		}
		return 0
	}
	home = realHome(home)
	if !toolName.MatchString(tool) {
		tool = "unknown"
	}
	if !release.MatchString(version) {
		version = "unknown"
	}
	c := &command{self: word(self), started: self, home: home, tool: tool, version: version, args: args, place: locate(dir, home), stdin: stdin, stdout: stdout, stderr: stderr, tty: tty, grown: grown, sharer: sharer}
	c.by = "om_tool: " + quote(tool) + "\nom_version: " + quote(version) + "\n"
	// The store's folder is chosen here and nowhere else: a temporary folder's own, but for a
	// person's view, setup, sync, export and import, and the export the person's other machines run.
	c.root = storeRoot(home)
	if len(args) > 0 && c.place.key != "" && !oneOf("view|setup|sync|export|import", args[0]) {
		c.root = filepath.Join(home, ".openmachine", "scratch", c.place.key)
	}
	if hook != "" {
		c.hook = hook
		// A failed checkpoint must not cause a full brief on every message.
		// Keep startup independent of the optional session file.
		var changes bytes.Buffer
		if c.refreshing() {
			c.stdout = &changes
		}
		if err := c.brief(false, "", "", "", ""); err != nil {
			fmt.Fprintln(stderr, "om:", err)
		} else if changes.Len() > 0 {
			changes.WriteTo(stdout)
		}
		return 0
	}
	switch err := c.run(args); {
	case err == nil:
		if c.groupHint != "" {
			fmt.Fprint(stdout, c.groupHint)
		}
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

// Adapt the same blocks to plain CLI output, Codex JSON or the selected Claude handler.
func (c *command) sendBrief(blocks []string) error {
	if c.hook == "" {
		_, err := fmt.Fprint(c.stdout, strings.Join(blocks, ""))
		return err
	}
	// Independent Claude handlers may arrive out of order or fail.
	if len(blocks) > 1 {
		for i := range blocks {
			blocks[i] = fmt.Sprintf("om memory %d/%d\n", i+1, len(blocks)) + blocks[i]
		}
	}
	switch c.hook {
	case "refresh", "codex-refresh":
		return c.sendContext("UserPromptSubmit", "Replace all earlier folder decisions with this current brief. Recheck any selected workload or other project.\n"+strings.Join(blocks, ""))
	case "codex":
		return c.sendContext("SessionStart", strings.Join(blocks, ""))
	}
	if i := slices.Index(claudeStart, c.hook); i >= 0 && i < len(blocks) {
		_, err := fmt.Fprint(c.stdout, blocks[i])
		return err
	}
	return nil
}

func (c *command) sendContext(event, text string) error {
	_, err := fmt.Fprintf(c.stdout, `{"hookSpecificOutput":{"hookEventName":%s,"additionalContext":%s}}`+"\n", quote(event), quote(text+c.suggestion))
	return err
}

func (c *command) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	supersede, why, undo := flags.String("supersede", "", ""), flags.String("reason", "", ""), flags.String("undo", "", "")
	by, author, text, file := flags.String("by", "", ""), flags.String("author", "", ""), flags.String("text", "", ""), flags.String("file", "", "")
	to := flags.String("to", "om-memory.zip", "")
	nickname := flags.String("nickname", "", "")
	preview, pick := flags.Bool("preview", false, ""), flags.String("pick", "", "")
	dispute, history, also := flags.Bool("dispute", false, ""), flags.Bool("history", false, ""), flags.Bool("also", false, "")
	remove, status := flags.Bool("remove", false, ""), flags.Bool("status", false, "")
	skills := flags.Bool("skill", false, "")
	flags.BoolVar(skills, "skills", false, "") // earlier agents can resume a brief printed before the rename
	more := flags.String("more", "", "")
	workload := flags.String("workload", "", "")
	var o options
	flags.String("domain", "", "") // an older om's, ignored
	flags.BoolVar(&o.global, "global", false, "")
	flags.StringVar(&o.target, "for", "", "")
	flags.StringVar(&o.binding, "binding", "", "")
	flags.Func("new-name", "", func(v string) error { o.newNames = append(o.newNames, v); return nil })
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
	// has reports whether the command line holds n words and only this command's flags, each of them unless optional.
	has := func(n int, needed []string, optional ...string) bool {
		ok := len(words) == n || n < 0 && len(words) >= -n
		flags.VisitAll(func(f *flag.Flag) {
			ok = ok && (given[f.Name] && slices.Contains(optional, f.Name) || given[f.Name] == slices.Contains(needed, f.Name))
		})
		return ok
	}
	switch command := args[0]; {
	case given["global"] && (given["for"] || given["binding"]), given["for"] && o.target == "", given["binding"] && (o.binding == "" || !given["for"]):
		return errUsage
	case command == "record" && has(0, nil, "domain", "file", "global", "for", "binding", "new-name"), command == "propose" && has(0, nil, "domain", "file", "global", "for", "binding", "new-name", "supersede", "reason", "dispute") && (*supersede == "") == (*why == "") && !(*dispute && *supersede != ""):
		// The document is the file --file names, so the command is plain words: one with
		// < is asked about, or kept in the sandbox, by an agent that allows om memory.
		if given["file"] {
			from, err := os.Open(*file)
			if err != nil {
				return fmt.Errorf("cannot read %s: %s", oneLine(*file), reason(err))
			}
			defer from.Close()
			c.stdin = from
		}
		if command == "record" {
			return c.record(o)
		}
		return c.propose(o, *supersede, *why, *dispute)
	case command == "mark" && len(words) > 0 && *author != "" && *why != "" &&
		(words[0] == "supersede" && *by != "" && has(2, []string{"by", "author", "reason"}) || oneOf("confirm|archive", words[0]) && has(2, []string{"author", "reason"})):
		return c.mark(words[0], words[1], *by, *author, *why)
	case command == "forget" && *author != "" && *why != "" && has(1, []string{"author", "reason"}):
		return c.forget(words[0], *author, *why)
	case command == "restore" && *author != "" && *why != "" && has(1, []string{"author", "reason"}):
		return c.restore(words[0], *author, *why)
	case command == "query" && has(-1, nil, "text", "history") && oneOf("records|knowledge", words[0]):
		var filters []filter
		for _, word := range words[1:] {
			key, values, ok := strings.Cut(word, "=")
			if !ok || !keyName.MatchString(key) {
				return errUsage
			}
			filters = append(filters, filter{key: key, values: strings.Split(values, ",")})
		}
		return c.query(words[0], filters, *text, *history)
	case command == "get" && has(1, nil):
		return c.get(words[0])
	case command == "view" && has(0, nil):
		return c.view()
	case command == "brief" && has(0, nil, "skill", "skills", "for", "more", "workload", "text") && !(given["skill"] && given["skills"]):
		if given["text"] && (!*skills || strings.TrimSpace(*text) == "") || (given["skill"] || given["skills"]) && (given["more"] || given["workload"]) || given["more"] && *more == "" || given["workload"] && !workloadName.MatchString(*workload) {
			return errUsage
		}
		return c.brief(*skills, o.target, *more, *workload, *text)
	case command == "project" && has(3, nil) && oneOf("create|link|unlink", words[0]):
		return c.projectFolder(words[0], words[1], words[2])
	case command == "guide" && has(0, nil):
		return c.guide("")
	case command == "guide" && has(1, nil) && oneOf("experiment|skill", words[0]):
		return c.guide(words[0])
	case command == "groups" && has(0, nil, "history"):
		return c.groups(*history)
	case command == "group" && has(0, []string{"undo"}, "author"):
		return c.undo(*undo, *author)
	case command == "group" && has(-2, nil, "also", "new-name", "author", "reason") && !(words[0] == "alone" && *also):
		return c.group(words[0], words[1:], *also, o.newNames, *author, *why)
	case command == "setup" && has(0, nil, "remove", "status") && !(*remove && *status):
		var result error
		Setup(c.started, c.home, *remove, *status, func(agent, state, path string) {
			fmt.Fprintf(c.stdout, "%s\t%s\t%s\n", agent, state, oneLine(path))
		}, func(err error) {
			fmt.Fprintln(c.stderr, "om:", err)
			result = errSaid
		})
		return result
	case command == "sync" && (has(0, nil) || has(1, nil, "remove") && (words[0] == "on" && !*remove || words[0] == "off")):
		return c.sync(words, *remove)
	case command == "export" && has(0, nil):
		return c.export()
	case command == "export" && has(-1, nil, "to", "nickname") && (!given["nickname"] || *nickname != ""):
		return c.exportTo(words, *to, *nickname)
	case command == "import" && has(-1, nil, "preview", "pick") && (!given["pick"] || *pick != ""):
		return c.importFrom(words[0], words[1:], *preview, *pick)
	}
	return errUsage
}

// Load only the chosen store. Project selection happens separately for each request.
func (c *command) load(whole func(name string) bool, warn io.Writer) {
	c.store = load(c.root, whole, warn)
	c.names = readComputer(c.home)
}

// Serialize each mutation with replacements, imports and sync. Wait for
// input before taking the lock. A refused first write must make no store.
func (c *command) loadForWrite(whole func(string) bool) (func(), error) {
	lock, err := lockRoot(c.root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, unwritable(c.root, err)
	}
	c.load(whole, io.Discard)
	c.ready = func() error {
		if lock != nil {
			return nil
		}
		// The store did not exist at validation. Lock it before committing
		// and refuse a stale decision if another writer got here first.
		if err := c.claim(); err != nil {
			return err
		}
		if err := os.MkdirAll(c.root, 0700); err != nil {
			return unwritable(c.root, err)
		}
		lock, err = lockRoot(c.root)
		if err != nil {
			return unwritable(c.root, err)
		}
		items, err := os.ReadDir(c.root)
		if err != nil {
			return unwritable(c.root, err)
		}
		for _, item := range items {
			if item.Name() == projectFile || !strings.HasPrefix(item.Name(), ".") {
				return errors.New("memory changed during the first write; check the current records and try again")
			}
		}
		return nil
	}
	return func() {
		if lock != nil {
			lock.Close()
		}
	}, nil
}

// write creates one file in folder, as the store's write does, and says in it what wrote it:
// the agent, the om and this computer, by its name in Console for the person and its device ID,
// which never changes, for agents; each that cannot be read is left out. The first write of a
// temporary folder makes its own store, once nothing refuses the file.
func (c *command) write(folder, prefix, front, body string) (*doc, error) {
	by := c.by
	if c.names.name != "" {
		by += "om_machine: " + quote(c.names.name) + "\n"
	}
	if c.names.id != "" {
		by += "om_machine_id: " + quote(c.names.id) + "\n"
	}
	d, err := c.store.write(folder, prefix, by+front, body, c.ready)
	if err != nil && c.rollbackLink != nil {
		return nil, errors.Join(err, c.rollbackLink())
	}
	return d, err
}

// how says how to update Open Machine on this computer.
func (c *command) how() string {
	if runtime.GOOS == "darwin" {
		return "in the app, Settings, About, Check for Updates"
	}
	return "the person can run " + c.self + " update"
}

// updates says, after a read, that a newer om wrote some of what it read.
func (c *command) updates() {
	if c.later > 0 {
		fmt.Fprintf(c.stderr, "om: a newer om wrote %d files here; this om reads them in part. The person can update Open Machine to read them in full: %s\n", c.later, c.how())
	}
}
