package daemon

import (
	"os/exec"
	"regexp"
	"strconv"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// pluggedSleep is the active scheme's plugged-in sleep timeout, in seconds.
func pluggedSleep(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("powercfg", "/q", "SCHEME_CURRENT", "SUB_SLEEP", "STANDBYIDLE").Output()
	m := regexp.MustCompile(`AC Power Setting Index: 0x([0-9a-f]+)`).FindSubmatch(out)
	if err != nil || m == nil {
		t.Fatalf("powercfg: %v\n%s", err, out)
	}
	n, _ := strconv.ParseInt(string(m[1]), 16, 64)
	return int(n)
}

func setPluggedSleep(t *testing.T, seconds int) {
	t.Helper()
	for _, args := range [][]string{{"/setacvalueindex", "SCHEME_CURRENT", "SUB_SLEEP", "STANDBYIDLE", strconv.Itoa(seconds)}, {"/setactive", "SCHEME_CURRENT"}} {
		if out, err := exec.Command("powercfg", args...).CombinedOutput(); err != nil {
			t.Fatalf("powercfg %s: %v\n%s", args[0], err, out)
		}
	}
}

// TestKeepOnline: on saves the plugged-in sleep timeout and sets it to Never,
// off restores it, and a policy that sets it leaves it alone. Someone's change
// while it is on, which the daemon watches for, is checked on a PC.
func TestKeepOnline(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("NOT RUN: the managed case writes a machine policy")
	}
	before := pluggedSleep(t)
	t.Cleanup(func() { setPluggedSleep(t, before) })
	setPluggedSleep(t, 1800)
	dir := t.TempDir()

	line, err := daemon.SetKeepOnline(dir, true)
	if err != nil || line != "This PC stays online while plugged in: its plugged-in sleep is now Never." || pluggedSleep(t) != 0 {
		t.Fatalf("on: %q, %v, sleep %d", line, err, pluggedSleep(t))
	}
	line, err = daemon.SetKeepOnline(dir, false)
	if err != nil || line != "Plugged-in sleep is back to 30 minutes." || pluggedSleep(t) != 1800 {
		t.Fatalf("off: %q, %v, sleep %d", line, err, pluggedSleep(t))
	}

	const policy = `SOFTWARE\Policies\Microsoft\Power\PowerSettings\29F6C1DB-86DA-48C5-9FDB-F2B67B1F44DA`
	if _, err := registry.OpenKey(registry.LOCAL_MACHINE, policy, registry.QUERY_VALUE); err == nil {
		t.Fatal("this PC has a sleep policy of its own")
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, policy, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.DeleteKey(registry.LOCAL_MACHINE, policy) })
	k.SetDWordValue("ACSettingIndex", 600)
	k.Close()
	_, err = daemon.SetKeepOnline(dir, true)
	if want := "This PC's sleep settings are managed by its organization, so Open Machine cannot keep it online."; err == nil || err.Error() != want || pluggedSleep(t) != 1800 {
		t.Fatalf("managed: %v, sleep %d", err, pluggedSleep(t))
	}
}
