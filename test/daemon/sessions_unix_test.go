//go:build !windows

package daemon

import (
	"strings"
	"testing"
)

// TestSessions runs ssh target.om on a client machine, through its own ssh_config and om proxy, into a target
// whose stub Core admits Full access and runs the command.
func TestSessions(t *testing.T) {
	core := core(t, `case "$*" in *" session --control-fd 3") ;; *) exit 1 ;; esac
read -r request <&3
printf '{"status":"admitted","policy":"full_access","pid":%d}\n' $$ >&3
exec 3>&-
exec sh -c "$(printf %s "$request" | sed 's/.*"command":"\([^"]*\)".*/\1/')"
`)
	h := startSessions(t, startNetwork(t), core, newHome(t))
	if out, errout, code := output(t, h.command("ssh", "target.om", "echo hi"), ""); out != "hi\n" || errout != "" || code != 0 {
		t.Fatalf("ssh target.om echo hi = %q, %q, exit %d", out, errout, code)
	}
	// The rule sees the script on stdin. An allowed script reaches Core intact.
	for _, tc := range []struct {
		script, stdout string
		code           int
	}{{"echo allowed\n", "allowed\n", 0}, {"echo blocked\n", "", 126}} {
		out, errout, code := output(t, h.command("ssh", "target.om", "sh -s"), tc.script)
		if out != tc.stdout || code != tc.code || (code == 126) != strings.Contains(errout, "Test rule") {
			t.Errorf("sh -s with %q = %q, %q, exit %d", tc.script, out, errout, code)
		}
	}
}
