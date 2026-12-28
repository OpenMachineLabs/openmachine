package memory

import (
	"fmt"
	"runtime"
	"strings"
	"time"
)

func (v *viewer) skillPage(t *text, d *doc, w int) {
	p := v.skills[d.domain]
	t.add(nil, wrap([]span{{title(d), bold + fg(255)}}, w)...)
	context := d.str("scope")
	if d.id != d.domain {
		context = p.Name
	}
	meta := []span{{"● " + p.Status, fg(hue(d))}, {"  ·  " + context, fg(246)}}
	if !v.props && p.Date != "" {
		meta = append(meta, span{"  ·  " + when(d, true), fg(246)})
	}
	t.add(nil, wrap(meta, w)...)
	if p.Detail != "" {
		t.add(nil, wrap([]span{{p.Detail, fg(246)}}, w)...)
	}
	body := strings.ReplaceAll(d.text, "\r\n", "\n")
	if d.id == d.domain {
		_, body, _ = strings.Cut(body, "\n---\n")
		if p.Description != "" {
			t.gap()
			t.add(nil, wrap(inline(p.Description, fg(254)), w)...)
		}
	}
	if v.props && len(p.Files) > 0 {
		p.properties(t, d.str("file"), w)
	}
	t.gap()
	if strings.HasSuffix(strings.ToLower(d.str("file")), ".md") {
		t.add(nil, markdown(strings.TrimSpace(body), w)...)
	} else {
		for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
			t.add(nil, wrap([]span{{strings.ReplaceAll(line, "\t", "    "), fg(252)}}, w)...)
		}
	}
}

func localMoment(raw string) string {
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return ""
	}
	return at.Local().Format("Jan 02, 2006  15:04")
}

func (p *SkillPage) properties(t *text, file string, w int) {
	t.gap()
	t.add(nil, []span{{"Properties", bold + fg(245)}})
	prop := func(key, val, detail string) {
		values := []span{{val, fg(252)}}
		if detail != "" {
			values = append(values, span{"  ·  " + detail, fg(246)})
		}
		for _, line := range wrap(values, w-13) {
			t.add(nil, append([]span{{fmt.Sprintf("%-13s", key), fg(244)}}, line...))
			key = ""
		}
	}
	if p.Revision > 0 {
		changes := "Initial version"
		if p.Revision > 1 {
			changes = plural(int(p.Revision-1), "change")
		}
		prop("Version", fmt.Sprintf("#%d", p.Revision), changes)
	} else if p.Version != "" {
		prop("Version", p.Version[:min(7, len(p.Version))], "")
	}
	if date := localMoment(p.Date); date != "" {
		if p.Status == "draft" {
			prop("Saved", date, "")
		} else {
			prop("Approved", date, p.Via)
		}
	}
	prop("Source", p.Source, plural(len(p.Files), "file"))
	if p.Workload != "" {
		prop("Workload", p.Workload, "")
	}
	if file != "SKILL.md" {
		prop("File", file, "")
	}
	local := "Local"
	if runtime.GOOS == "darwin" {
		local = "On this Mac"
	}
	if len(p.History) == 1 {
		prop(local, p.History[0].ID, localMoment(p.History[0].At))
	} else if len(p.History) > 1 {
		t.gap()
		count := plural(len(p.History), "version")
		if len(p.History) > 4 {
			count = "Latest 4 of " + count
		}
		t.add(nil, []span{{local, bold + fg(245)}, {"  " + count, fg(246)}})
		for _, k := range p.History[:min(4, len(p.History))] {
			line := []span{{k.ID, fg(247)}, {"   " + localMoment(k.At), fg(250)}}
			if k.Current {
				line[0].style = fg(79)
				line = append(line, span{"   current", fg(79)})
			}
			t.add(nil, wrap(line, w)...)
		}
	}
}

func (v *viewer) skillScope(t *text, r row, w int) {
	title := func(name string) { t.add(nil, wrap([]span{{name, bold + fg(255)}}, w)...) }
	note := func(msg string) { t.add(nil, wrap([]span{{msg, fg(246)}}, w)...) }
	heading := func(msg string) { t.gap(); t.add(nil, []span{{msg, bold + fg(110)}}) }
	list := func(g string) {
		for i, p := range v.in[g] {
			branch := "├─ "
			if i == len(v.in[g])-1 {
				branch = "└─ "
			}
			t.add(nil, wrap([]span{{branch, fg(243)}, {v.name(p), fg(252)}}, w)...)
		}
	}
	if r.key == groupsKey {
		title("Groups")
		note(plural(r.n, "group"))
		for _, g := range v.skillGroups() {
			t.gap()
			head := []span{{g, bold + fg(110)}, {"  " + plural(len(v.in[g]), "project"), fg(246)}}
			if n := len(v.visible[groupsKey+"/"+g]); n > 0 {
				head = append(head, span{" · " + plural(n, "shared skill"), fg(246)})
			}
			t.add(nil, wrap(head, w)...)
			list(g)
		}
		return
	}
	if r.depth >= 2 {
		title(strings.TrimPrefix(r.key, v.visible[r.key][0].domain+"/"))
		note(plural(r.n, "file"))
		t.gap()
		for _, d := range v.visible[r.key] {
			t.add(d, wrap([]span{{"● ", fg(hue(d))}, {strings.TrimPrefix(d.id, r.key+"/"), fg(252)}}, w)...)
		}
		return
	}
	title(v.name(r.key))
	g, group := strings.CutPrefix(r.key, groupsKey+"/")
	project, own := strings.CutPrefix(r.key, "project:")
	switch {
	case r.key == "global":
		note(plural(r.n, "skill") + " · all projects")
	case group:
		note(plural(r.n, "shared skill"))
	case own:
		note(plural(r.n, "project skill"))
	default:
		note(plural(r.n, "skill"))
	}
	t.gap()
	for _, d := range v.visible[r.key] {
		t.add(d, wrap([]span{{"● ", fg(hue(d))}, {label(d), fg(252)}, {"  " + when(d, false), fg(241)}}, w)...)
	}
	if group && len(v.in[g]) > 0 {
		heading("Projects")
		list(g)
	}
	if own && v.query == "" {
		seen := false
		owners := []string{"global"}
		for _, g := range groupsIn(v.member[foldProject(project)]) {
			owners = append(owners, groupsKey+"/"+g)
		}
		for _, key := range owners {
			n := 0
			for _, d := range v.visible[key] {
				if d.standing == "active" {
					n++
				}
			}
			if n > 0 {
				if !seen {
					heading("Also available")
					seen = true
				}
				note(v.name(key) + "  " + plural(n, "skill"))
			}
		}
	}
}

// Leave room for help and quit, even in the single-pane layout.
func (v *viewer) skillHints(w int) []string {
	var hints []string
	switch {
	case w < 36:
		return []string{"?", "help", "q", "quit"}
	case v.reading || v.zoom:
		hints = []string{"↑↓", "scroll", "←", "list"}
		if w >= 48 {
			hints = append(hints, "c", "copy")
		}
	case w < 56:
		hints = []string{"↑↓", "move", "/", "search"}
	default:
		hints = []string{"↑↓", "move", "→←", "open", "enter", "read", "/", "search"}
	}
	if w >= 88 {
		hints = append(hints, "z", "full width")
	}
	if w >= 72 {
		hints = append(hints, "p", "properties")
	}
	return append(hints, "?", "help", "q", "quit")
}
