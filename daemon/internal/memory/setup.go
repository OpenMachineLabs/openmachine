package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The line that has an agent use the store is these two around om's name, as one shell word:
// the first as setup writes it, the second as it wrote it before, which it replaces.
var lineTexts = [][2]string{
	{"At the start of every task and after your context is compacted, run ", " memory brief and follow it, unless its output is in your context now. Before you end a turn, keep in om memory what the person decided or prefers beyond this task or asked you to remember, and what your work found or did."},
	{"At the start of every task, and when I ask you to remember something, run ", " memory brief and follow it."},
}

// The commands an agent runs unasked, and those it asks the person about first: forget
// erases a file's text for good, restore brings back what the person archived, and sync
// shares memory with the person's other machines.
var allowed, asked = []string{"brief", "guide", "get", "query", "record", "propose", "mark", "groups", "group"}, []string{"forget", "restore", "sync"}

// The commands of om skills an agent runs unasked: those that read skills, and those that
// write only drafts. Every other falls to the agent's own default: approve installs a skill.
var drafting = []string{"draft", "list", "show", "reject"}

// What has om memory run, or ask first, in Codex and in Gemini CLI: all of om's file. Each
// rule matches a command of plain words only, which is why a write names its document with
// --file. Codex runs what it allows outside its sandbox; Gemini CLI's sandbox, when a person
// turned it on, still keeps the store from being written, and no setting of the person's
// opens it in every sandbox.
const (
	codexRules = `prefix_rule(pattern = [<om>, "memory", [<allowed>]], decision = "allow", justification = "Open Machine memory: reads and writes only ~/.openmachine")
prefix_rule(pattern = [<om>, "skills", [<drafting>]], decision = "allow", justification = "Open Machine skills: reads skills and writes only drafts in ~/.openmachine/drafts")
prefix_rule(pattern = [<om>, "memory", [<asked>]], decision = "prompt", justification = "Open Machine memory: forget erases a memory for good, restore brings one back and sync shares memory with the person's other machines, so the person says yes first")
prefix_rule(pattern = ["om", "memory", [<asked>]], decision = "prompt", justification = "Open Machine memory: forget erases a memory for good, restore brings one back and sync shares memory with the person's other machines, so the person says yes first")
`
	geminiPolicy = `[[rule]]
toolName = "run_shell_command"
commandPrefix = [<allowed commands>]
decision = "allow"
priority = 100

[[rule]]
toolName = "run_shell_command"
commandPrefix = [<asked commands>]
decision = "ask_user"
priority = 200
`
	// Kiro CLI's hooks, a file of om's own: brief at a new session and after a compaction,
	// and the reminder on each message.
	kiroHooks = `{
  "version": "v1",
  "hooks": [
    {"name": "om-memory-start", "trigger": "SessionStart", "action": {"type": "command", "command": <start>}, "timeout": 10, "enabled": true},
    {"name": "om-memory-compact", "trigger": "PostCompact", "action": {"type": "command", "command": <start>}, "timeout": 10, "enabled": true},
    {"name": "om-memory-prompt", "trigger": "UserPromptSubmit", "action": {"type": "command", "command": <prompt>}, "timeout": 10, "enabled": true}
  ]
}
`
)

// hookEvents are the events at which an agent's program runs om memory hook, and the word
// hook takes at each. A hook's plain output goes into the agent's context.
var hookEvents = [][2]string{{"SessionStart", "start"}, {"UserPromptSubmit", "prompt"}}

// hookCommand is the command of om's hook that takes word, for om as one shell word. It
// never fails, so an om without hook cannot refuse a message.
func hookCommand(om, word string) string { return om + " memory hook " + word + " || true" }

