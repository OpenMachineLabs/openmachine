package daemon

import (
	"io"
	"os"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/skills"
)

// Skills is om skills: the Agent Skills a person added on this computer, kept under home's
// .openmachine/skills and linked where agents read skills. self is how om was started. It
// never asks the running daemon, and connects only to the source a person names.
func Skills(self, home string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// A person can be asked only where both are a terminal; an agent's are not.
	in, _ := stdin.(*os.File)
	return skills.Main(self, home, args, stdin, stdout, stderr, in != nil && terminal(in) && terminal(stdout))
}
