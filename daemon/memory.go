package daemon

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
	"golang.org/x/sys/unix"
)

// Memory is om memory: what an agent tried and learned on this computer, kept as files
// the person owns under home's .openmachine/memory. self is how om was started, and dir the
// folder it runs in, which decides the project. It opens no connection and never asks the
// running daemon.
func Memory(self, home, dir string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	tool, release := MemoryBy()
	return memory.Main(self, home, dir, tool, release, args, stdin, stdout, stderr, memoryTerminal(stdin, stdout))
}

// MemoryBy names, in each file om memory writes, the agent tool that runs om and om's release.
// Tests replace it.
var MemoryBy = func() (tool, release string) {
	return Tool(os.Getppid(), os.Getenv, process), version()
}

// memoryTerminal is the terminal om memory view draws on, or nil when standard input or
// output is not one.
func memoryTerminal(stdin io.Reader, stdout io.Writer) *memory.Terminal {
	in, _ := stdin.(*os.File)
	out, _ := stdout.(*os.File)
	if in == nil || out == nil || !terminal(in) || !terminal(out) {
		return nil
	}
	return &memory.Terminal{
		Raw: func() (func(), error) { return rawMode(in) },
		Size: func() (int, int, error) {
			size, err := unix.IoctlGetWinsize(int(out.Fd()), unix.TIOCGWINSZ)
			if err != nil {
				return 0, 0, err
			}
			return int(size.Col), int(size.Row), nil
		},
	}
}

// rawMode has the terminal f pass each key as it is typed, with no echo, line editing or
// signals, and returns what sets it back.
func rawMode(f *os.File) (func(), error) {
	t, err := unix.IoctlGetTermios(int(f.Fd()), getTermios)
	if err != nil {
		return nil, err
	}
	saved := *t
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag = t.Cflag&^(unix.CSIZE|unix.PARENB) | unix.CS8
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(int(f.Fd()), setTermios, t); err != nil {
		return nil, err
	}
	return func() { unix.IoctlSetTermios(int(f.Fd()), setTermios, &saved) }, nil
}

// AccountHome is the home the user database names for the user om runs as. It is never
// $HOME, which a Read only or Workspace session sets to its sandbox home: there om memory
// reads the person's store, and cannot write it.
func AccountHome() (string, error) {
	u, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err == nil && !filepath.IsAbs(u.HomeDir) {
		err = fmt.Errorf("its home %q is not an absolute path", u.HomeDir)
	}
	if err != nil {
		return "", fmt.Errorf("cannot find this user's home in the user database: %v", err)
	}
	return u.HomeDir, nil
}
