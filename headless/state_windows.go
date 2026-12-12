package headless

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/OpenMachineLabs/openmachine/connector"
	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// Folder is where Open Machine is installed, %ProgramFiles%\OpenMachine.
// Tests replace it.
var Folder = func() string {
	om, _ := daemon.RootOM()
	return filepath.Dir(om)
}

// bundlePython is the Connector folder's interpreter.
const bundlePython = `python\python.exe`

// connectorFlags start the Connector's Python: -X utf8, because -I ignores
// PYTHONUTF8 and without it Python writes pipes in the system code page.
var connectorFlags = []string{"-I", "-X", "utf8", "-B"}

// unsafeLine refuses a path another account can change.
func unsafeLine(path string) error {
	return whole(path + " can be changed by other accounts, so om stopped. Download Open Machine from openmachine.app and run its installer to repair it.")
}

// open finds the installation of the account om runs as; load or take reads
// it. The Connector is the folder om runs from, through the root om.exe's link.
func open(stdout, stderr io.Writer) (*machine, error) {
	home, err := os.UserHomeDir()
	self, serr := Executable()
	if serr == nil {
		self, serr = filepath.EvalSymlinks(self)
	}
	if err != nil || serr != nil {
		return nil, fail("this account's profile or om's own path cannot be read.")
	}
	return &machine{home: home, state: daemon.StateDir(home), bundle: filepath.Dir(self), out: stdout, err: stderr}, nil
}

// take takes the installation for this command, since one changes it at a time, and reads it.
func (m *machine) take() error {
	if err := os.MkdirAll(m.state, 0o700); err != nil {
		return fail("%s cannot be created (%v).", m.state, err)
	}
	if connector.CheckPrivate(m.state) != nil {
		return unsafeLine(m.state)
	}
	f, err := os.OpenFile(m.path("headless.lock"), os.O_RDWR|os.O_CREATE|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		return fail("%s cannot be opened (%v).", m.path("headless.lock"), err)
	}
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return fail("another om command is running. Run this one again when it ends.")
	}
	m.lock = f
	return m.load()
}

// replace replaces path atomically with data, as the daemon writes its state.
func replace(path string, data []byte, _ os.FileMode) error { return daemon.WriteFile(path, data) }

// call runs one owner command with stdin, only the environment Python needs
// and the proxy om's own traffic takes, and a deadline, and returns its two
// outputs.
func (m *machine) call(limit time.Duration, stdin []byte, argv ...string) (stdout, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	for _, name := range []string{"SystemRoot", "USERPROFILE", "TEMP", "TMP"} {
		cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
	}
	server := m.rec.Release.Server
	if server == "" {
		server = defaultServer
	}
	if req, err := http.NewRequest("GET", server, nil); err == nil {
		if proxy, _ := daemon.OwnProxy(req); proxy != nil {
			cmd.Env = append(cmd.Env, "OPENMACHINE_PROXY="+proxy.String())
		}
	}
	cmd.Dir = m.home
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}

// ask sends the daemon one request on its pipe and returns its one-line reply.
func (m *machine) ask(request string) ([]byte, error) { return daemon.Ask(m.state, request) }

// elevated reports whether om runs elevated.
func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }
