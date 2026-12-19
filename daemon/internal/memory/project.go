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
	Path       string `json:"path"`
	Key        string `json:"key"`
	Label      string `json:"label"`
	Owner      string `json:"owner,omitempty"`
	Origin     string `json:"origin,omitempty"`
	Repository string `json:"repository,omitempty"`
	LocalRoot  string `json:"local_root,omitempty"` // first commit before publication
	FileDir    string `json:"file_dir,omitempty"`   // nested folder selected by the first file
	Automatic  bool   `json:"automatic,omitempty"`
	Revision   string `json:"revision"`
	Dev        uint64 `json:"dev"`
	Ino        uint64 `json:"ino"`
}

func slugKey(name, suffix string) string { return cmp.Or(slug(name, 15), "p") + "-" + suffix }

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
			b.Owner != "" && !validLabel(b.Owner) || b.Repository != "" && !projectKey.MatchString(b.Repository) ||
			b.Key == "" && (b.Label != "" || b.Repository != "" || b.Automatic) {
			return nil, bad
		}
		if b.Key != "" && (!validLabel(b.Key) || !validLabel(b.Label) || !projectKey.MatchString(b.Key) && b.Key != b.Label) {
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

func bindingAt(links []binding, path string) int {
	return slices.IndexFunc(links, func(b binding) bool { return samePath(b.Path, path) })
}

// Look up the path first so an explicit unlink still wins after a move.
func bindingFor(links []binding, dir string, dev, ino uint64) int {
	if i := bindingAt(links, dir); i >= 0 {
		return i
	}
	return slices.IndexFunc(links, func(b binding) bool { return b.Key != "" && b.Dev == dev && b.Ino == ino })
}

func documentDirID(path string) (string, error) {
	dev, ino, _, err := fileID(path)
	return digest([]byte(fmt.Sprintf("%s\x00%d\x00%d", path, dev, ino)))[:16], err
}

func (c *command) bound(p *place, links []binding, names labels) (*binding, error) {
	if p.key != "" || p.dir == "" || len(links) == 0 {
		return nil, nil
	}
	for dir := p.dir; ; {
		dev, ino, _, err := fileID(dir)
		if err != nil {
			return nil, err
		}
		if i := bindingFor(links, dir, dev, ino); i >= 0 {
			b := &links[i]
			if b.Key == "" {
				return b, nil
			}
			// An automatic folder doesn't claim unrelated work below it.
			if b.Automatic && dir != p.dir && dir != p.top {
				if id, err := documentDirID(p.dir); err != nil || id != b.FileDir {
					return nil, err
				}
			}
			moved := !samePath(dir, b.Path)
			if moved || dev != b.Dev || ino != b.Ino {
				if dir != p.top || p.repo == "" || b.Repository == "" {
					if moved {
						return nil, errors.New("project folder moved; check its association")
					}
					return nil, errors.New("project folder changed; link it again in Memory")
				}
				// Require the same verified repository and an unambiguous match.
				found, err := c.discover(p, false, links, names)
				if err != nil {
					return nil, err
				}
				if found.Repository != b.Repository || found.Key != b.Key {
					return nil, errors.New("repository changed; check its Memory association")
				}
				found.Automatic = b.Automatic
				b = &found
			} else if dir == p.top && (b.Origin != "" || b.Automatic && p.repo != "") {
				origin, owner, name := gitOrigin(dir)
				first := firstCommit(dir)
				repo := repositoryKey(first, origin, name)
				if b.Origin != "" && origin != b.Origin ||
					b.Repository != "" && repo != b.Repository ||
					b.LocalRoot != "" && b.LocalRoot != first {
					return nil, errors.New("repository changed; check its Memory association")
				}
				// A first remote, first commit or full fetch can complete the identity.
				if b.Repository == "" && repo != "" {
					updated := *b
					updated.Origin, updated.Owner, updated.Repository = origin, owner, repo
					updated.LocalRoot = ""
					updated.Revision = digest([]byte(b.Revision + repo))[:16]
					b = &updated
				}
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
	if !persistentFolder(root, c.home) {
		return errors.New("choose a persistent project folder")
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
			// Remember the opt-out, including below a linked parent.
			links[i] = binding{Path: root, Revision: nonce()}
			return saveState(c.root, projectFile, links)
		}
		if i >= 0 && links[i].Key == "" {
			links = slices.Delete(links, i, i+1)
			i = -1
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
			b.Key = slugKey(name, nonce())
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
		p := locate(root, c.home)
		if i >= 0 {
			prev := &links[i]
			if prev.Key != b.Key || prev.Dev != b.Dev || prev.Ino != b.Ino {
				return errors.New("check the existing folder association before changing it")
			}
			if prev.Automatic && p.repo == "" {
				prev.Automatic, prev.FileDir, prev.Revision = false, "", nonce()
				return saveState(c.root, projectFile, links)
			}
			return nil
		}
		if p.repo == root && p.top == root {
			origin, owner, repo := gitOrigin(root)
			b.Repository = repositoryKey(firstCommit(root), origin, repo)
			b.Owner = owner
			if action == "link" && strings.EqualFold(b.Key, repo) && b.Repository != "" {
				b.Origin = origin
				// A sibling may have been saved before the old base was identified.
				if !slices.ContainsFunc(links, func(other binding) bool { return other.Key == b.Key }) {
					c.groupHint = c.suggestGroup(b, links)
				}
			}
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

// discover is read-only. A file can use an established root, a repository,
// or the actual working folder containing it. An arbitrary attachment alone
// does not establish its parent as a project.
func (c *command) discover(p *place, file bool, links []binding, names labels) (binding, error) {
	none := binding{Key: noProject}
	root := p.top
	if p.key != "" {
		return none, nil
	}
	if p.repo == "" && file {
		if c.place.dir == "" || !within(p.dir, c.place.dir) {
			return none, nil
		}
		if bindingAt(links, c.place.dir) < 0 {
			root = c.place.dir
		}
	}
	if !automaticFolder(root, c.home) {
		return none, nil
	}
	dev, ino, _, err := fileID(root)
	if err != nil {
		return binding{}, err
	}
	b := binding{Path: root, Dev: dev, Ino: ino, Automatic: true, Label: filepath.Base(root)}
	if p.repo != "" {
		if info, err := os.Lstat(filepath.Join(root, ".git")); err != nil || !info.IsDir() {
			return none, nil
		}
		var name string
		b.Origin, b.Owner, name = gitOrigin(root)
		if b.Origin != "" {
			b.Label = name
			b.Repository = repositoryKey(firstCommit(root), b.Origin, name)
		} else {
			b.LocalRoot = firstCommit(root)
		}
	} else if root != p.dir {
		b.FileDir, err = documentDirID(p.dir)
		if err != nil {
			return binding{}, err
		}
	}
	if !validLabel(b.Label) {
		return none, nil
	}
	if b.Repository != "" {
		for _, other := range links {
			if other.Repository != b.Repository {
				continue
			}
			if names[other.Key] != other.Label || b.Key != "" && b.Key != other.Key {
				return binding{}, errors.New("several projects for this repository; select one explicitly")
			}
			b.Key, b.Label = other.Key, other.Label
		}
		if b.Key != b.Repository {
			key, err := c.syncedProject(b.Repository, names)
			if err != nil {
				return binding{}, err
			}
			if key != "" && b.Key != "" && b.Key != key || key == b.Repository && !strings.EqualFold(names[key], b.Label) {
				return binding{}, errors.New("cannot confirm this repository's project; select it explicitly")
			}
			if key != "" {
				b.Key, b.Label = key, names[key]
			}
		}
	}
	// A v0.3.29 local project has a path code. A remote's short name
	// carried no owner or history, so it needs an explicit link.
	if b.Key == "" && b.Origin == "" && !c.unread {
		key := b.Label + "-" + hash8(b.Path)
		if names[key] == key && !slices.ContainsFunc(links, func(other binding) bool { return other.Key == key }) {
			b.Key, b.Label = key, key
		}
	}
	b.Revision = digest([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s\x00%s", root, dev, ino, b.Origin, cmp.Or(b.Repository, b.LocalRoot, b.FileDir))))[:16]
	return b, nil
}

// A project started offline keeps its original key. Its private attachment
// and a matching note must both arrive through personal sync.
func (c *command) syncedProject(repo string, names labels) (string, error) {
	var key string
	if _, ok := names[repo]; ok {
		key = repo
	} else if len(c.attachments) == 0 {
		return "", nil
	}
	ids, err := received(c.home)
	if err != nil {
		return "", err
	}
	fingerprint := digest([]byte(repo))
	for d := range c.sourceFiles("repository") {
		if !ids[d.id] || d.str("repository") != fingerprint || !projectKey.MatchString(d.domain) {
			continue
		}
		if key != "" && key != d.domain {
			return "", errors.New("several projects for this repository; select one explicitly")
		}
		key = d.domain
	}
	if key != "" && !slices.ContainsFunc(c.docs, func(d *doc) bool {
		return ids[d.id] && d.domain == key && d.str("project") == key && names[key] != "" && d.str("om_project_label") == names[key]
	}) {
		return "", errors.New("cannot confirm this repository's project; select it explicitly")
	}
	return key, nil
}

// A verified link to a different repository resolves the name collision:
// this checkout can start its own project without claiming the old key.
func (b binding) olderProject(names labels, links []binding) string {
	for key := range names {
		if !strings.EqualFold(key, b.Label) {
			continue
		}
		if b.Repository != "" && slices.ContainsFunc(links, func(other binding) bool {
			return other.Key == key && other.Repository != "" && other.Repository != b.Repository
		}) {
			return ""
		}
		return key
	}
	return ""
}

func (c *command) prepareProject(b *binding, named string, names labels, links []binding) error {
	i := bindingFor(links, b.Path, b.Dev, b.Ino)
	if i >= 0 && links[i].Revision == b.Revision {
		return nil
	}
	if c.unread {
		return errors.New("cannot verify existing projects")
	}
	fresh := b.Key == ""
	publishing := i >= 0 && links[i].Repository == ""
	var source string
	if publishing {
		// Publishing cannot merge two independently established histories.
		key, err := c.syncedProject(b.Repository, names)
		if err != nil {
			return err
		}
		if key != "" && key != b.Key || slices.ContainsFunc(links, func(other binding) bool { return other.Repository == b.Repository }) {
			return errors.New("repository already belongs to another project; check its Memory association")
		}
		source = b.Repository
	} else if fresh {
		if named != "" {
			return errors.New("target and project disagree")
		}
		// An incomplete checkout can signal a conflict but cannot prove a match.
		if b.Origin != "" {
			pending, err := c.syncedProject(b.Origin, names)
			if err != nil {
				return err
			}
			conflict := pending != "" || slices.ContainsFunc(links, func(other binding) bool {
				return other.Origin == b.Origin && (other.Repository == "" || b.Repository == "")
			})
			if b.Repository == "" {
				source = b.Origin
				key, err := names.lookup(b.Label)
				if err != nil {
					return err
				}
				conflict = conflict || key != ""
			}
			if conflict {
				return errors.New("cannot verify this repository yet. Save in the original checkout with full history or use --for project:KEY")
			}
		}
		if b.olderProject(names, links) != "" {
			return errors.New("an older project has this name; identify the project before saving")
		}
		b.Key = cmp.Or(b.Repository, slugKey(b.Label, nonce()))
		if _, ok := names[b.Key]; ok || slices.Contains(c.domains, b.Key) {
			return errors.New("project key already in use")
		}
		names[b.Key] = b.Label
	}
	if fresh || publishing {
		c.groupHint = c.suggestGroup(*b, links)
	}
	c.stageBinding(links, i, *b, source)
	return nil
}

// Run after validation, under the same store lock as the first note. No
// failed validation, read, or unsuccessful file creation should enroll a root.
func (c *command) stageBinding(links []binding, i int, b binding, source string) {
	ready := c.ready
	c.ready = func() error {
		if err := ready(); err != nil {
			return err
		}
		if dev, ino, _, err := fileID(b.Path); err != nil || dev != b.Dev || ino != b.Ino {
			return errors.New("project folder changed during selection")
		}
		c.rollbackLink = func() error {
			if links == nil {
				err := os.Remove(filepath.Join(c.root, projectFile))
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			return saveState(c.root, projectFile, links)
		}
		updated := slices.Clone(links)
		if i < 0 {
			updated = append(updated, b)
		} else {
			updated[i] = b
		}
		if err := saveState(c.root, projectFile, updated); err != nil || source == "" || !projectKey.MatchString(b.Key) {
			return err
		}
		id, _ := newID("SRC")
		dir := filepath.Join(c.root, b.Key, "records")
		text := "---\nid: " + quote(id) + "\nkind: \"repository\"\nrepository: " + quote(digest([]byte(source))) + "\n---\n"
		if err := create(dir, id, text); err != nil {
			return unwritable(dir, err)
		}
		rollback := c.rollbackLink
		c.rollbackLink = func() error {
			return errors.Join(os.Remove(filepath.Join(dir, id+".md")), rollback())
		}
		return nil
	}
}
