package daemon

import "github.com/OpenMachineLabs/openmachine/daemon/internal/rules"

// A lease and the rule engine use the same types, including the error a
// session reports when a rule stops it.
type (
	Rules       = rules.Set
	CommandRule = rules.CommandRule
	FileRule    = rules.FileRule
	Pattern     = rules.Pattern
	Lock        = rules.Lock
	Stop        = rules.Stop
)

// SendsScript reports whether the command runs a script from standard input.
func SendsScript(line, home string) bool { return rules.SendsScript(line, home) }
