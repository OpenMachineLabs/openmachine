package connector

import (
	"fmt"
	"os"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

func private(dir string, _ os.FileInfo) error { return CheckPrivate(dir) }

// writeAccess is every right that changes a file or folder, its permissions
// or its owner. x/sys has no FILE_DELETE_CHILD (0x40).
const writeAccess = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | 0x40 |
	windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
	windows.GENERIC_WRITE | windows.GENERIC_ALL

// CheckPrivate returns an error unless no other Windows account can change
// path: it is not a reparse point, its owner is this process's account,
// Administrators or SYSTEM, and no ACE of its DACL, inherited or not, gives
// any other SID write, delete, WRITE_DAC or WRITE_OWNER.
func CheckPrivate(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return err
	}
	if fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("connector: %s is a link or junction", path)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	trusted := []string{user.User.Sid.String(), "S-1-5-32-544", "S-1-5-18"} // the account, Administrators, SYSTEM
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if !slices.Contains(trusted, owner.String()) {
		return fmt.Errorf("connector: %s is owned by %s", path, owner)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return fmt.Errorf("connector: %s has no DACL, so everyone can change it", path)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if ace.Mask&writeAccess != 0 && !slices.Contains(trusted, sid.String()) {
				return fmt.Errorf("connector: %s can be changed by %s", path, sid)
			}
		default: // a conditional or object ACE could grant anything
			return fmt.Errorf("connector: %s has an ACE of type %d", path, ace.Header.AceType)
		}
	}
	return nil
}
