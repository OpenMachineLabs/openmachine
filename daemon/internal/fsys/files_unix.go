//go:build !windows

// Package fsys holds the file operations whose Windows form differs.
package fsys

import (
	"os"
	"syscall"
)

// Rename is os.Rename.
func Rename(from, to string) error { return os.Rename(from, to) }

// RenameIn is r.Rename.
func RenameIn(r *os.Root, from, to string) error { return r.Rename(from, to) }

// ReadFile is os.ReadFile.
func ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

// Open is os.Open.
func Open(name string) (*os.File, error) { return os.Open(name) }

// Control runs f on c's descriptor without changing its blocking mode.
func Control(c syscall.Conn, f func(fd uintptr) error) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := raw.Control(func(fd uintptr) { ferr = f(fd) }); err != nil {
		return err
	}
	return ferr
}
