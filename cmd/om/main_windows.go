package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/OpenMachineLabs/openmachine/headless"
)

// On Windows om pty-host holds a terminal's pseudo console for the daemon,
// and every command but the ones all platforms share is the headless
// product's.
func init() {
	daemon.Offered = headless.Offered
	platform = func(args []string) (int, bool) {
		if len(args) > 0 && args[0] == "pty-host" {
			return daemon.PtyHost(args[1:]), true
		}
		if len(args) > 0 && slices.Contains([]string{"daemon", "proxy", "git-credential", "github", "memory", "skills"}, args[0]) {
			return 0, false
		}
		return headless.Main(args, os.Stdout, os.Stderr), true
	}
}

// self is the om.exe on PATH, which the commands om memory and om skills print, memory sync
// and om memory setup name, whichever om runs.
func self() string {
	om, err := daemon.RootOM()
	if err != nil {
		fmt.Fprintln(os.Stderr, "om:", err)
		os.Exit(1)
	}
	return filepath.ToSlash(om)
}
