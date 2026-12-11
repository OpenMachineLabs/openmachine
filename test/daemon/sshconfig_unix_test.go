//go:build !windows

package daemon

import "path/filepath"

// includeLine is the line Include puts in ~/.ssh/config for the daemon whose state is in state.
func includeLine(state string) string {
	return "Include \"" + filepath.Join(state, "ssh_config") + "\"\n"
}

// proxyState is how a ProxyCommand names the daemon's state.
func proxyState(state string) string { return "'" + state + "'" }
