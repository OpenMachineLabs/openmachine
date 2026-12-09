//go:build !windows

package daemon

import (
	"os"

	"golang.org/x/sys/unix"
)

// termState is a terminal's settings.
type termState = unix.Termios

// termSettings reads the settings of the terminal f.
func termSettings(f *os.File) (*termState, error) {
	return unix.IoctlGetTermios(int(f.Fd()), getTermios)
}

// setSize sets the size of the terminal whose master is f.
func setSize(f *os.File, cols, rows int) error {
	return unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
}
