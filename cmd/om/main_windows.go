package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// On Windows om pty-host holds a terminal's pseudo console for the daemon, and
// om screen reads and drives the desktop for agents.
func init() {
	platform = func(args []string) (int, bool) {
		switch {
		case len(args) > 0 && args[0] == "pty-host":
			return daemon.PtyHost(args[1:]), true
		case len(args) > 0 && args[0] == "screen":
			return daemon.Screen(args[1:], os.Stdout, os.Stderr), true
		}
		return 0, false
	}
	platformUsage = "\n       om screen status|windows|shot [ID]|press ID TEXT|click ID X Y|key ID KEY...|type ID TEXT"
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
