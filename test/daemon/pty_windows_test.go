package daemon

import (
	"os"
	"testing"
)

// terminalPair: Windows has no pseudo-terminal pair to hand a command, so its tests are Unix-only.
func terminalPair(t *testing.T) (master, slave *os.File) {
	t.Skip("a pseudo-terminal pair is Unix-only")
	return nil, nil
}
