package headless

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// AdminProtection reports whether Windows' Administrator protection is on,
// under which every elevation runs as another account. Tests replace it.
var AdminProtection = func() bool {
	v, err := registryInt(`SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, "TypeOfAdminApprovalMode")
	return err == nil && v == 2
}

// adminLine refuses to work under Administrator protection.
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

// notRunning is the status line while the daemon does not answer; elevated,
// the task's line in notes says why.
func (m *machine) notRunning() string {
	switch {
	case elevated():
		return "Not running. Run: om up"
	case AdminProtection():
		return adminLine
	}
	return "om is not running. Sign out of Windows and in again, or run om up in an administrator terminal."
}

// addSettings makes local controls available before the daemon has a device.
func (m *machine) addSettings(reply map[string]any, pending string) {
	reply["pending_sign_in"] = pending
	daemon.WindowsSettings(m.state, reply)
	if server, err := url.Parse(m.rec.Release.Server); err == nil && server.Scheme == "https" && server.User == nil && server.Host != "" {
		reply["origin"] = "https://" + server.Host
	}
}

// notes adds the screen, blocked files and machine settings to om status.
func (m *machine) notes() []string {
	var notes []string
	if line := sacLine(daemon.SmartAppControl()); line != "" {
		notes = append(notes, line)
	}
	if screen, err := daemon.ScreenStatus(); err == nil {
		notes = append(notes, screen)
	} else {
		notes = append(notes, "Windows could not read the screen state: "+err.Error())
	}
	var status struct {
		ProxyDirect string `json:"proxy_direct"`
		Blocked     string
	}
	if b, err := m.ask("status"); err == nil && json.Unmarshal(b, &status) == nil {
		if status.Blocked != "" {
			notes = append(notes, status.Blocked)
		}
		if status.ProxyDirect != "" {
			notes = append(notes, "Your proxy "+status.ProxyDirect+" refuses connections, so Open Machine connects directly; agents' sessions still use it.")
		}
	}
	if line := daemon.KeepOnlineChanged(m.state); line != "" {
		notes = append(notes, line)
	}
	if line := UpdateFailure(m.state, m.rec.Release.Version); line != "" {
		notes = append(notes, line)
	}
	if elevated() {
		if state := taskState(); state != "" {
			notes = append(notes, "Open Machine's scheduled task is "+state+"; run om up in an administrator terminal.")
		}
	}
	return notes
}

// sacLine is the line for Smart App Control's state, "" when it is off.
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
func (m *machine) signIn(link string) error {
	fmt.Fprintf(m.out, "Open this link in a browser to connect this machine:\n  %s\n", link)
	if !elevated() {
		verb, _ := windows.UTF16PtrFromString("open")
		target, err := windows.UTF16PtrFromString(link)
		if err != nil || windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL) != nil {
			return fail("Windows couldn’t open the browser. Check your default browser and try again.")
		}
	}
	return nil
}
