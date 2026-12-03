package memory

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// A membership is a conclusion that om memory group writes in a project's folder: which
// groups the project is in, on the person's word. A project's groups are those of its newest
// live membership; with none, it is in no group, and with [], the person kept it alone.
func membership(d *doc) bool {
	_, ok := d.val["groups"].([]string)
	return ok && d.folder == "knowledge" && d.str("topic") == "group"
}

// memberships are each project's newest live membership, by its project in lower case.
func (s *store) memberships() map[string]*doc {
	newest := map[string]*doc{}
	for _, d := range s.docs {
		p := strings.ToLower(d.str("project"))
		if membership(d) && live(d) && (newest[p] == nil || d.stamp() > newest[p].stamp()) {
			newest[p] = d
		}
	}
	return newest
}

// groupsIn are the groups m gives its project: nil for no membership, so no group.
func groupsIn(m *doc) []string {
	if m == nil {
		return nil
	}
	return m.list("groups")
}

// shownGroups is how a change names a project's groups.
func shownGroups(groups []string) string {
	switch {
	case groups == nil:
		return "no group"
	case len(groups) == 0:
		return "alone"
	}
	return strings.Join(groups, "+")
}

// projects are the store's projects, once each with case ignored, as first read, sorted.
func (s *store) projects() []string {
	var projects []string
	for _, d := range s.docs {
		p := d.str("project")
		if d.folder != "events" && p != "" && !strings.EqualFold(p, "no-project") && !slices.ContainsFunc(projects, func(q string) bool { return strings.EqualFold(p, q) }) {
			projects = append(projects, p)
		}
	}
	slices.SortFunc(projects, byName)
	return projects
}

// byName orders projects by name, case ignored.
func byName(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }

// grouped are the groups some project is in, each with its projects as their memberships name
// them, sorted.
func (s *store) grouped() map[string][]string {
	in := map[string][]string{}
	for _, m := range s.memberships() {
		for _, g := range m.list("groups") {
			in[g] = append(in[g], m.str("project"))
		}
	}
	for _, projects := range in {
		slices.Sort(projects)
	}
	return in
}

// nameKey is a project's name as a group's name is matched with it.
func nameKey(p string) string { return slug(p, len(p)) }

// and joins words as a sentence lists them: a, b and c.
func and(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// asWords are values as words of a shell command.
func asWords(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = word(v)
	}
	return strings.Join(quoted, " ")
}

// said is the command line this command was given, to name it in a file it writes.
func (c *command) said() string { return c.self + " memory " + asWords(c.args) }

// author is who a change of groups is by: author, else the tool that runs om, else the person.
func (c *command) author(author string) string {
	if c.tool == "unknown" {
		return cmp.Or(author, "person")
	}
	return cmp.Or(author, c.tool)
}

// groups is om memory groups: each group and its projects, then those in no group; or, with
// history, the newest changes.
func (c *command) groups(history bool) error {
	c.load(nil, c.stderr)
	defer c.updates()
	if history {
		c.history()
		return nil
	}
	projects := c.projects()
	if len(projects) == 0 {
		fmt.Fprintln(c.stdout, "om memory groups: no projects yet.")
		return nil
	}
	rows, many := c.table()
	width := 0
	for _, row := range rows {
		width = max(width, len(row[0])+1)
	}
	fmt.Fprintf(c.stdout, "om memory groups: %s, %s\n", plural(len(projects), "project"), plural(len(c.grouped()), "group"))
	for _, row := range rows {
		line := fmt.Sprintf("%-*s", width-1, row[0])
		for i, p := range row[1:] {
			if i > 0 && len(line)+1+len(p) > 80 {
				fmt.Fprintln(c.stdout, line)
				line = strings.Repeat(" ", width-1)
			}
			line += " " + p
		}
		fmt.Fprintln(c.stdout, line)
	}
	if many {
		fmt.Fprintln(c.stdout, "+ in more than one group")
	}
	return nil
}

// table is what om memory groups lists, and view's Groups page: a row for each group, then one
// for the projects in no group, each a name with a colon and its projects, a + after one in
// two groups or more; and whether one is.
func (s *store) table() (rows [][]string, many bool) {
	in, current := s.grouped(), s.memberships()
	for _, g := range slices.Sorted(maps.Keys(in)) {
		rows = append(rows, append([]string{g + ":"}, in[g]...))
	}
	alone := []string{"no group:"}
	for _, p := range s.projects() {
		if len(groupsIn(current[strings.ToLower(p)])) == 0 {
			alone = append(alone, p)
		}
	}
	if len(alone) > 1 {
		rows = append(rows, alone)
	}
	for _, row := range rows {
		for i, p := range row[1:] {
			if len(groupsIn(current[strings.ToLower(p)])) > 1 {
				row[i+1], many = p+"+", true
			}
		}
	}
	return rows, many
}

