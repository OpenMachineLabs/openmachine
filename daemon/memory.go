package daemon

import (
	"io"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// Memory is om memory: what an agent tried and learned on this computer, kept as files
// the person owns under ~/.openmachine/memory. self is how om was started. It opens no
// connection and never asks the running daemon.
func Memory(self string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return memory.Main(self, args, stdin, stdout, stderr)
}
