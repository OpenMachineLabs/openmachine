//go:build !windows

package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var coreFlags = []string{"-I", "-m", "openmachine_access"}

// prepare gives a Core command nothing of this daemon's environment, such as
// the network library's process-wide settings.
func (c Core) prepare(cmd *exec.Cmd) {
	cmd.Env = []string{"HOME=" + c.Home, "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Dir = "/"
}

// detached is how the daemon starts om update and om move: in a session of their own.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// group makes cmd lead a process group, which its cancellation kills.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

// session starts one channel's command, on tty when it has one and else on
// stdio, and returns it once Core admitted it. The launcher leads its own
// session, apart from the daemon's, as Core expects; signals sent to it are
// forwarded to the command.
func (c Core) session(r coreRequest, tty *pty, stdio [3]*os.File) (*launched, error) {
	if tty != nil {
		stdio = [3]*os.File{tty.slave, tty.slave, tty.slave}
	}
	pair, err := socketpair()
	if err != nil {
		return nil, err
	}
	parent, child := pair[0], pair[1]
	defer parent.Close()
	cmd := c.command(context.Background(), "session", "--control-fd", "3")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio[0], stdio[1], stdio[2]
	cmd.ExtraFiles = []*os.File{child}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	child.Close()
	if tty != nil {
		tty.slave.Close() // the command holds its own
	}
	if err != nil {
		return nil, errLauncher
	}
	if _, err := admit(parent, r, cmd); err != nil {
		return nil, err
	}
	return &launched{cmd}, nil
}

// socketpair returns a connected close-on-exec pair, made under the fork lock
// so no concurrently started command inherits it. The first end is ours and
// non-blocking, so its deadlines apply; the second is the child's.
func socketpair() ([2]*os.File, error) {
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
		err = unix.SetNonblock(fds[0], true)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		if fds[0] != 0 {
			unix.Close(fds[0])
			unix.Close(fds[1])
		}
		return [2]*os.File{}, err
	}
	return [2]*os.File{os.NewFile(uintptr(fds[0]), "control"), os.NewFile(uintptr(fds[1]), "control")}, nil
}

// control runs f on c's descriptor without changing its blocking mode.
func control(c syscall.Conn, f func(fd uintptr) error) error {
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

// setSize sets a terminal's window size.
func setSize(master *os.File, cols, rows uint32) error {
	return control(master, func(fd uintptr) error {
		return unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(min(cols, 0xffff)), Row: uint16(min(rows, 0xffff))})
	})
}

// hookOM is the om that memory setup writes into agents' hooks: the link on PATH that
// om's install makes.
func hookOM(home string) string {
	if os.Getuid() == 0 {
		return "/usr/local/bin/om"
	}
	return filepath.Join(home, ".local", "bin", "om")
}

// omClient is the om other programs run: this one.
func omClient() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	return exe, err
}