// history prints the 20 newest changes of groups: when, by whom, the change and why, then
// what each project's groups were and became.
func (c *command) history() {
	var tokens []string
	lines := map[string][]string{}
	for _, d := range c.docs {
		token := d.str("group_change")
		project, _, from, to, ok := c.changed(d)
		if !ok || !idForm.MatchString("K-"+token) {
			continue
		}
		if lines[token] == nil {
			tokens = append(tokens, token)
			lines[token] = []string{fmt.Sprintf("%s-%s-%s %s %s: %s", token[:4], token[4:6], token[6:8], d.str("author"), token, d.str("reason"))}
		}
		lines[token] = append(lines[token], "  "+project+": "+shownGroups(from)+" -> "+shownGroups(to))
	}
	slices.Sort(tokens)
	for _, token := range slices.Backward(tokens[max(0, len(tokens)-20):]) {
		for _, line := range lines[token] {
			fmt.Fprintln(c.stdout, line)
		}
	}
}

// changed is what d, a file of a change of groups, did: it set project's groups from before to
// after, leaving left as the project's newest live membership, nil after an archive. ok is false
// for any other file.
func (c *command) changed(d *doc) (project string, left *doc, before, after []string, ok bool) {
	switch m := c.byID[d.str("target")]; {
	case membership(d):
		return d.str("project"), d, groupsIn(c.byID[d.str("supersedes")]), d.list("groups"), true
	case d.folder == "events" && d.str("type") == "archive" && m != nil && membership(m):
		return m.str("project"), nil, m.list("groups"), nil, true
	}
	return "", nil, nil, nil, false
}

// A change sets a project's groups: from its newest live membership, or none, to groups; nil
// archives that membership, which leaves the project in no group.
type change struct {
	project string
	from    *doc
	to      []string
}

// group is om memory group: it sets each project's groups to exactly name, adds name to them
// with also, or keeps each alone, on the person's word.
func (c *command) group(name string, projects []string, also bool, newNames []string, author, why string) error {
	if err := plain("--author", author); err != nil {
		return err
	} else if err := plain("--reason", why); err != nil {
		return err
	}
	for _, n := range newNames {
		if err := plain("--new-name", n); err != nil {
			return err
		}
	}
	c.load(nil, io.Discard)
	g, alone, known := strings.ToLower(name), name == "alone", c.grouped()
	switch {
	case !alone && g == "alone":
		return fmt.Errorf("alone cannot name a group. To take projects out of their groups: %s memory group alone PROJECT...", c.self)
	case g == "no-project" || slices.ContainsFunc(projects, func(p string) bool { return strings.EqualFold(p, "no-project") }):
		return errors.New("no-project holds what belongs to no project; it is never grouped")
	case !alone && !domainName.MatchString(g):
		return fmt.Errorf("a group name is 1 to 32 of a-z, 0-9 and -, not starting with -: %s is not one", name)
	}
	admitted := slices.ContainsFunc(newNames, func(n string) bool { return strings.ToLower(n) == g })
	for _, other := range slices.Sorted(maps.Keys(known)) {
		if !alone && !admitted && other != g && nearProject(other, g) {
			return fmt.Errorf("group %s is close to the group %s: use that name, or run again with --new-name %s", g, other, g)
		}
	}
	stored, current := c.projects(), c.memberships()
	var changes []change
	for _, p := range projects {
		i := slices.IndexFunc(stored, func(s string) bool { return strings.EqualFold(s, p) })
		if i < 0 {
			return fmt.Errorf("%s is not a project here%s; %s memory groups lists them", p, nearest(p, stored), c.self)
		}
		p = stored[i]
		from, to := current[strings.ToLower(p)], []string{}
		switch {
		case also:
			to = append(slices.Clone(groupsIn(from)), g)
			slices.Sort(to)
			to = slices.Compact(to)
		case !alone:
			to = []string{g}
		}
		if (from != nil && slices.Equal(from.list("groups"), to)) || slices.ContainsFunc(changes, func(ch change) bool { return ch.project == p }) {
			continue
		}
		changes = append(changes, change{p, from, to})
	}
	if len(changes) == 0 {
		fmt.Fprintln(c.stdout, "Nothing to change: each project is there already.")
		return nil
	}
	return c.apply(changes, c.author(author), cmp.Or(why, c.said()))
}

// nearest names, as a question, the project of projects nearest to p, or "" when there is none.
func nearest(p string, projects []string) string {
	if len(projects) == 0 {
		return ""
	}
	far := func(q string) int { return distance(strings.ToLower(p), strings.ToLower(q)) }
	return " (did you mean " + slices.MinFunc(projects, func(a, b string) int { return cmp.Compare(far(a), far(b)) }) + "?)"
}

// distance is how many characters to insert, delete or change to make a into b.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		last := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			change := 1
			if a[i-1] == b[j-1] {
				change = 0
			}
			last, row[j] = row[j], min(row[j]+1, row[j-1]+1, last+change)
		}
	}
	return row[len(b)]
}

// undo is om memory group --undo: each project the change token set, and nothing has changed
// since, back to what it was, as a change of its own.
func (c *command) undo(token, author string) error {
	if err := plain("--author", author); err != nil {
		return err
	}
	c.load(nil, io.Discard)
	current, found := c.memberships(), false
	var changes []change
	for _, d := range c.docs {
		if token == "" || d.str("group_change") != token {
			continue
		}
		found = true
		switch project, left, before, _, ok := c.changed(d); {
		case !ok:
		case current[strings.ToLower(project)] == left:
			changes = append(changes, change{project, left, before})
		default:
			fmt.Fprintf(c.stdout, "%s: changed since: left as it is\n", project)
		}
	}
	if !found {
		return fmt.Errorf("no group change %s: %s memory groups --history lists them", token, c.self)
	}
	if len(changes) == 0 {
		return nil
	}
	return c.apply(changes, c.author(author), c.said())
}

// apply writes changes as one change of groups, one file at a time, each whole; it prints each
// project changed, then how to take the change back. If a file cannot be written, it says how
// many projects changed, and how to finish or undo.
func (c *command) apply(changes []change, author, why string) error {
	for _, ch := range changes {
		if err := c.unknown(ch.project); err != nil {
			return err
		}
	}
	id, _ := newID("K")
	token := strings.TrimPrefix(id, "K-")
	for k, ch := range changes {
		if err := c.member(ch, author, why, token); err != nil {
			return fmt.Errorf("%v. %d of %d projects changed (change %s): run the same command again to finish, or %s memory group --undo %s", err, k, len(changes), token, c.self, token)
		}
		fmt.Fprintf(c.stdout, "%s: %s -> %s\n", ch.project, shownGroups(groupsIn(ch.from)), shownGroups(ch.to))
	}
	fmt.Fprintf(c.stdout, "Changed %s (change %s). To take it back: %s memory group --undo %s\n", plural(len(changes), "project"), token, c.self, token)
	return nil
}

// unknown refuses a change of project p while this om cannot tell what p's groups are: a
// knowledge file or folder it could not read may hold p's membership, or p's newest membership
// is one a later om wrote or changed, refused as a write naming the file. An older one under a
// newer live membership changes nothing.
func (c *command) unknown(p string) error {
	if path := c.hides(p); path != "" {
		return fmt.Errorf("%s cannot be read by this om and may hold the groups of %s: this om changes them only once it can read it", shownPath(path), p)
	}
	var newest *doc
	for _, d := range c.docs {
		if d.folder == "knowledge" && d.str("topic") == "group" && strings.EqualFold(d.str("project"), p) &&
			(live(d) || d.standing == "unknown") && (newest == nil || d.stamp() > newest.stamp()) {
			newest = d
		}
	}
	if newest == nil || live(newest) {
		return nil
	}
	_, err := c.ref(newest.id)
	return err
}

// hides returns a knowledge folder or file this om could not read that may hold a membership of
// p, or "". A file holds none when its front matter gives another topic, or another project.
func (c *command) hides(p string) string {
	for _, path := range c.hidden {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= maxDoc {
			if text, err := os.ReadFile(path); err == nil && (other(string(text), "topic", "group") || other(string(text), "project", p)) {
				continue
			}
		}
		return path
	}
	return ""
}

// other reports whether text's front matter gives key, each time it gives it, a quoted value
// other than v, case ignored. A value cut short or not quoted may be v.
func other(text, key, v string) bool {
	front, _, _ := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---")
	given := false
	for _, line := range strings.Split(front, "\n") {
		k, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		if value, err := strconv.Unquote(strings.TrimSpace(value)); err != nil || strings.EqualFold(value, v) {
			return false
		}
		given = true
	}
	return given
}

