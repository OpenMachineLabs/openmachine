package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// On Windows the store is in the profile folder of om's account, whatever HOME and USERPROFILE say.
func TestMemoryAccountHomeOnWindows(t *testing.T) {
	profile := os.Getenv("USERPROFILE")
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if home, err := daemon.AccountHome(); err != nil || profile == "" || !strings.EqualFold(home, profile) {
		t.Errorf("the account's home is %q, %v; want %q", home, err, profile)
	}
}
