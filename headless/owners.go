package headless

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// ownerError is a refusal by Core or the Connector, with the owner's own
// code and message.
type ownerError struct{ code, message string }

func (e *ownerError) Error() string { return e.code }

// code is the owner's code behind err, else what failed.
func code(err error) string {
	if oe := (*ownerError)(nil); errors.As(err, &oe) {
		return oe.code
	}
	return err.Error()
}

// connector runs one command of the Connector bundle at dir, with request as
// its JSON input, and returns its reply or its refusal.
func (m *machine) connector(dir string, request any, args ...string) (map[string]any, error) {
	var stdin []byte
	if request != nil {
		stdin, _ = json.Marshal(request)
	}
	argv := append([]string{filepath.Join(dir, bundlePython)}, connectorFlags...)
	argv = append(append(argv, filepath.Join(dir, "entry.py")), args...)
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(150 * time.Millisecond) {
		out, errOut, err := m.call(90*time.Second, stdin, argv...)
		var reply map[string]any
		if json.Unmarshal(out, &reply) == nil && reply != nil {
			return reply, nil // remove also prints its result when it is incomplete
		}
		var refusal struct {
			Error struct{ Code, Message string }
		}
		if json.Unmarshal(errOut, &refusal) == nil && refusal.Error.Code != "" {
			// The Connector refuses before admission while a browser poll
			// holds its lock. Never retry an unknown outcome or another error.
			if refusal.Error.Code == "connector_busy" && time.Now().Before(deadline) {
				continue
			}
			return nil, &ownerError{code: refusal.Error.Code, message: refusal.Error.Message}
		}
		return nil, fmt.Errorf("the Connector gave no answer (%v)", err)
	}
}

// companion performs one Connector account action under a recorded operation
// ID and returns its result. Only the ID is recorded, never input, which may
// hold a key.
func (m *machine) companion(action string, input map[string]any) (map[string]any, error) {
	op, err := m.begin("companion", action, nil)
	if err != nil {
		return nil, err
	}
	input["operation_id"] = op.ID
	reply, err := m.connector(m.bundle, input, "companion", action)
	if err != nil {
		return nil, err // read back by its ID before the next action
	}
	return m.settled(reply)
}

// settled ends the recorded Connector operation that reply reports as
// finished and returns its result, or the code it was refused with.
func (m *machine) settled(reply map[string]any) (map[string]any, error) {
	refused, _ := reply["error"].(string)
	switch reply["status"] {
	case "verified":
		result, _ := reply["result"].(map[string]any)
		return result, m.end("companion")
	case "rejected":
		if refused == "" {
			refused = "not_admitted"
		}
		if err := m.end("companion"); err != nil {
			return nil, err
		}
	}
	return nil, &ownerError{code: refused, message: text(reply, "message")} // unknown: it stays recorded
}

// settle reads back the Connector account action a previous om command left
// unfinished, by its recorded ID, before this one sends another: an effect
// whose outcome is unknown is never repeated.
func (m *machine) settle() error {
	op, ok := m.rec.Operations["companion"]
	if !ok {
		return nil
	}
	reply, err := m.connector(m.bundle, map[string]any{"operation_id": op.ID}, "companion", "operation")
	if err == nil {
		_, err = m.settled(reply)
	}
	if _, unfinished := m.rec.Operations["companion"]; unfinished {
		return fail("an earlier %s is unfinished (%s). Check the network and run the command again.", op.Action, code(err))
	}
	return nil
}

// connection is the Connector's connection, read from its own state.
func (m *machine) connection() (map[string]any, error) {
	return m.connector(m.bundle, map[string]any{}, "companion", "connection")
}

// snapshot is the Connector's account, device and connection, read from Cloud;
// it is also what records an approved device on this machine.
func (m *machine) snapshot() (map[string]any, error) {
	return m.connector(m.bundle, map[string]any{}, "companion", "snapshot")
}

// field reads a nested field of an owner's reply.
func field[T any](value any, path ...string) (T, bool) {
	for _, key := range path {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	found, ok := value.(T)
	return found, ok
}

func text(value any, path ...string) string {
	s, _ := field[string](value, path...)
	return s
}
