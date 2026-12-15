package launch

import (
	"fmt"
	"os"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/fsys"

	"golang.org/x/sys/unix"
)

// Terminal attributes, for setModes.
const getTermios, setTermios, vdisable = unix.TCGETS, unix.TCSETS, 0

type tcflag = uint32

// openPTY returns a new terminal pair. The master is close-on-exec, so no
// other command can hold this terminal open.
func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var n uint32
	err = fsys.Control(master, func(fd uintptr) error {
		if err := unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); err != nil {
			return err
		}
		n, err = unix.IoctlGetUint32(int(fd), unix.TIOCGPTN)
		return err
	})
	if err == nil {
		slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	}
	if err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