// An agent is one whose instructions are a file it reads into every session.
type agent struct {
	name     string
	variable string // moves its folder when set: to its value, then under
	under    string
	folder   string // its folder in the home, otherwise
	file     string // the file the line goes in
	own      bool   // that file, and its hooks file, are om's own, not the person's
	override string // the file it reads in place of file, while that holds text
	instead  string // the file in the home it reads while it has no file
	allow    string // the file that says which om memory commands run unasked
	text     string // all that file holds, when it is om's own; else om adds its values to it
	hooks    string // the file that has its program run om memory hook: Claude Code's is allow
	named    bool   // hooks maps hook names to events (Antigravity), not hooks.<Event> groups
}

var agents = []agent{
	{name: "Claude Code", variable: "CLAUDE_CONFIG_DIR", folder: ".claude", file: "CLAUDE.md", allow: "settings.json"},
	{name: "Codex", variable: "CODEX_HOME", folder: ".codex", file: "AGENTS.md", override: "AGENTS.override.md", allow: "rules/om-memory.rules", text: codexRules, hooks: "hooks.json"},
	{name: "Gemini CLI", variable: "GEMINI_CLI_HOME", under: ".gemini", folder: ".gemini", file: "GEMINI.md", allow: "policies/om-memory.toml", text: geminiPolicy},
	// Antigravity, Antigravity IDE and Antigravity CLI read Gemini CLI's file in the home,
	// wherever GEMINI_CLI_HOME is, and share ~/.gemini/config/hooks.json.
	{name: "Antigravity", folder: ".gemini/antigravity", file: "../GEMINI.md", hooks: "../config/hooks.json", named: true},
	{name: "Antigravity IDE", folder: ".gemini/antigravity-ide", file: "../GEMINI.md", hooks: "../config/hooks.json", named: true},
	{name: "Antigravity CLI", folder: ".gemini/antigravity-cli", file: "../GEMINI.md", hooks: "../config/hooks.json", named: true},
	{name: "GitHub Copilot", variable: "COPILOT_HOME", folder: ".copilot", file: "copilot-instructions.md"},
	{name: "OpenCode", folder: ".config/opencode", file: "AGENTS.md", instead: ".claude/CLAUDE.md"},
	{name: "Qwen Code", variable: "QWEN_HOME", folder: ".qwen", file: "QWEN.md", hooks: "settings.json"},
	{name: "Goose", folder: ".config/goose", file: ".goosehints"},
	{name: "Factory Droid", folder: ".factory", file: "AGENTS.md", hooks: "settings.json"},
	{name: "Amp", folder: ".config/amp", file: "AGENTS.md"},
	{name: "Crush", folder: ".config/crush", file: "CRUSH.md"},
	{name: "Zed", folder: ".config/zed", file: "AGENTS.md"},
	{name: "Kiro", folder: ".kiro", file: "steering/om-memory.md", own: true, hooks: "hooks/om-memory.json"},
	{name: "Auggie", folder: ".augment", file: "rules/om-memory.md", own: true},
}

// A kept file is one that turns memory on for an agent.
type kept struct {
	path string
	kind int    // theirs, ours, hooked, settings or named
	text string // the line, for theirs; all it holds, for ours; om as one shell word, for the others
	old  bool   // the agent does not read it now: it only loses the line, when memory is turned off
}

const (
	theirs   = iota // a person's file, which gains the line and keeps the rest
	ours            // a file of om's own, which holds only om's text
	hooked          // an agent's settings, a JSON object that gains om's two hook groups
	settings        // Claude Code's settings, which gain om's other values too
	named           // Antigravity's hooks.json, a JSON object that gains om's named hook key
)

