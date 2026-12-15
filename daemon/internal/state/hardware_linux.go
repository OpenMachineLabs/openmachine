package state

import (
	"errors"
	"os"
	"strings"
)

// HardwareID reads the file hardware-id in the Connector's state directory
// dir if it exists, else this machine's /etc/machine-id. Only the Connector
// creates that file, for a machine without a readable /etc/machine-id.
func HardwareID(dir string) (string, error) {
	name := "hardware-id"
	b, err := ReadPrivate(dir, name, 64)
	if errors.Is(err, os.ErrNotExist) {
		name = "/etc/machine-id"
		b, err = os.ReadFile(name)
	}
	id := strings.TrimSpace(string(b))
	if err == nil && !machineID.MatchString(id) {
		err = errors.New("malformed " + name)
	}
	return id, err
}
