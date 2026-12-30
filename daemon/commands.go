package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"golang.org/x/term"
)

// Memory is om memory: what an agent tried and learned on this computer, kept as files
// the person owns under home's .openmachine/memory. self is how om was started, and dir the
// folder it runs in, which decides the project, and now the time brief counts skill
// candidates at. Only a project export asks for the current local account view.
func Memory(self, home, dir string, args []string, now func() time.Time, stdin io.Reader, stdout, stderr io.Writer) int {
	tool, release := MemoryBy()
	// brief counts skill candidates against what om skill holds, which memory never reads itself.
	grown := func() memory.Grown { return skills.Grown(home, now()) }
	share := func() (memory.Sharer, error) {
		data, err := Ask(StateDir(home), "memory-share")
		var s memory.Sharer
		if err != nil || json.Unmarshal(data, &s) != nil || !identifier.MatchString(s.Device) || !slices.Contains(s.Own, s.Device) {
			return memory.Sharer{}, nil
		}
		// Keep the nickname with this device registration. Changing
		// accounts must never reuse the previous person's choice.
		device := &state.Store{Dir: filepath.Join(StateDir(home), "devices", s.Device)}
		if name, err := device.Read("memory-name", 512); err == nil {
			s.Name, s.Login = string(name), ""
		} else if !errors.Is(err, os.ErrNotExist) {
			return memory.Sharer{}, err
		}
		s.Remember = func(name string) error { return device.Write("memory-name", []byte(name)) }
		return s, nil
	}
	var tty *memory.Terminal
	if len(args) > 0 && args[0] == "view" {
		tty = viewTerminal(skillSystem(home, SkillsSystem{Now: now}), stdin, stdout)
	}
	return memory.Main(self, home, dir, tool, release, args, stdin, stdout, stderr, tty, grown, share)
}

// MemoryBy names, in each file om memory writes, the agent tool that runs om and om's release.
// Tests replace it.
var MemoryBy = func() (tool, release string) {
	return Tool(os.Getppid(), os.Getenv, Process), state.Version()
}

// viewTerminal is the terminal the Memory and Skill views draw on, or nil when standard input or
// output is not one. On a Mac's own screen, not over SSH, it copies with pbcopy, and else in
// tmux with tmux, which keeps a program's own OSC 52 from the terminal but passes on its own.
func viewTerminal(sys skills.System, stdin io.Reader, stdout io.Writer) *memory.Terminal {
	in, _ := stdin.(*os.File)
	out, _ := stdout.(*os.File)
	if in == nil || out == nil || !terminal(in) || !terminal(out) {
		return nil
	}
	t := &memory.Terminal{
		Skills: sys.ViewSource,
		Raw:    func() (func(), error) { return rawMode(in) },
		Size:   func() (int, int, error) { return term.GetSize(int(out.Fd())) },
	}
	if runtime.GOOS == "darwin" && os.Getenv("SSH_CONNECTION") == "" {
		t.Copy = func(s string) error {
			cmd := exec.Command("/usr/bin/pbcopy")
			// pbcopy reads text in its locale's encoding, which a terminal may leave unset.
			cmd.Env = []string{"LC_CTYPE=UTF-8"}
			return feed(cmd, s)
		}
	} else if os.Getenv("TMUX") != "" {
		t.Copy = func(s string) error { return feed(exec.Command("tmux", "load-buffer", "-w", "-"), s) }
	}
	return t
}

// feed runs cmd with s on its standard input, and when it fails, says why in its own words.
func feed(cmd *exec.Cmd, s string) error {
	cmd.Stdin = strings.NewReader(s)
	out, err := cmd.CombinedOutput()
	if msg := strings.TrimSpace(string(out)); err != nil && msg != "" {
		return errors.New(msg)
	}
	return err
}

