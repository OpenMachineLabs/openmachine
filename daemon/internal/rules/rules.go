// Package rules reads and checks commands against an account's rules without
// running them. A Windows home selects Windows parsing on every platform.
package rules

import (
	"slices"
	"strings"
)

// Set holds what the target's account blocks on it.
// om checks every new session against them before Core runs it.
type Set struct {
	Head     string        `json:"head"` // Blocked by Open Machine on <machine>
	Foot     string        `json:"foot"` // who can change the rules
	Commands []CommandRule `json:"commands"`
	Files    []FileRule    `json:"files"`
	Writes   []Pattern     `json:"writes"` // the commands that change the files they name
	Uses     []Pattern     `json:"uses"`   // those that may name a No access file
	Copies   []string      `json:"copies"` // those that change only the last file they name
	Lock     *Lock         `json:"lock"`   // nil unless only listed commands run
}

// CommandRule stops a line one of whose commands its patterns hold, or that
// touches its paths at the level read.
type CommandRule struct {
	Title string    `json:"title"`
	Note  string    `json:"note"`
	Match []Pattern `json:"match"`
	Paths []string  `json:"paths"`
}

// FileRule stops a line one of whose commands touches its paths at its
// level, none or read.
type FileRule struct {
	Title string   `json:"title"`
	Note  string   `json:"note"`
	Level string   `json:"level"`
	Paths []string `json:"paths"`
}

// Pattern holds a command whose name matches its first token and whose words
// match each other one.
type Pattern struct {
	W    [][]string `json:"w"`    // tokens, each a list of alternatives
	Into []string   `json:"into"` // when not nil, what the command's output goes into matches one
	Not  bool       `json:"not"`  // an exception
}

// Lock runs only the commands that begin with an allowed one.
type Lock struct {
	Title string     `json:"title"`
	Note  string     `json:"note"`
	Allow [][]string `json:"allow"`
}

// Stop is what stops a session: a rule, the lock, or a line too long or too
// nested to check.
type Stop struct {
	Rule    string // the title of the rule or the lock; "" for a line not checked
	Lock    bool
	Message string // the lines its stderr gets
}

func (s *Stop) Error() string { return s.Message }

// Readable reports whether every level of r is none or read, every pattern
// has a token, every token and into an alternative, and every allowed command
// a word: om reads other rules as an unreadable policy.
func Readable(r *Set) bool {
	if r == nil {
		return true
	}
	patterns := slices.Concat(r.Writes, r.Uses)
	for _, rule := range r.Commands {
		patterns = append(patterns, rule.Match...)
	}
	empty := func(words []string) bool { return len(words) == 0 }
	return !slices.ContainsFunc(patterns, func(p Pattern) bool {
		return len(p.W) == 0 || slices.ContainsFunc(p.W, empty) || p.Into != nil && empty(p.Into)
	}) &&
		!slices.ContainsFunc(r.Files, func(f FileRule) bool { return f.Level != "none" && f.Level != "read" }) &&
		(r.Lock == nil || !slices.ContainsFunc(r.Lock.Allow, empty))
}

// Check returns what stops a session of kind with line, its exec command, on
// the machine whose user's home is home, or nil. A shell, sftp or forward is
// stopped only by the lock; nil rules stop nothing.
//
// A home with a drive, such as C:\Users\me, marks a Windows machine, whose
// lines and rules are read as docs/om.md's Rules section says; \* in a rule
// is still a star there.
func (r *Set) Check(kind, line, home string) *Stop {
	stop, _ := check(r, kind, line, home)
	return stop
}

// Session checks a new session and reports whether to hold its input for
// another check. A terminal is also a conversation, which only a lock stops.
func Session(r *Set, kind, line, home string, terminal bool) (stop *Stop, hold bool) {
	stop, commands := check(r, kind, line, home)
	if stop == nil && terminal {
		stop = r.Check("shell", "", home)
	}
	return stop, stop == nil && r != nil && (kind == "shell" && !terminal || sendsScript(commands))
}

// Keep the parsed commands for the input decision on an allowed exec.
func check(r *Set, kind, line, home string) (*Stop, []*command) {
	if r == nil {
		return nil, nil
	}
	if kind != "exec" {
		if r.Lock != nil {
			return r.stop(r.Lock.Title, r.Lock.Note, true), nil
		}
		return nil, nil
	}
	commands, ok := parse(line, windowsHome(home))
	if !ok {
		return &Stop{Message: r.Head + ": This line is too long or too nested to check.\r\nSend it as shorter commands.\r\n"}, nil
	}
	for _, rule := range r.Commands {
		for _, c := range commands {
			if held(rule.Match, c) || (len(rule.Paths) > 0 && r.touches("read", rule.Paths, c, home)) {
				return r.stop(rule.Title, rule.Note, false), nil
			}
		}
	}
	for _, rule := range r.Files {
		for _, c := range commands {
			if r.touches(rule.Level, rule.Paths, c, home) {
				return r.stop(rule.Title, rule.Note, false), nil
			}
		}
	}
	if r.Lock != nil {
		for _, c := range commands {
			if !c.part && len(c.words) > 0 && !slices.ContainsFunc(r.Lock.Allow, func(allowed []string) bool { return begins(allowed, c) }) {
				return r.stop(r.Lock.Title, r.Lock.Note, true), nil
			}
		}
	}
	return nil, commands
}

func (r *Set) stop(title, note string, lock bool) *Stop {
	message := r.Head + ": " + title + ".\r\n"
	if note != "" {
		message += note + "\r\n"
	}
	return &Stop{Rule: title, Lock: lock, Message: message + r.Foot + "\r\n"}
}

// SendsScript reports whether line runs what the connection's input holds:
// anywhere in it, a pipe's included, a shell given no
// -c and no file, su given no -c, or one of starts given nothing to run, such
// as bash -euo pipefail, cd /srv && bash -s or sudo -i, on the machine whose
// user's home is home.
func SendsScript(line, home string) bool {
	commands, _ := parse(line, windowsHome(home))
	return sendsScript(commands)
}

func sendsScript(commands []*command) bool {
	return slices.ContainsFunc(commands, func(c *command) bool {
		own, words := runs(c), c.words
		if shell, ok := starts[own]; ok {
			return len(c.skip) == 0 && (shell == "" || slices.ContainsFunc(words[1:], func(w string) bool {
				return w == "--shell" || w == "--login" || len(w) > 1 && w[0] == '-' && w[1] != '-' && strings.ContainsAny(w, shell)
			}))
		}
		if !shells[own] {
			return false
		}
		// A -c among a shell's options gives it a command; su hands the words after its user to the shell, so any -c does.
		if own == "su" {
			return commandAt(words) == 0
		}
		at := operand(words, 1)
		return commandAt(words[:at]) == 0 && (at == len(words) || slices.ContainsFunc(words[1:at], func(w string) bool {
			return strings.HasPrefix(w, "-") && strings.Trim(w[1:], letters) == "" && strings.Contains(w, "s")
		}))
	})
}
