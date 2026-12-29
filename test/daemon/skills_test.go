package daemon

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// A sk is one test's home, a short path under /tmp, which om skill is run on as /x/bin/om
// in the folder dir, by default none, on the computer skHost.
type sk struct {
	t         *testing.T
	home, dir string
	*skHost
}

// An skHost is the computer a test's om skill and daemons run on, which the machines of
// its account share: off a terminal unless terminal is set, at the time now, with the Git on
// PATH and no xcode-select, and env set over this process's environment for Git.
type skHost struct {
	now              time.Time
	terminal         bool
	transport        http.RoundTripper
	git, xcodeSelect string
	env              []string
	// What a daemon's own fetches take, when its sync starts, for a public address and for a host's addresses.
	public  func(netip.Addr) bool
	resolve func(host string) ([]netip.Addr, error)
}

// skHome gives the test an empty home with ~/.claude in it, which Git takes for HOME, so that
// neither om nor Git reads or writes the home of whoever runs the tests.
func skHome(t *testing.T) *sk {
	t.Helper()
	dir, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				os.Chmod(path, 0o700)
			}
			return nil
		})
		os.RemoveAll(dir)
	})
	home, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &sk{t: t, home: home, skHost: &skHost{now: time.Date(2026, 12, 2, 8, 15, 0, 0, time.UTC), git: "git",
		env: []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "GIT_CONFIG_NOSYSTEM=1"}}}
	s.write(".local/state/openmachine-om/names.json", `{"device_id":"dev_1","self":"mac-1","hosts":[]}`)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

// host is the computer as om skill and a daemon's sync take it: this one for a machine of
// an account that skHome did not start.
func (s *sk) host() daemon.SkillsSystem {
	if s.skHost == nil {
		return daemon.SkillsHost()
	}
	return daemon.SkillsSystem{Git: s.git, XcodeSelect: s.xcodeSelect, Transport: s.transport, Now: func() time.Time { return s.now },
		Terminal: func(io.Reader, io.Writer) bool { return s.terminal }, Public: s.public, Resolve: s.resolve, Env: s.env}
}

// path is name in the home.
func (s *sk) path(name string) string { return filepath.Join(s.home, filepath.FromSlash(name)) }

// write writes the file name in the home, executable when its name ends .sh.
func (s *sk) write(name, text string) string {
	s.t.Helper()
	path := s.path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.t.Fatal(err)
	}
	mode := os.FileMode(0o644)
	if strings.HasSuffix(name, ".sh") {
		mode = 0o755
	}
	os.Remove(path)
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		s.t.Fatal(err)
	}
	return path
}

// read reads the file name in the home, "" when it is not there.
func (s *sk) read(name string) string {
	data, _ := skReadFile(s.path(name))
	return string(data)
}

// exists reports whether name is in the home, itself and not what a link points to.
func (s *sk) exists(name string) bool {
	_, err := os.Lstat(s.path(name))
	return err == nil
}

// link is where the link name in the home points, as an absolute path, "" when it is no link.
func (s *sk) link(name string) string {
	to, _ := os.Readlink(s.path(name))
	if to == "" || filepath.IsAbs(to) {
		return to
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(s.path(name)))
	if err != nil {
		s.t.Fatal(err)
	}
	return filepath.Join(dir, to)
}

