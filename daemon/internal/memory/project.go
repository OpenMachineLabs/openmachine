package memory

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Project labels travel with their notes. Directory identities and revisions
// are local to this account and never enter a note, import or sync payload.
const projectFile = ".projects.json"

var projectKey = regexp.MustCompile(`^[a-z0-9-]{1,15}-[0-9a-f]{16}$`)

type binding struct {
	Path     string `json:"path"`
	Key      string `json:"key"`
	Label    string `json:"label"`
	Revision string `json:"revision"`
	Dev      uint64 `json:"dev"`
	Ino      uint64 `json:"ino"`
}

func nonce() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func validLabel(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && utf8.ValidString(name) && len(name) <= 128 &&
		!strings.ContainsAny(name, "/\\,") && !nearProject(name, noProject) && !nearProject(name, "global") &&
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) && plain("project", name) == nil
}

func (c *command) bindings() ([]binding, error) {
	if c.root != storeRoot(c.home) {
		return nil, nil
	}
	bad := errors.New("cannot read local Memory project folders")
	root, err := os.OpenRoot(c.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, bad
	}
	defer root.Close()
	data, err := readRegular(root, projectFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var list []binding
	if err != nil || json.Unmarshal(data, &list) != nil || list == nil {
		return nil, bad
	}
	seen := map[string]bool{}
	for _, b := range list {
		if !filepath.IsAbs(b.Path) || seen[b.Path] || b.Revision == "" || control(b.Path+b.Revision) ||
			!validLabel(b.Key) || !validLabel(b.Label) || !projectKey.MatchString(b.Key) && b.Key != b.Label {
			return nil, bad
		}
		seen[b.Path] = true
	}
	return list, nil
}

// labels indexes all known keys, including an approved folder with no notes yet.
// Conflicting imported labels are never resolved by whichever file came first.
type labels map[string]string

func (s *store) labels(links []binding) labels {
	names := labels{}
	add := func(key, name string) {
		if key == "" || strings.EqualFold(key, noProject) {
			return
		}
		prev, ok := names[key]
		if name == "" || !projectKey.MatchString(key) {
			// Older projects can also have a key that ends in 16 hex digits.
			if !ok {
				names[key] = key
			}
			return
		}
		if prev == name {
			return
		}
		if ok && prev != key || !validLabel(name) {
			name = ""
		}
		names[key] = name
	}
	for _, b := range links {
		add(b.Key, b.Label)
	}
	for _, d := range s.docs {
		if d.folder != "events" && !membership(d) && !d.later {
			add(d.str("project"), d.str("om_project_label"))
		}
	}
	return names
}

func (c *command) projectLabels() (labels, error) {
	links, err := c.bindings()
	if err != nil {
		return nil, err
	}
	return c.labels(links), nil
}

func (names labels) lookup(value string) (string, error) {
	if names[value] != "" {
		return value, nil
	}
	if strings.EqualFold(value, noProject) {
		return noProject, nil
	}
	var match string
	for key, label := range names {
		if strings.EqualFold(key, value) || label != "" && strings.EqualFold(label, value) {
			if label == "" {
				return "", fmt.Errorf("conflicting labels for project %q", key)
			}
			if match != "" && !strings.EqualFold(match, key) {
				return "", fmt.Errorf("ambiguous project %q; use its exact key from om memory groups", value)
			}
			if match == "" || key < match {
				match = key
			}
		}
	}
	return match, nil
}

func (names labels) resolve(value string) (string, error) {
	match, err := names.lookup(value)
	if err != nil {
		return "", err
	}
	if match == "" {
		return "", fmt.Errorf("unknown project %q; use an existing project or --for none. Do not infer a project from a folder name", value)
	}
	return match, nil
}

// Resolve unambiguous labels while preserving existing key spelling and errors for unknown projects.
func (names labels) canonicalize(projects []string) error {
	for i, p := range projects {
		key, err := names.lookup(p)
		if err != nil {
			return err
		}
		if key != "" && !strings.EqualFold(key, p) {
			projects[i] = key
		}
	}
	return nil
}

func (names labels) display(key string) string {
	label := names[key]
	if label == "" || label == key {
		return key
	}
	if match, err := names.resolve(label); err != nil || match != key {
		return label + " (" + key + ")"
	}
	return label
}

func bindingAt(links []binding, path string) int {
	return slices.IndexFunc(links, func(b binding) bool { return samePath(b.Path, path) })
}

func (p *place) bound(links []binding) (*binding, error) {
	if p.key != "" || p.dir == "" || len(links) == 0 {
		return nil, nil
	}
	for dir := p.dir; ; {
		dev, ino, _, err := fileID(dir)
		if err != nil {
			return nil, err
		}
		if i := bindingAt(links, dir); i >= 0 {
			b := &links[i]
			if dev != b.Dev || ino != b.Ino {
				return nil, errors.New("project folder changed; link it again in Memory")
			}
			// A registered worktree shares the checkout's root. A different
			// project nested there does not extend to this worktree by name.
			if dir == p.top && p.repo != "" && p.repo != dir {
				rel, err := filepath.Rel(p.repo, p.dir)
				if err != nil {
					return nil, err
				}
				for d := filepath.Join(dir, rel); d != dir; d = filepath.Dir(d) {
					if j := bindingAt(links, d); j >= 0 && links[j].Key != b.Key {
						return nil, errors.New("nested project in the main checkout; select the project explicitly")
					}
				}
			}
			return b, nil
		}
		// A moved nested root must never inherit the parent project.
		if slices.ContainsFunc(links, func(b binding) bool { return b.Dev == dev && b.Ino == ino }) {
			return nil, errors.New("project folder moved; check its association")
		}
		switch {
		case dir == p.repo && p.top != p.repo:
			dir = p.top
		case dir == p.top && p.repo != "" || dir == filepath.Dir(dir):
			return nil, nil
		default:
			dir = filepath.Dir(dir)
		}
	}
}

// Project changes are separate from ordinary Memory writes. Supported clients
// apply their existing permission policy to this verb, just as for sync.
func (c *command) projectFolder(action, name, path string) error {
	if c.place.key != "" {
		return errors.New("temporary work cannot change project folders")
	}
	if path == "" || control(path) || !validLabel(name) {
		return errors.New("use a project name and a persistent folder")
	}
	path, err := c.place.absolute(path)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(path)
	if action == "unlink" && filepath.Clean(path) == path {
		// A stale root may now be missing or point at a different linked folder.
		// Unlink only the recorded path, never its replacement.
		root = path
	} else if err != nil {
		return err
	}
	if filepath.Dir(root) == root || samePath(root, c.home) || within(root, filepath.Join(c.home, ".openmachine")) || tempRoot(root, c.home) != "" || control(root) {
		return errors.New("choose a persistent project folder")
	}
	for _, dir := range []string{"Desktop", "Documents", "Downloads"} {
		if samePath(root, filepath.Join(c.home, dir)) {
			return errors.New("choose a persistent project folder")
		}
	}
	b := binding{Path: root}
	if action != "unlink" {
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			return errors.New("choose an existing project folder")
		}
		b.Dev, b.Ino, _, err = fileID(root)
		if err != nil {
			return err
		}
	}
	err = locked(c.home, func() error {
		links, err := c.bindings()
		if err != nil {
			return err
		}
		i := bindingAt(links, root)
		if action == "unlink" {
			if i < 0 || links[i].Key != name {
				return errors.New("project and folder do not match; unlink the recorded physical path")
			}
			return saveState(c.root, projectFile, slices.Delete(links, i, i+1))
		}
		c.load(nil, io.Discard)
		if c.unread {
			return errors.New("cannot verify existing projects")
		}
		names := c.labels(links)
		switch {
		case action == "create" && i >= 0:
			b.Key, b.Label = links[i].Key, name
			if links[i].Label != name || names[b.Key] != name {
				return errors.New("folder already belongs to another project")
			}
		case action == "create":
			for key := range names {
				if strings.EqualFold(key, name) {
					return fmt.Errorf("project %s already exists; link the existing project or choose a distinct name", key)
				}
			}
			b.Label = name
			b.Key = cmp.Or(slug(name, 15), "p") + "-" + nonce()
			if _, ok := names[b.Key]; ok || slices.Contains(c.domains, b.Key) {
				return errors.New("project key already in use")
			}
		default:
			b.Key, err = names.resolve(name)
			if err != nil {
				return err
			}
			b.Label = names[b.Key]
			if !validLabel(b.Label) {
				return errors.New("cannot link this project")
			}
		}
		if dev, ino, _, err := fileID(root); err != nil || dev != b.Dev || ino != b.Ino {
			return errors.New("folder changed during selection")
		}
		if i >= 0 {
			if prev := links[i]; prev.Key != b.Key || prev.Dev != b.Dev || prev.Ino != b.Ino {
				return errors.New("check the existing folder association before changing it")
			}
			return nil
		}
		b.Revision = nonce()
		links = append(links, b)
		return saveState(c.root, projectFile, links)
	})
	if err != nil {
		return err
	}
	if action == "unlink" {
		fmt.Fprintln(c.stdout, "Folder unlinked. Existing memory is unchanged.")
	} else {
		fmt.Fprintln(c.stdout, b.Key)
	}
	return nil
}
