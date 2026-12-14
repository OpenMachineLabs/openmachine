package skills

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// gitTime is how long a repository may take to give a skill.
const gitTime = 120 * time.Second

// An object is one entry of a Git tree: a file, a link or another repository.
type object struct {
	mode, id, path string
}

// git runs Git in dir, a repository of om's own, with input on its standard input, and
// returns what it printed. It runs with the person's own configuration and credentials, so a
// private repository they can read works, but with nothing that asks them anything, no
// hooks, and https and ssh only. It never runs in the folder the command was started in,
// whose repository, anyone's, would add its own configuration.
func (c *command) git(ctx context.Context, dir string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.sys.Git, append(c.settings(), args...)...)
	cmd.Dir = dir
	cmd.Env = c.environment()
	cmd.Stdin = bytes.NewReader(input)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	if c.private != nil {
		c.private.failure()
	}
	if err := cmd.Run(); err != nil {
		if c.private != nil {
			// A connection the daemon's proxy would not or could not make says why better than Git.
			if failed := c.private.failure(); failed != nil {
				return nil, failed
			}
		}
		return nil, &gitError{said: said.String(), err: err}
	}
	return out.Bytes(), nil
}

// settings are what every Git command starts with: no hook and nothing that asks, and for
// the daemon's own Git its rules for what it fetches.
func (c *command) settings() []string {
	if c.private != nil {
		return c.private.arguments()
	}
	return []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.askPass="}
}

// gitLocal are the variables that point Git at the repository of the place om was started
// from, its objects or its index: those git rev-parse --local-env-vars lists, but for the
// person's configuration.
var gitLocal = []string{"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE", "GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_PREFIX", "GIT_INTERNAL_SUPER_PREFIX",
	"GIT_SHALLOW_FILE", "GIT_COMMON_DIR"}

// gitEnvironment is env without what would let Git ask the person or send it to another
// repository, and with ssh, the person's own ssh command, told to ask nothing.
func gitEnvironment(env []string, ssh string) []string {
	env = slices.DeleteFunc(env, func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return name == "GIT_ASKPASS" || name == "SSH_ASKPASS" || name == "GIT_SSH_COMMAND" || slices.Contains(gitLocal, name)
	})
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND="+cmp.Or(ssh, "ssh")+" -o BatchMode=yes", "GIT_ALLOW_PROTOCOL=https:ssh", "LC_ALL=C")
}

// environment is what Git runs with: the person's own, or the daemon's.
func (c *command) environment() []string {
	env := append(os.Environ(), c.sys.Env...)
	if c.private != nil {
		return c.private.environment(env)
	}
	return gitEnvironment(env, c.ssh)
}

// sshCommand is the ssh command the person set for Git, as Git itself chooses it: the
// variable GIT_SSH_COMMAND, their core.sshCommand, the program GIT_SSH names, or ssh.
func (c *command) sshCommand(ctx context.Context, dir string) string {
	if set := os.Getenv("GIT_SSH_COMMAND"); set != "" {
		return set
	} else if out, err := c.git(ctx, dir, nil, "config", "--get", "core.sshCommand"); err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out))
	} else if program := os.Getenv("GIT_SSH"); program != "" {
		return "'" + strings.ReplaceAll(program, "'", `'\''`) + "'"
	}
	return "ssh"
}

// A gitError is a Git command that failed, with what it said.
type gitError struct {
	said string
	err  error
}

func (e *gitError) Error() string { return e.err.Error() }

// reason is why a fetch failed, in Git's own words: the first line it said, which names the
// cause (ssh's, the host's or Git's own) where the lines after it repeat it, as "Could not
// read from remote repository." does, and a blank line starts Git's advice. Warnings, hints
// and a host's empty or ruled lines are passed by.
func reason(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return "it took over 120 seconds"
	}
	var failed *gitError
	if !errors.As(err, &failed) {
		return err.Error()
	}
	for _, line := range strings.Split(strings.TrimSpace(failed.said), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			break
		} else if lower := strings.ToLower(line); strings.HasPrefix(lower, "warning:") || strings.HasPrefix(lower, "hint:") || strings.HasPrefix(line, "**") {
			continue
		}
		for _, prefix := range []string{"fatal:", "error:", "remote:"} {
			line = strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
		if strings.ContainsFunc(line, unicode.IsLetter) {
			return line
		}
	}
	return failed.err.Error()
}

