package memory

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
)

// A place is the folder om memory runs in, which decides the project a new file belongs to and
// which store a command uses. It is worked out once per command.
type place struct {
	top    string // the repository's top folder, else the folder itself
	name   string // NAME: origin's last path segment, else top's base name
	remote bool   // name is origin's
	legacy string // what an older om called the project here: the folder holding the nearest .git
	code   string // CODE: of top's path
	coded  string // in a place whose name has no letter a-z or digit, the code of its English name
	none   bool   // a place of no project: the home, its Desktop, Documents or Downloads, /, a Claude app scratch workspace
	temp   string // the temporary root the place is in, or ""
	key    string // the place's own store, in a temporary root: its path, device and inode
	dev    uint64
	ino    uint64
}

var (
	// codedName is a project named NAME-CODE, by a path or an English name.
	codedName = regexp.MustCompile(`^(.*)-([0-9a-f]{8})$`)
	notSlug   = regexp.MustCompile(`[^a-z0-9]+`)
	macTemp   = regexp.MustCompile(`^/private/var/folders/[^/]+/[^/]+/T(/|$)`)
	english   = regexp.MustCompile(`^[a-z0-9 -]+$`)
)

// locate works out the place of dir, which the caller took from getcwd, for the account's home,
// both with their symbolic links resolved. A dir that cannot be resolved is a place of no project.
func locate(dir, home string) *place {
	p := &place{none: true}
	if dir == "" {
		return p
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return p
	}
	p.top = dir
	common := ""
	for d := dir; ; d = filepath.Dir(d) {
		// A .git folder without HEAD, as a sandbox leaves one to mount, is passed, as git passes it.
		if info, err := os.Stat(filepath.Join(d, ".git")); err == nil && (!info.IsDir() || isFile(filepath.Join(d, ".git", "HEAD"))) {
			if c, top, legacy := repository(d, info.IsDir()); c != "" && top != home && top != "/" {
				common, p.top, p.legacy = c, top, legacy
			}
			break
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	// The Claude app gives each session without a folder a scratch workspace of its own there.
	p.none = common == "" && (dir == "/" || dir == home || filepath.Dir(dir) == home && oneOf("Desktop|Documents|Downloads", filepath.Base(dir)) ||
		within(dir, filepath.Join(home, "Library", "Application Support", "Claude", "scratch-workspaces")))
	p.name = printed(filepath.Base(p.top))
	if common != "" {
		if name := remoteName(origin(filepath.Join(common, "config"))); name != "" {
			p.name, p.remote = name, true
		} else if common == p.top {
			p.name = strings.TrimSuffix(p.name, ".git") // a bare repository's
		}
	}
	p.code = hash8(p.top)
	if slug(p.name, 32) == "" {
		p.coded = p.code
		if p.remote {
			p.coded = hash8(p.name) // the same in every clone
		}
	}
	if p.temp = tempRoot(cmp.Or(common, dir), home); p.temp != "" {
		var st syscall.Stat_t
		syscall.Stat(p.top, &st)
		p.dev, p.ino = uint64(st.Dev), st.Ino
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", p.top, p.dev, p.ino)))
		p.key = hex.EncodeToString(sum[:8])
	}
	return p
}

// repository reads the .git at d, a folder or a file: the repository's shared git folder and
// its top folder, and the folder an older om named the project after; "" when it names none.
func repository(d string, folder bool) (common, top, legacy string) {
	if folder {
		return filepath.Join(d, ".git"), d, printed(filepath.Base(d))
	}
	b, _ := os.ReadFile(filepath.Join(d, ".git"))
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return "", "", ""
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(d, gitdir)
	}
	if real, err := filepath.EvalSymlinks(gitdir); err == nil {
		gitdir = real
	}
	legacy = d
	if worktrees := filepath.Dir(gitdir); filepath.Base(worktrees) == "worktrees" && filepath.Base(filepath.Dir(worktrees)) == ".git" {
		legacy = filepath.Dir(filepath.Dir(worktrees))
	}
	legacy = printed(filepath.Base(legacy))
	shared, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return gitdir, d, legacy // a submodule, or a separate git folder
	}
	common = strings.TrimSpace(string(shared))
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitdir, common)
	}
	if info, err := os.Stat(common); err != nil || !info.IsDir() {
		return gitdir, d, legacy
	}
	if real, err := filepath.EvalSymlinks(common); err == nil {
		common = real
	}
	if filepath.Base(common) == ".git" {
		return common, filepath.Dir(common), legacy // a worktree
	}
	return common, common, legacy // a bare repository's worktree
}

