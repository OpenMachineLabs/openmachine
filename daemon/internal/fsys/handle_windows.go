package fsys

import (
	"golang.org/x/sys/windows"
)

// AccountSDDL is a DACL that grants only SYSTEM and this account.
func AccountSDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;" + u.User.Sid.String() + ")", nil
}