// setup is om memory setup: it turns memory on, or off, for each agent found in the home, or
// only says how each stands. It prints one line per agent, and never reads or writes the
// store: it only makes its folders, for Claude Code.
func (c *command) setup(remove, status bool) error {
	om, err := fullPath(c.started)
	if err != nil {
		return err
	}
	self := word(om)
	line := lineTexts[0][0] + self + lineTexts[0][1]
	// Codex's rules name om's path as it is, and the commands; Gemini CLI's name each command
	// whole, with om as one shell word. Both ask also for om found on PATH.
	joined := func(prefix string, names []string) string {
		each := make([]string, len(names))
		for i, name := range names {
			each[i] = quote(prefix + name)
		}
		return strings.Join(each, ", ")
	}
	texts := strings.NewReplacer("<om>", quote(om), "<allowed>", joined("", allowed), "<asked>", joined("", asked), "<drafting>", joined("", drafting),
		"<allowed commands>", joined(self+" memory ", allowed)+", "+joined(self+" skills ", drafting), "<asked commands>", joined(self+" memory ", asked)+", "+joined("om memory ", asked),
		"<start>", quote(hookCommand(self, "start")), "<prompt>", quote(hookCommand(self, "prompt")))
	failed := map[string]bool{} // the files that could not be written, each said once
	for _, a := range agents {
		dir := filepath.Join(c.home, a.folder)
		if moved := os.Getenv(a.variable); moved != "" {
			dir = filepath.Join(moved, a.under)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			fmt.Fprintf(c.stdout, "%s\tnot found\t%s\n", a.name, oneLine(filepath.Join(dir, a.file)))
			continue
		}
		// The files are chosen before any is written, so a write does not move the line.
		files := []kept{{path: filepath.Join(dir, a.file), text: line}}
		switch other, instead := filepath.Join(dir, a.override), filepath.Join(c.home, a.instead); {
		case a.own:
			files[0].kind, files[0].text = ours, line+"\n"
		case a.override != "" && blank(other):
			files = append(files, kept{path: other, old: true})
		case a.override != "":
			files = []kept{{path: other, text: line}, {path: files[0].path, old: true}}
		case a.instead != "" && !there(files[0].path) && there(instead):
			files[0].path = instead
		}
		if a.text != "" {
			files = append(files, kept{path: filepath.Join(dir, a.allow), kind: ours, text: texts.Replace(a.text)})
		} else if a.allow != "" {
			files = append(files, kept{path: filepath.Join(dir, a.allow), kind: settings, text: self})
			// Claude Code's sandbox on Linux lets a command write only a folder that is there
			// when the session starts, so the store's folders are made now, empty. They are never removed.
			for _, folder := range []string{"memory", "scratch", "drafts"} {
				if store := filepath.Join(c.home, ".openmachine", folder); !status && !remove {
					if err := os.MkdirAll(store, 0o700); err != nil {
						fmt.Fprintf(c.stderr, "om: cannot write %s: %s\n", oneLine(store), reason(err))
						failed[store] = true
					}
				}
			}
		}
		if a.hooks != "" && a.own {
			files = append(files, kept{path: filepath.Join(dir, a.hooks), kind: ours, text: texts.Replace(kiroHooks)})
		} else if a.hooks != "" && a.named {
			files = append(files, kept{path: filepath.Join(dir, a.hooks), kind: named, text: self})
		} else if a.hooks != "" {
			files = append(files, kept{path: filepath.Join(dir, a.hooks), kind: hooked, text: self})
		}
		for _, f := range files {
			if !status && (remove || !f.old) {
				if err := f.turn(!remove); err != nil && !failed[f.path] {
					fmt.Fprintf(c.stderr, "om: cannot write %s: %s\n", oneLine(f.path), reason(err))
					failed[f.path] = true
				}
			}
		}
		// How it stands is read back from the file the line is in, whatever was written: the
		// line is what has the agent use the store, so while it stays the agent is on, even
		// when an entry is missing or could not be taken out. The line an older om wrote, or one
		// that names another om, has it on too: setup run again then writes this om's.
		state := "off"
		if text, _, err := contents(files[0].path); err == nil && holdsLine(string(text)) {
			state = "on"
		}
		fmt.Fprintf(c.stdout, "%s\t%s\t%s\n", a.name, state, oneLine(files[0].path))
	}
	if len(failed) > 0 {
		return errSaid
	}
	return nil
}

