package daemon

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// sleep is the active scheme's sleep timeout plugged in (AC, 0) or on battery (DC, 1), in seconds:
// the last two values powercfg prints, in that order, whatever Windows' language.
func sleep(t *testing.T, power int) int {
	t.Helper()
	out, err := exec.Command("powercfg", "/q", "SCHEME_CURRENT", "SUB_SLEEP", "STANDBYIDLE").Output()
	m := regexp.MustCompile(`: 0x([0-9a-f]{8})\s`).FindAllSubmatch(out, -1)
	if err != nil || len(m) < 2 {
		t.Fatalf("powercfg: %v\n%s", err, out)
	}
	n, _ := strconv.ParseInt(string(m[len(m)-2+power][1]), 16, 64)
	return int(n)
}

func pluggedSleep(t *testing.T) int { return sleep(t, 0) }
func batterySleep(t *testing.T) int { return sleep(t, 1) }

func setPluggedSleep(t *testing.T, seconds int) { setSleep(t, "/setacvalueindex", seconds) }
func setBatterySleep(t *testing.T, seconds int) { setSleep(t, "/setdcvalueindex", seconds) }

func setSleep(t *testing.T, command string, seconds int) {
	t.Helper()
	for _, args := range [][]string{{command, "SCHEME_CURRENT", "SUB_SLEEP", "STANDBYIDLE", strconv.Itoa(seconds)}, {"/setactive", "SCHEME_CURRENT"}} {
		if out, err := exec.Command("powercfg", args...).CombinedOutput(); err != nil {
			t.Fatalf("powercfg %s: %v\n%s", args[0], err, out)
		}
	}
}

// TestKeepOnline: on saves the plugged-in sleep timeout and sets it to Never,
// off restores it, and a policy that sets it leaves it alone.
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

	t.Run("managed before enabling", func(t *testing.T) {
		manageSleep(t)
		_, err = daemon.SetKeepOnline(dir, true)
		if want := "This PC's sleep settings are managed by its organization, so Open Machine cannot keep it online."; err == nil || err.Error() != want || pluggedSleep(t) != 1800 {
			t.Fatalf("managed: %v, sleep %d", err, pluggedSleep(t))
		}
	})

	// A policy imposed after turning it on must not lose the timeout to restore.
	if _, err := daemon.SetKeepOnline(dir, true); err != nil {
		t.Fatal(err)
	}
	t.Run("managed", func(t *testing.T) {
		manageSleep(t)
		if _, err := daemon.SetKeepOnline(dir, false); err == nil || pluggedSleep(t) != 0 {
			t.Fatalf("managed off: %v, sleep %d", err, pluggedSleep(t))
		}
	})
	if _, err := daemon.SetKeepOnline(dir, false); err != nil || pluggedSleep(t) != 1800 {
		t.Fatalf("retry after policy: %v, sleep %d", err, pluggedSleep(t))
	}
}

func manageSleep(t *testing.T) {
	t.Helper()
	// A policy that sets the plugged-in sleep timeout; the test removes it and each key it created.
	keys := []string{`SOFTWARE\Policies\Microsoft\Power`, `SOFTWARE\Policies\Microsoft\Power\PowerSettings`,
		`SOFTWARE\Policies\Microsoft\Power\PowerSettings\29F6C1DB-86DA-48C5-9FDB-F2B67B1F44DA`}
	for _, key := range keys {
		k, created, err := registry.CreateKey(registry.LOCAL_MACHINE, key, registry.SET_VALUE|registry.QUERY_VALUE)
		if err != nil {
			t.Fatal(err)
		}
		if created {
			t.Cleanup(func() { registry.DeleteKey(registry.LOCAL_MACHINE, key) })
		}
		if key == keys[len(keys)-1] {
			if _, _, err := k.GetIntegerValue("ACSettingIndex"); err == nil {
				t.Fatal("this PC has a sleep policy of its own")
			}
			err = k.SetDWordValue("ACSettingIndex", 600)
			t.Cleanup(func() { // before the key's own cleanup, which runs later
				if k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.SET_VALUE); err == nil {
					k.DeleteValue("ACSettingIndex")
					k.Close()
				}
			})
		}
		k.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestKeepOnlineWatch: while keep online is on, the daemon turns it off when
// someone changes the plugged-in sleep timeout, keeping their setting, and
// not when only the on-battery one changes.
func TestKeepOnlineWatch(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("NOT RUN: it changes the PC's sleep setting")
	}
	before, onBattery := pluggedSleep(t), batterySleep(t)
	t.Cleanup(func() { setPluggedSleep(t, before); setBatterySleep(t, onBattery) })
	_, srv := codeCloud(t)
	dir := daemon.StateDir(runDaemon(t, srv.URL, "dev_power", "exit 1"))
	if _, err := daemon.SetKeepOnline(dir, true); err != nil {
		t.Fatal(err)
	}
	// The pipe's status carries Windows' fields.
	reply, err := daemon.Ask(dir, "status")
	var status map[string]any
	if err != nil || json.Unmarshal(reply, &status) != nil {
		t.Fatalf("status: %v %q", err, reply)
	}
	for _, key := range []string{"keep_online", "update", "smart_app_control", "proxy_direct", "blocked"} {
		if _, ok := status[key]; !ok {
			t.Fatalf("status has no %s: %s", key, reply)
		}
	}
	if status["keep_online"] != true {
		t.Fatalf("status: %s", reply)
	}
	if status["origin"] != srv.URL || status["auto_update"] != nil || status["power_managed"] != false {
		t.Fatalf("settings without an install: %s", reply)
	}
	for value, want := range map[string]any{
		`{"auto_update":true}`: true, `{"auto_update":false}`: false,
		`{}`: nil, `{"auto_update":null}`: nil, `{"auto_update":bad}`: nil,
	} {
		if err := os.WriteFile(filepath.Join(dir, "headless.json"), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		reply, err := daemon.Ask(dir, "status")
		var got map[string]any
		if err != nil || json.Unmarshal(reply, &got) != nil || got["auto_update"] != want {
			t.Fatalf("auto_update %s: %v %s", value, err, reply)
		}
	}
	setBatterySleep(t, onBattery+60)
	time.Sleep(2 * time.Second)
	if line := daemon.KeepOnlineChanged(dir); line != "" || pluggedSleep(t) != 0 {
		t.Fatalf("an on-battery change turned keep online off: %q, sleep %d", line, pluggedSleep(t))
	}
	setPluggedSleep(t, 600)
	waitFor(t, 10*time.Second, "keep online turned off", func() bool {
		return daemon.KeepOnlineChanged(dir) == "Plugged-in sleep was changed to 10 minutes, so keep online is off."
	})
	reply, err = daemon.Ask(dir, "status")
	if err != nil || json.Unmarshal(reply, &status) != nil || status["keep_online"] != false || status["power_changed"] != daemon.KeepOnlineChanged(dir) {
		t.Fatalf("changed sleep setting: %v %s", err, reply)
	}
	if pluggedSleep(t) != 600 {
		t.Fatalf("the person's setting was not kept: %d", pluggedSleep(t))
	}
}
