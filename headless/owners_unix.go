//go:build !windows

package headless

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// bundlePython is the Connector bundle's interpreter.
const bundlePython = "python/bin/python3"

// connectorFlags start the Connector's Python.
var connectorFlags = []string{"-I", "-B"}

// call runs one owner command with stdin, nothing of om's environment but
// HOME, and a deadline, and returns its two outputs.
func (m *machine) call(limit time.Duration, stdin []byte, argv ...string) (stdout, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"HOME=" + m.home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.Bytes(), errOut.Bytes(), err
}

func (m *machine) coreConfig() string {
	return filepath.Join(m.home, ".config/openmachine/config.toml")
}

func (m *machine) coreState() string { return filepath.Join(m.home, ".local/state/openmachine") }

// manage runs one Core management action and returns Core's reply, whatever
// its status: through Core's bound entry, or, with payload, by that release
// payload's own interpreter, as a first install must.
func (m *machine) manage(payload string, args ...string) (map[string]any, error) {
	argv := []string{m.rec.Core.Python, "-I", m.rec.Core.Path, "--contract", "1"}
	if payload != "" {
		argv = []string{filepath.Join(payload, "python/bin/python3"), "-I", "-B", "-m", "openmachine_access.cli",
			"--config", m.coreConfig(), "--state-dir", m.coreState(), "manage", "--contract", "1"}
	}
	out, _, err := m.call(60*time.Second, nil, append(argv, args...)...)
	var reply map[string]any
	if json.Unmarshal(out, &reply) != nil || reply == nil {
		return nil, fmt.Errorf("Core gave no answer (%v)", err)
	}
	return reply, nil
}

// coreOperation sends a recorded Core install or update, which Core admits
// once per ID, and follows it to its end.
func (m *machine) coreOperation(payload string, op operation, resumed bool) error {
	args := []string{op.Action, "--operation-id", op.ID, "--payload", op.Input["payload"], "--sha256", op.Input["sha256"]}
	if op.Action == "update" {
		args = append(args, "--expected-selection-sha256", op.Input["selection"])
	}
	reply, err := m.manage(payload, args...)
	if err != nil {
		return err
	}
	if _, admitted := reply["operation"]; !admitted && reply["status"] != "rejected" {
		return fail("Core did not take this release (%s). Run the command again.", text(reply, "reason"))
	}
	return m.follow(payload, op, reply, resumed)
}

// follow reads a Core operation, whose last reply was reply, until it ends,
// continuing it where Core asks. A resumed one that Core ends as rejected is
// over; any other outcome but completed is an error.
func (m *machine) follow(payload string, op operation, reply map[string]any, resumed bool) error {
	for deadline := time.Now().Add(10 * time.Minute); ; time.Sleep(time.Second) {
		reason := text(reply, "operation", "reason")
		if reason == "" {
			reason = text(reply, "reason")
		}
		switch reply["status"] {
		case "completed":
			return m.end("core")
		case "rejected":
			if err := m.end("core"); err != nil || resumed {
				return err
			}
			return fail("Core refused this release (%s). Run the command again.", reason)
		case "continuation_required": // Core runs it on or ends it
			if _, err := m.manage(payload, "continue", "--operation-id", op.ID); err != nil {
				return err
			}
		case "accepted", "busy":
		default:
			return fail("Core could not be changed (%s). Run the command again.", reason)
		}
		if time.Now().After(deadline) {
			return fail("Core is still being installed. Run the command again in a few minutes.")
		}
		var err error
		if reply, err = m.manage(payload, "operation", "--operation-id", op.ID); err != nil {
			return err
		}
	}
}

// daemonPID returns the process that holds the daemon's lock, 0 when none
// does, or -1 when its holder wrote no process ID.
func (m *machine) daemonPID() int {
	f, err := os.Open(m.path("daemon.lock"))
	if err != nil {
		return 0
	}
	defer f.Close()
	if unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB) == nil {
		return 0 // released when f closes
	}
	// A daemon that has just taken the lock writes its process ID next.
	for attempt := 0; attempt < 20; attempt++ {
		b := make([]byte, 16)
		n, _ := f.ReadAt(b, 0)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n]))); err == nil && pid > 1 {
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	return -1
}

// ask sends the daemon one request on its socket and returns its one-line reply.
func (m *machine) ask(request string) ([]byte, error) {
	c, err := net.DialTimeout("unix", m.path("daemon.sock"), 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintln(c, request); err != nil {
		return nil, err
	}
	return bufio.NewReader(c).ReadBytes('\n')
}
