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
func (c *command) target(selector string, links []binding, names labels) (binding, error) {
	kind, value, _ := strings.Cut(selector, ":")
	switch {
	case selector == "none":
		return binding{Key: noProject}, nil
	case kind == "project" && value != "":
		key, err := names.resolve(value)
		return binding{Key: key}, err
	case kind == "task" && value != "":
		previous, err := c.ref(value)
		if err != nil {
			return binding{}, err
		}
		if previous.str("kind") != "task" || previous.standing != "standing" || previous.str("project") == "" {
			return binding{}, errors.New("select a current, non-global task")
		}
		key := previous.str("project")
		if key != noProject && names[key] == "" {
			return binding{}, errors.New("cannot verify the task project")
		}
		return binding{Key: key}, nil
	case selector == "here", kind == "path" && value != "":
		p := c.place
		file := false
		if kind == "path" {
			full, err := c.place.absolute(value)
			if err != nil {
				return binding{}, err
			}
			path, err := filepath.EvalSymlinks(full)
			if err != nil {
				return binding{}, err
			}
			info, err := os.Stat(path)
			if err != nil {
				return binding{}, err
			}
			if !info.IsDir() {
				file = true
				path = filepath.Dir(path)
			}
			p = locate(path, c.home)
			if p.key != c.place.key {
				return binding{}, errors.New("target and launch folder must use the same Memory store")
			}
		}
		if p.dir == "" {
			return binding{}, errors.New("cannot resolve the working folder")
		}
		b, err := p.bound(links)
		if err != nil {
			return binding{}, err
		}
		if b == nil {
			return c.discover(p, file, links, names)
		}
		if b.Key == "" {
			return binding{Key: noProject}, nil
		}
		if names[b.Key] != b.Label {
			return binding{}, errors.New("conflicting project identity; check project folders")
		}
		return *b, nil
	default:
		return binding{}, errors.New("--for takes here, path:PATH, project:KEY, task:ID or none")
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
		b, err := c.target(o.target, links, names)
		if err != nil {
			return err
		}
		if b.Revision != o.binding || (b.Revision != "" && !b.Automatic && named != b.Key) {
			return errors.New("missing or stale folder selection; repeat the scoped brief and supply its project key and --binding")
		}
		if b.Automatic && bindingAt(links, b.Path) < 0 {
			if err := c.prepareProject(&b, key, names, links); err != nil {
				return err
			}
		}
		selected := b.Key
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
		} else if b != nil && b.Key != "" {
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
