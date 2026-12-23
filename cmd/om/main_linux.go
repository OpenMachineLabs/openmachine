package main

import (
	"os"
	"slices"

	"github.com/OpenMachineLabs/openmachine/headless"
)

// On Linux every command but the ones all platforms share is the headless product's.
func init() {
	platform = func(args []string) (int, bool) {
		if len(args) > 0 && slices.Contains([]string{"daemon", "proxy", "git-credential", "github", "memory", "skills", "communication"}, args[0]) {
			return 0, false
		}
		return headless.Main(args, os.Stdout, os.Stderr), true
	}
}