// rawMode has the terminal f pass each key as it is typed, with no echo, line editing or
// signals, and returns what sets it back.
func rawMode(f *os.File) (func(), error) {
	saved, err := term.MakeRaw(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	return func() { term.Restore(int(f.Fd()), saved) }, nil
}

// AccountHome is the home the user database names for the user om runs as, on Windows the
// profile folder of its account. It is never $HOME, which a Read only or Workspace session
// sets to its sandbox home: there om memory reads the person's store, and cannot write it.
func AccountHome() (string, error) {
	var u *user.User
	var err error
	if runtime.GOOS == "windows" {
		u, err = user.Current() // from om's token: Windows has no uid
	} else {
		u, err = user.LookupId(strconv.Itoa(os.Getuid()))
	}
	if err == nil && !filepath.IsAbs(u.HomeDir) {
		err = fmt.Errorf("its home %q is not an absolute path", u.HomeDir)
	}
	if err != nil {
		return "", fmt.Errorf("cannot find this user's home in the user database: %v", err)
	}
	return u.HomeDir, nil
}

// terminal reports whether w is a terminal, where a person reads the command's output; an AI
// agent's output is not.
func terminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// Skills is om skill: Agent Skills added once on this computer, checked, kept by version
// under home's .openmachine/skills and linked into the folders coding agents read. self is
// how om was started, and dir the folder it runs in, where a draft of a skill grown from
// memory is counted; host is the computer it runs on. Only share asks the running
// daemon, and none reaches another machine.
func Skills(self, home, dir string, args []string, host SkillsSystem, stdin io.Reader, stdout, stderr io.Writer) int {
	sys := skillSystem(home, host)
	sys.Terminal = host.Terminal(stdin, stdout)
	if len(args) > 0 && args[0] == "view" {
		sys.View = viewTerminal(sys, stdin, stdout)
	}
	return skills.Main(self, home, dir, args, sys, stdin, stdout, stderr)
}

func skillSystem(home string, host SkillsSystem) skills.System {
	sys := host.system()
	// A yes on this machine is recorded with its device ID, once it has one.
	var names nameFile
	if data, err := os.ReadFile(filepath.Join(StateDir(home), "names.json")); err == nil && json.Unmarshal(data, &names) == nil {
		sys.Device, sys.Name = names.DeviceID, names.Name
	}
	sys.Share = func(r skills.ShareRequest) (reply skills.ShareReply, err error) {
		line, err := json.Marshal(r)
		if err != nil {
			return reply, err
		}
		data, err := ask(StateDir(home), "skill-share "+string(line), shareWait)
		if err != nil {
			return reply, err
		}
		err = json.Unmarshal(data, &reply)
		return reply, err
	}
	return sys
}

// A SkillsSystem is what om skill takes from the computer it runs on.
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

func (h SkillsSystem) system() skills.System {
	return skills.System{Git: h.Git, XcodeSelect: h.XcodeSelect, Transport: h.Transport, Now: h.Now, Env: h.Env}
}

// SkillsHost is this computer for om skill.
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

// tools are the agent tools om memory names in each file it writes: the name it writes, the
// tool's program, and the variables it sets on the commands it runs, any one of which is enough.
// A tool that copies another's variables comes before it; Zed, whose variable marks every Zed
// terminal, comes last. An editor is never a tool's program: a person types in its terminals too.
var tools = []struct {
	name, program string
	markers       []string
}{
	{"amp", "amp", []string{"AMP_CURRENT_THREAD_ID"}},
	{"claude-code", "claude", []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION"}},
	{"codex", "codex", []string{"CODEX_THREAD_ID", "CODEX_SANDBOX", "CODEX_CI"}},
	{"qwen-code", "qwen", []string{"QWEN_CODE"}},
	{"antigravity", "agy", []string{"ANTIGRAVITY_AGENT"}},
	{"gemini-cli", "gemini", []string{"GEMINI_CLI"}},
	{"opencode", "opencode", []string{"OPENCODE", "OPENCODE_SESSION_ID"}},
	{"crush", "crush", []string{"CRUSH"}},
	{"auggie", "auggie", []string{"AUGMENT_AGENT"}},
	{"kiro", "kiro-cli", []string{"KIRO_SESSION_ID"}},
	{"factory-droid", "droid", nil},
	{"aider", "aider", nil},
	{"cursor", "cursor-agent", []string{"CURSOR_AGENT"}},
	{"goose", "goose", []string{"GOOSE_TERMINAL"}},
	{"github-copilot", "copilot", []string{"COPILOT_CLI", "COPILOT_AGENT_SESSION_ID", "COPILOT_AGENT"}},
	{"pi", "pi", []string{"PI_CODING_AGENT"}},
	{"pi", "pi-rpc", nil},
	{"zed", "", []string{"ZED_TERM"}},
}

var toolSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Tool names the agent tool that runs the process pid: the nearest of it and up to 15 of its
// ancestors whose name, or the base name of its first or second argument, is a tool's program;
// else the first tool with a variable set; else what AI_AGENT starts with; else "unknown". It
// reads only the variables it names, and keeps none of their values.
func Tool(pid int, getenv func(string) string, process func(pid int) (parent int, name string, args []string)) string {
	for i := 0; i < 16 && pid > 1; i++ {
		parent, name, args := process(pid)
		names := programs(name, args)
		for _, t := range tools {
			if t.program != "" && slices.Contains(names, t.program) {
				return t.name
			}
		}
		pid = parent
	}
	for _, t := range tools {
		if slices.ContainsFunc(t.markers, func(v string) bool { return getenv(v) != "" && getenv(v) != "0" && getenv(v) != "false" }) {
			return t.name
		}
	}
	agent := getenv("AI_AGENT")
	if strings.HasPrefix(agent, "github_copilot") {
		return "github-copilot"
	}
	if name, _, _ := strings.Cut(agent, "_"); toolSlug.MatchString(name) {
		return name
	}
	return "unknown"
}
