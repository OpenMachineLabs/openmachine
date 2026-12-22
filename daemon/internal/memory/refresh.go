package memory

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// Keep only IDs and fingerprints on this machine. The store remains the
// source of the labels for withdrawals, even after an archive or dispute.
type snapshot struct {
	Stamp, Scope string
	Seen         map[string]string
}

type session struct {
	files      state.Store
	name       string
	last, next snapshot
}

// SessionStart seeds the comparison. Only Claude's first handler writes.
// On submission compare directory times before opening any memory files.
func (c *command) checkSession() (*session, bool) {
	if c.args[0] != "hook" {
		return nil, false
	}
	hook := c.args[1]
	refresh := hook == "refresh"
	if !refresh && hook != "codex" && hook != claudeStart[0] {
		return nil, false
	}
	var in struct {
		ID string `json:"session_id"`
	}
	if c.stdin == nil || json.NewDecoder(io.LimitReader(c.stdin, 8<<20)).Decode(&in) != nil || in.ID == "" {
		return nil, refresh
	}
	s := &session{name: digest([]byte(in.ID))}
	s.files.Dir = filepath.Join(c.home, ".openmachine", "memory-sessions")
	// Take the stamp before loading so a concurrent change is retried.
	times := folderStamp(c.root, "knowledge", "events")
	s.next.Stamp = digest([]byte(strings.Join([]string{c.root, c.place.dir, readComputer(c.home).self, times}, "\x00")))
	if refresh {
		if err := s.files.ReadJSON(s.name, 8<<20, &s.last); err != nil {
			s.last = snapshot{}
		} else if s.last.Seen != nil && s.last.Stamp == s.next.Stamp {
			return nil, true
		}
	}
	return s, false
}

func (s *session) deliver(c *command, b binding, general, scoped brief, render func(int) section) error {
	s.next.Scope = digest([]byte(c.root + "\x00" + b.Key + "\x00" + b.Revision))
	s.next.Seen = make(map[string]string)
	changed, ok := s.changes(c, general, scoped)
	var err error
	switch {
	case !ok || len(changed) > briefBytes || changed != "" && len(changed) >= len(render(0).text):
		err = c.pages(c.self+" memory brief", "", false, render)
	case changed != "":
		err = c.sendChanges(changed)
	}
	if err != nil {
		return err
	}
	// Retry an incomplete read even when no directory timestamp changes.
	if c.unread || len(c.hidden) > 0 {
		s.next.Stamp = ""
	}
	if err := os.MkdirAll(s.files.Dir, 0700); err != nil {
		return err
	}
	return s.files.WriteJSON(s.name, s.next)
}

func (c *command) sendChanges(text string) error {
	_, err := fmt.Fprintf(c.stdout, `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":%s}}`+"\n", quote(text))
	return err
}

func (s *session) changes(c *command, general, scoped brief) (string, bool) {
	var add, remove strings.Builder
	kinds := map[string]bool{}
	replaced := map[string]bool{}
	compare := s.last.Seen != nil && s.last.Scope == s.next.Scope
	for _, part := range []brief{general, scoped} {
		for _, d := range part.decided {
			s.next.Seen[d.id] = fingerprint(d)
			if compare && s.last.Seen[d.id] != s.next.Seen[d.id] {
				replaced[d.scope()] = true
				fmt.Fprintln(&add, decision(d, c.self))
			}
		}
		for kind, docs := range part.kinds {
			for _, d := range docs {
				s.next.Seen[d.id] = fingerprint(d)
				if compare && s.last.Seen[d.id] != s.next.Seen[d.id] {
					kinds[kind] = true
				}
			}
		}
	}
	if !compare {
		return "", false
	}
	for _, id := range slices.Sorted(maps.Keys(s.last.Seen)) {
		if _, exists := s.next.Seen[id]; exists {
			continue
		}
		d := c.byID[id]
		if d == nil || fingerprint(d) != s.last.Seen[id] {
			return "", false
		}
		if kind := d.str("workload"); kind != "" {
			kinds[kind] = true
			continue
		}
		if !replaced[d.scope()] {
			fmt.Fprintln(&remove, decisionLabel(d, c.self)+": removed, now unset.")
		}
	}
	var text strings.Builder
	if remove.Len() > 0 {
		text.WriteString("Removed decisions. Discard their previous values even if repeated in the conversation:\n" + remove.String())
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
	return "OM memory update for the current folder.\n" + text.String(), true
}

func fingerprint(d *doc) string { return digest([]byte(d.scope() + "\x00" + d.str("claim"))) }
