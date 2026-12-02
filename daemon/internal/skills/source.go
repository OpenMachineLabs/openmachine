package skills

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// A source's files, before any is read as a skill: the folders that hold a SKILL.md, ""
// for the top, whether a plugin's files lie beside them, and the skill in one folder.
type files interface {
	roots() (roots []string, plugin bool, err error)
	read(root string) *tree
}

// fetched is a source brought here.
type fetched struct {
	files
	from  source // what the lock keeps of it; a skill's own path is added once it is chosen
	label string // the source as the person reads it
	only  *string
	done  func()
}

var (
	// remote is a Git address that is not a web link; shorthand is a GitHub repository as owner/repo.
	remote    = regexp.MustCompile(`^(ssh|git|file)://|^[\w.-]+@[\w.-]+:`)
	shorthand = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
	// installers begin a command that installs a skill, which is no skill.
	installers = []string{"npx", "npm", "pnpm", "yarn", "bunx", "bun", "uvx", "pipx", "pip", "gh", "git", "claude", "codex", "gemini", "skills", "curl", "wget", "brew", "sudo"}
	// pluginMark is a folder that makes a repository an agent's plugin.
	pluginMark = regexp.MustCompile(`^\.[\w-]+-plugin$`)
	archives   = []string{".zip", ".skill", ".tar.gz", ".tgz", ".tar"}
)

func archive(name string) bool {
	name = strings.ToLower(name)
	return slices.ContainsFunc(archives, func(end string) bool { return strings.HasSuffix(name, end) })
}

// fetch recognizes what the person gave and brings its files here.
func (c *command) fetch(words []string) (*fetched, error) {
	input := strings.Join(words, " ")
	missing := func(what string) error { return fmt.Errorf("%s is not a skill: %s", oneLine(input), what) }
	info, err := os.Stat(input)
	switch first := strings.Fields(input); {
	case err == nil:
		return c.local(input, info, missing)
	case len(first) == 0:
		return nil, errUsage
	case slices.Contains(installers, first[0]):
		return nil, errors.New("this is a command, not a skill: paste the repository's address it names")
	case len(words) > 1:
		return nil, errUsage
	case strings.HasPrefix(input, "http://"):
		return nil, missing("give an https link")
	case strings.HasPrefix(input, "https://"):
		return c.web(input, missing)
	case remote.MatchString(input):
		return c.clone(input, "", "")
	case shorthand.MatchString(input):
		return c.clone("https://github.com/"+input, "", "")
	case !errors.Is(err, fs.ErrNotExist):
		return nil, missing(reason(err))
	}
	return nil, missing("there is no such file or folder, and it is not a link")
}

// local reads a SKILL.md, an archive or a folder on this computer.
func (c *command) local(input string, info fs.FileInfo, missing func(string) error) (*fetched, error) {
	full, err := filepath.Abs(input)
	if err == nil {
		full, err = filepath.EvalSymlinks(full)
	}
	if err != nil {
		return nil, missing(reason(err))
	}
	got := &fetched{label: oneLine(input), done: func() {}}
	switch name := filepath.Base(full); {
	case info.IsDir():
		got.files, got.from = &disk{full, name}, source{Type: "dir", Path: full}
	case !info.Mode().IsRegular() || name != "SKILL.md" && !archive(name):
		return nil, missing("it is not a SKILL.md, a folder or an archive")
	case info.Size() > maxSkill:
		return nil, fmt.Errorf("%s cannot be installed: more than 16 MiB", oneLine(input))
	default:
		data, err := os.ReadFile(full)
		if err != nil {
			return nil, missing(reason(err))
		}
		got.from = source{Type: "archive", Path: full}
		if name == "SKILL.md" {
			got.from.Type = "file"
		}
		if got.files, err = pack(name, data); err != nil {
			return nil, fmt.Errorf("%s cannot be installed: %v", oneLine(input), err)
		}
	}
	return got, nil
}

// web reads an https link: a folder or file in a repository, as its web pages name it; a
// SKILL.md or an archive, which is downloaded; else a repository's own address.
func (c *command) web(input string, missing func(string) error) (*fetched, error) {
	u, err := url.Parse(input)
	if err != nil || u.Host == "" {
		return nil, missing("it is not a link")
	}
	if repo, rest, ok := webLink(u); ok {
		refs, err := c.lsRemote(context.Background(), true, repo)
		if err != nil {
			return nil, c.failed(repo, err)
		}
		// A branch's name may hold /: the longest one the repository has is the ref, and the rest the path.
		ref, at := rest[0], strings.Join(rest[1:], "/")
		for n := len(rest); n > 0; n-- {
			name := strings.Join(rest[:n], "/")
			if refs["refs/heads/"+name] != "" || refs["refs/tags/"+name] != "" {
				ref, at = name, strings.Join(rest[n:], "/")
				break
			}
		}
		return c.clone(repo, ref, at)
	}
	if name := path.Base(u.Path); name == "SKILL.md" || archive(name) {
		return c.download(input, name)
	}
	u.RawQuery, u.Fragment = "", ""
	repo := strings.TrimSuffix(u.String(), "/")
	if _, err := c.lsRemote(context.Background(), true, repo); err == errNoGit {
		return nil, c.failed(repo, err)
	} else if err != nil {
		return nil, missing("it is not a repository or a file: give the repository it links")
	}
	return c.clone(repo, "", "")
}

