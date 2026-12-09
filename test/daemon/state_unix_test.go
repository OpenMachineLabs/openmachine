//go:build !windows

package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// TestState writes the daemon's private state on a real file system.
func TestState(t *testing.T) {
	if home := os.Getenv("OM_STATE_TEST_HOME"); home != "" {
		// A child, alone under a file size limit of 0: the daemon's first write, its host key, fails.
		daemon.HardwareID = func(string) (string, error) { return "hardware-A", nil }
		var limit syscall.Rlimit
		syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit)
		syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: limit.Max})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := runNative(ctx, daemon.Core{Home: home}); !errors.Is(err, syscall.EFBIG) {
			fmt.Printf("Run with no room to write = %v, want EFBIG\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	t.Run("a failed write is an error and publishes nothing", func(t *testing.T) {
		home, _ := filepath.EvalSymlinks(t.TempDir())
		signIn(t, home, "https://cloud.test", "dev_one", make([]byte, ed25519.SeedSize))
		ownEntry(t)
		child := exec.Command(os.Args[0], "-test.run=^TestState$")
		child.Env = append(os.Environ(), "OM_STATE_TEST_HOME="+home)
		if out, err := child.CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
		// The first write is the daemon's process ID into its lock: it fails there and goes no further.
		filepath.WalkDir(daemon.StateDir(home), func(path string, e os.DirEntry, err error) error {
			if err == nil && path != daemon.StateDir(home) && e.Name() != "daemon.lock" {
				t.Errorf("a failed write published %s", path)
			}
			return err
		})
		if pid, _ := os.ReadFile(filepath.Join(daemon.StateDir(home), "daemon.lock")); len(pid) != 0 {
			t.Errorf("daemon.lock holds %q", pid)
		}
	})
}
