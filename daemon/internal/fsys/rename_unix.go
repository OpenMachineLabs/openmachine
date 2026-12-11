//go:build !windows

// Package fsys holds the file operations whose Windows form differs.
package fsys

import "os"

// Rename is os.Rename.
func Rename(from, to string) error { return os.Rename(from, to) }

// RenameIn is r.Rename.
func RenameIn(r *os.Root, from, to string) error { return r.Rename(from, to) }

// ReadFile is os.ReadFile.
func ReadFile(name string) ([]byte, error) { return os.ReadFile(name) }

// Open is os.Open.
func Open(name string) (*os.File, error) { return os.Open(name) }
