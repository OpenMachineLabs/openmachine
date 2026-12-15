// Package fsys holds the file operations whose Windows form differs.
package fsys

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Rename is os.Rename, which replaces a read-only file as on Unix, retried
// for up to 2 s while another program has the file open without sharing its
// deletion, as antivirus and indexers do.
func Rename(from, to string) error { return replace(os.Rename, os.Chmod, from, to) }

// RenameIn is Rename inside r.
func RenameIn(r *os.Root, from, to string) error { return replace(r.Rename, r.Chmod, from, to) }

func replace(rename func(from, to string) error, chmod func(string, os.FileMode) error, from, to string) error {
	return retry(func() error {
		err := rename(from, to)
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			chmod(to, 0o600) // Windows replaces no read-only file
		}
		return err
	})
}

// ReadFile is os.ReadFile, retried for up to 2 s while a Rename replaces
// the file, which Windows refuses a reader for that moment.
func ReadFile(name string) (data []byte, err error) {
	err = retry(func() error {
		data, err = os.ReadFile(name)
		return err
	})
	return data, err
}

// Open is os.Open, retried as ReadFile is.
func Open(name string) (f *os.File, err error) {
	err = retry(func() error {
		f, err = os.Open(name)
		return err
	})
	return f, err
}

// retry runs do until it succeeds, fails for a reason other than the
// file's being in use, or 2 s have passed.
func retry(do func() error) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := do()
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// AccountSDDL is a DACL that grants only SYSTEM and this account.
func AccountSDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;" + u.User.Sid.String() + ")", nil
}
