package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

// Skills is om skills: Agent Skills added once on this computer, checked, kept by version
// under home's .openmachine/skills and linked into the folders coding agents read. self is
// how om was started, and dir the folder it runs in, where a draft of a skill grown from
// memory is counted; host is the computer it runs on. It never asks the running daemon, and
// reaches no other machine.
func Skills(self, home, dir string, args []string, host SkillsSystem, stdin io.Reader, stdout, stderr io.Writer) int {
	sys := skills.System{Git: host.Git, XcodeSelect: host.XcodeSelect, Transport: host.Transport, Now: host.Now,
		Terminal: host.Terminal(stdin, stdout), Env: host.Env}
	// A yes on this machine is recorded with its device ID, once it has one.
	var names nameFile
	if data, err := os.ReadFile(filepath.Join(StateDir(home), "names.json")); err == nil && json.Unmarshal(data, &names) == nil {
		sys.Device = names.DeviceID
	}
	return skills.Main(self, home, dir, args, sys, stdin, stdout, stderr)
}

// A SkillsSystem is what om skills takes from the computer it runs on.
type SkillsSystem struct {
	Git         string                                       // the git to run
	XcodeSelect string                                       // on a Mac, what says whether Git is installed
	Transport   http.RoundTripper                            // how a link is downloaded; nil is the default
	Now         func() time.Time                             // the time
	Terminal    func(stdin io.Reader, stdout io.Writer) bool // whether a person reads the output and answers
	// Public and Resolve replace, in tests, the daemon's rule for a public address and its
	// resolver; Env is what tests set over this process's environment for Git, such as HOME.
	Public  func(netip.Addr) bool
	Resolve func(host string) ([]netip.Addr, error)
	Env     []string
}

// SkillsHost is this computer for om skills.
func SkillsHost() SkillsSystem {
	host := SkillsSystem{Git: "git", Now: time.Now, Terminal: func(stdin io.Reader, stdout io.Writer) bool {
		in, _ := stdin.(*os.File)
		return in != nil && terminal(in) && terminal(stdout)
	}}
	switch runtime.GOOS {
	case "darwin":
		// macOS answers /usr/bin/git with a window that offers to install it, unless xcode-select finds the tools.
		host.Git, host.XcodeSelect = "/usr/bin/git", "/usr/bin/xcode-select"
	case "windows":
		// The git of the bash installed beside om, versions\<version>\bash, which sessions find first on PATH.
		// An om that is not installed, as in tests, runs the git on PATH.
		if exe, err := os.Executable(); err == nil {
			if exe, err = filepath.EvalSymlinks(exe); err == nil {
				git := filepath.Join(filepath.Dir(filepath.Dir(exe)), `bash\ucrt64\bin\git.exe`)
				if _, err := os.Stat(git); err == nil {
					host.Git = git
				}
			}
		}
	}
	return host
}
