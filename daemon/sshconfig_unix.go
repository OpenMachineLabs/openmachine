//go:build !windows

package daemon

import (
	"os"
	"syscall"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/launch"
)

// sshPath is how ssh_config names path, a file of the daemon's state under
// home: absolute, since Include resolves ~ by HOME.
func sshPath(_, path string) string { return path }

// proxyQuote quotes a word for the shell OpenSSH runs ProxyCommand with.
func proxyQuote(s string) string { return launch.Quote(s) }

// ownedByUser reports whether this user owns the file path, which fi describes.
func ownedByUser(_ string, fi os.FileInfo) bool {
	return fi.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid())
}
