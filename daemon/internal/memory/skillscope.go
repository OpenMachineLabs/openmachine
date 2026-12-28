package memory

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A skill's scope says where agents learn of it: "" for every project, project:KEY for one, or
// group:NAME for the projects now in a group. One this om does not know holds nowhere.

// ScopeOf is the scope of the project p, every project's for none.
func ScopeOf(p string) string {
	if p == "" {
		return ""
	}
	return "project:" + p
}

// Audience is who a skill of scope is for, as a person reads it.
func Audience(scope string) string {
	kind, name, _ := strings.Cut(scope, ":")
	switch {
	case scope == "":
		return "every agent on this computer"
	case kind == "group":
		return "agents working in the projects of group " + printable(oneLine(name))
	case kind == "project":
		return "agents working in project " + printable(oneLine(name))
	}
	return "a scope this om does not know"
}

// scopes returns whether a scope holds in a project, by the groups the projects are in now.
func (s *store) scopes() func(scope, project string) bool {
	_, current := s.grouped()
	return func(scope, project string) bool {
		if scope == "" {
			return true
		}
		kind, name, _ := strings.Cut(scope, ":")
		return project != "" && (kind == "project" && strings.EqualFold(name, project) ||
			kind == "group" && slices.Contains(groupsIn(current[foldProject(project)]), name))
	}
}

// A group with different skills for the same workload cannot presume
// either is shared. Never move a skill away from one of its projects.
func groupOffer(skills []Skill, workload string, members []string, groups map[string][]string, covers func(string, string) bool, latest time.Time) (share bool, wider string) {
	for _, s := range skills {
		if !slices.Contains(s.Workloads, workload) || !slices.ContainsFunc(members, func(p string) bool { return covers(s.Scope, p) }) {
			continue
		}
		if wider != "" || !s.Promoted || !s.Active || !latest.After(s.Used) || s.Edited != nil && s.Edited() {
			return false, ""
		}
		if name, ok := strings.CutPrefix(s.Scope, "group:"); ok {
			for _, p := range groups[name] {
				if !slices.Contains(members, p) {
					return false, ""
				}
			}
		}
		wider = s.Name
	}
	return wider == "", wider
}

// groupAdvice keeps a draft for its project by default. Sharing is the person's option.
func (n Candidate) groupAdvice(self string) string {
	if n.Group == "" {
		return ""
	}
	scope := "group:" + n.Group
	text := "Compare " + scope + " records for " + n.Workload + " (" + printable(oneLine(strings.Join(n.Members, ", "))) + "). Draft for this project: omit --scope, or if steps differ use --scope project:KEY for its records alone."
	switch {
	case n.Wider != "":
		text += fmt.Sprintf(" Optional: %s does %s elsewhere. Read %s skills show %s. Only if it fits as it is and the person chooses to widen it: %s skills scope %s %s", n.Wider, n.Workload, self, n.Wider, self, n.Wider, scope)
	case n.Share:
		text += " Optional: only if steps match everywhere and the person chooses to share it, use --scope " + scope + "."
	}
	return text + "\n"
}

// Members returns the current projects a group approval would cover.
func (r *Records) Members(scope string) []string {
	name, ok := strings.CutPrefix(scope, "group:")
	if !ok || r.c.unread {
		return nil
	}
	in, _ := r.c.grouped()
	return in[name]
}

// Includes reports whether a skill of the scope wide is already for all that scope is.
func (r *Records) Includes(wide, scope string) bool {
	p, one := strings.CutPrefix(scope, "project:")
	return wide == "" || strings.EqualFold(wide, scope) || one && r.c.scopes()(wide, p)
}

// Project is the project of the folder om runs in, "" for none, or why it cannot be told.
func (r *Records) Project() (string, error) {
	if r.unknown != nil {
		return "", fmt.Errorf("cannot tell this folder's project: %v. Name it with --scope project:KEY", r.unknown)
	}
	return r.project, nil
}

// Scope reads a scope as a command line gives it: all, project:KEY or group:NAME, of a project
// or a group the store has.
func (r *Records) Scope(value string) (string, error) {
	kind, name, _ := strings.Cut(value, ":")
	switch {
	case value == "all":
		return "", nil
	case kind == "project" && name != "":
		names, err := r.c.projectLabels()
		if err != nil {
			return "", err
		}
		key, err := names.resolve(name)
		if err == nil && key == noProject {
			err = errors.New("work of no project is no scope: use all, project:KEY or group:NAME")
		}
		return ScopeOf(key), err
	case kind == "group" && name != "":
		name = strings.ToLower(name)
		if in, _ := r.c.grouped(); len(in[name]) == 0 {
			return "", fmt.Errorf("no group %s: om memory groups lists them", printable(oneLine(name)))
		}
		return "group:" + name, nil
	}
	return "", errors.New("--scope takes all, project:KEY or group:NAME")
}

