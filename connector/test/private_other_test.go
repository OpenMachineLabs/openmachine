//go:build !windows

package test

import (
	"os"
	"testing"
)

const exe = ""

// share lets other accounts read dir.
func share(t *testing.T, dir string) {
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}
