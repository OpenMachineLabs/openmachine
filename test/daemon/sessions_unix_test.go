//go:build !windows

package daemon

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// TestSessions runs ssh target.om on a client machine, through its own ssh_config and om proxy, into a target
// whose stub Core admits Full access and runs the command.
func TestSessions(t *testing.T) {
	core := core(t, `case "$*" in *" session --control-fd 3") ;; *) exit 1 ;; esac
read -r request <&3
command=$(printf %s "$request" | sed 's/.*"command":"\([^"]*\)".*/\1/')
case "$command" in
	refused)
		printf '{"status":"denied","error":{"code":"user_rejected","message":"User rejected","effect":"known_no_effect"}}\n' >&3
		exit 1 ;;
	lost|queued)
		echo "$command" >> "$HOME/starts"
		if [ "$command" = lost ]; then read -r release < "$HOME/release"; fi
		exit 1 ;;
esac
printf '{"status":"admitted","policy":"full_access","pid":%d}\n' $$ >&3
exec 3>&-
exec sh -c "$command"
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
	t.Run("Core refused", func(t *testing.T) {
		if out, errout, code := output(t, h.command("ssh", "target.om", "refused"), ""); out != "" || errout != "om: User rejected (user_rejected; nothing ran)\r\n" || code != 255 {
			t.Fatalf("refused = %q, %q, exit %d", out, errout, code)
		}
	})
	t.Run("lost acknowledgment", h.lostAcknowledgment)
}

func (h *sessions) lostAcknowledgment(t *testing.T) {
	// Hold Core's reply until both exec requests are on the same channel.
	path := filepath.Join(h.target, "release")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	gate, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	client := h.dial(t)
	ch, status := channel(t, client)
	send(t, ch, "exec", ssh.Marshal(struct{ Command string }{"lost"}))
	if _, err := ch.SendRequest("exec", false, ssh.Marshal(struct{ Command string }{"queued"})); err != nil {
		t.Fatal(err)
	}

	// The daemon closes the channel before it finishes draining requests. Occupy
	// this connection's other slots so the next opening proves it finished.
	open := func() bool {
		_, _, err := client.OpenChannel("session", nil)
		var rejected *ssh.OpenChannelError
		if err != nil && (!errors.As(err, &rejected) || rejected.Reason != ssh.ResourceShortage) {
			t.Fatal(err)
		}
		return err == nil
	}
	for n := 0; open(); n++ {
		if n >= 64 {
			t.Fatal("connection did not reach its channel limit")
		}
	}
	if _, err := gate.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	message, err := io.ReadAll(ch.Stderr())
	if err != nil {
		t.Fatal(err)
	}
	const lost = "om: the launch was not acknowledged; the command may be running in its lifetime (launch_unverified; it may have run)\r\n"
	if code := <-status; code != 255 || string(message) != lost {
		t.Fatalf("lost reply = %q, exit %d", message, code)
	}
	waitFor(t, 5*time.Second, "the session's slot", open)
	if got, err := os.ReadFile(filepath.Join(h.target, "starts")); err != nil || string(got) != "lost\n" {
		t.Fatalf("Core starts = %q, %v; want only lost", got, err)
	}
}
