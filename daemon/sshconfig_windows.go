package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"

	"github.com/OpenMachineLabs/openmachine/connector"
)

// sshPath is how ssh_config names path, a file of the daemon's state under
// home: from ~ and with /, which Windows' OpenSSH and Git Bash's ssh both
// read.
func sshPath(home, path string) string {
	if rel, err := filepath.Rel(home, path); err == nil && !strings.HasPrefix(rel, "..") {
		path = "~/" + rel
	}
	return filepath.ToSlash(path)
}

// proxyQuote quotes a path for Windows' OpenSSH, which starts ProxyCommand
// itself, with /.
func proxyQuote(s string) string { return `"` + filepath.ToSlash(s) + `"` }

// ownedByUser reports whether no other account can change path.
func ownedByUser(path string, _ os.FileInfo) bool { return connector.CheckPrivate(path) == nil }

// RemoveInclude removes the line Include added to ~/.ssh/config under home
// for the daemon's state in dir.
func RemoveInclude(home, dir string) error {
	path := filepath.Join(home, ".ssh", "config")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	line := "Include \"" + sshPath(home, filepath.Join(dir, "ssh_config")) + "\"\n"
	if kept := bytes.Replace(b, []byte(line), nil, 1); len(kept) != len(b) {
		if err := state.Replace(filepath.Dir(path), "config", kept, 0o600); err != nil {
			return err
		}
	}
	return nil
}
