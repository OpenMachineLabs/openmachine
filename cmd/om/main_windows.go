package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/OpenMachineLabs/openmachine/headless"
)

// The desktop and terminal host run here. Other Windows commands belong to headless.
func init() {
	daemon.Offered = headless.Offered
	daemon.UpdateFailure = func(state string) string { return headless.UpdateFailure(state, headless.Version) }
	platform = func(args []string) (int, bool) {
		if len(args) > 0 {
			switch args[0] {
			case "pty-host":
				return daemon.PtyHost(args[1:]), true
			case "screen":
				return daemon.Screen(args[1:], os.Stdout, os.Stderr), true
			case "daemon", "proxy", "git-credential", "github", "memory", "skills", "communication":
				return 0, false
			}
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