// member writes one change of a project's groups: a membership that supersedes its newest live
// one, and an event by it that supersedes each other live one; or, for a change to nil, an
// archive of the newest.
func (c *command) member(ch change, author, why, token string) error {
	tag := "group_change: " + quote(token) + "\n"
	if ch.to == nil {
		_, err := c.write(ch.from.domain, "EV", event("archive", ch.from.id, "", why, author)+tag, "")
		return err
	}
	front := "topic: \"group\"\nclaim: " + quote(claimOf(ch.project, ch.to)) + "\nbasis: \"user_stated\"\nauthor: " + quote(author) +
		"\nproject: " + quote(ch.project) + "\ngroups: " + quoteList(ch.to) + "\n" + tag + "reason: " + quote(why) + "\n"
	if ch.from != nil {
		front += "supersedes: " + quote(ch.from.id) + "\n"
	}
	written, err := c.write(c.folder(ch.project), "K", front, "Written by "+c.said()+".\n")
	for _, d := range c.docs {
		if err == nil && d != written && d != ch.from && membership(d) && live(d) && strings.EqualFold(d.str("project"), ch.project) {
			_, err = c.write(d.domain, "EV", event("supersede", d.id, written.id, why, author)+tag, "")
		}
	}
	return err
}

// claimOf is a membership's claim.
func claimOf(p string, groups []string) string {
	switch len(groups) {
	case 0:
		return p + " is in no group."
	case 1:
		return p + " is in group " + groups[0] + "."
	}
	return p + " is in groups " + and(groups) + "."
}

// join follows a project's first write by this om: it puts the project in the group its name
// starts with, or, once, asks the agent to ask the person whether to group it with the
// projects named like it. A project named by its path is never matched by its name, and one
// whose membership a file this om could not read may hold is left as it is.
func (c *command) join(written *doc) {
	p := written.str("project")
	if p == "" || codedName.MatchString(p) {
		return
	}
	for _, d := range c.docs {
		if _, newer := d.val["om_version"]; d != written && strings.EqualFold(d.str("project"), p) && (newer || membership(d)) {
			return
		}
	}
	if c.hides(p) != "" {
		return
	}
	k, best := nameKey(p), ""
	grouped, current := c.grouped(), c.memberships()
	for g := range grouped {
		if (k == g || strings.HasPrefix(k, g+"-")) && len(g) > len(best) {
			best = g
		}
	}
	if best != "" {
		id, _ := newID("K")
		if err := c.member(change{p, nil, []string{best}}, c.author(""), p+" joined group "+best+" by its name", strings.TrimPrefix(id, "K-")); err != nil {
			fmt.Fprintf(c.stderr, "om: %v\n", err)
			return
		}
		fmt.Fprintf(c.stdout, "%s joined group %s by its name. If it does not belong there, on the person's word: %s memory group alone %s\n", p, best, c.self, word(p))
		return
	}
	// The other projects named like it: those of its first word, but those named by a path,
	// this place's older names and those the person kept alone.
	w, _, _ := strings.Cut(k, "-")
	var like, free []string
	in := map[string][]string{}
	for _, q := range c.projects() {
		m := current[strings.ToLower(q)]
		if strings.EqualFold(q, p) || codedName.MatchString(q) || c.ours(q, false) || m != nil && len(groupsIn(m)) == 0 || nameKey(q) != w && !strings.HasPrefix(nameKey(q), w+"-") {
			continue
		}
		like = append(like, q)
		if m == nil {
			free = append(free, q)
		}
		for _, g := range groupsIn(m) {
			in[g] = append(in[g], q)
		}
	}
	switch {
	case len(like) == 0:
	case len(in) == 1:
		for h, members := range in {
			add := append([]string{p}, free...)
			slices.SortFunc(add, byName)
			fmt.Fprintf(c.stdout, "%s's name starts like %s, of group %s. In your final message, ask the person once whether to add %s to group %s. For yes: %s memory group %s %s; for no: %s memory group alone %s\n",
				p, and(members), h, and(add), h, c.self, h, asWords(add), c.self, word(p))
		}
	case len(in) == 0 && domainName.MatchString(w) && w != "alone": // w holds no -, so it is never no-project
		all := append([]string{p}, like...)
		slices.SortFunc(all, byName)
		fmt.Fprintf(c.stdout, "%s's name starts like %s. In your final message, ask the person once whether to keep their memory together as group %s; later projects named %s-… then join it by themselves. For yes: %s memory group %s %s; for no: %s memory group alone %s\n",
			p, and(like), w, w, c.self, w, asWords(all), c.self, word(p))
	}
}
