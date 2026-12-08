package skills

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A request is what a SOURCE names: a file, an archive or a folder on this machine, a Git
// repository with what the link says of a ref and a folder, or a file to download.
type request struct {
	given string // the SOURCE, as it was given but for what signs in to a link's host (bare)
	kind  string // file, archive, dir, git or url
	local string // a local source's absolute path
	link  string // a download's address

	repository string   // a Git repository's address
	rest       []string // what a link holds after the repository: a ref, which may hold /, then a folder
	ref        string   // a ref the link names apart from the folder
	tag        bool     // ref is a tag
	commit     string   // a commit the link names
	folder     string   // the folder, where the link gives it apart from the ref

	hintRef, hintCommit string // a ref the link's path may start with and its commit, as the Console read them
}

var (
	installForm = regexp.MustCompile(`^\s*((npx|bunx|pnpx)\s|(pnpm|yarn)\s+dlx\s|(npm|pnpm|yarn|bun)\s+(exec|x|i|install|add)\s|gh\s+skill\s|skills\s+add\s|claude\s+plugin\s)`)
	ownerRepo   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	hostFirst   = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+(:[0-9]+)?/`)
	scpForm     = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9._-]*)(:[^@/]*)?@([A-Za-z0-9_][A-Za-z0-9._-]*:(?:[^/]|/[^/]).*)$`)
	commitForm  = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	// A ref name no hint is taken for, as a host may resolve it otherwise than split: a
	// commit's ID, whole or short, HEAD, a full name, a revision, or one past 255 characters.
	revForm     = regexp.MustCompile(`^([0-9a-f]{4,64}|HEAD|@|refs/.*)$|\.\.|@\{|[\x00-\x20\x7f~^:?*\[\\]|.{256}`)
	archiveEnds = []string{".zip", ".skill", ".tar", ".tar.gz", ".tgz"}
)

// The hosts whose repository pages are plain owner/name paths.
var forges = []string{"github.com", "gitlab.com", "codeberg.org", "bitbucket.org", "gitea.com"}

// parse decides what source is. A path that exists on this machine is that file or folder;
// anything else is read as a link.
func parse(given string) (*request, error) {
	if info, err := os.Stat(given); err == nil {
		r := &request{given: given}
		r.local, _ = filepath.Abs(given)
		switch lower := strings.ToLower(given); {
		case info.IsDir():
			r.kind = "dir"
		case filepath.Base(given) == skillFile:
			r.kind = "file"
		case slices.ContainsFunc(archiveEnds, func(end string) bool { return strings.HasSuffix(lower, end) }):
			r.kind = "archive"
		default:
			return nil, notArchive(given)
		}
		return r, nil
	}
	return link(bare(given))
}

