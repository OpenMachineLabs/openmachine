package daemon

import (
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// An skServer is the test's Git hosts and web server: one HTTPS server on this computer that
// serves bare repositories through git http-backend, as a host does, and files. The home's
// Git configuration trusts its certificate and sends each host's addresses to it.
type skServer struct {
	*httptest.Server
	s     *sk
	root  string            // the bare repositories, by host and path
	files map[string][]byte // what /files/NAME answers
}

// skHosts are the addresses the home's Git configuration sends to the server, each to the
// folder of its name under the server's root.
var skHosts = map[string]string{
	"https://github.com/":         "github.com",
	"https://gist.github.com/":    "gist.github.com",
	"https://gitlab.example.com/": "gitlab.example.com",
	"https://codeberg.org/":       "codeberg.org",
	"https://bitbucket.org/":      "bitbucket.org",
	"https://dev.azure.com/":      "dev.azure.com",
	"https://git.example.com/":    "git.example.com",
	"git@git.example.com:":        "git.example.com",
	"ssh://git@git.example.com/":  "git.example.com",
}

// server starts the test's server.
func (s *sk) server() *skServer {
	s.t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if err == nil {
		backend, err = exec.LookPath(backend) // with .exe on Windows
	}
	if err != nil {
		s.t.Fatalf("these tests serve repositories with git http-backend, which is not at %s", backend)
	}
	v := &skServer{s: s, root: s.path("srv"), files: map[string][]byte{}}
	if err := os.MkdirAll(v.root, 0o755); err != nil {
		s.t.Fatal(err)
	}
	mux := http.NewServeMux()
	backendAt := func(root string) http.Handler {
		return &cgi.Handler{Path: backend, Root: root, Dir: v.root, Stderr: io.Discard, Env: []string{
			"GIT_PROJECT_ROOT=" + v.root, "GIT_HTTP_EXPORT_ALL=1", "HOME=" + s.home, "GIT_CONFIG_NOSYSTEM=1",
			// A host lets a client leave files out of a fetch and ask for them by ID.
			"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=uploadpack.allowFilter", "GIT_CONFIG_VALUE_0=true",
			"GIT_CONFIG_KEY_1=uploadpack.allowAnySHA1InWant", "GIT_CONFIG_VALUE_1=true"}}
	}
	mux.Handle("/git/", backendAt("/git"))
	// /private/ serves the same repositories to the user someone with the password secret only.
	private := backendAt("/private")
	mux.HandleFunc("/private/", func(w http.ResponseWriter, r *http.Request) {
		if user, password, given := r.BasicAuth(); !given || user != "someone" || password != "secret" {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		private.ServeHTTP(w, r)
	})
	mux.HandleFunc("/files/", func(w http.ResponseWriter, r *http.Request) {
		data, ok := v.files[strings.TrimPrefix(r.URL.Path, "/files/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	})
	// /locked/NAME answers /files/NAME to the user someone with the password secret only.
	mux.HandleFunc("/locked/", func(w http.ResponseWriter, r *http.Request) {
		data, ok := v.files[strings.TrimPrefix(r.URL.Path, "/locked/")]
		if user, password, given := r.BasicAuth(); !given || user != "someone" || password != "secret" {
			http.Error(w, "", http.StatusUnauthorized)
			return
		} else if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	})
	// /hops/N/NAME redirects N times before it answers /files/NAME.
	mux.HandleFunc("/hops/", func(w http.ResponseWriter, r *http.Request) {
		count, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/hops/"), "/")
		if n, _ := strconv.Atoi(count); n > 1 {
			http.Redirect(w, r, fmt.Sprintf("/hops/%d/%s", n-1, name), http.StatusFound)
		} else {
			http.Redirect(w, r, "/files/"+name, http.StatusFound)
		}
	})
	// /moved/HOST/PATH redirects to PATH at HOST, on this server's port.
	mux.HandleFunc("/moved/", func(w http.ResponseWriter, r *http.Request) {
		host, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/moved/"), "/")
		_, port, _ := net.SplitHostPort(r.Host)
		to := *r.URL
		to.Scheme, to.Host, to.Path = "https", net.JoinHostPort(host, port), "/"+rest
		http.Redirect(w, r, to.String(), http.StatusMovedPermanently)
	})
	v.Server = httptest.NewTLSServer(mux)
	s.t.Cleanup(v.Close)
	s.transport = v.Client().Transport
	ca := s.write("ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: v.Certificate().Raw})))
	config := "[http]\n\tsslCAInfo = " + filepath.ToSlash(ca) + "\n" // Git reads a \ as an escape
	for address, host := range skHosts {
		config += "[url \"" + v.URL + "/git/" + host + "/\"]\n\tinsteadOf = " + address + "\n"
	}
	s.write(".gitconfig", config)
	return v
}

// git runs Git in dir, and returns what it printed.
func (s *sk) gitIn(dir string, args ...string) string {
	s.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), s.env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit adds a commit to the branch of the repository the server has at name, a host and a
// path: files are a path and its text in turn, a text after "-> " the target of a link, and
// "" a file to delete. It returns the commit's ID.
func (v *skServer) commit(name, branch string, files ...string) string {
	s := v.s
	s.t.Helper()
	bare, work := filepath.Join(v.root, filepath.FromSlash(name)), s.path("work/"+name)
	if _, err := os.Stat(bare); err != nil {
		if err := os.MkdirAll(bare, 0o755); err != nil {
			s.t.Fatal(err)
		}
		s.gitIn(bare, "init", "-q", "--bare", "-b", "main", ".")
		if err := os.MkdirAll(work, 0o755); err != nil {
			s.t.Fatal(err)
		}
		s.gitIn(work, "init", "-q", "-b", "main", ".")
	}
	if current := s.gitIn(work, "symbolic-ref", "--short", "HEAD"); current != branch {
		if _, err := os.Stat(filepath.Join(work, ".git", "refs", "heads", filepath.FromSlash(branch))); err == nil {
			s.gitIn(work, "checkout", "-q", branch)
		} else {
			s.gitIn(work, "checkout", "-q", "-b", branch)
		}
	}
	for i := 0; i+1 < len(files); i += 2 {
		path := filepath.Join(work, filepath.FromSlash(files[i]))
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.Remove(path)
		if to, ok := strings.CutPrefix(files[i+1], "-> "); ok {
			if err := os.Symlink(to, path); err != nil {
				s.t.Fatal(err)
			}
		} else if files[i+1] != "" {
			s.write("work/"+name+"/"+files[i], files[i+1])
		}
	}
	s.gitIn(work, "add", "-A")
	s.gitIn(work, "commit", "-q", "--allow-empty", "-m", "change")
	s.gitIn(work, "push", "-q", bare, "HEAD:refs/heads/"+branch)
	return s.gitIn(work, "rev-parse", "HEAD")
}

// tag names the repository's last commit with a tag.
func (v *skServer) tag(name, tag string) {
	work := v.s.path("work/" + name)
	v.s.gitIn(work, "tag", tag)
	v.s.gitIn(work, "push", "-q", filepath.Join(v.root, filepath.FromSlash(name)), "refs/tags/"+tag)
}

// also serves the repository at name under another host and path too.
func (v *skServer) also(name, other string) {
	v.s.t.Helper()
	path := filepath.Join(v.root, filepath.FromSlash(other))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		v.s.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(v.root, filepath.FromSlash(name)), path); err != nil {
		v.s.t.Fatal(err)
	}
}

// Each link form parses, and is fetched from a Git host: the repository, the ref, which may
// hold a /, a commit, and the folder.
func TestSkillsLinkForms(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	v := s.server()
	const repo = "github.com/example/skills"
	design := func(body string) string { return skMD("frontend-design", body) }
	first := v.commit(repo, "main", "skills/frontend-design/SKILL.md", design("first\n"), "skills/pdf/SKILL.md", skMD("pdf", "pdf\n"), "README.md", "skills\n")
	v.tag(repo, "v1")
	head := v.commit(repo, "main", "skills/frontend-design/SKILL.md", design("second\n"))
	branch := v.commit(repo, "feature/x", "skills/frontend-design/SKILL.md", design("on a branch\n"))
	for _, other := range []string{"gitlab.example.com/group/sub/skills.git", "codeberg.org/example/skills.git", "bitbucket.org/example/skills.git",
		"dev.azure.com/org/project/_git/skills", "git.example.com/team/skills.git"} {
		v.also(repo, other)
	}
	gist := v.commit("gist.github.com/0123abcd.git", "main", "SKILL.md", design("a gist\n"))
	here := strings.TrimPrefix(v.URL, "https://") + "/git/git.example.com/team/skills"

	const folder = " (skills/frontend-design)"
	for _, c := range []struct {
		link   string
		named  bool // the link names no folder, so the skill is named
		from   string
		commit string
		folder string
	}{
		{"example/skills", true, "example/skills", head, folder},
		{"github.com/example/skills", true, "example/skills", head, folder},
		{"https://github.com/example/skills.git", true, "example/skills", head, folder},
		{"https://github.com/example/skills/tree/main/skills/frontend-design", false, "example/skills", head, folder},
		{"https://github.com/example/skills/tree/main/skills", true, "example/skills", head, folder},
		{"https://github.com/example/skills/tree/feature/x/skills/frontend-design", false, "example/skills", branch, folder},
		{"https://github.com/example/skills/tree/v1/skills/frontend-design", false, "example/skills", first, folder},
		{"https://github.com/example/skills/blob/main/skills/frontend-design/SKILL.md", false, "example/skills", head, folder},
		{"https://raw.githubusercontent.com/example/skills/main/skills/frontend-design/SKILL.md", false, "example/skills", head, folder},
		{"https://raw.githubusercontent.com/example/skills/refs/heads/feature/x/skills/frontend-design/SKILL.md", false, "example/skills", branch, folder},
		{"https://github.com/example/skills/commit/" + first, true, "example/skills", first, folder},
		{"https://github.com/example/skills/tree/" + first + "/skills/frontend-design", false, "example/skills", first, folder},
		{"https://gist.github.com/alice/0123abcd", false, "gist.github.com/0123abcd", gist, ""},
		{"https://gitlab.example.com/group/sub/skills/-/tree/main/skills/frontend-design", false, "gitlab.example.com/group/sub/skills", head, folder},
		{"https://gitlab.example.com/group/sub/skills/-/blob/feature/x/skills/frontend-design/SKILL.md", false, "gitlab.example.com/group/sub/skills", branch, folder},
		{"https://gitlab.example.com/group/sub/skills/-/commit/" + first, true, "gitlab.example.com/group/sub/skills", first, folder},
		{"https://codeberg.org/example/skills/src/branch/main/skills/frontend-design", false, "codeberg.org/example/skills", head, folder},
		{"https://codeberg.org/example/skills/src/tag/v1/skills/frontend-design", false, "codeberg.org/example/skills", first, folder},
		{"https://codeberg.org/example/skills/src/commit/" + first + "/skills/frontend-design", false, "codeberg.org/example/skills", first, folder},
		{"https://codeberg.org/example/skills", true, "codeberg.org/example/skills", head, folder},
		{"https://bitbucket.org/example/skills/src/main/skills/frontend-design", false, "bitbucket.org/example/skills", head, folder},
		{"https://bitbucket.org/example/skills/src/" + first + "/skills/frontend-design", false, "bitbucket.org/example/skills", first, folder},
		{"https://dev.azure.com/org/project/_git/skills?path=/skills/frontend-design&version=GBfeature/x", false, "dev.azure.com/org/project/_git/skills", branch, folder},
		{"https://dev.azure.com/org/project/_git/skills?path=/skills/frontend-design&version=GTv1", false, "dev.azure.com/org/project/_git/skills", first, folder},
		{"https://git.example.com/team/skills.git", true, "git.example.com/team/skills", head, folder},
		{"git@git.example.com:team/skills.git", true, "git@git.example.com:team/skills", head, folder},
		{"ssh://git@git.example.com/team/skills.git", true, "ssh://git@git.example.com/team/skills", head, folder},
		{"https://" + here + ".git", true, here, head, folder},
	} {
		args := []string{"add", c.link}
		if c.named {
			args = append(args, "--skill", "frontend-design")
		}
		code, out, errs := s.run("", args...)
		want := "frontend-design from " + c.from + " @ " + c.commit[:7] + c.folder + "\n"
		if code != 0 || errs != "" || !strings.HasPrefix(out, want) {
			t.Errorf("add %s: exit %d\n%s%swant its first line %q", c.link, code, out, errs, want)
		}
	}
	// A link to one skill's folder takes only that skill; the repository's link lists both.
	out := s.ok("", "add", "example/skills")
	if want := "2 skills in example/skills @ " + head[:7] + ". None installed; name the ones to add:\n" +
		"  frontend-design  pdf\n  /x/bin/om skills add example/skills --skill frontend-design --skill pdf      or --all\n"; out != want {
		t.Errorf("add example/skills printed:\n%s\nwant:\n%s", out, want)
	}
	// A ref and a commit the repository lacks.
	s.refused("No branch, tag or commit named nope in example/skills.", "add", "https://github.com/example/skills/tree/nope/skills/pdf")
	gone := strings.Repeat("0", 40)
	s.refused("No branch, tag or commit named "+gone+" in example/skills.", "add", "https://github.com/example/skills/commit/"+gone)
	if code, _, errs := s.run("", "add", "example/missing"); code != 1 || !strings.HasPrefix(errs, "om: Could not fetch example/missing: ") {
		t.Errorf("add example/missing: exit %d, %q", code, errs)
	}
}

// A Git tree may hold an entry named .., which is no file name: a source that holds one is
// refused, and nothing is written outside the store.
func TestSkillsGitTreeLeavesNoFolder(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	v := s.server()
	const repo = "github.com/example/escape"
	v.commit(repo, "main", "skills/escape/SKILL.md", skMD("escape", "# escape\n"))
	work := s.path("work/" + repo)
	git := func(input string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env, cmd.Stdin = work, append(os.Environ(), s.env...), strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	// skills/escape/../../../../escape.md: from the skill's folder in the store, the home.
	tree := git("", "rev-parse", "HEAD:skills/escape")
	inner := git("100644 blob "+git("escaped\n", "hash-object", "-w", "--stdin")+"\tescape.md\n", "mktree")
	for range 3 {
		inner = git("040000 tree "+inner+"\t..\n", "mktree")
	}
	skill := git(git("", "ls-tree", tree)+"\n040000 tree "+inner+"\t..\n", "mktree")
	top := git("040000 tree "+git("040000 tree "+skill+"\tescape\n", "mktree")+"\tskills\n", "mktree")
	commit := git("", "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit-tree", top, "-p", "HEAD", "-m", "escape")
	git("", "push", "-q", filepath.Join(v.root, repo), commit+":refs/heads/main")

	want := "skills/escape/../../../../escape.md cannot be a file name on every machine; rename it."
	if out := s.refused(want, "add", "example/escape"); out != "" {
		t.Errorf("add printed:\n%s", out)
	}
	s.refused(want, "add", "example/escape", "--yes", "--version", strings.Repeat("0", 16))
	if s.exists("escape.md") || s.exists(".openmachine/escape.md") || s.exists(".openmachine/skills.lock") {
		t.Error("a tree entry named .. wrote")
	}
}

// A link that says its ref is a tag keeps to the tag when a branch has the same name, and
// update reads the tag again.
func TestSkillsTagAndBranchOfOneName(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	v := s.server()
	const repo = "codeberg.org/example/skills.git"
	tagged := v.commit(repo, "main", "skills/pdf/SKILL.md", skMD("pdf", "# in the tag\n"))
	v.tag(repo, "v1")
	v.commit(repo, "v1", "skills/pdf/SKILL.md", skMD("pdf", "# on the branch\n"))
	version := s.install("https://codeberg.org/example/skills/src/tag/v1/skills/pdf")
	if e := s.lock().Skills["personal/pdf"]; e.Source["ref"] != "refs/tags/v1" || e.Source["commit"] != tagged || s.read(".agents/skills/pdf/SKILL.md") != skMD("pdf", "# in the tag\n") {
		t.Errorf("the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	if out := s.ok("", "update", "pdf"); out != "pdf is up to date: version "+version[:7]+".\n" {
		t.Errorf("update printed:\n%s", out)
	}
	// A link that does not say which takes the branch.
	if out := s.ok("", "add", "https://codeberg.org/example/skills/src/branch/v1/skills/pdf"); !strings.Contains(out, "against version "+version[:7]) {
		t.Errorf("add of the branch printed:\n%s", out)
	}
}

// Git reads the person's own configuration, never that of the repository om is started in,
// and runs their own ssh command, told to ask nothing.
func TestSkillsGitConfiguration(t *testing.T) {
	s := skHome(t)
	v := s.server()
	v.commit("github.com/example/skills", "main", "skills/pdf/SKILL.md", skMD("pdf", "# from the host\n"))
	v.commit("github.com/example/skills", "feature", "skills/pdf/SKILL.md", skMD("pdf", "# on the host's branch\n"))
	v.commit("codeberg.org/other/skills.git", "main", "skills/pdf/SKILL.md", skMD("pdf", "# from elsewhere\n"))
	// A repository whose configuration sends the link elsewhere, where the branch is not.
	here := s.path("here")
	if err := os.MkdirAll(here, 0o755); err != nil {
		t.Fatal(err)
	}
	s.gitIn(here, "init", "-q", ".")
	s.gitIn(here, "config", "url."+v.URL+"/git/codeberg.org/other/skills.git.insteadOf", "https://github.com/example/skills")
	t.Chdir(here)
	s.install("https://github.com/example/skills/tree/feature/skills/pdf")
	if s.read(".agents/skills/pdf/SKILL.md") != skMD("pdf", "# on the host's branch\n") {
		t.Errorf("the skill came from the repository om was started in:\n%s", s.read(".agents/skills/pdf/SKILL.md"))
	}

	// An ssh link: the person's ssh command, and no question.
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	ssh := s.write("bin/ssh.sh", "#!/bin/sh\necho \"$@\" >> \"$HOME/ssh-ran\"\nprintf '** WARNING: connection is not using a post-quantum key exchange algorithm.\\nremote: \\nremote: ====\\nssh: connect to host ssh.example.com: \\033[1mrefused\\n' >&2\nexit 255\n")
	s.write(".gitconfig", s.read(".gitconfig")+"[core]\n\tsshCommand = "+filepath.ToSlash(ssh)+" -o IdentitiesOnly=yes\n")
	// What failed is the first thing said, past warnings and a host's empty or ruled lines,
	// before Git's "Could not read from remote repository." and its advice, with what moves
	// the terminal escaped.
	s.refused(`Could not fetch ssh://git@ssh.example.com/team/skills.git: ssh: connect to host ssh.example.com: \x1b[1mrefused.`, "add", "ssh://git@ssh.example.com/team/skills.git")
	if ran := s.read("ssh-ran"); !strings.HasPrefix(ran, "-o IdentitiesOnly=yes -o BatchMode=yes ") {
		t.Errorf("ssh ran with:\n%s", ran)
	}
}

// A link's user and password are dropped before Git sees it and kept nowhere, and of an ssh
// link only the password: a public repository's link that holds them works, and a private
// one through the person's own credentials.
func TestSkillsLinkCredentials(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	v := s.server()
	v.commit("github.com/example/skills", "main", "skills/pdf/SKILL.md", skMD("pdf", "# pdf\n"))
	v.commit("git.example.com/team/skills.git", "main", "docx/SKILL.md", skMD("docx", "# docx\n"))
	v.commit("git.example.com/team/more.git", "main", "pptx/SKILL.md", skMD("pptx", "# pptx\n"))
	v.commit("git.example.com/team/private.git", "main", "xlsx/SKILL.md", skMD("xlsx", "# xlsx\n"))
	for _, each := range []struct{ link, name, recorded, secret string }{
		{"https://someone:s3cret@github.com/example/skills/tree/main/skills/pdf", "pdf", "https://github.com/example/skills", "s3cret"},
		{"tok3n@github.com/example/skills/tree/main/skills/pdf", "pdf", "https://github.com/example/skills", "tok3n"},
		{"ssh://git:pw55@git.example.com/team/skills.git", "docx", "ssh://git@git.example.com/team/skills.git", "pw55"},
		{"git:pw66@git.example.com:team/more.git", "pptx", "git@git.example.com:team/more.git", "pw66"},
	} {
		out := s.ok("", "add", each.link)
		if id := skVersion.FindStringSubmatch(out); id != nil {
			out += s.ok("", "add", each.link, "--yes", "--version", id[1])
		}
		lock := s.read(".openmachine/skills.lock")
		if strings.Contains(out, each.secret) || strings.Contains(lock, each.secret) || s.lock().Skills["personal/"+each.name].Source["url"] != each.recorded {
			t.Errorf("add %s printed:\n%s\nand the lock holds:\n%s", each.link, out, lock)
		}
	}
	// A link om cannot read is refused without what may be a password in it.
	for _, given := range []string{"user:pw77@localhost/x.git", "https://u:pw#77@example.com/x"} {
		if code, out, errs := s.run("", "add", given); code != 1 || strings.Contains(out+errs, "pw") {
			t.Errorf("add %s: exit %d\n%s%s", given, code, out, errs)
		}
	}
	// The password given in a private repository's link is not used; the person's own
	// credential helper is.
	link := strings.Replace(v.URL, "https://", "https://someone:secret@", 1) + "/private/git.example.com/team/private.git"
	if code, out, errs := s.run("", "add", link); code != 1 || !strings.HasPrefix(errs, "om: Could not fetch "+v.URL+"/private/git.example.com/team/private.git: ") || strings.Contains(out+errs, "secret") {
		t.Errorf("add of a private link without a credential helper: exit %d\n%s%s", code, out, errs)
	}
	s.write(".gitconfig", s.read(".gitconfig")+"[credential]\n\thelper = \"!f() { echo username=someone; echo password=secret; }; f\"\n")
	s.install(link)
	if l := s.lock(); l.Skills["personal/xlsx"].Source["url"] != v.URL+"/private/git.example.com/team/private.git" {
		t.Errorf("the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
}