// webLink reads the address of a repository's page for one folder or file: GitHub's and
// Gitea's /tree/, /blob/, /raw/ and /src/ after owner/repo, GitLab's after /-/, and a raw
// file's. It returns the repository and what follows: the ref, then the path.
func webLink(u *url.URL) (repo string, rest []string, ok bool) {
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	base := "https://" + u.Host + "/"
	from := func(i int) []string {
		rest := parts[i:]
		if len(rest) > 2 && rest[0] == "refs" && (rest[1] == "heads" || rest[1] == "tags") {
			rest = rest[2:]
		}
		return rest
	}
	if u.Host == "raw.githubusercontent.com" && len(parts) > 3 {
		return "https://github.com/" + parts[0] + "/" + parts[1], from(2), true
	}
	for i, part := range parts {
		view := func(s string) bool { return slices.Contains([]string{"tree", "blob", "raw", "src"}, s) }
		switch {
		case part == "-" && i >= 2 && i+2 < len(parts) && view(parts[i+1]):
			return base + strings.Join(parts[:i], "/"), from(i + 2), true
		case i == 2 && view(part) && len(parts) > 3:
			// Gitea names the kind of ref before it.
			if (part == "src" || part == "raw") && len(parts) > 4 && slices.Contains([]string{"branch", "tag", "commit"}, parts[3]) {
				return base + parts[0] + "/" + parts[1], from(4), true
			}
			return base + parts[0] + "/" + parts[1], from(3), true
		}
	}
	return "", nil, false
}

var errNoGit = errors.New("no git")

// git runs the system's Git in dir and returns what it printed. As the person's own it has
// their configuration and credentials, and asks them only at a terminal: a command they
// started runs so. Otherwise it reads none of their configuration, has no credential to
// give and asks nothing: the daily look at a source runs so.
func (c *command) git(ctx context.Context, own bool, dir string, args ...string) (string, error) {
	program, err := exec.LookPath("git")
	// On a Mac without the command line tools, /usr/bin/git only offers to install them.
	if err != nil || runtime.GOOS == "darwin" && program == "/usr/bin/git" && exec.Command("/usr/bin/xcode-select", "-p").Run() != nil {
		return "", errNoGit
	}
	environment := os.Environ()
	if !own {
		args = append([]string{"-c", "credential.helper="}, args...)
		environment = append(environment, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ASKPASS=", "SSH_ASKPASS=")
	}
	if !own || !c.terminal {
		environment = append(environment, "GIT_TERMINAL_PROMPT=0")
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = dir, environment
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(errs.String()), "\n")
		return "", errors.New(oneLine(strings.TrimPrefix(lines[len(lines)-1], "fatal: ")))
	}
	return out.String(), nil
}

// lsRemote asks a repository for its refs: each one's commit.
func (c *command) lsRemote(ctx context.Context, own bool, repo string) (map[string]string, error) {
	if strings.HasPrefix(repo, "-") {
		return nil, errors.New("it is not a repository's address")
	}
	out, err := c.git(ctx, own, "", "ls-remote", "--", repo)
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if commit, ref, ok := strings.Cut(line, "\t"); ok {
			refs[ref] = commit
		}
	}
	return refs, err
}

// head is the commit a ref of a source names among refs: a branch's or a tag's, or the
// default branch's when no ref was asked for; "" when it names a commit itself.
func head(refs map[string]string, ref string) string {
	if ref == "" {
		return refs["HEAD"]
	}
	for _, name := range []string{"refs/heads/" + ref, "refs/tags/" + ref + "^{}", "refs/tags/" + ref} {
		if refs[name] != "" {
			return refs[name]
		}
	}
	return ""
}

func (c *command) failed(repo string, err error) error {
	if err == errNoGit {
		return fmt.Errorf("fetching %s needs Git: install it, or give a .zip", oneLine(repo))
	}
	return fmt.Errorf("fetching %s failed: %v", oneLine(repo), err)
}

