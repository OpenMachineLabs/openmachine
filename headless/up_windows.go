package headless

import (
	"encoding/json"
	"fmt"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// AdminProtection reports whether Windows' Administrator protection is on,
// under which every elevation runs as another account. Tests replace it.
var AdminProtection = func() bool {
	v, err := registryInt(`SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, "TypeOfAdminApprovalMode")
	return err == nil && v == 2
}

// adminLine is T5.
const adminLine = "Open Machine does not work with Administrator protection. Turn it off in Windows Security, then restart Windows."

// serve repairs the task when elevated, so that it runs om.
func (m *machine) serve() error {
	if !elevated() {
		return nil
	}
	return m.repairTask()
}

// revive does nothing: the task and its supervisor keep the daemon running.
func (m *machine) revive() error { return nil }

// running reports whether the daemon answers on its pipe.
func (m *machine) running() bool {
	_, err := m.ask("status")
	return err == nil
}

// notRunning is the status line while the daemon does not answer: T25, or
// T5 under Administrator protection, which an elevated om status leaves to T9.
func (m *machine) notRunning() string {
	switch {
	case elevated():
		return "Not running. Run: om up"
	case AdminProtection():
		return adminLine
	}
	return "om is not running. Sign out of Windows and in again, or run om up in an administrator terminal."
}

// notes are om status's lines after what it knows of the machine: Smart App
// Control (T15), a refusing proxy (T10), a changed sleep setting (T20), a
// failed update (T23) and, elevated, the task (T9).
func (m *machine) notes() []string {
	var notes []string
	if line := sacLine(daemon.SmartAppControl()); line != "" {
		notes = append(notes, line)
	}
	var status struct {
		ProxyDirect string `json:"proxy_direct"`
	}
	if b, err := m.ask("status"); err == nil && json.Unmarshal(b, &status) == nil && status.ProxyDirect != "" {
		notes = append(notes, "Your proxy "+status.ProxyDirect+" refuses connections, so Open Machine connects directly; agents' sessions still use it.")
	}
	if line := daemon.KeepOnlineChanged(m.state); line != "" {
		notes = append(notes, line)
	}
	if line := m.lastUpdate(); line != "" {
		notes = append(notes, line)
	}
	if elevated() {
		if state := taskState(); state != "" {
			notes = append(notes, "Open Machine's scheduled task is "+state+"; run om up in an administrator terminal.")
		}
	}
	return notes
}

// sacLine is T15 for Smart App Control's state, "" when it is off.
func sacLine(state int) string {
	switch state {
	case 1:
		return "Smart App Control is on, so Windows blocks unsigned programs and native modules, including ones built on this PC. Someone at this PC can turn it off in Windows Security; Open Machine never does."
	case 2:
		return "Smart App Control is evaluating this PC and may turn on, then block unsigned programs and native modules. Someone at this PC can turn it off in Windows Security; Open Machine never does."
	}
	return ""
}

// signIn opens the sign-in link in the account's browser when om is not
// elevated, and prints it.
func (m *machine) signIn(link string) {
	if !elevated() {
		verb, _ := windows.UTF16PtrFromString("open")
		target, err := windows.UTF16PtrFromString(link)
		if err == nil {
			windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
		}
	}
	fmt.Fprintf(m.out, "Open this link in a browser to connect this machine:\n  %s\n", link)
}
