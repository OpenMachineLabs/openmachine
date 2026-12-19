package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// target resolves just this operation. An empty selector is the neutral brief,
// whereas "none" is an explicit personal task. Neither loads No Project.
func (c *command) target(selector string, links []binding, names labels) (key, revision string, err error) {
	kind, value, _ := strings.Cut(selector, ":")
	switch {
	case selector == "none":
		return noProject, "", nil
	case kind == "project" && value != "":
		key, err = names.resolve(value)
		return key, "", err
	case kind == "task" && value != "":
		previous, err := c.ref(value)
		if err != nil {
			return "", "", err
		}
		if previous.str("kind") != "task" || previous.standing != "standing" || previous.str("project") == "" {
			return "", "", errors.New("select a current, non-global task")
		}
		key = previous.str("project")
		if key != noProject && names[key] == "" {
			return "", "", errors.New("cannot verify the task project")
		}
		return key, "", nil
	case selector == "here", kind == "path" && value != "":
		p := c.place
		if kind == "path" {
			full, err := c.place.absolute(value)
			if err != nil {
				return "", "", err
			}
			path, err := filepath.EvalSymlinks(full)
			if err != nil {
				return "", "", err
			}
			info, err := os.Stat(path)
			if err != nil {
				return "", "", err
			}
			if !info.IsDir() {
				path = filepath.Dir(path)
			}
			p = locate(path, c.home)
			if p.key != c.place.key {
				return "", "", errors.New("target and launch folder must use the same Memory store")
			}
		}
		if p.dir == "" {
			return "", "", errors.New("cannot resolve the working folder")
		}
		b, err := p.bound(links)
		if err != nil {
			return "", "", err
		}
		if b == nil {
			return noProject, "", nil
		}
		if names[b.Key] != b.Label {
			return "", "", errors.New("conflicting project identity; check project folders")
		}
		return b.Key, b.Revision, nil
	default:
		return "", "", errors.New("--for takes here, path:PATH, project:KEY, task:ID or none")
	}
}

func (c *command) assign(d *doc, o options, old *doc) error {
	named := d.str("project")
	if o.global {
		if named != "" {
			return errors.New("--global keeps it for every project, but the document names project " + named + ". Remove one and run again")
		}
		if old != nil && old.str("project") != "" {
			return errors.New("a global item cannot replace project work")
		}
		d.set("project", nil)
		return nil
	}
	if old != nil && old.str("project") == "" {
		return errors.New("to replace a global item, use --global")
	}
	links, err := c.bindings()
	if err != nil {
		return err
	}
	names := c.labels(links)
	var key string
	if named != "" {
		key, err = names.resolve(named)
		if err != nil {
			return err
		}
	}
	switch {
	case o.target != "":
		selected, rev, err := c.target(o.target, links, names)
		if err != nil {
			return err
		}
		if rev != o.binding || rev != "" && named != selected {
			return errors.New("missing or stale folder selection; repeat the scoped brief and supply its project key and --binding")
		}
		if key != "" && !strings.EqualFold(key, selected) {
			return errors.New("target and project disagree")
		}
		if old != nil && old.str("kind") == "task" && strings.HasPrefix(o.target, "task:") && o.target != "task:"+old.id {
			return errors.New("the selected task and replaces must match")
		}
		key = selected
	case named == "" && old != nil:
		key = old.str("project")
	case named == "":
		if b, err := c.place.bound(links); err != nil {
			return err
		} else if b != nil {
			return fmt.Errorf("nothing saved. For work on this folder run %s memory brief --for here first. Otherwise choose --for project:KEY or --for none for personal or unclear work", c.self)
		}
		key = noProject
	}
	if old != nil && !strings.EqualFold(old.str("project"), key) {
		return fmt.Errorf("project %s cannot replace work in %s; save a separate item", key, old.str("project"))
	}
	if projectKey.MatchString(key) && names[key] != key {
		if names[key] == "" {
			return errors.New("conflicting or missing project label")
		}
		d.set("om_project_label", names[key])
	}
	d.set("project", key)
	c.project = key
	return nil
}
