package launch

import (
	"fmt"
	"log"
	"os"
	"sync"

	"golang.org/x/sys/windows"
)

// PTY is a session's terminal: its size until the shell starts, then om
// pty-host's pseudo console through three pipes, and the shell, which Close
// ends.
type PTY struct {
	cols, rows       uint32
	in, out, control *os.File   // om's ends
	mu               sync.Mutex // attach and Close run on different goroutines
	shell            windows.Handle
	once             sync.Once
}

// OpenTerminal returns a terminal of the pty-req's size; Windows has no
// terminal modes to set.
func OpenTerminal(_ string, cols, rows uint32) (*PTY, error) {
	return &PTY{cols: cols, rows: rows}, nil
}

func (t *PTY) Read(p []byte) (int, error)  { return t.out.Read(p) }
func (t *PTY) Write(p []byte) (int, error) { return t.in.Write(p) }

// Close hangs the terminal up: it ends the shell with exit code 129 and closes
// pty-host's pipes, as closing the master does on Unix.
func (t *PTY) Close() error {
	t.once.Do(func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.shell != 0 {
			windows.TerminateProcess(t.shell, 129)
			windows.CloseHandle(t.shell)
		}
		for _, f := range []*os.File{t.in, t.out, t.control} {
			if f != nil {
				f.Close()
			}
		}
	})
	return nil
}

func (t *PTY) Resize(cols, rows uint32) error {
	t.cols, t.rows = cols, rows
	if t.control == nil {
		return nil // pty-host starts with it
	}
	_, err := fmt.Fprintf(t.control, "resize %d %d\n", cols, rows)
	return err
}

func (t *PTY) Width() int { return int(t.cols) }

// pipes makes pty-host's input, output and control pipes, keeps om's ends
// and returns pty-host's.
func (t *PTY) pipes() ([3]*os.File, error) {
	var theirs [3]*os.File
	for i, ours := range []**os.File{&t.in, &t.out, &t.control} {
		r, w, err := os.Pipe()
		if err != nil {
			for _, f := range theirs[:i] {
				f.Close()
			}
			return theirs, err
		}
		if i == 1 { // output flows the other way
			r, w = w, r
		}
		*ours, theirs[i] = w, r
	}
	return theirs, nil
}

// attach keeps shell for Close and gives pty-host, the process host, its
// own handle to it, which it ends when om goes.
func (t *PTY) attach(shell windows.Handle, host int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, shell, self, &t.shell, windows.PROCESS_TERMINATE, false, 0); err != nil {
		return err
	}
	p, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE, false, uint32(host))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	var theirs windows.Handle
	if err := windows.DuplicateHandle(self, shell, p, &theirs, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, 0); err != nil {
		return err
	}
	_, err = fmt.Fprintf(t.control, "shell %d\n", theirs)
	return err
}

// Command is a session's command, which Core started and om opened by its
// process ID, and what ends blocked-file lines on the session's stderr.
type Command struct {
	process windows.Handle
	unwatch func()
}

// Result waits for the command and returns its exit code; Windows has no exit
// signal. Then the session's stderr gets no more blocked-file lines.
func (c *Command) Result() (status int, signal string, dumped bool) {
	windows.WaitForSingleObject(c.process, windows.INFINITE)
	c.unwatch()
	var code uint32
	windows.GetExitCodeProcess(c.process, &code)
	windows.CloseHandle(c.process)
	return int(code), "", false
}

// Signal interrupts a terminal's command as Ctrl+C does. Windows cannot
// deliver any other signal to a program bash started, so the rest are refused
// and logged.
func (c *Command) Signal(tty *PTY, id, name string) bool {
	if name == "INT" && tty != nil {
		_, err := tty.Write([]byte{3})
		return err == nil
	}
	log.Printf("native: session %s: signal %q is refused on Windows", id, name)
	return false
}