// fullPath is the full path of the om started as self, which the line and the entries
// name: self, or where PATH has it when it names no folder.
func fullPath(self string) (string, error) {
	if !strings.Contains(self, "/") {
		found, err := exec.LookPath(self)
		if err != nil {
			return "", fmt.Errorf("cannot find %s on PATH: start om by its full path", oneLine(word(self)))
		}
		self = found
	}
	if !filepath.IsAbs(self) || control(self) {
		return "", fmt.Errorf("%s is not a full path a line can name: start om by its full path", oneLine(word(self)))
	}
	return self, nil
}

// oneLine is a path as om prints it, on one line and in one field.
func oneLine(path string) string {
	return printable(strings.NewReplacer("\n", `\n`, "\t", `\t`).Replace(path))
}

func there(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// blank reports whether the file at path holds no text, or is missing. One that cannot be
// read is not known to be blank.
func blank(path string) bool {
	data, _, err := contents(path)
	return err == nil && strings.TrimSpace(string(data)) == ""
}

// contents returns what the file at path holds, and whether a file is there. What is there
// and is no file, or cannot be read, is an error: it is never taken for a missing file.
func contents(path string) ([]byte, bool, error) {
	switch info, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case !info.Mode().IsRegular():
		return nil, false, errors.New("it is not a file")
	}
	data, err := os.ReadFile(path)
	return data, err == nil, err
}

// turn makes the file what memory on, or off, needs of it, and writes nothing when it is so
// already.
func (f kept) turn(on bool) error {
	old, was, err := contents(f.path)
	if err != nil {
		return err
	}
	text, stays, err := f.turned(old, was, on)
	switch {
	case err != nil:
		return err
	case stays == was && bytes.Equal(text, old):
		return nil
	case !stays:
		return os.Remove(f.path)
	}
	return replace(f.path, text)
}

// turned returns what the file holds once memory is on, or off, in it, given what it holds
// now, and whether it is then a file at all.
func (f kept) turned(old []byte, was, on bool) ([]byte, bool, error) {
	switch {
	case f.kind == ours && on:
		return []byte(f.text), true, nil
	case f.kind == ours, !was && !on:
		return nil, false, nil
	case f.kind == theirs && on:
		return []byte(lined(string(old), f.text)), true, nil
	case f.kind == theirs:
		return []byte(unlined(string(old), "")), true, nil
	case was && !json.Valid(old):
		return nil, false, errors.New("not a JSON object")
	}
	text, changed := old, false
	if !was {
		text = []byte("{}")
	}
	if f.kind == named {
		var val []byte
		if on {
			val = []byte(`{"SessionStart":[{"type":"command","command":` + quote(hookCommand(f.text, "antigravity")) + `,"timeout":10}]}`)
		}
		var err error
		if text, changed, err = keyed(text, "om-memory", val); err != nil {
			return nil, false, err
		}
	} else {
		// edit has the list that keys name hold what leaf leaves in it.
		edit := func(keys []string, in bool, leaf func([]json.RawMessage) ([]json.RawMessage, bool)) error {
			next, did, err := listed(text, keys, 0, in, leaf)
			if err == nil {
				text, changed = next, changed || did
			}
			return err
		}
		if f.kind == settings {
			// Each value is the keys of its list, then itself. An older om's values come out once the
			// new ones are in, and all of them when memory is turned off.
			var values [][]string
			for _, name := range allowed {
				values = append(values, []string{"permissions", "allow", "Bash(" + f.text + " memory " + name + " *)"})
			}
			for _, name := range drafting {
				values = append(values, []string{"permissions", "allow", "Bash(" + f.text + " skills " + name + " *)"})
			}
			for _, om := range []string{f.text, "om"} {
				for _, name := range asked {
					values = append(values, []string{"permissions", "ask", "Bash(" + om + " memory " + name + " *)"})
				}
			}
			for _, folder := range []string{"memory", "scratch", "drafts"} {
				values = append(values, []string{"sandbox", "filesystem", "allowWrite", "~/.openmachine/" + folder})
			}
			n := len(values)
			values = append(values, []string{"permissions", "allow", "Bash(" + f.text + " memory *)"}, []string{"sandbox", "filesystem", "allowWrite", "~/.openmachine"})
			for i, value := range values {
				if err := edit(value[:len(value)-1], on && i < n, valued(value[len(value)-1], on && i < n)); err != nil {
					return nil, false, err
				}
			}
		}
		// Each event's list holds om's group once: with no matcher, so at every source of the event.
		for _, event := range hookEvents {
			var group []byte
			if on {
				group = []byte(`{"hooks":[{"type":"command","command":` + quote(hookCommand(f.text, event[1])) + `,"timeout":10}]}`)
			}
			if err := edit([]string{"hooks", event[0]}, on, grouped(group)); err != nil {
				return nil, false, err
			}
		}
	}
	if !changed {
		return old, was, nil
	}
	var indented bytes.Buffer
	json.Indent(&indented, text, "", "  ")
	if !was || bytes.HasSuffix(old, []byte("\n")) {
		indented.WriteByte('\n')
	}
	return indented.Bytes(), true, nil
}