// run runs om skill with stdin, and returns its exit status and what it printed.
func (s *sk) run(stdin string, args ...string) (code int, out, errs string) {
	var stdout, stderr bytes.Buffer
	code = daemon.Skills("/x/bin/om", s.home, s.dir, args, s.host(), strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// ok runs om skill, which must exit 0 and print nothing on stderr, and returns its output.
func (s *sk) ok(stdin string, args ...string) string {
	s.t.Helper()
	code, out, errs := s.run(stdin, args...)
	if code != 0 || errs != "" {
		s.t.Fatalf("om skill %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errs)
	}
	return out
}

// refused runs om skill, which must exit 1 with the one line want on stderr, and returns
// what it printed on stdout.
func (s *sk) refused(want string, args ...string) string {
	s.t.Helper()
	code, out, errs := s.run("", args...)
	if code != 1 || errs != "om: "+want+"\n" {
		s.t.Fatalf("om skill %s: exit %d, stderr %q, want exit 1 and %q\n%s", strings.Join(args, " "), code, errs, "om: "+want, out)
	}
	return out
}

// skMD is a SKILL.md for name, with body after its front matter.
func skMD(name, body string) string {
	return "---\nname: " + name + "\ndescription: Use when testing " + name + ".\n---\n" + body
}

// skill writes a skill folder dir in the home: a SKILL.md for the folder's name, and files,
// name and text in turn.
func (s *sk) skill(dir string, files ...string) string {
	s.t.Helper()
	s.write(dir+"/SKILL.md", skMD(filepath.Base(dir), "# "+filepath.Base(dir)+"\n"))
	for i := 0; i+1 < len(files); i += 2 {
		s.write(dir+"/"+files[i], files[i+1])
	}
	return s.path(dir)
}

// An skEntry is one entry of an archive a test makes: a file, or with link a link to it.
type skEntry struct {
	name, text, link string
}

// skZip is a zip of entries.
func skZip(t *testing.T, entries ...skEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		header := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		header.SetMode(0o644)
		text := e.text
		if e.link != "" {
			header.SetMode(os.ModeSymlink | 0o777)
			text = e.link
		}
		f, err := w.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(text))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// skTar is a tar of entries, gzipped when zipped.
func skTar(t *testing.T, zipped bool, entries ...skEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	var out io.Writer = &b
	var gz *gzip.Writer
	if zipped {
		gz = gzip.NewWriter(&b)
		out = gz
	}
	w := tar.NewWriter(out)
	for _, e := range entries {
		header := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.text)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if e.link != "" {
			header.Typeflag, header.Linkname, header.Size = tar.TypeSymlink, e.link, 0
		}
		if err := w.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if e.link == "" {
			w.Write([]byte(e.text))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if gz != nil {
		gz.Close()
	}
	return b.Bytes()
}

// skLock is skills.lock as the home holds it.
type skLock struct {
	Format    int                 `json:"format"`
	Skills    map[string]*skSkill `json:"skills"`
	Proposals []skProposal        `json:"proposals"`
	Keep      []string            `json:"keep"`
	Staged    []string            `json:"staged"`
	Account   *skAccount          `json:"account"`
	Team      string              `json:"team"`
	Recovered *string             `json:"recovered"`
}

// skProposal is what a machine asks of the account and has no answer to yet.
type skProposal struct {
	ScopeTag  string `json:"scope_tag"`
	UpdateTag string `json:"update_tag"`
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Key       string `json:"key"`
	Digest    string `json:"digest"`
	At        string `json:"at"`
}

// skAccount is the daemon's note of this machine's place in the account.
type skAccount struct {
	Device string  `json:"device"`
	At     string  `json:"at"`
	Active bool    `json:"active"`
	Code   *string `json:"code"`
}

// skCloud is what the account last said of a skill here.
type skCloud struct {
	ScopeConflict bool   `json:"scope_conflict,omitempty"`
	ScopeTag      string `json:"scope_tag"`
	UpdateTag     string `json:"update_tag"`
	Origin        string
	Device        string  `json:"device"`
	Version       *string `json:"version"`
	Change        int64   `json:"change"`
	Status        string  `json:"status"`
	Refused       string  `json:"refused"`
	Removed       bool    `json:"removed"`
	Failed        *struct {
		Code   string  `json:"code"`
		Path   *string `json:"path"`
		Holder *string `json:"holder"`
		Name   *string `json:"name"`
		Reason string  `json:"reason"`
	} `json:"failed"`
	Waiting string `json:"waiting"`
	Holder  string `json:"holder"`
}

// skPin is a version of this machine's own.
type skPin struct {
	UpdateTag string  `json:"update_tag,omitempty"`
	Digest    string  `json:"digest"`
	Base      *string `json:"base"`
	Against   int64   `json:"against"`
}

type skSkill struct {
	Scope    string
	ScopeAt  string            `json:"scope_at"`
	Digest   *string           `json:"digest"`
	Off      bool              `json:"off"`
	Review   *skReview         `json:"review"`
	Source   map[string]string `json:"source"`
	Approved *struct {
		Via   string      `json:"via"`
		By    *string     `json:"by"`
		At    string      `json:"at"`
		Flags []skFinding `json:"flags"`
	} `json:"approved"`
	Versions []struct {
		Digest string       `json:"digest"`
		At     string       `json:"at"`
		Commit *string      `json:"commit"`
		Flags  *[]skFinding `json:"flags"`
	} `json:"versions"`
	Links []string `json:"links"`
	Found *struct {
		Digest string      `json:"digest"`
		Flags  []skFinding `json:"flags"`
	} `json:"found"`
	Cloud    *skCloud `json:"cloud"`
	Pin      *skPin   `json:"pin"`
	Upstream *struct {
		CheckedAt string `json:"checked_at"`
		Newer     *struct {
			Commit *string `json:"commit"`
			Digest string  `json:"digest"`
		} `json:"newer"`
	} `json:"upstream"`
	Preview *struct {
		Base   string `json:"base"`
		Digest string `json:"digest"`
	} `json:"preview"`
	Before []string `json:"before"`
}

type skReview struct {
	Digest string      `json:"digest"`
	Flags  []skFinding `json:"flags"`
	At     string      `json:"at"`
	Commit string      `json:"commit"`
}

type skFinding struct {
	Rule string `json:"rule"`
	Path string `json:"path"`
	Line int    `json:"line"`
}

// lock reads the home's skills.lock, which must be one this format reads.
func (s *sk) lock() *skLock {
	s.t.Helper()
	var l skLock
	decoder := json.NewDecoder(strings.NewReader(s.read(".openmachine/skills.lock")))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&l); err != nil {
		s.t.Fatalf("skills.lock: %v\n%s", err, s.read(".openmachine/skills.lock"))
	}
	return &l
}

var skVersion = regexp.MustCompile(`version ([0-9a-f]{16})\b`)

// version is the 16 characters of a version's ID that out prints.
func (s *sk) version(out string) string {
	s.t.Helper()
	m := skVersion.FindStringSubmatch(out)
	if m == nil {
		s.t.Fatalf("no version in:\n%s", out)
	}
	return m[1]
}

// skID is the ID of a version of files, each a mode, a path and a text, given by path: the
// SHA-256 of one line a file.
func skID(files ...string) string {
	lines := sha256.New()
	for i := 0; i+2 < len(files); i += 3 {
		fmt.Fprintf(lines, "%s %x %s\n", files[i], sha256.Sum256([]byte(files[i+2])), files[i+1])
	}
	return hex.EncodeToString(lines.Sum(nil))
}

// install adds source off a terminal as an agent does: once to read what it prints, then
// with --yes and the version printed. It returns that version's 16 characters.
func (s *sk) install(source string, flags ...string) string {
	s.t.Helper()
	version := s.version(s.ok("", append([]string{"add", source}, flags...)...))
	s.ok("", append([]string{"add", source, "--yes", "--version", version}, flags...)...)
	return version
}

func TestSkillsAddShowsThenInstalls(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	dir := s.skill("src/frontend-design", "LICENSE.txt", "MIT\n")
	out := s.ok("", "add", dir)
	version := s.version(out)
	want := "frontend-design from a folder on this machine\n" +
		"  2 files, 99 bytes, version " + version + ". No findings. Checks catch obvious problems only.\n" +
		"Not installed. Show the person the lines above; after their yes:\n" +
		"  /x/bin/om skill add " + skWord(dir) + " --yes --version " + version + "\n"
	if out != want {
		t.Fatalf("add printed:\n%s\nwant:\n%s", out, want)
	}
	if s.exists(".openmachine/skills.lock") || s.exists(".agents") {
		t.Fatal("add without a yes wrote the lock or a link")
	}
	out = s.ok("", "add", dir, "--yes", "--version", version)
	if !strings.HasSuffix(out, "installed frontend-design: ~/.agents/skills, ~/.claude/skills\n") {
		t.Fatalf("add --yes printed:\n%s", out)
	}
}