// clone brings one commit of a repository here, with the system's Git and no submodules:
// ref's, or the default branch's. at, when given, is the one folder in it to read, or a
// file in that folder.
func (c *command) clone(repo, ref, at string) (*fetched, error) {
	if strings.HasPrefix(repo, "-") || strings.HasPrefix(ref, "-") || slices.Contains(strings.Split(at, "/"), "..") {
		return nil, fmt.Errorf("%s is not a skill: it is not a repository's address", oneLine(repo))
	}
	dir, err := os.MkdirTemp("", "om-skill-")
	if err != nil {
		return nil, unwritable(os.TempDir(), err)
	}
	got := &fetched{files: &disk{dir, ""}, done: func() { os.RemoveAll(dir) }}
	what := ref
	if what == "" {
		what = "HEAD"
	}
	ctx, commit := context.Background(), ""
	if _, err = c.git(ctx, true, dir, "init", "-q"); err == nil {
		_, err = c.git(ctx, true, dir, "fetch", "-q", "--depth", "1", "--no-tags", "--", repo, what)
	}
	if err == nil {
		_, err = c.git(ctx, true, dir, "-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD")
	}
	if err == nil {
		commit, err = c.git(ctx, true, dir, "rev-parse", "HEAD")
	}
	if err != nil {
		got.done()
		return nil, c.failed(repo, err)
	}
	commit = strings.TrimSpace(commit)
	got.from = source{Type: "git", URL: repo, Ref: ref, Commit: commit}
	got.label = brief(repo) + " @ " + commit[:min(8, len(commit))]
	if at != "" {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(at)))
		if err != nil {
			got.done()
			return nil, fmt.Errorf("%s is not a skill: %s has no %s there", oneLine(repo), what, oneLine(at))
		} else if at = path.Clean(at); !info.IsDir() {
			at = parent(at)
		}
		got.only = &at
	}
	return got, nil
}

// brief is a repository's address as a person names it: owner/repo on GitHub, else
// without its scheme.
func brief(repo string) string {
	repo = strings.TrimSuffix(repo, ".git")
	if name, ok := strings.CutPrefix(repo, "https://github.com/"); ok {
		return name
	}
	return strings.TrimPrefix(repo, "https://")
}

// download fetches an https link to a SKILL.md or an archive, to https only, counting the
// limit as it reads.
func (c *command) download(link, name string) (*fetched, error) {
	failed := func(why string) error { return fmt.Errorf("fetching %s failed: %s", oneLine(link), why) }
	client := &http.Client{Timeout: time.Minute, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("it redirects to what is not https")
		}
		return nil
	}}
	reply, err := client.Get(link)
	if err != nil {
		return nil, failed(reason(err))
	}
	defer reply.Body.Close()
	if reply.StatusCode != http.StatusOK {
		return nil, failed(reply.Status)
	}
	data, err := io.ReadAll(io.LimitReader(reply.Body, maxSkill+1))
	if err != nil {
		return nil, failed(reason(err))
	} else if len(data) > maxSkill {
		return nil, fmt.Errorf("%s cannot be installed: more than 16 MiB", oneLine(link))
	}
	got := &fetched{label: oneLine(link), done: func() {}, from: source{Type: "url", URL: link, Download: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}}
	if got.files, err = pack(name, data); err != nil {
		return nil, fmt.Errorf("%s cannot be installed: %v", oneLine(link), err)
	}
	return got, nil
}

// A disk is a folder on this computer: one given, or a repository's commit. top is the
// name the folder itself has as a skill's folder, "" for a repository's.
type disk struct{ dir, top string }

var errLarge = errors.New("it has no SKILL.md at its top and too many folders to search: give the skill's own folder")

func (d *disk) roots() (roots []string, plugin bool, err error) {
	seen := 0
	var search func(rel string) error
	search = func(rel string) error {
		entries, err := os.ReadDir(filepath.Join(d.dir, filepath.FromSlash(rel)))
		if err != nil {
			return errors.New(reason(err))
		} else if seen++; seen > 10000 {
			return errLarge
		}
		var folders []string
		for _, e := range entries {
			switch name := e.Name(); {
			case name == "SKILL.md" && !e.IsDir():
				roots = append(roots, rel)
				return nil
			case pluginMark.MatchString(name):
				plugin = true
			case e.IsDir() && !ignored(name) && name != "node_modules":
				folders = append(folders, path.Join(rel, name))
			}
		}
		for _, folder := range folders {
			if err := search(folder); err != nil {
				return err
			}
		}
		return nil
	}
	return roots, plugin, search("")
}

func (d *disk) read(root string) *tree {
	folder := path.Base(root)
	if root == "" {
		folder = d.top
	}
	return readDir(filepath.Join(d.dir, filepath.FromSlash(root)), folder)
}

// packed is what an archive, or a SKILL.md by itself, holds, in memory.
type packed struct{ nodes []node }

