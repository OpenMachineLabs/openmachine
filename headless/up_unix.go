//go:build !windows

package headless

import "fmt"

// coreVersion is the installed Core's version, "" when Core does not answer.
func (m *machine) coreVersion() string {
	reply, err := m.manage("", "status")
	if err != nil {
		return ""
	}
	return text(reply, "product_version")
}

// revive starts the daemon of the shell kind, which has no supervisor, when it
// is not running.
func (m *machine) revive() error {
	if m.rec.Service == "shell" && m.daemonPID() == 0 {
		if err := m.start(); err != nil {
			return fail("the daemon could not be started (%v). Run: om up", err)
		}
	}
	return nil
}

// running reports whether a daemon holds its lock.
func (m *machine) running() bool { return m.daemonPID() != 0 }

func (m *machine) notRunning() string { return "Not running. Run: om up" }

// notes are om status's lines after what it knows of the machine: none on Linux.
func (m *machine) notes() []string { return nil }

// signIn prints the sign-in link.
func (m *machine) signIn(link string) error {
	fmt.Fprintf(m.out, "Open this link in a browser to connect this machine:\n  %s\n", link)
	return nil
}

func (m *machine) addSettings(map[string]any, string) {}
