package daemon

import "path/filepath"

// includeLine is the line Include puts in ~/.ssh/config: from ~ and with /, which Windows' OpenSSH reads.
func includeLine(string) string { return "Include \"~/.local/state/openmachine-om/ssh_config\"\n" }

// proxyState is how a ProxyCommand names the daemon's state, which Windows' OpenSSH starts itself.
func proxyState(state string) string { return `"` + filepath.ToSlash(state) + `"` }
