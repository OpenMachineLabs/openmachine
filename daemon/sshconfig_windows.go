package daemon

import (
	"os"
	"path/filepath"
	"strings"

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
