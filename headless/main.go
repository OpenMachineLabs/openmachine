package headless

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Main runs om with args and returns its exit status:
// 0, or 1 with one line on stderr that says what to do next, or 2 for a
// command it does not have.
func Main(args []string, stdout, stderr io.Writer) int {
	err := run(args, stdout, stderr)
	var f *failure
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintln(stderr, usage)
		return 2
	case !errors.As(err, &f):
		fmt.Fprintf(stderr, "om: %v. Run the command again.\n", err)
	case f.whole:
		fmt.Fprintln(stderr, f.line)
	case f.line != "":
		fmt.Fprintln(stderr, "om: "+f.line)
	}
	return 1
}

var errUsage = errors.New("usage")
var errBusy = fail("another om command is running. Run this one again when it ends.")

// readKey is the key given on the command line or in keyFile.
func readKey(key, keyFile string) (string, error) {
	if keyFile == "" {
		return key, nil
	}
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return "", fail("the key file cannot be read (%v).", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// change runs a command that changes an installed machine, alone, after
// the Connector action an earlier command left unfinished is read back.
func (m *machine) change(command func() error) error {
	if err := m.take(); err != nil {
		return err
	}
	if err := m.installed(); err != nil {
		return err
	}
	if err := m.settle(); err != nil {
		return err
	}
	return command()
}
