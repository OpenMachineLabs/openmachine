//go:build !windows

package launch

import (
	"context"
	"os/exec"
	"syscall"
)

var (
	// signals are those a client may send, the ones Core's launcher forwards to the command.
	signals = map[string]syscall.Signal{"ABRT": syscall.SIGABRT, "ALRM": syscall.SIGALRM, "HUP": syscall.SIGHUP,
		"INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT, "TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2}
	// exits names the signals RFC 4254 reports by name.
	exits = map[syscall.Signal]string{syscall.SIGABRT: "ABRT", syscall.SIGALRM: "ALRM", syscall.SIGFPE: "FPE",
		syscall.SIGHUP: "HUP", syscall.SIGILL: "ILL", syscall.SIGINT: "INT", syscall.SIGKILL: "KILL", syscall.SIGPIPE: "PIPE",
		syscall.SIGQUIT: "QUIT", syscall.SIGSEGV: "SEGV", syscall.SIGTERM: "TERM", syscall.SIGUSR1: "USR1", syscall.SIGUSR2: "USR2"}
)

// Only Windows reports Code Integrity events.
func WatchBlocks(context.Context) {}

// Command is a session's command: Core's launcher, which becomes it.
type Command struct{ *exec.Cmd }

// Result waits for the command and returns its exit status, or the name of the
// signal that ended it and whether it dumped core.
func (c *Command) Result() (status int, signal string, dumped bool) {
	c.Wait()
	ws := c.ProcessState.Sys().(syscall.WaitStatus)
	if name, named := exits[ws.Signal()]; ws.Signaled() && named {
		return 0, name, ws.CoreDump()
	}
	if ws.Signaled() {
		return 128 + int(ws.Signal()), "", false // as a shell reports a signal without a standard name
	}
	return ws.ExitStatus(), "", false
}

// Signal sends the named signal to Core's launcher, which forwards it to the command.
func (c *Command) Signal(_ *PTY, _, name string) bool {
	sig := signals[name]
	return sig != 0 && c.Process.Signal(sig) == nil
}
