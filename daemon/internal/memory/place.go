package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The launch directory selects the store and the default brief target.
type place struct {
	dir, repo, top string // physical directory, nearest Git boundary and shared worktree root
	temp, key      string
	dev, ino       uint64
}

var (
	codedName = regexp.MustCompile(`^(.*)-([0-9a-f]{8})$`)
	notSlug   = regexp.MustCompile(`[^a-z0-9]+`)
)

func locate(dir, home string) *place {
	p := &place{}
	if dir == "" {
		return p
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return p
	}
	p.dir, p.top = dir, dir
	for d := dir; ; d = filepath.Dir(d) {
		git := filepath.Join(d, ".git")
		// Skip empty .git mounts as Git does. A broken pointer is still a boundary.
		info, err := os.Lstat(git)
		if err == nil && (!info.IsDir() || isFile(filepath.Join(git, "HEAD"))) || err != nil && !errors.Is(err, fs.ErrNotExist) {
			p.repo, p.top = d, d
			if info != nil && info.Mode().IsRegular() {
				if top := worktreeRoot(git); top != "" {
					p.top = top
				}
			}
			break
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if p.temp = tempRoot(p.top, home); p.temp != "" {
		p.dev, p.ino, _, _ = fileID(p.top)
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", p.top, p.dev, p.ino)))
		p.key = hex.EncodeToString(sum[:8])
	}
	return p
}

// Only a registered worktree can cross the repository or scratch boundary.
// A submodule, detached gitdir or a copied .git pointer stays independent.
func worktreeRoot(git string) string {
	pointer := func(file, prefix string) string {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return ""
		}
		data, err := os.ReadFile(file)
		name, ok := strings.CutPrefix(strings.TrimSpace(string(data)), prefix)
		if err != nil || !ok || name == "" {
			return ""
		}
		if !filepath.IsAbs(name) {
			name = filepath.Dir(file) + string(filepath.Separator) + name
		}
		resolved, _ := filepath.EvalSymlinks(name)
		return resolved
	}
	admin := pointer(git, "gitdir: ")
	if admin == "" || filepath.Base(filepath.Dir(admin)) != "worktrees" || pointer(filepath.Join(admin, "gitdir"), "") != git {
		return ""
	}
	common := pointer(filepath.Join(admin, "commondir"), "")
	if common == "" || filepath.Dir(filepath.Dir(admin)) != common {
		return ""
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return common
}

// isFile reports whether path names a file that is not a folder.
func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// Preserve ".." until EvalSymlinks follows the preceding component.
func (p *place) absolute(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	if path == "" || p.dir == "" || filepath.VolumeName(path) != "" || os.IsPathSeparator(path[0]) {
		return "", errors.New("use an absolute folder path")
	}
	return p.dir + string(filepath.Separator) + path, nil
}

// Respect the volume's case sensitivity, including alternate spellings of
// home and temporary roots on macOS and Windows.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	return strings.EqualFold(a, b) && sameFile(a, b)
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func within(path, root string) bool {
	if path == root || strings.HasPrefix(path, root+string(filepath.Separator)) {
		return true
	}
	for d := path; ; d = filepath.Dir(d) {
		if samePath(d, root) {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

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

// An empty scope selects global facts. No Project stays query-only.
func (c *command) holds(d *doc) bool {
	return c.project != noProject && strings.EqualFold(d.str("project"), c.project)
}

// folder is the top folder a new file of project p goes in: global for none; else its
// name, or the name with its code, whichever p founded, or its name while no project has.
func (c *command) folder(p string) string {
	if p == "" {
		return "global"
	}
	if projectKey.MatchString(p) {
		return p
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
		return f != nil && strings.EqualFold(f.str("project"), p)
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
		b, err := os.ReadFile(filepath.Join(scratch, e.Name(), ".place"))
		if len(e.Name()) != 16 || strings.Trim(e.Name(), "0123456789abcdef") != "" || err != nil || json.Unmarshal(b, &was) != nil || was.Path == "" {
			continue
		}
		r := tempRoot(was.Path, c.home)
		if dev, _, _, err := fileID(r); r == "" || err != nil || dev != was.RootDev {
			continue // a root on another device now, as a sandbox's own /tmp
		}
		if dev, ino, _, err := fileID(was.Path); errors.Is(err, fs.ErrNotExist) || err == nil && (dev != was.Dev || ino != was.Ino) {
			os.RemoveAll(filepath.Join(scratch, e.Name()))
		}
	}
	rootDev, _, _, _ := fileID(c.place.temp)
	b, _ := json.Marshal(placeFile{c.place.top, c.place.dev, c.place.ino, rootDev})
	err := os.MkdirAll(c.root, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(c.root, ".place"), append(b, '\n'), 0o600)
	}
	if err != nil {
		return unwritable(c.root, err)
	}
	return nil
}

func persistentFolder(root, home string) bool {
	if root == "" || filepath.Dir(root) == root || samePath(root, home) || within(root, filepath.Join(home, ".openmachine")) || tempRoot(root, home) != "" || control(root) {
		return false
	}
	for _, dir := range []string{"Desktop", "Documents", "Downloads"} {
		if samePath(root, filepath.Join(home, dir)) {
			return false
		}
	}
	return true
}

// A registered worktree is checked at the main checkout, even when the
// client launched it in a disposable workspace.
func automaticFolder(root, home string) bool {
	if !persistentFolder(root, home) {
		return false
	}
	for _, dir := range []string{"Documents/Codex", ".codex", ".claude", "Library/Application Support/Claude", "AppData/Roaming/Claude", ".config/Claude", "Downloads"} {
		if within(root, filepath.Join(home, filepath.FromSlash(dir))) {
			return false
		}
	}
	return true
}

// A host, namespace and repository together distinguish forks. Only use
// conventional network remotes. Never return credentials or URL parameters.
func remoteProject(raw string) (source, owner, name string) {
	if strings.HasPrefix(raw, "git@") && !strings.Contains(raw, "://") {
		server, path, ok := strings.Cut(raw, ":")
		if !ok {
			return
		}
		raw = "ssh://" + server + "/" + path
	}
	u, err := url.Parse(raw)
	if err != nil || !oneOf("https|ssh", u.Scheme) || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || control(raw) {
		return
	}
	path := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), ".git")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 2 {
		return
	}
	for _, part := range parts {
		if !validLabel(part) || part == "." || part == ".." {
			return
		}
	}
	if strings.EqualFold(u.Host, "github.com") {
		path = strings.ToLower(path)
	}
	return digest([]byte(strings.ToLower(u.Host) + path)), parts[len(parts)-2], strings.ToLower(parts[len(parts)-1])
}

// Consult only local Git metadata, including packed history. Do not let a
// partial clone fetch missing objects or inherit a caller's Git directory.
func localGit(root string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0"}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func gitOrigin(root string) (string, string, string) {
	return remoteProject(localGit(root, "config", "--local", "--no-includes", "--get-all", "remote.origin.url"))
}

func firstCommit(root string) string {
	if localGit(root, "rev-parse", "--is-shallow-repository") != "false" {
		return ""
	}
	first := localGit(root, "rev-list", "--first-parent", "--max-parents=0", "HEAD")
	if len(first) != 40 && len(first) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(first); err != nil {
		return ""
	}
	return first
}

// Neither a URL alone nor a shared commit alone identifies a repository.
func repositoryKey(first, source, name string) string {
	if first == "" || source == "" {
		return ""
	}
	return slugKey(name, digest([]byte(source + first))[:16])
}
