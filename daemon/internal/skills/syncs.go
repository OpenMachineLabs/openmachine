package skills

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Syncs reports whether the machine of the account home syncs skills: its skills.lock holds
// an account whose code is null, as the daemon writes it once Cloud has answered a report
// for a person's machine. A lock that is absent or cannot be read syncs none.
func Syncs(home string) bool {
	data, err := os.ReadFile(filepath.Join(home, ".openmachine", "skills.lock"))
	if err != nil {
		return false
	}
	var held struct {
		Account map[string]json.RawMessage `json:"account"`
	}
	if json.Unmarshal(data, &held) != nil {
		return false
	}
	code, ok := held.Account["code"]
	return ok && string(code) == "null"
}
