package daemon

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// skWord is a path of the test's home as om prints it in a command: quoted, for its
// backslashes.
func skWord(path string) string { return "'" + path + "'" }

// skReadFile is os.ReadFile, retried for up to 2 s while a daemon replaces the file, as om
// retries it.
func skReadFile(name string) (data []byte, err error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, err = os.ReadFile(name)
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) || time.Now().After(deadline) {
			return data, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// program writes the shell script name.sh in the home, and returns the program that runs it
// with the arguments it is given: a copy of this test binary, name.exe, which runs it with
// Git for Windows' sh.
func (s *sk) program(name, script string) string {
	s.t.Helper()
	s.write(name+".sh", script)
	self, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		s.t.Fatal(err)
	}
	path := s.path(name + ".exe")
	if err := os.WriteFile(path, b, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return path
}

// In a copy of this test binary that program made, init runs the script beside
// it with sh. The arguments reach sh in a script of their own, since sh would
// expand the wildcards and braces of a command line's, and MSYS_NO_PATHCONV
// passes them on unconverted.
func init() {
	self, err := os.Executable()
	script := strings.TrimSuffix(self, ".exe") + ".sh"
	if _, missing := os.Stat(script); err != nil || missing != nil {
		return
	}
	run := "set --"
	for _, arg := range os.Args[1:] {
		run += " '" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	args := filepath.Join(filepath.Dir(script), fmt.Sprintf("args-%d.sh", os.Getpid()))
	err = os.WriteFile(args, []byte(run+"\n. '"+filepath.ToSlash(script)+"'\n"), 0o644)
	if err == nil {
		cmd := exec.Command("sh", filepath.ToSlash(args))
		cmd.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		err = cmd.Run()
		os.Remove(args)
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		os.Exit(exit.ExitCode())
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(127)
	}
	os.Exit(0)
}

// executable lists the file name of the folder dir in the home in the folder's .om-exec,
// where om on Windows keeps the exec bit Windows does not.
func (s *sk) executable(dir, name string) {
	s.write(dir+"/.om-exec", s.read(dir+"/.om-exec")+name+"\n")
}

// A skills.lock another program holds for a moment, as a daemon replacing it does, is read
// once it lets go, not taken as damaged.
func TestSkillsLockHeldAMoment(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	version := s.install(s.skill("src/pdf"))
	name, err := windows.UTF16PtrFromString(s.path(".openmachine/skills.lock"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(300 * time.Millisecond); windows.CloseHandle(held) }()
	if out := s.ok("", "list"); !strings.HasPrefix(out, "pdf  active  version "+version[:7]) {
		t.Errorf("list printed:\n%s", out)
	}
}

// A skill's links are directory junctions, which need no elevation.
func TestSkillsLinksAreJunctions(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	s.install(s.skill("src/pdf"))
	for _, name := range []string{".agents/skills/pdf", ".claude/skills/pdf"} {
		if info, err := os.Lstat(s.path(name)); err != nil || info.Mode().Type() != fs.ModeIrregular || s.link(name) != s.path(".openmachine/skills/personal/pdf") {
			t.Errorf("%s: %v, to %q; want a junction to the working copy", name, err, s.link(name))
		}
	}
}

// This test binary answers om skills too, in the home it is given.
func init() {
	om["skills"] = func(args []string) int {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return daemon.Skills("om", home, home, args, daemon.SkillsHost(), os.Stdin, os.Stdout, os.Stderr)
	}
}

// An installed om runs the git of the bash installed beside it, which sessions find first on
// PATH, not the git on its own PATH.
func TestSkillsRunTheBundledGit(t *testing.T) {
	t.Parallel()
	s := skHome(t)
	om := s.program("versions/1/connector/om", "")
	os.Remove(s.path("versions/1/connector/om.sh")) // with no script beside it, the copy answers as om
	s.program("versions/1/bash/ucrt64/bin/git", "echo \"$*\" >> "+filepath.ToSlash(s.path("git.log"))+"\n")
	cmd := exec.Command(om, "skills", "add", "https://git.example.com/team/skills.git")
	cmd.Env = append(os.Environ(), "USERPROFILE="+s.home, "HOME="+s.home)
	out, _ := cmd.CombinedOutput()
	if log, _ := os.ReadFile(s.path("git.log")); !strings.Contains(string(log), "init") {
		t.Errorf("om skills add ran no git of its bash; it printed:\n%s", out)
	}
}
