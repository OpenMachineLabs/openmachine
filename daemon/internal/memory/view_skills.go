package memory

import (
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

// SkillPage is the snapshot supplied by om skill. The viewer owns project
// names and group membership, but does not open or interpret the skill store.
type SkillPage struct {
	Name, Scope, Status, Detail, Description, Workload string
	Source, Version, Date, Via                         string
	Revision                                           int64
	History                                            []SkillVersion
	Files                                              []SkillFile
}

type SkillVersion struct {
	ID, At  string
	Current bool
}

type SkillFile struct{ Path, Text string }

// ViewSkills uses the same terminal and search as Memory View. Re-read on
// publication of a lock or draft or a change to the project directory.
func ViewSkills(home string, tty *Terminal, in io.Reader, out, stderr io.Writer, read func() ([]SkillPage, error), watch ...string) error {
	root := storeRoot(home)
	version := func() string {
		s := folderStamp(root, "knowledge", "events")
		for _, file := range watch {
			if info, err := os.Stat(file); err == nil {
				dev, ino, _, _ := fileID(file)
				s += fmt.Sprintf(" %s %d %d %d %d", file, dev, ino, info.ModTime().UnixNano(), info.Size())
			}
		}
		return s
	}
	v := newViewer()
	v.open["global"] = true
	err := v.run(tty, in, out, version, func() shelf {
		items, err := read()
		if err != nil {
			return shelf{err: err}
		}
		return skillShelf(home, items)
	})
	io.WriteString(stderr, v.said)
	return err
}

// Index a skill under exactly one scope. Its main page is SKILL.md;
// companion files are searchable leaves under the same page.
func skillShelf(home string, items []SkillPage) shelf {
	var warn strings.Builder
	root := storeRoot(home)
	store := load(root, nil, &warn)
	links, err := (&command{home: home, root: root}).bindings()
	if err != nil {
		return shelf{err: err}
	}
	s := shelf{said: warn.String(), display: store.labels(links).forView(links, home), skills: map[string]*SkillPage{},
		byID: map[string]*doc{}, lower: map[*doc]string{}, isKey: map[string]bool{"since": true, "id": true}}
	s.in, s.member = store.grouped()
	s.keyList = []string{"file", "name", "scope", "source", "status", "version", "workload"}
	for _, key := range s.keyList {
		s.isKey[key] = true
	}
	for i := range items {
		p := &items[i]
		kind, name, _ := strings.Cut(p.Scope, ":")
		owner := "global"
		switch {
		case p.Scope == "":
		case kind == "project" && validLabel(name):
			owner = p.Scope
			s.display[owner] = s.name(name)
		case kind == "group" && domainName.MatchString(name):
			owner = groupsKey + "/" + name
			if _, ok := s.in[name]; !ok {
				s.in[name] = nil
			}
			s.display[owner] = "Groups › " + name
		default:
			owner = "/unknown"
			s.display[owner] = "Unknown scope"
			if p.Status == "active" {
				p.Status = "unavailable"
			}
		}
		id := owner + "/" + p.Name
		if p.Status == "draft" {
			id += "@draft"
		}
		s.skills[id] = p
		if !strings.HasPrefix(owner, groupsKey+"/") && !slices.Contains(s.domains, owner) {
			s.domains = append(s.domains, owner)
		}
		var versions []string
		if p.Revision > 0 {
			versions = append(versions, fmt.Sprintf("#%d", p.Revision))
		}
		if p.Version != "" {
			versions = append(versions, p.Version)
		}
		add := func(key, title, file, body string) {
			d := &doc{id: key, domain: id, folder: "skills", text: body, standing: p.Status, keys: s.keyList, val: map[string]any{
				"name": p.Name, "scope": s.name(owner), "source": p.Source, "version": versions, "workload": p.Workload,
				"title": title, "created": p.Date, "file": file, "kind": p.Status,
			}}
			s.byID[key] = d
			s.all = append(s.all, d)
			s.lower[d] = strings.ToLower(strings.Join([]string{p.Name, p.Status, p.Source, s.name(owner), p.Scope, p.Workload, strings.Join(versions, " "), file, body}, "\n"))
		}
		var main string
		for _, f := range p.Files {
			if f.Path == "SKILL.md" {
				main = f.Text
				continue
			}
			add(id+"/"+f.Path, path.Base(f.Path), f.Path, f.Text)
		}
		add(id, p.Name, "SKILL.md", main)
	}
	slices.SortFunc(s.domains, func(a, b string) int { return byName(s.name(a), s.name(b)) })
	return s
}

func (v *viewer) skillRows() {
	// A matching companion file also keeps its skill and every ancestor.
	v.visible = map[string][]*doc{}
	for _, d := range v.all {
		if d.id != d.domain && v.matches(d, v.filter) {
			v.visible[d.domain] = append(v.visible[d.domain], d)
		}
	}
	for _, d := range v.all {
		if d.id != d.domain || len(v.visible[d.id]) == 0 && !v.matches(d, v.filter) {
			continue
		}
		owner := path.Dir(d.id)
		v.visible[owner] = append(v.visible[owner], d)
		v.total++
		if d.standing == "active" {
			v.used++
		}
	}
	v.count = v.total
	show := func(owner string, depth int) {
		docs := v.visible[owner]
		if len(docs) == 0 && v.query != "" {
			return
		}
		v.rows = append(v.rows, row{key: owner, depth: depth, n: len(docs)})
		if !v.isOpen(owner) {
			return
		}
		for _, d := range docs {
			files := v.visible[d.id]
			v.rows = append(v.rows, row{doc: d, key: d.id, depth: depth + 1, n: len(files)})
			if v.isOpen(d.id) {
				v.fileRows(d.id, files, depth+2)
			}
		}
	}
	if groups := v.skillGroups(); len(groups) > 0 {
		v.rows = append(v.rows, row{key: groupsKey, n: len(groups)})
		if v.isOpen(groupsKey) {
			for _, g := range groups {
				show(groupsKey+"/"+g, 1)
			}
		}
	}
	for _, owner := range v.domains {
		show(owner, 0)
	}
}

func (v *viewer) skillGroups() []string {
	groups := slices.Sorted(maps.Keys(v.in))
	if v.query != "" {
		groups = slices.DeleteFunc(groups, func(g string) bool { return len(v.visible[groupsKey+"/"+g]) == 0 })
	}
	return groups
}

// Each folder has only its immediate children. Paths are the verified
// names in the version, never paths opened in response to input.
func (v *viewer) fileRows(parent string, files []*doc, depth int) {
	dirs := map[string][]*doc{}
	for _, d := range files {
		name, _, dir := strings.Cut(strings.TrimPrefix(d.id, parent+"/"), "/")
		if dir {
			dirs[name] = append(dirs[name], d)
		} else {
			v.rows = append(v.rows, row{doc: d, depth: depth})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(dirs)) {
		key := parent + "/" + name
		v.visible[key] = dirs[name]
		v.rows = append(v.rows, row{key: key, n: len(dirs[name]), depth: depth})
		if v.isOpen(key) {
			v.fileRows(key, dirs[name], depth+1)
		}
	}
}
