//go:build !windows

// Package fsys holds the file operations whose Windows form differs.
package fsys

import "os"

// Rename is os.Rename.
func Rename(from, to string) error { return os.Rename(from, to) }

// ReadFile is os.ReadFile.
func ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }
