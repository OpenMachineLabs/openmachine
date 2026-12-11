//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
)

// self is how om was started: the commands om memory and om skills print start with it, so an
// agent that copies one runs this om, whatever PATH holds.
func self() string {
	self := os.Args[0]
	if abs, err := filepath.Abs(self); err == nil && strings.ContainsAny(self, "/"+string(filepath.Separator)) {
		self = abs
	}
	return self
}
