//go:build !windows

package daemon

import (
	"os"
	"testing"
)

// clientFolder names the folder of a session's client: a name Git's configuration must quote and escape.
const clientFolder = `o"m\x`

// unreadable makes the file at path unreadable to this user.
func unreadable(t *testing.T, path string) { os.Chmod(path, 0) }

// unwritable makes the folder dir unwritable to this user for the rest of the test.
func unwritable(t *testing.T, dir string) {
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
}
