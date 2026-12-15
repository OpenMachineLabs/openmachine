package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"
)

// Core runs Core's access launcher, the one boundary through which Code work
// starts: Go checks Cloud authority, and Core checks
// paths and confines the command.
type Core struct {
	Python string   // Core's interpreter
	Args   []string // optional --config and --state-dir for Core
	Home   string   // HOME for Core, so its control paths cover this daemon's state
	Login  string   // on Windows, the login name sessions run as
	Bash   string   // on Windows, the bundled bash's folder
}

// coreRequest is one channel's launch request, Core access protocol 4.
type coreRequest struct {
	Protocol    int               `json:"protocol"`
	Connection  string            `json:"connection"` // SSH_CONNECTION: the client's and the server's address and port
	User        string            `json:"user"`
	Lifetime    string            `json:"lifetime"`
	Policy      string            `json:"policy"`
	Folders     []string          `json:"folders,omitempty"` // exactly for workspace
	Home        string            `json:"home,omitempty"`    // the source's, whose sandbox home a restricted session then uses
	Team        bool              `json:"team,omitempty"`    // on a team's machine, where every sandbox home links the skills; only to a launcher that lists team
	Kind        string            `json:"kind"`              // shell, exec or sftp
	Command     *string           `json:"command,omitempty"`
	Terminal    *coreTerminal     `json:"terminal,omitempty"`
	Environment map[string]string `json:"environment"`
	GitHub      *coreGitHub       `json:"github,omitempty"` // only to a launcher that lists github
	HuggingFace *coreHuggingFace  `json:"huggingface,omitempty"`
}

// coreHuggingFace is a session's Hugging Face environment, which points its tools at the broker.
type coreHuggingFace struct {
	Environment map[string]string `json:"environment"`
}

// coreGitHub is a session's Git routing: the broker's environment, and
// the om client the session runs as its credential helper and om github.
type coreGitHub struct {
	Environment map[string]string `json:"environment"`
	Client      string            `json:"client"`
}

type coreTerminal struct {
	Term string `json:"term"`
}

// coreDenied is a launch Core refused. Effect is known_no_effect or
// effect_unknown; a lost reply is effect_unknown too.
type coreDenied struct{ Code, Message, Effect string }

func (e *coreDenied) Error() string {
	if e.Effect == "known_no_effect" {
		return e.Message + " (" + e.Code + "; nothing ran)"
	}
	return e.Message + " (" + e.Code + "; it may have run)"
}

const launchTimeout = 30 * time.Second // Core's own launch steps are bounded by about 15 s

func (c Core) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.Python, c.argv(args...)[1:]...)
	c.prepare(cmd)
	return cmd
}

// argv is Core's access launcher with args.
func (c Core) argv(args ...string) []string {
	return slices.Concat([]string{c.Python}, coreFlags, c.Args, args)
}

// coreCapabilities is what Core's access launcher says it supports.
type coreCapabilities struct {
	Protocol    int               `json:"protocol"`
	GitHub      string            `json:"github"`        // include: it takes a session's Git routing to a TLS broker as a file in GitHubRouting
	Client      string            `json:"github_client"` // its own copy of om, which restricted sessions run
	HuggingFace string            `json:"huggingface"`   // include: it takes a session's Hugging Face environment
	Team        string            `json:"team"`          // include: it takes whether this is a team's machine
	Version     string            `json:"version"`       // Core's version
	Policies    map[string]string `json:"policies"`      // each mode: available, or why Core cannot enforce it
}

// errCoreProtocol is a Core that answered in another access protocol.
var errCoreProtocol = errors.New("native: Core speaks another access protocol; update Open Machine")

// capabilities asks Core's access launcher what it supports; an error means it
// runs no session for this daemon. A Core of another access protocol is one:
// its answer comes back with errCoreProtocol.
func (c Core) capabilities(ctx context.Context) (coreCapabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := c.command(ctx, "capabilities")
	cmd.WaitDelay = time.Second // a child holding the output pipe cannot stall shutdown
	out, err := cmd.Output()
	var caps coreCapabilities
	if err == nil {
		err = json.Unmarshal(out, &caps)
	}
	if err == nil && caps.Protocol != 4 {
		err = errCoreProtocol
	}
	if err == nil && caps.Client != "" && !filepath.IsAbs(caps.Client) {
		err = errors.New("native: Core named a relative github_client")
	}
	return caps, err
}