// repository reads the skills a Git link names: only the folders it will check, as a
// shallow fetch without files and then the files of those folders, never a checkout.
func (c *command) repository(r *request, wanted func(dir string) bool) (*haul, error) {
	if c.sys.XcodeSelect != "" && exec.Command(c.sys.XcodeSelect, "-p").Run() != nil {
		// Without the developer tools macOS answers /usr/bin/git with a window that offers to install them.
		return nil, noGit
	}
	if c.private != nil && !gitFine(c.sys) {
		return nil, oldGit
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTime)
	defer cancel()
	unreadable := func(err error) error {
		var refused *refusal
		if errors.As(err, &refused) {
			return refused
		}
		return linkUnreadable(r.given, reason(ctx, err))
	}
	src := source{Type: "git", URL: r.repository}

	dir, err := os.MkdirTemp("", "om-skills-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if _, err := c.git(ctx, dir, nil, "init", "-q", "--bare", "."); err != nil {
		return nil, unreadable(err)
	}
	if c.private == nil {
		c.ssh = c.sshCommand(ctx, dir)
	}

	if _, err := c.git(ctx, dir, nil, "remote", "add", "origin", r.repository); err != nil {
		return nil, unreadable(err)
	}
	// The remote's branches and tags are read only when split needs them: a link to the
	// repository's root fetches HEAD, and one whose path starts with a commit, that commit.
	// One whose path starts with the ref the Console read for it fetches the commit read with
	// it instead, and reads them only once Git itself fails to fetch that.
	hint := commitForm.MatchString(r.hintCommit) && r.commit == "" && r.ref == "" && len(r.rest) > 0 && !commitForm.MatchString(r.rest[0]) &&
		r.hintRef != "" && !revForm.MatchString(r.hintRef) && inside(strings.Join(r.rest, "/"), r.hintRef)
	var ref, commit, folder string
	for {
		head, heads, tags, full := "HEAD", map[string]bool{}, map[string]bool{}, ""
		if hint {
			// As split gives a ref the remote has, but fetched at the commit read: the source
			// keeps to the ref, as without it.
			ref, commit, folder = r.hintRef, r.hintCommit, strings.TrimPrefix(strings.TrimPrefix(strings.Join(r.rest, "/"), r.hintRef), "/")
			if r.tag {
				full = "refs/tags/" + ref
			}
		} else {
			if r.commit == "" && (r.ref != "" || len(r.rest) > 0 && !commitForm.MatchString(r.rest[0])) {
				out, err := c.git(ctx, dir, nil, "ls-remote", "--symref", "--", r.repository, "HEAD", "refs/heads/*", "refs/tags/*")
				if err != nil {
					return nil, unreadable(err)
				}
				for _, line := range strings.Split(string(out), "\n") {
					first, name, _ := strings.Cut(line, "\t")
					if to, ok := strings.CutPrefix(first, "ref: "); ok && name == "HEAD" && strings.HasPrefix(to, "refs/heads/") {
						// The remote names it, and it goes to git fetch: a branch's full name is no option.
						head = to
					} else if branch, ok := strings.CutPrefix(name, "refs/heads/"); ok {
						heads[branch] = true
					} else if tag, ok := strings.CutPrefix(name, "refs/tags/"); ok {
						tags[strings.TrimSuffix(tag, "^{}")] = true
					}
				}
			}
			var ok bool
			if ref, full, commit, folder, ok = r.split(heads, tags); !ok {
				return nil, noRef(ref, src.label())
			} else if commit != "" && !commitForm.MatchString(commit) {
				return nil, noRef(commit, src.label())
			}
		}
		// A link to a skill's SKILL.md means its folder.
		if folder == skillFile {
			folder = ""
		}
		folder = strings.TrimSuffix(folder, "/"+skillFile)
		if cleaned, ok := clean(folder); folder != "" && (!ok || cleaned != folder) {
			return nil, noSkill
		}
		// A link that says its ref is a tag keeps to the tag, whatever branch has its name; one
		// to a commit keeps to it: its ref is that commit. update reads the ref again.
		if r.tag && full != "" {
			ref = full
		}
		_, err := c.git(ctx, dir, nil, "fetch", "-q", "--no-tags", "--depth=1", "--filter=blob:none", "origin", cmp.Or(commit, full, head))
		if err == nil {
			break
		}
		var failed *gitError
		if ctx.Err() == nil && errors.As(err, &failed) {
			if hint {
				hint = false
				continue
			} else if commit != "" && strings.Contains(failed.said, "not our ref") {
				return nil, noRef(commit, src.label())
			}
		}
		return nil, unreadable(err)
	}
	src.Ref = cmp.Or(ref, commit)
	out, err := c.git(ctx, dir, nil, "rev-parse", "FETCH_HEAD^{commit}")
	if err != nil {
		return nil, unreadable(err)
	}
	src.Commit = strings.TrimSpace(string(out))
	list := []string{"ls-tree", "-r", "-z", "--full-tree", src.Commit}
	if folder != "" {
		list = append(list, "--", folder)
	}
	if out, err = c.git(ctx, dir, nil, list...); err != nil {
		return nil, unreadable(err)
	}
	var tree []object
	var paths []string
	for _, line := range strings.Split(string(out), "\x00") {
		about, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(about)
		if !ok || len(fields) != 3 || !inside(name, folder) || name == folder {
			continue
		}
		tree = append(tree, object{mode: fields[0], id: fields[2], path: name})
		paths = append(paths, strings.TrimPrefix(strings.TrimPrefix(name, folder), "/"))
	}
	h := &haul{source: src, plugin: plugin(paths)}
	h.source.Path = folder
	// Each skill's entries, and of the skills to check, the files to fetch.
	type skill struct {
		dir     string
		entries []object
		refused *refusal
	}
	var skills []*skill
	var ids []string
	for _, root := range roots(paths) {
		at := path.Join(folder, root)
		if !wanted(at) {
			continue
		}
		s := &skill{dir: at}
		skills = append(skills, s)
		for _, o := range tree {
			if !inside(o.path, at) || ignored(strings.TrimPrefix(strings.TrimPrefix(o.path, at), "/")) {
				continue
			}
			if o.mode != "100644" && o.mode != "100755" && s.refused == nil {
				s.refused = treeLink(o.path)
			}
			s.entries = append(s.entries, o)
		}
		if s.refused == nil && len(s.entries) > maxFiles {
			s.refused = tooManyFiles
		}
		if s.refused == nil {
			for _, o := range s.entries {
				ids = append(ids, o.id)
			}
		}
	}
	if len(skills) == 0 {
		return nil, noSkill
	} else if len(ids) > maxSourceFiles {
		return nil, tooManyFiles
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	blobs := map[string]file{}
	if len(ids) > 0 {
		input := []byte(strings.Join(ids, "\n") + "\n")
		// The files come in one fetch, as Git itself fetches what a filtered clone lacks.
		if _, err := c.git(ctx, dir, input, "-c", "fetch.negotiationAlgorithm=noop", "fetch", "-q", "origin", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin"); err != nil {
			return nil, unreadable(err)
		}
		if blobs, err = c.blobs(ctx, dir, input); err != nil {
			var refused *refusal
			if errors.As(err, &refused) {
				return nil, refused
			}
			return nil, unreadable(err)
		}
	}
	for _, s := range skills {
		found := found{name: path.Base(s.dir), dir: s.dir, refusal: s.refused}
		if s.dir == "" {
			found.name = ""
		}
		if s.refused == nil {
			files := make([]file, len(s.entries))
			for i, o := range s.entries {
				files[i] = blobs[o.id]
				files[i].path = strings.TrimPrefix(strings.TrimPrefix(o.path, s.dir), "/")
				files[i].exec = o.mode == "100755"
			}
			from := src
			from.Path = s.dir
			found = judge(found.name, s.dir, files, from)
		}
		h.found = append(h.found, found)
	}
	return h, nil
}

// blobs reads the files Git holds under the IDs in input, one a line: each whole, or marked
// as over a file's limit and left unread.
func (c *command) blobs(ctx context.Context, dir string, input []byte) (map[string]file, error) {
	// With the same settings as a fetch: a Git before 2.45 does not know GIT_NO_LAZY_FETCH, and
	// fetches a file the repository left out.
	cmd := exec.CommandContext(ctx, c.sys.Git, append(c.settings(), "cat-file", "--batch")...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, append(c.environment(), "GIT_NO_LAZY_FETCH=1"), bytes.NewReader(input)
	var said bytes.Buffer
	cmd.Stderr = &said
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	} else if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	blobs := map[string]file{}
	var total int64
	for reader := bufio.NewReader(out); ; {
		line, err := reader.ReadString('\n')
		if err == io.EOF && line == "" {
			return blobs, nil
		}
		fields := strings.Fields(line)
		if err != nil || len(fields) != 3 || fields[1] != "blob" {
			return nil, &gitError{said: said.String(), err: fmt.Errorf("the repository did not send %s", strings.TrimSpace(line))}
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, err
		}
		f := file{over: size > maxFile}
		if f.over {
			_, err = io.CopyN(io.Discard, reader, size+1)
		} else {
			f.data = make([]byte, size+1)
			if _, err = io.ReadFull(reader, f.data); err == nil {
				f.data = f.data[:size]
			}
			if total += size; total > maxSourceBytes {
				return nil, skillTooLarge
			}
		}
		if err != nil {
			return nil, err
		}
		blobs[fields[0]] = f
	}
}
