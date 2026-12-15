package state

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// HardwareID reads this PC's MachineGuid, in lower case without dashes.
func HardwareID(string) (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	guid, _, err := k.GetStringValue("MachineGuid")
	id := strings.ReplaceAll(strings.ToLower(guid), "-", "")
	if err == nil && !machineID.MatchString(id) {
		err = errors.New("malformed MachineGuid")
	}
	return id, err
}
