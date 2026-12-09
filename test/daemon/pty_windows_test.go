package daemon

import (
	"errors"
	"os"
	"testing"
)

// terminalPair: Windows has no pseudo-terminal pair to hand a command, so its tests are Unix-only.
func terminalPair(t *testing.T) (master, slave *os.File) {
	t.Skip("a pseudo-terminal pair is Unix-only")
	return nil, nil
}

// termState, termSettings and setSize are never reached: terminalPair skips first.
type termState struct{}

func termSettings(*os.File) (*termState, error) { return nil, errors.ErrUnsupported }

func setSize(*os.File, int, int) error { return errors.ErrUnsupported }
