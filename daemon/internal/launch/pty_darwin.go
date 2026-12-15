package launch

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Terminal attributes, for setModes.
const getTermios, setTermios, vdisable = unix.TIOCGETA, unix.TIOCSETA, 0xff

type tcflag = uint64

// unlockPTY grants access to the terminal and gets its slave's name.
func unlockPTY(fd uintptr) (string, error) {
	for _, req := range []uintptr{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, 0); e != 0 {
			return "", e
		}
	}
	var name [128]byte
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); e != 0 {
		return "", e
	}
	return unix.ByteSliceToString(name[:]), nil
}
