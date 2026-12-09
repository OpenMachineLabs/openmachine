package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// On Windows om pty-host holds a terminal's pseudo console for the daemon.
func init() {
	platform = func(args []string) (int, bool) {
		if len(args) == 0 || args[0] != "pty-host" {
			return 0, false
		}
		return daemon.PtyHost(args[1:]), true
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
