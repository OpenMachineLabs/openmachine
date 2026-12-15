//go:build !windows

package daemon

import (
	"context"
	"os"
	"path/filepath"
)

// hookOM is the om that memory setup writes into agents' hooks: the link on PATH that
// om's install makes.
func hookOM(home string) string {
	if os.Getuid() == 0 {
		return "/usr/local/bin/om"
	}
	return filepath.Join(home, ".local", "bin", "om")
}

// omClient is the om other programs run: this one.
func omClient() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	return exe, err
}

// Only Windows adds account proxy settings to a session.
var sessionProxy func([]string) ([]string, string)

// addStatus adds nothing to the status line's reply off Windows.
func (d *daemon) addStatus(map[string]any) {}

// answer answers no other request off Windows.
func (d *daemon) answer(string) []byte { return nil }

// watchMachine watches nothing off Windows.
func (d *daemon) watchMachine(context.Context) {}
