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

// ValidSkillScope checks a personal choice received before the projects or groups arrive.
func ValidSkillScope(value string) bool {
	kind, name, _ := strings.Cut(value, ":")
	return value == "all" || kind == "project" && validLabel(name) || kind == "group" && domainName.MatchString(name)
}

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
	project := printable(oneLine(n.Project))
	text := "Compare " + scope + " records for " + n.Workload + " (" + printable(oneLine(strings.Join(n.Members, ", "))) + ")."
	text += " Draft from the " + project + " folder. Omit --scope to learn from the group. Use --scope project:" + word(project) + " for local records only."
	switch {
	case n.Wider != "":
		text += fmt.Sprintf(" Optional: %s does %s elsewhere. Read %s skill show %s SKILL.md. Only if it fits as it is and the person chooses to widen it: %s skill scope %s %s", n.Wider, n.Workload, self, n.Wider, self, n.Wider, scope)
	case n.Share:
		text += " Optional: only if steps match everywhere and the person chooses to share it, use --scope " + scope + "."
	}
	return text + "\n"
}

// Members returns the current projects a group approval would cover.
func (r *Records) Members(scope string) []string {
	name, ok := strings.CutPrefix(scope, "group:")
	if !ok || r.c.unread || len(r.c.hidden) > 0 || r.c.later > 0 {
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
			fmt.Fprintf(c.stdout, "Skills for this project. When a task matches one, first read %s skill show NAME SKILL.md:\n", c.self)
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

// Only the current project's approved matching terms go in the disposable
// session file. Never copy the prompt, procedure body or Memory text.
type skillCue struct {
	Name             string
	Workloads, Terms []string
}

func (c *command) skillCues(skills []Skill, project string) []skillCue {
	covers := c.scopes()
	var cues []skillCue
	for _, s := range skills {
		if s.Active && s.Scope != "" && covers(s.Scope, project) {
			cues = append(cues, skillCue{s.Name, s.Workloads, skillTerms(s.Description)})
		}
	}
	return cues
}

// Match a whole skill name before splitting identifiers into words.
// "ios-release" must not make "release" win on description overlap.
var skillNames = regexp.MustCompile(`[a-z0-9]+(-[a-z0-9]+)*`)

func (c *command) suggest(skills []skillCue, prompt string) string {
	if len(skills) == 0 || prompt == "" || len(prompt) > 64<<10 {
		return ""
	}
	exact := map[string]bool{}
	for _, name := range skillNames.FindAllString(strings.ToLower(prompt), -1) {
		exact[name] = true
	}
	words := map[string]bool{}
	for _, w := range skillTerms(prompt) {
		words[w] = true
	}
	all := func(name string) bool {
		if exact[name] {
			return true
		}
		parts := skillWords.FindAllString(strings.ToLower(name), -1)
		return len(parts) > 1 && !slices.ContainsFunc(parts, func(w string) bool { return !exact[w] })
	}
	var names []string
	best, overlap := 0, 0
	for _, s := range skills {
		priority := 1
		switch {
		case exact[s.Name] && strings.Contains(s.Name, "-"):
			priority = 5
		case strings.Contains(s.Name, "-") && all(s.Name):
			priority = 4
		case all(s.Name):
			priority = 3
		case slices.ContainsFunc(s.Workloads, all):
			priority = 2
		}
		if priority < best {
			continue
		}
		// Two occurrences of a term or two overlapping Han pairs are one clue.
		seen := map[string]bool{}
		previous := -2
		for i, w := range s.Terms {
			if len(w) < 4 || !words[w] || seen[w] || oneOf("when|with|this|that|from|your|into|what|where|which|have|will|only|then|should|using|project|skill|please|需要|使用|可以|时候|这个|一个|进行|如何", w) {
				continue
			}
			if r, _ := utf8.DecodeRuneInString(w); unicode.Is(unicode.Han, r) {
				if i == previous+1 && strings.HasSuffix(s.Terms[previous], string(r)) {
					continue
				}
				previous = i
			}
			seen[w] = true
		}
		if priority == 1 && len(seen) < 2 {
			continue
		}
		order := cmp.Compare(priority, best)
		if order == 0 && priority < 3 {
			order = cmp.Compare(len(seen), overlap)
		}
		if order < 0 {
			continue
		}
		if order > 0 {
			best, overlap = priority, len(seen)
			names = nil
		}
		names = append(names, word(s.Name))
	}
	switch len(names) {
	case 1:
		return "Keep the requested reply format. If relevant, read " + c.self + " skill show " + names[0] + " SKILL.md\n"
	case 2, 3:
		return "Possible project skills: " + strings.Join(names, ", ") + ". Read the matching one with " + c.self + " skill show NAME SKILL.md.\n"
	}
	return ""
}
