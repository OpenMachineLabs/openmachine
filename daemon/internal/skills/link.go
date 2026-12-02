package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// folders are the folders agents read skills from on this computer: ~/.agents/skills,
// which nearly every agent reads, and Claude Code's own, when Claude Code has a folder.
func (c *command) folders() []string {
	folders := []string{filepath.Join(c.home, ".agents", "skills")}
	claude := os.Getenv("CLAUDE_CONFIG_DIR")
	if !filepath.IsAbs(claude) {
		claude = filepath.Join(c.home, ".claude")
	}
	if info, err := os.Stat(claude); err == nil && info.IsDir() {
		folders = append(folders, filepath.Join(claude, "skills"))
	}
	return folders
}

// What is at a link's path.
const (
	nothing = iota
	ours    // a symbolic link to the skill's folder in the store
	theirs  // anything else: never replaced, never removed
)

func at(link, target string) int {
	if _, err := os.Lstat(link); err != nil {
		return nothing
	} else if to, err := os.Readlink(link); err == nil && to == target {
		return ours
	}
	return theirs
}

// link makes one skill's links right: in each folder while it is active, and where the
// lock records one elsewhere, as under a CLAUDE_CONFIG_DIR this command was not given. A
// disabled skill has none. It returns what a person has to see: a name another program
// holds, or a link the system refused.
func (c *command) link(name string, e *entry) (problems []string) {
	target := c.dir(e.Scope, name)
	var here, links []string
	if e.Status == "active" {
		for _, folder := range c.folders() {
			here = append(here, filepath.Join(folder, name))
		}
	}
	elsewhere := slices.DeleteFunc(slices.Clone(e.Links), func(link string) bool { return slices.Contains(here, link) })
	for _, link := range append(slices.Clone(here), elsewhere...) {
		switch state := at(link, target); {
		case e.Status != "active":
			if state == ours {
				os.Remove(link)
			}
		case state == ours:
			links = append(links, link)
		case state == theirs:
			if slices.Contains(here, link) {
				problems = append(problems, fmt.Sprintf("%s exists and was not made by om: rename or remove it", link))
			}
		case !slices.Contains(here, link) && !there(filepath.Dir(link)):
			// A folder that is gone loses its link.
		default:
			err := os.MkdirAll(filepath.Dir(link), 0o755)
			if err == nil {
				err = os.Symlink(target, link)
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("cannot write %s: %s", link, reason(err)))
			} else {
				links = append(links, link)
			}
		}
	}
	e.Links = links
	return problems
}

// unlink removes the links the lock records for a skill, and only those still its own.
func (c *command) unlink(name string, e *entry) {
	for _, link := range e.Links {
		if at(link, c.dir(e.Scope, name)) == ours {
			os.Remove(link)
		}
	}
	e.Links = nil
}

func there(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