// replace writes data as the file at path, whole or not at all: to a temporary file beside
// it, renamed over it. A link is followed to its file and stays a link. A file there keeps
// its mode, and is left when the person made it read-only; a new one is 0644.
func replace(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if file, err := filepath.EvalSymlinks(path); err == nil {
		info, err := os.Stat(file)
		if err != nil {
			return err
		}
		writable, err := os.OpenFile(file, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		writable.Close()
		path, mode = file, info.Mode().Perm()
	} else if _, err := os.Lstat(path); err == nil {
		return errors.New("it is a link that leads to no file")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".om-memory-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// unbroken is one line of a file without its line break.
func unbroken(piece string) string {
	return strings.TrimSuffix(strings.TrimSuffix(piece, "\n"), "\r")
}

// setups reports whether text is the line as setup writes it, or wrote it before, whatever
// om it names.
func setups(text string) bool {
	return slices.ContainsFunc(lineTexts, func(around [2]string) bool {
		om, starts := strings.CutPrefix(text, around[0])
		om, ends := strings.CutSuffix(om, around[1])
		_, one := spelled(om)
		return starts && ends && one
	})
}

// spelled is the name that om spells, and whether om is one shell word as word writes it.
func spelled(om string) (string, bool) {
	name := om
	if len(om) > 1 && om[0] == '\'' && om[len(om)-1] == '\'' {
		name = strings.ReplaceAll(om[1:len(om)-1], `'\''`, "'")
	}
	return name, word(name) == om
}

// lined returns a person's text with the line in it once: setup's first line there, of any
// om and either text, becomes the line where it is, and any later one comes out as with
// unlined; with none, the line is added at the end after an empty line. Every other byte
// stays, and the text ends in a line break only if it did.
func lined(text, line string) string {
	if holdsLine(text) {
		return unlined(text, line)
	}
	end := "\n"
	if strings.Contains(text, "\r\n") {
		end = "\r\n"
	}
	switch {
	case text == "":
		return line + end
	case strings.HasSuffix(text, "\n"):
		return text + end + line + end
	}
	return text + end + end + line
}

// holdsLine reports whether text holds one of setup's lines, of any om and either text.
func holdsLine(text string) bool {
	return slices.ContainsFunc(strings.SplitAfter(text, "\n"), func(piece string) bool { return setups(unbroken(piece)) })
}

// unlined returns a person's text without setup's lines, each with an empty line just
// before it: what lined added to a text comes out to the byte. With keep, the first of them
// becomes keep where it is.
func unlined(text, keep string) string {
	var pieces []string
	for _, piece := range strings.SplitAfter(text, "\n") {
		switch was := unbroken(piece); {
		case !setups(was):
			pieces = append(pieces, piece)
			continue
		case keep != "":
			pieces, keep = append(pieces, keep+piece[len(was):]), ""
			continue
		}
		empty := ""
		if n := len(pieces); n > 0 && pieces[n-1] != "" && unbroken(pieces[n-1]) == "" {
			empty, pieces = pieces[n-1], pieces[:n-1]
		}
		// A line that ended the text with no line break takes the one before it: the one
		// lined added, which is the empty line's, so a carriage return of the person's stays.
		if n := len(pieces); n > 0 && !strings.HasSuffix(piece, "\n") && empty != "" {
			pieces[n-1] = strings.TrimSuffix(pieces[n-1], empty)
		} else if n > 0 && !strings.HasSuffix(piece, "\n") {
			pieces[n-1] = unbroken(pieces[n-1])
		}
	}
	return strings.Join(pieces, "")
}

// A member is one key of a JSON object, and its value, each as it is written.
type member struct {
	key   string // the key it is found by
	name  []byte
	value json.RawMessage
}

// members splits the text of a JSON object into its members, in order, or reports that it
// is no object. raw is valid JSON.
func members(raw []byte) ([]member, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := decoder.Token(); start != json.Delim('{') {
		return nil, false
	}
	var list []member
	for decoder.More() {
		from := decoder.InputOffset()
		key, _ := decoder.Token()
		m := member{key: key.(string), name: raw[from:decoder.InputOffset()]}
		m.name = m.name[bytes.IndexByte(m.name, '"'):]
		decoder.Decode(&m.value)
		list = append(list, m)
	}
	return list, true
}

// valued is the change to a list that puts the string value in it, or takes it out.
func valued(value string, in bool) func([]json.RawMessage) ([]json.RawMessage, bool) {
	is := func(element json.RawMessage) bool {
		var text string
		return json.Unmarshal(element, &text) == nil && text == value
	}
	return func(list []json.RawMessage) ([]json.RawMessage, bool) {
		switch has := slices.ContainsFunc(list, is); {
		case in && !has:
			return append(list, json.RawMessage(quote(value))), true
		case !in && has:
			return slices.DeleteFunc(list, is), true
		}
		return list, false
	}
}

// oms reports whether an element of an event's list is om's group: one whose hooks hold
// exactly one handler, and its command is om memory hook start or prompt, then || true, for
// any om: one shell word whose file name is om.
func oms(element json.RawMessage) bool {
	var group struct{ Hooks []struct{ Command string } }
	if json.Unmarshal(element, &group) != nil || len(group.Hooks) != 1 {
		return false
	}
	for _, event := range hookEvents {
		if om, ok := strings.CutSuffix(group.Hooks[0].Command, hookCommand("", event[1])); ok {
			name, one := spelled(om)
			return one && filepath.Base(name) == "om"
		}
	}
	return false
}

// grouped is the change to an event's list that leaves om's group in it once, as group: in
// the place of the first of om's, or last when it has none, so that no other group moves:
// Codex keeps a hook's approval by its place. With no group, om's groups go.
func grouped(group []byte) func([]json.RawMessage) ([]json.RawMessage, bool) {
	return func(list []json.RawMessage) ([]json.RawMessage, bool) {
		var next []json.RawMessage
		placed, changed := group == nil, false
		for _, element := range list {
			var written bytes.Buffer
			switch json.Compact(&written, element); {
			case !oms(element):
				next = append(next, element)
			case placed:
				changed = true
			default:
				next, placed, changed = append(next, group), true, changed || !bytes.Equal(written.Bytes(), group)
			}
		}
		if !placed {
			next, changed = append(next, group), true
		}
		return next, changed
	}
}

// listed returns the JSON object raw with the list that keys name from keys[depth] on as
// change leaves it, and whether that changed it: change gets the list's elements, and
// returns them as they are then. With in, an object or a list that is missing is made, and
// what is there in the place of one is refused; without it, that is left as it is. A list or
// an object the change leaves empty is dropped, but the top one: nil is a value to drop.
// Every other key and value stays as it is written, in its order.
func listed(raw []byte, keys []string, depth int, in bool, change func([]json.RawMessage) ([]json.RawMessage, bool)) ([]byte, bool, error) {
	var out bytes.Buffer
	if depth == len(keys) {
		var list []json.RawMessage
		if raw != nil && (raw[0] != '[' || json.Unmarshal(raw, &list) != nil) {
			if in {
				return nil, false, fmt.Errorf("%s is not a JSON list", strings.Join(keys, "."))
			}
			return raw, false, nil
		}
		list, changed := change(list)
		if !changed {
			return raw, false, nil
		} else if len(list) == 0 {
			return nil, true, nil
		}
		out.WriteByte('[')
		for i, element := range list {
			if i > 0 {
				out.WriteByte(',')
			}
			out.Write(element)
		}
		out.WriteByte(']')
		return out.Bytes(), true, nil
	}
	var list []member
	if raw != nil {
		object, ok := members(raw)
		if !ok && in && depth == 0 {
			return nil, false, errors.New("not a JSON object")
		} else if !ok && in {
			return nil, false, fmt.Errorf("%s is not a JSON object", strings.Join(keys[:depth], "."))
		} else if !ok {
			return raw, false, nil
		}
		list = object
	}
	// The last of a key written twice is the one a reader keeps.
	at := -1
	var inner []byte
	for i, m := range list {
		if m.key == keys[depth] {
			at, inner = i, m.value
		}
	}
	if at < 0 && !in {
		return raw, false, nil
	}
	inner, changed, err := listed(inner, keys, depth+1, in, change)
	if err != nil || !changed {
		return raw, false, err
	}
	switch {
	case at < 0:
		list = append(list, member{name: []byte(quote(keys[depth])), value: inner})
	case inner == nil && slices.ContainsFunc(list[:at], func(m member) bool { return m.key == keys[depth] }):
		// An earlier copy of the key would be read in its place, so the emptied one stays.
		if list[at].value = []byte("{}"); depth+1 == len(keys) {
			list[at].value = []byte("[]")
		}
	case inner == nil:
		if list = slices.Delete(list, at, at+1); len(list) == 0 && depth > 0 {
			return nil, true, nil
		}
	default:
		list[at].value = inner
	}
	out.WriteByte('{')
	for i, m := range list {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(m.name)
		out.WriteByte(':')
		out.Write(m.value)
	}
	out.WriteByte('}')
	return out.Bytes(), true, nil
}

// keyed returns the JSON object raw with its top-level key set to val (or removed when val
// is nil), and whether that changed it. Every other key and value stays as it is written, in
// its order.
func keyed(raw []byte, key string, val []byte) ([]byte, bool, error) {
	list, ok := members(raw)
	if !ok {
		if val != nil {
			return nil, false, errors.New("not a JSON object")
		}
		return raw, false, nil
	}
	var next []member
	placed, changed := val == nil, false
	for _, m := range list {
		if m.key != key {
			next = append(next, m)
			continue
		}
		if placed {
			changed = true
		} else {
			var written bytes.Buffer
			json.Compact(&written, m.value)
			next, placed, changed = append(next, member{name: m.name, value: val}), true, changed || !bytes.Equal(written.Bytes(), val)
		}
	}
	if !placed {
		next, changed = append(next, member{name: []byte(quote(key)), value: val}), true
	}
	if !changed {
		return raw, false, nil
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for i, m := range next {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(m.name)
		out.WriteByte(':')
		out.Write(m.value)
	}
	out.WriteByte('}')
	return out.Bytes(), true, nil
}
