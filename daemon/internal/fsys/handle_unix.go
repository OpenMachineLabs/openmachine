//go:build !windows

package fsys

import (
	"syscall"
)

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