type node struct {
	path string
	mode fs.FileMode
	data []byte
}

func (p *packed) roots() (roots []string, plugin bool, err error) {
	for _, n := range p.nodes {
		if path.Base(n.path) == "SKILL.md" && n.mode.IsRegular() {
			roots = append(roots, parent(n.path))
		}
		plugin = plugin || slices.ContainsFunc(strings.Split(n.path, "/"), pluginMark.MatchString)
	}
	// A SKILL.md inside a skill's folder is that skill's file.
	slices.Sort(roots)
	return slices.DeleteFunc(roots, func(root string) bool {
		return slices.ContainsFunc(roots, func(above string) bool { return above != root && under(root, above) })
	}), plugin, nil
}

// parent is the folder a path is in, "" for the top.
func parent(at string) string {
	if at = path.Dir(at); at == "." {
		return ""
	}
	return at
}

// under reports whether path is in the folder root, or is it.
func under(at, root string) bool {
	return root == "" || at == root || strings.HasPrefix(at, root+"/")
}

func (p *packed) read(root string) *tree {
	t := &tree{folder: path.Base(root)}
	if root == "" {
		t.folder = ""
	}
	for _, n := range p.nodes {
		rel := strings.TrimPrefix(strings.TrimPrefix(n.path, root), "/")
		switch {
		case !under(n.path, root) || n.path == root:
		case !n.mode.IsRegular():
			t.refuse(other(n.mode), rel)
		case !t.put(rel, n.mode&0o111 != 0, bytes.NewReader(n.data)):
			t.sort()
			return t
		}
	}
	t.sort()
	return t
}

// pack reads a SKILL.md, or unpacks an archive whole: a zip, or a tar that may be gzipped.
// The limits are counted over all the archive holds, as it is unpacked, and an entry that
// would leave the folder refuses all of it.
func pack(name string, data []byte) (*packed, error) {
	p := &packed{}
	if name == "SKILL.md" {
		p.nodes = []node{{"SKILL.md", 0o644, data}}
		return p, nil
	}
	total := 0
	// take adds one entry, read from r, of the size its archive says.
	take := func(name string, mode fs.FileMode, said int64, open func() (io.ReadCloser, error)) error {
		at, err := inside(name)
		if err != nil {
			return fmt.Errorf("%v (%s)", err, oneLine(name))
		}
		switch {
		case at == "" || mode.IsDir():
			return nil
		case ignored(at):
			// What is skipped is still unpacked to be skipped.
			if total += int(min(said, maxSkill+1)); total > maxSkill {
				return errors.New("more than 16 MiB")
			}
			return nil
		case !mode.IsRegular():
			p.nodes = append(p.nodes, node{at, mode, nil})
			return nil
		case len(p.nodes) >= maxFiles:
			return errors.New("more than 512 files")
		}
		r, err := open()
		if err != nil {
			return fmt.Errorf("it cannot be unpacked: %v", err)
		}
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, maxFile+1))
		switch total += len(data); {
		case err != nil:
			return fmt.Errorf("it cannot be unpacked: %v", err)
		case len(data) > maxFile:
			return fmt.Errorf("a file over 1 MiB (%s)", oneLine(at))
		case total > maxSkill:
			return errors.New("more than 16 MiB")
		}
		p.nodes = append(p.nodes, node{at, mode, data})
		return nil
	}
	if lower := strings.ToLower(name); strings.HasSuffix(lower, ".zip") || strings.HasSuffix(lower, ".skill") {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil && err != zip.ErrInsecurePath {
			return nil, fmt.Errorf("it cannot be unpacked: %v", err)
		}
		for _, f := range z.File {
			if err := take(f.Name, f.Mode(), int64(f.UncompressedSize64), f.Open); err != nil {
				return nil, err
			}
		}
		return p, nil
	}
	var in io.Reader = bytes.NewReader(data)
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		unzipped, err := gzip.NewReader(in)
		if err != nil {
			return nil, fmt.Errorf("it cannot be unpacked: %v", err)
		}
		in = unzipped
	}
	for t := tar.NewReader(in); ; {
		header, err := t.Next()
		if err == io.EOF {
			return p, nil
		} else if err != nil && err != tar.ErrInsecurePath {
			return nil, fmt.Errorf("it cannot be unpacked: %v", err)
		}
		mode := header.FileInfo().Mode()
		switch header.Typeflag {
		case tar.TypeLink:
			mode = fs.ModeSymlink // a hard link is a link too
		case tar.TypeXGlobalHeader, tar.TypeXHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}
		if err := take(header.Name, mode, header.Size, func() (io.ReadCloser, error) { return io.NopCloser(t), nil }); err != nil {
			return nil, err
		}
	}
}
