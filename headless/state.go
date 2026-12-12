// Package headless is om, the Linux and Windows product: what the Desktop app
// is to macOS. It installs Core and the Connector, keeps the om daemon
// running, holds the connection intent and drives sign-in and updates, only
// through the owners Desktop calls: Core's manage, the Connector's own
// commands, and the daemon's socket. On Windows the installer places Core and
// the Connector, and om installs the rest.
package headless

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// What om reads of the machine it runs on; tests replace them.
var (
	// Executable is this om's path.
	Executable = os.Executable
	// Input is om's standard input, where the daemon gives a move's secret.
	Input io.Reader = os.Stdin
)

// record is headless.json in the daemon's state.
type record struct {
	Format     int                  `json:"format"`
	Release    release              `json:"release"`              // the installed release and the pointer updates follow
	Core       coreEntry            `json:"core"`                 // Core's bound management entry
	Service    string               `json:"service,omitempty"`    // system, user or shell
	Daemon     []string             `json:"daemon,omitempty"`     // the daemon om started last
	AutoUpdate bool                 `json:"auto_update"`          // the daemon asks for updates
	Operations map[string]operation `json:"operations,omitempty"` // each owner's unfinished operation
	Login      string               `json:"login,omitempty"`      // on Windows, the login name the daemon's SSH server accepts
}

type release struct {
	Version   string `json:"version"`          // empty until the first install completes
	Channel   string `json:"channel"`          // stable or staging
	Downloads string `json:"downloads"`        // where releases are published
	Server    string `json:"server,omitempty"` // on Windows, the Cloud the Connector was configured for
}

// coreEntry is the entry of Core's manage status: the pinned interpreter runs path.
type coreEntry struct {
	Python       string `json:"python"`
	Path         string `json:"path"`
	Config       string `json:"config"`
	State        string `json:"state"`
	AccessPython string `json:"access_python"` // the selected installation's interpreter, which the daemon runs
}

// operation is an effect on Core or the Connector, recorded before it is sent.
type operation struct {
	ID     string            `json:"id"`
	Action string            `json:"action"`
	Input  map[string]string `json:"input,omitempty"` // what reading it back or continuing it needs
}

// machine is this installation, for one om command.
type machine struct {
	home     string
	account  string // the home of the user's account, which systemd's managers use
	user     string
	uid      int
	state    string // the daemon's state directory
	bundle   string // the Connector bundle this om runs from
	rec      record
	lock     *os.File
	out, err io.Writer
}

// failure is a command's one line on stderr, which says what to do next: after
// "om: ", or whole.
type failure struct {
	line  string
	whole bool
}

func (f *failure) Error() string { return f.line }

func fail(format string, args ...any) error { return &failure{line: fmt.Sprintf(format, args...)} }

// load reads headless.json; a machine without one updates itself once installed.
func (m *machine) load() error {
	m.rec = record{Format: 1, AutoUpdate: true}
	b, err := os.ReadFile(m.path("headless.json"))
	if err == nil {
		err = json.Unmarshal(b, &m.rec)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail("%s is unreadable (%v). Run the install command again.", m.path("headless.json"), err)
	}
	if m.rec.Login != "" {
		m.user = m.rec.Login
	}
	return nil
}

func (m *machine) path(name string) string { return filepath.Join(m.state, name) }

// installed requires a completed install.
func (m *machine) installed() error {
	if m.rec.Release.Version == "" {
		return fail("Open Machine is not installed for %s. Run the install command.", m.user)
	}
	return nil
}

func (m *machine) save() error {
	b, err := json.MarshalIndent(m.rec, "", "  ")
	if err != nil {
		return err
	}
	return replace(m.path("headless.json"), append(b, '\n'), 0o600)
}

// begin records an operation before its effect is sent.
func (m *machine) begin(owner, action string, input map[string]string) (operation, error) {
	id := make([]byte, 16)
	rand.Read(id)
	op := operation{ID: hex.EncodeToString(id), Action: action, Input: input}
	if m.rec.Operations == nil {
		m.rec.Operations = map[string]operation{}
	}
	m.rec.Operations[owner] = op
	return op, m.save()
}

// end forgets an operation whose outcome its owner reported.
func (m *machine) end(owner string) error {
	delete(m.rec.Operations, owner)
	return m.save()
}