const (
	foldersTimeout = 120 * time.Second // covers a macOS privacy prompt the check may raise
	maxFolders     = 64 << 10
)

// Folders runs Core's Workspace folder check in its
// own Core process, with request on its stdin, for at most 120 seconds, and
// returns the JSON object Core writes: the canonical folders or Core's
// refusal. Anything else, such as more than 64 KiB or a failed launcher, is an
// error.
func (c Core) Folders(request []byte) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), foldersTimeout)
	defer cancel()
	cmd := c.command(ctx, "folders")
	cmd.Stdin = bytes.NewReader(request)
	out := &bounded{max: maxFolders}
	cmd.Stdout = out
	group(cmd) // ending it ends what it started too
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	if b := bytes.TrimSpace(out.buf.Bytes()); len(b) > 0 && b[0] == '{' && json.Valid(b) {
		return b, nil
	}
	return nil, errors.New("native: Core's folder check answered no JSON object")
}

// bounded is a buffer that fails a write past max bytes. It has no ReadFrom,
// so io.Copy writes through Write.
type bounded struct {
	buf bytes.Buffer
	max int
}

func (b *bounded) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		return 0, errors.New("native: Core's answer is too large")
	}
	return b.buf.Write(p)
}

// admit sends r on control, Core's control channel, and returns the PID Core
// reports, once Core admitted it, or why nothing ran, or that it may be
// running. launcher is Core's process, or what started it, which admit waits
// for unless Core admitted r.
func admit(control *os.File, r coreRequest, launcher *exec.Cmd) (int, error) {
	b, _ := json.Marshal(r)
	if err := control.SetDeadline(time.Now().Add(launchTimeout)); err != nil {
		go launcher.Wait() // closing control ends the launcher before any request reached it
		return 0, err
	}
	var reply struct {
		Status string     `json:"status"`
		PID    int        `json:"pid"` // the command's, on Windows
		Error  coreDenied `json:"error"`
	}
	_, err := control.Write(append(b, '\n'))
	if err == nil {
		var line []byte
		line, err = bufio.NewReaderSize(control, 4096).ReadSlice('\n')
		if err == nil {
			err = json.Unmarshal(line, &reply)
		}
	}
	switch {
	case err == nil && reply.Status == "admitted":
		return reply.PID, nil
	case err == nil && reply.Status == "denied" && reply.Error.Effect == "known_no_effect":
		launcher.Wait()
		return 0, &reply.Error
	}
	// The command may be running: it stays in its lifetime, never replayed or killed.
	go launcher.Wait()
	if err == nil && reply.Status == "denied" {
		return 0, &coreDenied{reply.Error.Code, reply.Error.Message, "effect_unknown"}
	}
	return 0, &coreDenied{"launch_unverified", "the launch was not acknowledged; the command may be running in its lifetime", "effect_unknown"}
}

// errLauncher is Core's access launcher that did not start.
var errLauncher = &coreDenied{"launcher_unavailable", "Core's access launcher could not start", "known_no_effect"}

// Folders is a Linux machine's own check of l's Workspace folders: nil, or the
// first refusal. That is Core's, or folder_changed for a folder whose path is
// not the kernel's, which admission refuses, or folders_unavailable when Core
// gave no answer. A Mac runs no check here: its
// folders are checked in the app before they are saved.
func (d *daemon) Folders(l Lease) *Refusal {
	if runtime.GOOS != "linux" || l.Target == nil {
		return nil
	}
	p, err := parsePolicy(l.Target.Policy)
	if err != nil || p.Mode != "workspace" {
		return nil
	}
	request, _ := json.Marshal(map[string]any{"folders": p.Folders})
	d.foldersMu.Lock()
	out, err := d.core.Folders(request)
	d.foldersMu.Unlock()
	var reply struct {
		Folders []string
		Error   *struct {
			Code  string
			Index *int
		}
	}
	if err == nil {
		err = json.Unmarshal(out, &reply)
	}
	switch e := reply.Error; {
	case err == nil && e != nil && policyState.MatchString(e.Code) && e.Index != nil && *e.Index >= 0 && *e.Index < len(p.Folders):
		return &Refusal{e.Code, *e.Index}
	case err == nil && e == nil && len(reply.Folders) == len(p.Folders):
		for i, folder := range p.Folders {
			if reply.Folders[i] != folder {
				return &Refusal{"folder_changed", i}
			}
		}
		return nil
	}
	return &Refusal{"folders_unavailable", 0}
}
