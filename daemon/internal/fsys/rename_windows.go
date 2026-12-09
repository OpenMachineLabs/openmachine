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
func Rename(from, to string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := os.Rename(from, to)
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) || time.Now().After(deadline) {
			return err
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			os.Chmod(to, 0o600) // Windows replaces no read-only file
		}
		time.Sleep(20 * time.Millisecond)
	}
}
