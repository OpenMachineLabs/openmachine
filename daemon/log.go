package daemon

import (
	"bufio"
	"crypto/ed25519"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/access"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
	"tailscale.com/types/logger"
)

type (
	Log      = access.Log
	Record   = access.Record
	Visit    = access.Visit
	LogFrame = access.LogFrame
)

// OpenLog opens the signed activity queue for a device.
func OpenLog(dir, device string, key ed25519.PrivateKey) *Log {
	return access.OpenLog(dir, device, key)
}

var (
	appName = regexp.MustCompile(`^OM-APP ([A-Za-z0-9 .+_-]{1,40})\r?\n$`)
	// apps are the apps a source's processes name, each with the names that match it.
	apps = [][]string{
		{"Claude Code", "claude", "claude-code"},
		{"Codex", "codex"},
		{"Cursor", "Cursor", "Cursor Helper*", "cursor", "cursor-agent"},
		{"Windsurf", "Windsurf", "Windsurf Helper*", "windsurf"},
		{"Antigravity", "Antigravity", "Antigravity Helper*", "antigravity", "agy"},
		{"VS Code", "Code", "Code Helper*", "code", "code-insiders"},
		{"Zed", "Zed", "zed"},
		{"Gemini CLI", "gemini"},
		{"OpenCode", "opencode"},
		{"Aider", "aider"},
		{"Goose", "goose"},
		{"Amp", "amp"},
		{"Factory Droid", "droid"},
		{"GitHub Copilot", "copilot"},
		{"Pi", "pi", "pi-rpc"},
	}
)

// programs are the names of the program a process may run: the process's own, and the last
// path segment of its first and second arguments, as an interpreter's second is its script.
// pi, the usual account on a Raspberry Pi, names no program as the second, as in su pi:
// Pi names its own process, except on Windows, where npm's Pi shows as node.
func programs(name string, args []string) []string {
	names := []string{name}
	for i, arg := range args[:min(2, len(args))] {
		if base := filepath.Base(arg); i == 0 || base != "pi" {
			names = append(names, base)
		}
	}
	return names
}

// App names the app that ran the ssh whose process is pid: the nearest of up
// to 8 processes, from ssh's parent upward, whose name, or the last path
// segment of its first or second argument, matches an app; else Terminal.
// process returns a process's parent, name and arguments.
func App(pid int, process func(pid int) (parent int, name string, args []string)) string {
	pid, _, _ = process(pid)
	for i := 0; i < 8 && pid > 0; i++ {
		parent, name, args := process(pid)
		names := programs(name, args)
		for _, app := range apps {
			for _, match := range app[1:] {
				prefix, any := strings.CutSuffix(match, "*")
				if slices.ContainsFunc(names, func(n string) bool { return n == match || any && strings.HasPrefix(n, prefix) }) {
					return app[0]
				}
			}
		}
		pid = parent
	}
	return "Terminal"
}

// ReadApp reads the line a source's om proxy sends before SSH, OM-APP and
// the app's name, from a reader whose 64-byte buffer bounds it: the name, or
// "" for a line that is not one. A stream that starts otherwise is left unread.
func ReadApp(r *bufio.Reader) string {
	if head, _ := r.Peek(len("OM-APP ")); string(head) != "OM-APP " {
		return ""
	}
	line, _ := r.ReadSlice('\n')
	if m := appName.FindSubmatch(line); m != nil {
		return string(m[1])
	}
	return ""
}

// MaxDaemonLog bounds daemon.log; one earlier file, daemon.log.1, is kept. Tests shorten it.
var MaxDaemonLog int64 = 1 << 20

// LogDiscarded sends the daemon's log to daemon.log in its state directory dir
// when its standard error is closed or /dev/null, as launchd leaves a Mac's
// agent, so why it is not connected can be read. A supervisor that keeps the
// log, as systemd or om's shell kind does, keeps it alone.
func LogDiscarded(dir string) {
	if !state.StderrDiscarded() {
		return
	}
	log.SetOutput(&daemonLog{path: filepath.Join(dir, "daemon.log")})
}

// daemonLog appends to an owner-only file, opened once the state directory
// exists, and starts a new one past MaxDaemonLog. A write that fails is
// dropped: the log never stops the daemon.
type daemonLog struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

func (l *daemonLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil && !l.open() {
		return len(b), nil
	}
	if l.size > 0 && l.size+int64(len(b)) > MaxDaemonLog {
		l.f.Close()
		l.f = nil
		moved := fsys.Rename(l.path, l.path+".1") == nil
		if !l.open() {
			return len(b), nil
		}
		if !moved && state.Truncate(l.f, 0) == nil { // no earlier file can be kept: start over, within the bound
			l.size = 0
		}
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
	return len(b), nil
}

func (l *daemonLog) open() bool {
	f, err := state.OpenFile(l.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return false
	}
	l.f, l.size = f, fi.Size()
	return true
}

var (
	authKeyForm  = regexp.MustCompile(`\b(hskey|tskey)-[A-Za-z0-9_-]+`)
	urlQueryForm = regexp.MustCompile(`(https?://[^\s"'?]*)\?[^\s"']*`)
)

// RedactNetwork removes from a network log line what must not reach a log:
// what secret.Redact hides, the node's registration key, any other key of that form
// and URL queries; and writes home as ~, so a log can be shared.
func RedactNetwork(line, home, authKey string) string {
	if authKey != "" {
		line = strings.ReplaceAll(line, authKey, "[key]")
	}
	line = secret.Redact(line)
	line = authKeyForm.ReplaceAllString(line, "$1-[key]")
	line = urlQueryForm.ReplaceAllString(line, "$1?[query]")
	if home != "" && home != "/" {
		forms := []string{home + "/"}
		if len(home) > 3 && home[1] == ':' && home[2] == '\\' { // a Windows profile, also as Go and Git Bash write it
			slashed := strings.ReplaceAll(home, `\`, "/")
			forms = []string{home + `\`, slashed + "/", "/" + strings.ToLower(home[:1]) + slashed[2:] + "/"}
		}
		for _, form := range forms {
			line = strings.ReplaceAll(line, form, "~"+form[len(form)-1:])
		}
	}
	return line
}

// netLog is om's log of its network node: each line, redacted and prefixed
// network:. The most verbose lines are dropped, and each kind of line is
// rate-limited over the daemon's life, as Tailscale limits its own log, so a
// node that keeps failing to start logs its start once and cannot push om's
// own lines out of a bounded daemon.log.
type netLog struct {
	home string
	logf logger.Logf
	mu   sync.Mutex
	key  string // the registration key of the node starting, to redact
}

func newNetLog(home string) *netLog {
	n := &netLog{home: home}
	n.logf = logger.RateLimitedFn(n.print, 10*time.Minute, 3, 500)
	return n
}

func (n *netLog) print(format string, args ...any) {
	if strings.Contains(format, "[v2] ") {
		return
	}
	log.Print("network: " + n.redact(strings.TrimSpace(fmt.Sprintf(format, args...))))
}

func (n *netLog) redact(line string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return RedactNetwork(line, n.home, n.key)
}