// isFile reports whether path names a file that is not a folder.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// printed is s without its control characters, as a name is printed and compared.
func printed(s string) string {
	return strings.Map(func(r rune) rune {
		if controlRune(r) {
			return -1
		}
		return r
	}, s)
}

// origin is the first url of [remote "origin"] in a git config file, or "". Other remotes,
// insteadOf and include are not read.
func origin(config string) string {
	b, _ := os.ReadFile(config)
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if head, ok := strings.CutPrefix(line, "["); ok {
			section, _, _ := strings.Cut(head, "]")
			words := strings.Fields(section)
			in = len(words) == 2 && strings.EqualFold(words[0], "remote") && words[1] == `"origin"`
		} else if key, value, ok := strings.Cut(line, "="); in && ok && strings.EqualFold(strings.TrimSpace(key), "url") {
			var url strings.Builder
			quoted := false
			for _, r := range strings.TrimSpace(value) {
				if r == '"' {
					quoted = !quoted
				} else if !quoted && (r == ';' || r == '#') {
					break
				} else {
					url.WriteRune(r)
				}
			}
			return strings.TrimSpace(url.String())
		}
	}
	return ""
}

// remoteName is the last segment of a remote URL's path, in lower case and without .git; ""
// when it has none that names a project. Nothing before the path is read, so a credential in
// the URL is never one.
func remoteName(url string) string {
	path := url
	if _, rest, ok := strings.Cut(url, "://"); ok {
		if _, path, ok = strings.Cut(rest, "/"); !ok {
			return ""
		}
	} else if i := strings.Index(url, ":"); i >= 0 && !strings.Contains(url[:i], "/") {
		path = url[i+1:] // [user@]host:path
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	path = strings.Trim(strings.TrimSuffix(strings.Trim(strings.ToLower(path), "/"), ".git"), "/")
	name := printed(path[strings.LastIndex(path, "/")+1:])
	if name == "" || name == "." || name == ".." || secret.Found(name) != "" {
		return ""
	}
	return name
}

// tempRoot is the temporary root path is in, or "" when it is in none or in the home: /tmp,
// /var/tmp, /dev/shm and a Mac's per-user temporary folder, with their links resolved.
func tempRoot(path, home string) string {
	if within(path, home) {
		return ""
	}
	if m := macTemp.FindString(path); runtime.GOOS == "darwin" && m != "" {
		return strings.TrimSuffix(m, "/")
	}
	for _, name := range []string{"/tmp", "/var/tmp", "/dev/shm"} {
		if root, err := filepath.EvalSymlinks(name); err == nil && within(path, root) {
			return root
		}
	}
	return ""
}

// within reports whether path is root or in it.
func within(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }

func hash8(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// slug is s in lower case, each run of other characters than a-z and 0-9 one -, with no - at
// either end, and cut at a - to at most n bytes.
func slug(s string, n int) string {
	s = strings.Trim(notSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > n {
		cut := n
		if i := strings.LastIndex(s[:n], "-"); i > n/2 {
			cut = i
		}
		s = strings.TrimRight(s[:cut], "-")
	}
	return s
}

// project is this place's project in a store: "" in a place of no project, and in one whose
// name has no letter a-z or digit until a write gives it an English one.
func (p *place) project(docs []*doc) string {
	switch {
	case p.none:
		return ""
	case p.coded != "":
		project, first := "", ""
		for _, d := range docs {
			// An English name is its own slug, then the code.
			name, ok := strings.CutSuffix(d.str("project"), "-"+p.coded)
			if ok && name != "" && slug(name, len(name)) == name && (project == "" || d.stamp() < first) {
				project, first = d.str("project"), d.stamp()
			}
		}
		return project
	case p.remote:
		return p.name
	}
	return p.name + "-" + p.code
}

// ours reports whether a project's value names this place: its project, the name an older om
// gave it, unless newer, or a name that ends in one of its codes.
func (c *command) ours(v string, newer bool) bool {
	lower := strings.ToLower(v)
	return v != "" && !c.place.none && (strings.EqualFold(v, c.project) || !newer && strings.EqualFold(v, c.place.legacy) ||
		strings.HasSuffix(lower, "-"+c.place.code) || c.place.coded != "" && strings.HasSuffix(lower, "-"+c.place.coded))
}

// holds reports whether d is in this place's reading set: in a project, a file of it, wherever
// it lies; in a place of no project, one that names none.
func (c *command) holds(d *doc) bool {
	if c.place.none {
		return d.str("project") == ""
	}
	_, newer := d.val["om_version"]
	return c.ours(d.str("project"), newer)
}

// here is this place's project for a write. In a place whose name has no letter a-z or digit,
// the first write names it in English.
func (c *command) here(name string) (string, error) {
	switch {
	case c.project != "":
		return c.project, nil
	case name == "":
		return "", fmt.Errorf("this folder's name %s has no letter a-z or digit. Run again with --english NAME: what it means, in lower-case English words joined by -, such as field-notes. It names this project from now on", c.place.name)
	case !english.MatchString(name) || slug(name, 23) == "":
		return "", errors.New("--english takes English words, such as field-notes")
	}
	return slug(name, 23) + "-" + c.place.coded, nil
}

// folder is the top folder a new file of project p goes in: global for none; else its
// name, or the name with its code, whichever p founded, or its name while no project has.
func (c *command) folder(p string) string {
	if p == "" {
		return "global"
	}
	base, code := p, hash8(p)
	if m := codedName.FindStringSubmatch(p); m != nil {
		base, code = m[1], m[2]
	}
	clean, withCode := slug(base, 32), slug(base, 23)+"-"+code
	if clean == "" {
		clean, withCode = "p-"+code, "p-"+code
	}
	// Each folder's founder: its oldest record or conclusion of this om with a project.
	founder := map[string]*doc{}
	for _, d := range c.docs {
		if f := founder[d.domain]; d.folder != "events" && !d.later && d.str("project") != "" && (f == nil || d.stamp() < f.stamp()) {
			founder[d.domain] = d
		}
	}
	founded := func(folder string) bool {
		f := founder[folder]
		return f != nil && (strings.EqualFold(f.str("project"), p) || p == c.project && c.holds(f))
	}
	switch {
	case clean != "global" && founded(clean):
		return clean
	case founded(withCode):
		return withCode
	case clean != "global" && founder[clean] == nil:
		return clean
	}
	return withCode
}

// placeFile is a temporary store's .place: the folder it is for, and the device of its root.
type placeFile struct {
	Path    string `json:"path"`
	Dev     uint64 `json:"dev"`
	Ino     uint64 `json:"ino"`
	RootDev uint64 `json:"root_dev"`
}

// claim makes a temporary place's own store at its first write, and says there which folder it
// is for, after removing the stores of temporary folders that are gone.
func (c *command) claim() error {
	if _, err := os.Lstat(c.root); c.place.temp == "" || !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	scratch := filepath.Dir(c.root)
	entries, _ := os.ReadDir(scratch)
	for _, e := range entries {
		var was placeFile
		var st syscall.Stat_t
		b, err := os.ReadFile(filepath.Join(scratch, e.Name(), ".place"))
		if len(e.Name()) != 16 || strings.Trim(e.Name(), "0123456789abcdef") != "" || err != nil || json.Unmarshal(b, &was) != nil || was.Path == "" {
			continue
		}
		if r := tempRoot(was.Path, c.home); r == "" || syscall.Stat(r, &st) != nil || uint64(st.Dev) != was.RootDev {
			continue // a root on another device now, as a sandbox's own /tmp
		}
		if err := syscall.Lstat(was.Path, &st); errors.Is(err, fs.ErrNotExist) || err == nil && (uint64(st.Dev) != was.Dev || st.Ino != was.Ino) {
			os.RemoveAll(filepath.Join(scratch, e.Name()))
		}
	}
	var root syscall.Stat_t
	syscall.Stat(c.place.temp, &root)
	b, _ := json.Marshal(placeFile{c.place.top, c.place.dev, c.place.ino, uint64(root.Dev)})
	err := os.MkdirAll(c.root, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(c.root, ".place"), append(b, '\n'), 0o600)
	}
	if err != nil {
		return unwritable(c.root, err)
	}
	return nil
}