// link reads given as a link, without what signs in to its host.
func link(given string) (*request, error) {
	r := &request{given: given}
	switch {
	case installForm.MatchString(given):
		return nil, installCommand
	case scpForm.MatchString(given), strings.HasPrefix(given, "ssh://"):
		r.kind, r.repository = "git", given
		return r, nil
	case strings.HasPrefix(given, "/"), strings.HasPrefix(given, "./"), strings.HasPrefix(given, "../"), strings.HasPrefix(given, "~"):
		return nil, noSource(given)
	case ownerRepo.MatchString(given):
		r.kind, r.repository = "git", "https://github.com/"+strings.TrimSuffix(given, ".git")
		return r, nil
	}
	address := given
	if !strings.Contains(address, "://") && hostFirst.MatchString(address) {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return nil, noSource(hidden(given))
	} else if u.Scheme != "https" {
		return nil, linkUnreadable(given, "only https links are fetched")
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	origin := "https://" + strings.ToLower(u.Host) + "/"
	at := func(word string, from int) int { // where the path has word, at from or later
		for i := from; i < len(parts); i++ {
			if parts[i] == word {
				return i
			}
		}
		return -1
	}
	git := func(repository string, rest []string) (*request, error) {
		r.kind, r.repository, r.rest = "git", repository, rest
		return r, nil
	}
	switch {
	case host == "clawhub.ai" || host == "clawhub.com" || strings.HasSuffix(host, ".clawhub.ai") || strings.HasSuffix(host, ".clawhub.com"):
		return nil, clawHub
	case host == "skills.sh" || strings.HasPrefix(u.Path, "/.well-known/agent-skills"):
		return nil, skillsPage
	case host == "raw.githubusercontent.com" && len(parts) >= 3:
		return git("https://github.com/"+parts[0]+"/"+parts[1], parts[2:])
	case host == "gist.github.com" && (len(parts) == 1 || len(parts) == 2):
		return git("https://gist.github.com/"+strings.TrimSuffix(parts[len(parts)-1], ".git")+".git", nil)
	case host == "github.com" && len(parts) >= 2:
		repository := "https://github.com/" + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
		switch {
		case len(parts) == 2:
			return git(repository, nil)
		case len(parts) >= 4 && (parts[2] == "tree" || parts[2] == "blob"):
			return git(repository, parts[3:])
		case len(parts) == 4 && parts[2] == "commit":
			r.commit = parts[3]
			return git(repository, nil)
		}
	case host == "dev.azure.com" && len(parts) == 4 && parts[2] == "_git":
		r.folder = strings.Trim(u.Query().Get("path"), "/")
		switch version := u.Query().Get("version"); {
		case strings.HasPrefix(version, "GB"):
			r.ref = version[2:]
		case strings.HasPrefix(version, "GT"):
			r.ref, r.tag = version[2:], true
		case strings.HasPrefix(version, "GC"):
			r.commit = version[2:]
		}
		return git(origin+strings.Join(parts, "/"), nil)
	case host == "bitbucket.org" && len(parts) >= 2:
		repository := "https://bitbucket.org/" + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git") + ".git"
		switch {
		case len(parts) == 2:
			return git(repository, nil)
		case len(parts) >= 4 && parts[2] == "src":
			return git(repository, parts[3:])
		case len(parts) == 4 && (parts[2] == "commits" || parts[2] == "commit"):
			r.commit = parts[3]
			return git(repository, nil)
		}
	case at("-", 1) >= 2 && at("-", 1)+2 < len(parts) && slices.Contains([]string{"tree", "blob", "commit"}, parts[at("-", 1)+1]):
		// GitLab, on any host: the repository's path, which may hold groups, then /-/.
		dash := at("-", 1)
		repository := origin + strings.TrimSuffix(strings.Join(parts[:dash], "/"), ".git") + ".git"
		if parts[dash+1] == "commit" {
			r.commit = parts[dash+2]
			return git(repository, nil)
		}
		return git(repository, parts[dash+2:])
	case len(parts) >= 5 && parts[2] == "src" && slices.Contains([]string{"branch", "tag", "commit"}, parts[3]):
		// Gitea, Forgejo and Codeberg name the kind of ref before it.
		repository := origin + parts[0] + "/" + strings.TrimSuffix(parts[1], ".git") + ".git"
		if parts[3] == "commit" {
			r.commit, r.folder = parts[4], strings.Join(parts[5:], "/")
			return git(repository, nil)
		}
		r.tag = parts[3] == "tag"
		return git(repository, parts[4:])
	case len(parts) == 4 && parts[2] == "commit":
		r.commit = parts[3]
		return git(origin+parts[0]+"/"+strings.TrimSuffix(parts[1], ".git")+".git", nil)
	case strings.HasSuffix(u.Path, ".git"):
		return git(origin+strings.Join(parts, "/"), nil)
	case slices.Contains(forges, host) && (len(parts) == 2 || host == "gitlab.com" && len(parts) > 2):
		return git(origin+strings.Join(parts, "/")+".git", nil)
	}
	r.kind, r.link = "url", address
	return r, nil
}

// split divides what a link holds after its repository into a ref and a folder: a commit's
// ID, or the longest of the remote's branches and tags the path starts with. It returns the
// ref as the link names it and in full, or the commit, and the folder; found is false, with
// the name that matched nothing as ref, when the link names a ref the remote lacks.
func (r *request) split(heads, tags map[string]bool) (ref, full, commit, folder string, found bool) {
	switch {
	case r.commit != "":
		return "", "", r.commit, r.folder, true
	case r.ref != "":
		full = refName(r.ref, r.tag, heads, tags)
		return r.ref, full, "", r.folder, full != ""
	case len(r.rest) == 0:
		return "", "", "", r.folder, true
	case commitForm.MatchString(r.rest[0]):
		return "", "", r.rest[0], strings.Join(r.rest[1:], "/"), true
	}
	for n := len(r.rest); n > 0; n-- {
		name := strings.Join(r.rest[:n], "/")
		if full := refName(name, r.tag, heads, tags); full != "" {
			return name, full, "", strings.Join(r.rest[n:], "/"), true
		}
	}
	return r.rest[0], "", "", "", false
}

// refName is the full name of the remote's ref a link calls name: a branch before a tag,
// unless the link says it is a tag.
func refName(name string, tag bool, heads, tags map[string]bool) string {
	branch, isBranch := strings.CutPrefix(name, "refs/heads/")
	label, isTag := strings.CutPrefix(name, "refs/tags/")
	switch {
	case isBranch && heads[branch], isTag && tags[label]:
		return name
	case !tag && heads[name]:
		return "refs/heads/" + name
	case tags[name]:
		return "refs/tags/" + name
	}
	return ""
}

// label is how om names where a skill came from. A local source's path stays on the machine
// it was added on, so one without a path is another machine's.
func (s source) label() string {
	here := "this machine"
	if s.Path == "" {
		here = "another machine"
	}
	switch s.Type {
	case "git":
		if rest, ok := strings.CutPrefix(s.URL, "https://github.com/"); ok {
			return rest
		}
		return strings.TrimSuffix(strings.TrimPrefix(s.URL, "https://"), ".git")
	case "url":
		return s.URL
	case "dir":
		return "a folder on " + here
	case "file":
		return "a file on " + here
	case "archive":
		return "an archive on " + here
	case "upload":
		return "a file uploaded in the Console"
	case "promoted":
		return "this machine's memory"
	case "team":
		return "your team"
	case "shared":
		return "a team member"
	}
	return "an unknown source"
}

// bare is a link without what signs in to its host: the user and password that end in @
// ahead of the host, or of an ssh link only the password, since its user is the account it
// signs in as. om drops them before Git or a download sees the link, so that they are never
// recorded or shown; a public repository's link still works, a private one takes the
// person's own Git credentials.
func bare(link string) string {
	if m := scpForm.FindStringSubmatch(link); m != nil {
		return m[1] + "@" + m[3]
	}
	scheme, rest, linked := strings.Cut(link, "://")
	if !linked {
		rest = link
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	at := strings.LastIndex(rest[:end], "@")
	switch {
	case at < 0:
		return link
	case !linked && hostFirst.MatchString(rest[at+1:]):
		return rest[at+1:]
	case !linked:
		return link
	case strings.EqualFold(scheme, "ssh"):
		user, _, _ := strings.Cut(rest[:at], ":")
		return scheme + "://" + user + rest[at:]
	}
	return scheme + "://" + rest[at+1:]
}

// hidden is a source om could not read as a refusal shows it: without what ends in @ ahead
// of its first /, which may be a password bare could not tell apart.
func hidden(given string) string {
	start := 0
	if i := strings.Index(given, "://"); i >= 0 {
		start = i + 3
	}
	end := strings.IndexByte(given[start:], '/')
	if end < 0 {
		end = len(given) - start
	}
	if at := strings.LastIndex(given[start:start+end], "@"); at >= 0 {
		return given[:start] + given[start+at+1:]
	}
	return given
}

// from is label with the commit and the folder a Git source names.
func (s source) from() string {
	text := s.label()
	if s.Commit != "" {
		text += " @ " + s.Commit[:min(7, len(s.Commit))]
	}
	if s.Type == "git" && s.Path != "" {
		text += " (" + s.Path + ")"
	}
	return shown(text)
}

// inside reports whether name is the folder dir or below it; every name is inside "".
func inside(name, dir string) bool {
	return dir == "" || name == dir || strings.HasPrefix(name, dir+"/")
}

// parent is the folder that holds name, "" at the top.
func parent(name string) string {
	if dir := path.Dir(name); dir != "." {
		return dir
	}
	return ""
}
