package launch

import (
	"os"
	"syscall"
	"unsafe"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"

	"golang.org/x/sys/unix"
)

// Terminal attributes, for setModes.
const getTermios, setTermios, vdisable = unix.TIOCGETA, unix.TIOCSETA, 0xff

type tcflag = uint64

// openPTY returns a new terminal pair. The master is close-on-exec, so no
// other command can hold this terminal open.
func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte
	err = fsys.Control(master, func(fd uintptr) error {
		for _, req := range []uintptr{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK} {
			if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, 0); e != 0 {
				return e
			}
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); e != 0 {
			return e
		}
		return nil
	})
	if err == nil {
		slave, err = os.OpenFile(unix.ByteSliceToString(name[:]), os.O_RDWR|unix.O_NOCTTY, 0)
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
