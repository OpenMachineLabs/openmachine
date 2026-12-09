package daemon

import (
	"context"
	"crypto/ed25519"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"golang.org/x/sys/windows"
)

// grant adds an inheritable ACE that gives sid write access to path.
func grant(t *testing.T, path, sid string) {
	t.Helper()
	s, err := windows.StringToSid(sid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_GENERIC_WRITE,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(s)},
	}}, dacl)
	runtime.KeepAlive(s) // the trustee holds s as a uintptr
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

// TestUnsafeState: a state folder another account can change, om's, device identity's or the network node's, stops om
// with the line that says how to repair it.
func TestUnsafeState(t *testing.T) {
	for _, folder := range []string{".local/state/openmachine-om", ".local/state/openmachine-connector",
		".local/state/openmachine-om/devices/dev_one/network"} {
		t.Run(folder, func(t *testing.T) {
			home := t.TempDir()
			signIn(t, home, "https://cloud.test", "dev_one", make([]byte, ed25519.SeedSize))
			onHardware(t, "hardware-A", nil)
			ownEntry(t)
			dir := filepath.Join(home, filepath.FromSlash(folder))
			os.MkdirAll(dir, 0o700)
			grant(t, dir, "S-1-5-32-545") // Users
			var logged syncBuffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			runNative(ctx, daemon.Core{Home: home})
			want := dir + " can be changed by other accounts, so om stopped. Download Open Machine from openmachine.app and run its installer to repair it."
			if !strings.Contains(logged.String(), want) {
				t.Errorf("log %q lacks %q", logged.String(), want)
			}
		})
	}
}

// TestUnsafeSSH: an unsafe ~/.ssh only skips the Include line.
func TestUnsafeSSH(t *testing.T) {
	home := t.TempDir()
	state := daemon.StateDir(home)
	os.MkdirAll(state, 0o700)
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	grant(t, filepath.Join(home, ".ssh"), "S-1-5-32-545")
	if err := daemon.Include(home, state); err == nil {
		t.Error("Include into an unsafe ~/.ssh succeeded")
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "config")); err == nil {
		t.Error("Include wrote ~/.ssh/config")
	}
}

// TestStateLock: a second daemon on the same state is refused.
func TestStateLock(t *testing.T) {
	_, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_one", "exit 1")
	ownEntry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runNative(ctx, daemon.Core{Home: home}); err == nil || !strings.Contains(err.Error(), "another om daemon owns") {
		t.Errorf("a second daemon = %v", err)
	}
}

// TestRenameRetry: a file another program holds open is replaced once it lets go, as Windows refuses until then.
func TestRenameRetry(t *testing.T) {
	home := t.TempDir()
	state := daemon.StateDir(home)
	os.MkdirAll(state, 0o700)
	config := filepath.Join(home, ".ssh", "config")
	os.MkdirAll(filepath.Dir(config), 0o700)
	os.WriteFile(config, []byte("Host x\n"), 0o600)
	held, err := os.Open(config) // without FILE_SHARE_DELETE
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(300 * time.Millisecond); held.Close() }()
	if err := daemon.Include(home, state); err != nil {
		t.Fatalf("Include = %v", err)
	}
	if got, _ := os.ReadFile(config); !strings.HasPrefix(string(got), "Include ") || !strings.HasSuffix(string(got), "Host x\n") {
		t.Errorf("config = %q", got)
	}
}
