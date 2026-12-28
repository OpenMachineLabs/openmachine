package memory

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Decisions are immutable. A revision gets a new ID. Keep neither the
// text nor a hash of the text after forget. Read withdrawal labels from
// the store while the old decision still exists.
type snapshot struct {
	Stamp, Scope string
	Seen         map[string]bool
	Skills       []skillCue `json:",omitempty"`
}

type session struct {
	dir, name  string
	last, next snapshot
	prompt     string // current submission only, never saved
}

func sessionDir(home string) string { return filepath.Join(home, ".openmachine", "memory-sessions") }

var sessionFile = regexp.MustCompile(`^session-[a-f0-9]{64}$`)

// Session files are disposable. Never prune the person's memory.
func pruneSessions(dir string, all bool) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !sessionFile.MatchString(f.Name()) || !f.Type().IsRegular() {
			continue
		}
		if info, err := f.Info(); err == nil && (all || time.Since(info.ModTime()) > 30*24*time.Hour) {
			os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

func (c *command) refreshing() bool {
	return c.hook == "refresh" || c.hook == "codex-refresh"
}

// SessionStart seeds the comparison. Only Claude's first handler writes.
// On submission compare directory times before opening any memory files.
func (c *command) checkSession() (*session, bool) {
	refresh := c.refreshing()
	if !refresh && c.hook != "codex" && c.hook != claudeStart[0] {
		return nil, false
	}
	var in struct {
		ID     string          `json:"session_id"`
		Prompt json.RawMessage `json:"prompt"`
	}
	if c.stdin == nil || json.NewDecoder(io.LimitReader(c.stdin, 8<<20)).Decode(&in) != nil || in.ID == "" {
		return nil, refresh
	}
	s := &session{dir: sessionDir(c.home), name: "session-" + digest([]byte(in.ID))}
	// A client may submit structured content. Keep decision delivery
	// independent of the optional text used for skill discovery.
	if refresh && c.grown != nil && c.place.key == "" {
		if json.Unmarshal(in.Prompt, &s.prompt) != nil {
			s.prompt = ""
		}
	}
	// Take the stamp before loading so a concurrent change is retried.
	times := folderStamp(c.root, "knowledge", "events")
	// The skill lock is atomically replaced on install, sync, scope and
	// enable/disable. Use its file stamp, never the skill store on a hit.
	if c.grown != nil && c.place.key == "" {
		path := filepath.Join(c.home, ".openmachine", "skills.lock")
		if info, err := os.Stat(path); err == nil {
			dev, ino, _, _ := fileID(path)
			times += fmt.Sprintf(" skills %d %d %d %d", dev, ino, info.ModTime().UnixNano(), info.Size())
		}
	}
	dev, ino, _, _ := fileID(c.place.top)
	times += fmt.Sprintf(" top %d %d", dev, ino)
	if c.place.repo != "" {
		git := filepath.Join(c.place.top, ".git")
		if c.place.repo != c.place.top && !isFile(filepath.Join(git, "HEAD")) {
			git = c.place.top // a worktree of a bare repository
		}
		for _, name := range []string{"config", "HEAD", "shallow", "refs/heads"} {
			if info, err := os.Stat(filepath.Join(git, name)); err == nil {
				times += fmt.Sprintf(" %s %d", name, info.ModTime().UnixNano())
			}
		}
	}
	s.next.Stamp = digest([]byte(strings.Join([]string{c.root, c.place.dir, c.place.repo, c.place.top, readComputer(c.home).self, times}, "\x00")))
	if !refresh {
		pruneSessions(s.dir, false)
	} else if root, err := os.OpenRoot(s.dir); err == nil {
		data, err := readRegular(root, s.name)
		root.Close()
		if err != nil || json.Unmarshal(data, &s.last) != nil {
			s.last = snapshot{}
		} else if s.last.Seen != nil && s.last.Stamp == s.next.Stamp {
			return s, true
		}
	}
	return s, false
}

func (s *session) deliver(c *command, b binding, decided []*doc, workloads map[string][]*doc, render func(int) section) error {
	s.next.Scope = digest([]byte(c.root + "\x00" + b.Key + "\x00" + b.Revision))
	s.next.Seen = make(map[string]bool)
	changed, ok := s.changes(c, decided, workloads)
	var err error
	switch {
	case !ok || len(changed) > briefBytes || changed != "" && len(changed) >= len(render(0).text):
		err = c.pages(c.self+" memory brief", "", false, render)
	case changed != "" || c.suggestion != "":
		err = c.sendContext("UserPromptSubmit", changed)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	// Optional cues must never make the decision snapshot unreadable.
	if len(s.next.Skills) > 0 {
		if encoded, _ := json.Marshal(s.next); len(encoded) >= maxDoc {
			s.next.Skills = nil
		}
	}
	return saveState(s.dir, s.name, s.next)
}

func (s *session) changes(c *command, decided []*doc, workloads map[string][]*doc) (string, bool) {
	var add, remove strings.Builder
	kinds := map[string]bool{}
	replaced := map[string]bool{}
	compare := s.last.Seen != nil && s.last.Scope == s.next.Scope
	track := func(d *doc) bool {
		s.next.Seen[d.id] = true
		return compare && !s.last.Seen[d.id]
	}
	for _, d := range decided {
		if track(d) {
			replaced[d.scope()] = true
			fmt.Fprintln(&add, decision(d, c.self))
		}
	}
	for name, docs := range workloads {
		for _, d := range docs {
			if track(d) {
				kinds[name] = true
			}
		}
	}
	if !compare {
		return "", false
	}
	for _, id := range slices.Sorted(maps.Keys(s.last.Seen)) {
		if s.next.Seen[id] {
			continue
		}
		if c.skipped[id] {
			s.next.Seen[id] = true
			continue
		}
		d := c.byID[id]
		if d == nil || d.forgotten() {
			return "", false
		}
		if kind := d.str("workload"); workloadName.MatchString(kind) {
			kinds[kind] = true
			continue
		}
		if !replaced[d.scope()] {
			status := "removed, now unset"
			if d.standing == "unknown" || d.standing == "disputed" {
				status = d.standing + ", verify before relying on it"
			}
			fmt.Fprintf(&remove, "%s: %s.\n", decisionLabel(d, c.self), status)
		}
	}
	var text strings.Builder
	if remove.Len() > 0 {
		text.WriteString("Discard these previous values, even if repeated in the conversation:\n" + remove.String())
	}
	if add.Len() > 0 {
		text.WriteString("Current decisions (replace any earlier values for these scopes):\n" + add.String())
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		fmt.Fprintf(&text, "Discard previous %s workload decisions here. Before that work run %s memory brief --workload %s\n", kind, c.self, kind)
	}
	if text.Len() == 0 {
		return "", true
	}
	return "Current folder memory. Apply silently. Follow the requested reply format without recapping changes.\n" + text.String(), true
}