// from is the one project e comes from, "" for none or several.
func (r *Records) from(e Evidence) string {
	var only string
	for _, id := range e.IDs {
		d := r.c.byID[id]
		if d == nil {
			continue
		}
		switch p := d.str("project"); {
		case p == "" || strings.EqualFold(p, noProject) || strings.EqualFold(p, only):
		case only != "":
			return ""
		default:
			only = p
		}
	}
	return only
}

// Default is the scope of a new skill nobody gave one: the one project its evidence comes
// from, else the folder's.
func (r *Records) Default(e Evidence) string {
	if p := r.from(e); p != "" {
		return ScopeOf(p)
	}
	return ScopeOf(r.project)
}

// listSkills is the explicit catalogue. A search omits unrelated draft advice.
func (c *command) listSkills(skills []Skill, project, text string) {
	covers := c.scopes()
	words := strings.Fields(strings.ToLower(text))
	first := true
	for _, s := range skills {
		if !s.Active || s.Scope == "" || !covers(s.Scope, project) {
			continue
		}
		lower := strings.ToLower(s.Name + " " + strings.Join(s.Workloads, " ") + " " + s.Description)
		if slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(lower, w) }) {
			continue
		}
		if first {
			fmt.Fprintf(c.stdout, "Skills for this project. When a task matches one, first read %s skills show NAME:\n", c.self)
			first = false
		}
		fmt.Fprintf(c.stdout, "- %s: %s\n", s.Name, printable(oneLine(s.Description)))
	}
}

// Match locally before opening Memory on an otherwise unchanged turn.
// Only the command for a matching name leaves the hook, never the prompt
// or a skill's description. Keep identifiers next to CJK text distinct.
var skillWords = regexp.MustCompile(`[\p{Latin}\p{M}\p{N}]+|\p{Han}+|[^\P{L}\p{Latin}\p{Han}]+`)

// Chinese text often has no spaces between words. Compare adjacent pairs
// so a different sentence containing the same term still matches.
func skillTerms(text string) []string {
	var terms []string
	for _, w := range skillWords.FindAllString(strings.ToLower(text), -1) {
		r, n := utf8.DecodeRuneInString(w)
		if !unicode.Is(unicode.Han, r) || len(w) <= n {
			terms = append(terms, w)
			continue
		}
		for len(w) > n {
			_, size := utf8.DecodeRuneInString(w[n:])
			terms = append(terms, w[:n+size])
			w = w[n:]
			n = size
		}
	}
	return terms
}

type skillMatch struct {
	name, scope     string
	priority, terms int
}

func matchSkills(skills []Skill, prompt string) []skillMatch {
	if len(skills) == 0 || len(prompt) > 64<<10 {
		return nil
	}
	words := map[string]bool{}
	for _, w := range skillTerms(prompt) {
		words[w] = true
	}
	all := func(name string) bool {
		parts := skillWords.FindAllString(strings.ToLower(name), -1)
		return len(parts) > 0 && !slices.ContainsFunc(parts, func(w string) bool { return !words[w] })
	}
	var matches []skillMatch
	for _, s := range skills {
		if !s.Active || s.Scope == "" {
			continue
		}
		m := skillMatch{name: s.Name, scope: s.Scope}
		switch {
		case all(s.Name):
			m.priority = 3
		case slices.ContainsFunc(s.Workloads, all):
			m.priority = 2
		default:
			m.priority = 1
		}
		// Prefer more specific matches within each tier. Two occurrences
		// of one term, or two overlapping Han pairs, are not two clues.
		seen := map[string]bool{}
		previous := -2
		for i, w := range skillTerms(s.Description) {
			if len(w) < 4 || !words[w] || seen[w] || oneOf("when|with|this|that|from|your|into|what|where|which|have|will|only|then|should|using|project|skill|please|需要|使用|可以|时候|这个|一个|进行|如何", w) {
				continue
			}
			if r, _ := utf8.DecodeRuneInString(w); unicode.Is(unicode.Han, r) {
				if i == previous+1 {
					continue
				}
				previous = i
			}
			seen[w] = true
		}
		m.terms = len(seen)
		if m.priority > 1 || m.terms >= 2 {
			matches = append(matches, m)
		}
	}
	return matches
}

// Resolve scope before preferring a name or checking ambiguity. An unrelated
// project's skills must never mask a match in this one.
func (c *command) suggest(matches []skillMatch, project string) string {
	covers := c.scopes()
	var names []string
	var best skillMatch
	for _, m := range matches {
		order := cmp.Or(cmp.Compare(m.priority, best.priority), cmp.Compare(m.terms, best.terms))
		if !covers(m.scope, project) || order < 0 {
			continue
		}
		if order > 0 {
			best = m
			names = nil
		}
		names = append(names, word(m.name))
	}
	switch len(names) {
	case 1:
		return "Keep the requested reply format. If relevant, read " + c.self + " skills show " + names[0] + "\n"
	case 2, 3:
		return "Possible project skills: " + strings.Join(names, ", ") + ". Read the matching one with " + c.self + " skills show NAME.\n"
	}
	return ""
}
