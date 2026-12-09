//go:build !windows

package connector

import (
	"fmt"
	"os"
)

func private(dir string, fi os.FileInfo) error {
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("connector: state directory %s must be owner-only", dir)
	}
	return nil
}
