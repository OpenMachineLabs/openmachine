package test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/OpenMachineLabs/openmachine/connector"
)

const exe = ".exe"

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

// share lets every local account write dir.
func share(t *testing.T, dir string) { grant(t, dir, "S-1-5-32-545") } // Users

func TestCheckPrivate(t *testing.T) {
	dir := t.TempDir()
	created := filepath.Join(dir, "created")
	if err := os.MkdirAll(created, 0o700); err != nil { // as Start creates its state directory
		t.Fatal(err)
	}
	if err := connector.CheckPrivate(created); err != nil {
		t.Fatalf("a folder the connector creates: %v", err)
	}

	other, shared := filepath.Join(dir, "other"), filepath.Join(dir, "shared")
	inherited, junction := filepath.Join(shared, "inherited"), filepath.Join(dir, "junction")
	for _, d := range []string{other, shared} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	grant(t, other, "S-1-5-21-1-2-3-1001") // an account that is not this one
	share(t, shared)
	if err := os.Mkdir(inherited, 0o700); err != nil { // its DACL is not protected, so it inherits Users' ACE
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, created).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}
	for name, path := range map[string]string{
		"another account's write ACE":      other,
		"an inherited write ACE for Users": inherited,
		"a junction":                       junction,
	} {
		if err := connector.CheckPrivate(path); err == nil {
			t.Errorf("%s: CheckPrivate passed", name)
		}
	}
}
