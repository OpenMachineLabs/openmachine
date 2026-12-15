package launch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Terminal attributes, for setModes.
const getTermios, setTermios, vdisable = unix.TCGETS, unix.TCSETS, 0

type tcflag = uint32

// unlockPTY unlocks the terminal and gets its slave's name.
func unlockPTY(fd uintptr) (string, error) {
	if err := unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); err != nil {
		return "", err
	}
	n, err := unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/dev/pts/%d", n), nil
}
