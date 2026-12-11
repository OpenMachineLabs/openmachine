package daemon

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// TestHardwareIDOnWindows reads the PC's MachineGuid in lower case without dashes, as reg.exe shows it.
// It never leaves the machine and is not printed.
func TestHardwareIDOnWindows(t *testing.T) {
	out, err := exec.Command("reg", "query", `HKLM\SOFTWARE\Microsoft\Cryptography`, "/v", "MachineGuid").Output()
	f := strings.Fields(string(out))
	if err != nil || len(f) == 0 {
		t.Fatalf("reg query: %v", err)
	}
	want := strings.ReplaceAll(strings.ToLower(f[len(f)-1]), "-", "")
	if got, err := daemon.HardwareID(t.TempDir()); err != nil || got != want || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got) {
		t.Fatalf("HardwareID: MachineGuid in lower case without dashes = %t, %v", got == want, err)
	}
}
