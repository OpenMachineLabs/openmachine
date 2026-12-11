package daemon

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// clientFolder names the folder of a session's client: a name Git's configuration must quote (#) and
// escape, as the \ of every Windows path. Windows names hold no ".
const clientFolder = "o#m"

// unreadable denies this user reading the file at path.
func unreadable(t *testing.T, path string) { deny(t, path, windows.FILE_READ_DATA) }

// unwritable denies this user adding a file to the folder dir.
func unwritable(t *testing.T, dir string) { deny(t, dir, windows.FILE_WRITE_DATA) } // FILE_ADD_FILE on a folder

// deny adds an ACE that denies this user access to path, which an elevated process does not bypass.
func deny(t *testing.T, path string, access windows.ACCESS_MASK) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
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
		AccessPermissions: access,
		AccessMode:        windows.DENY_ACCESS,
		Trustee:           windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid)},
	}}, dacl)
	runtime.KeepAlive(user) // the trustee holds its SID as a uintptr
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}
