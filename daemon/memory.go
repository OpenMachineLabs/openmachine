package daemon

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// Memory is om memory: what an agent tried and learned on this computer, kept as files
// the person owns under home's .openmachine/memory. self is how om was started. It opens no
// connection and never asks the running daemon.
func Memory(self, home string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return memory.Main(self, home, args, stdin, stdout, stderr)
}

// AccountHome is the home the user database names for the user om runs as. It is never
// $HOME, which a Read only or Workspace session sets to its sandbox home: there om memory
// reads the person's store, and cannot write it.
func AccountHome() (string, error) {
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err == nil && !filepath.IsAbs(u.HomeDir) {
		err = fmt.Errorf("its home %q is not an absolute path", u.HomeDir)
	}
	if err != nil {
		return "", fmt.Errorf("cannot find this user's home in the user database: %v", err)
	}
	return u.HomeDir, nil
}
