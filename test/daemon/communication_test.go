package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
	"github.com/coder/websocket/wsjson"
)

type messageSettings struct {
	Supported bool
	Teams     []struct {
		Team, Revision     string
		Enabled, Available bool
	}
}

func setting(t *testing.T, home string, args ...string) messageSettings {
	t.Helper()
	var s messageSettings
	var out, errout bytes.Buffer
	if daemon.Communication(home, append(args, "--json"), strings.NewReader(""), &out, &errout) != 0 || json.Unmarshal(out.Bytes(), &s) != nil {
		t.Fatalf("communication %s: %s %s", args[0], out.String(), errout.String())
	}
	return s
}

func enableMessages(t *testing.T, home string) {
	t.Helper()
	var status messageSettings
	waitFor(t, 5*time.Second, "messaging support", func() bool {
		status = setting(t, home, "status")
		return status.Supported && len(status.Teams) == 1 && status.Teams[0].Available
	})
	if status.Teams[0].Enabled {
		t.Fatal("enabled by default")
	}
	for _, args := range [][]string{{"on"}, {"on", "--json", "--confirmed", "stale"}} {
		if daemon.Communication(home, args, strings.NewReader("y\n"), io.Discard, io.Discard) == 0 {
			t.Fatalf("enabled without confirmation on %v", args)
		}
	}
	status = setting(t, home, "on", "--team", "lab", "--confirmed", status.Teams[0].Revision)
	if !status.Teams[0].Enabled || !status.Teams[0].Available {
		t.Fatal("missing opt-in")
	}
}

// Consent renewals must not reapply the same SSH revision. Deliver the
// on reply after local off and make the first reconciliation lose its CAS.
func TestCommunicationConsent(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root cannot represent a team member")
	}
	cloud, srv := codeCloud(t)
	home := runDaemon(t, srv.URL, "dev_user", "exit 1")
	p := cloud.presence()
	full := func(seq int64, result string, version int, on bool) {
		f := frame(seq, "ssh", 60000, granted())
		f["account"] = map[string]string{"provider": "github", "principal_id": "acct_one"}
		f["messages"] = map[string]any{"result": result, "teams": []any{map[string]any{
			"team": "lab", "member": "self", "membership": "first", "enabled": on,
			"version": version, "grant": fmt.Sprint(version), "peers": []any{},
		}}}
		p.write(f)
	}
	change := func(on bool, version int) int64 {
		t.Helper()
		for {
			q := p.read()
			if q["type"] != "renew" {
				t.Fatalf("unexpected %s on a message-only change", q["type"])
			}
			if v, ok := q["message_consent"].(map[string]any); ok {
				if v["enabled"] != on || v["expected_version"] != float64(version) || v["membership"] != "first" {
					t.Fatal("unexpected change")
				}
				return int64(q["seq"].(float64))
			}
		}
	}
	full(p.renewal(), "", 0, false)
	p.applied(t, "ssh")
	done := make(chan int, 1)
	enable := func(rev string) {
		done <- daemon.Communication(home, []string{"on", "--json", "--confirmed", rev}, strings.NewReader(""), io.Discard, io.Discard)
	}
	go enable("0")
	seq := change(true, 0)
	if setting(t, home, "off").Teams[0].Enabled || <-done == 0 {
		t.Fatal("a pending opt-in survived off")
	}
	full(seq, "applied", 1, true)
	full(change(false, 1), "conflict", 2, true)
	if seq = change(false, 2); setting(t, home, "status").Teams[0].Enabled {
		t.Fatal("a delayed confirmation enabled messages")
	}
	full(seq, "applied", 3, false)
	waitFor(t, 3*time.Second, "off acknowledged", func() bool {
		return setting(t, home, "status").Teams[0].Available
	})
	// A later short renewal can overtake a full reply. Never count it as
	// consent, nor let the discarded reply block the pending off forever.
	go enable("3")
	seq = change(true, 3)
	p.changed()
	p.write(map[string]any{"type": "renewed", "seq": p.renewal(), "ttl_ms": 60000})
	full(seq, "applied", 4, true)
	if <-done == 0 {
		t.Fatal("accepted stale opt-in")
	}
	full(change(false, 3), "applied", 4, false)
}

// Exercise the local wire contract independently of the daemon's private
// encoders. A fixture can act as either an agent or the local daemon.
type chatContact struct {
	V      int    `json:"v"`
	Team   string `json:"team"`
	Member string `json:"member"`
	Device string `json:"device"`
	Route  string `json:"route"`
}
type chatFrame struct {
	Op      string       `json:"op,omitempty"`
	Status  string       `json:"status,omitempty"`
	Event   bool         `json:"event,omitempty"`
	ID      string       `json:"id,omitempty"`
	Team    string       `json:"team,omitempty"`
	Member  string       `json:"member,omitempty"`
	Device  string       `json:"device,omitempty"`
	Work    string       `json:"work,omitempty"`
	Reply   string       `json:"reply,omitempty"`
	Text    string       `json:"text,omitempty"`
	Notice  string       `json:"notice,omitempty"`
	Contact *chatContact `json:"contact,omitempty"`
}

type chatClient struct {
	t *testing.T
	c net.Conn
	r *json.Decoder
}

func newChat(t *testing.T, home string) *chatClient {
	c, err := dialSocket(daemon.StateDir(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintln(c, "communication-agent")
	return &chatClient{t, c, json.NewDecoder(c)}
}

func (a *chatClient) read(status string) chatFrame {
	a.t.Helper()
	var result chatFrame
	a.c.SetReadDeadline(time.Now().Add(12 * time.Second))
	if err := a.r.Decode(&result); err != nil || result.Status != status {
		a.t.Fatalf("got status %q, want %q (%v)", result.Status, status, err)
	}
	return result
}

func (a *chatClient) call(q chatFrame, status string) chatFrame {
	a.t.Helper()
	if err := json.NewEncoder(a.c).Encode(q); err != nil {
		a.t.Fatal(err)
	}
	return a.read(status)
}

// Use the same two real daemons and Connector network as TestSessions. Only
// Cloud is a fixture. Message-only updates deliberately keep one SSH revision.
func messageLab(t *testing.T, n *network) (string, string) {
	cloud := startCloud(t, n, false)
	versions := map[string]int{}
	enabled := map[string]bool{}
	cloud.editLease = func(device string, q, f map[string]any) {
		cloud.mu.Lock()
		defer cloud.mu.Unlock()
		f["revision"] = "no-ssh"
		f["sources"], f["hosts"] = []any{}, []any{}
		field := map[string]any{}
		if change, ok := q["message_consent"].(map[string]any); ok {
			if change["team"] != "lab" || change["membership"] != device || change["expected_version"] != float64(versions[device]) {
				t.Error("unexpected consent")
				return
			}
			versions[device]++
			enabled[device] = change["enabled"] == true
			field["result"] = "applied"
			for _, conn := range cloud.presences {
				wsjson.Write(context.Background(), conn, map[string]string{"type": "changed"})
			}
		}
		other := "dev_target"
		if device == other {
			other = "dev_client"
		}
		grant := func(d string) string { return fmt.Sprintf("%s-%d", d, versions[d]) }
		var peers []any
		if enabled[device] && enabled[other] && cloud.hosts[other].NodeKey != "" {
			peers = append(peers, map[string]any{"member": other, "name": "Ada", "device": other, "grant": grant(other), "node_key": cloud.hosts[other].NodeKey})
		}
		field["teams"] = []any{map[string]any{"team": "lab", "member": device, "membership": device, "name": "Lab", "version": versions[device], "enabled": enabled[device], "grant": grant(device), "peers": peers}}
		f["messages"] = field
	}
	onHardware(t, "hardware-A", nil)
	start := func(id string) string {
		home := newHome(t)
		signIn(t, home, cloud.URL, id, make([]byte, ed25519.SeedSize))
		runFor(t, daemon.Core{Home: home})
		return home
	}
	a, b := start("dev_client"), start("dev_target")
	waitFor(t, 40*time.Second, "two registered users", func() bool {
		cloud.mu.Lock()
		defer cloud.mu.Unlock()
		return cloud.hosts["dev_target"].Key != "" && cloud.hosts["dev_client"].Key != ""
	})
	enableMessages(t, a)
	enableMessages(t, b)
	return a, b
}

func testCommunication(t *testing.T, n *network) {
	if os.Getuid() == 0 {
		t.Skip("root cannot represent a team member")
	}
	a, b := messageLab(t, n)
	q, origin, fork := newChat(t, a), newChat(t, b), newChat(t, b)
	issue := chatFrame{Op: "contact", Team: "lab", Work: strings.Repeat("a", 32)}
	c := origin.call(issue, "ok").Contact
	ask := chatFrame{Op: "send", Contact: c, Member: "@Ada", Work: issue.Work, Text: "which build?"}
	bad := ask
	bad.Member = "different"
	q.call(bad, "needs_context")
	bad = ask
	bad.Work = strings.Repeat("b", 32)
	// Allow the real network map and the other device's changed lease to arrive.
	waitFor(t, 25*time.Second, "online message peer", func() bool {
		json.NewEncoder(q.c).Encode(ask)
		var result chatFrame
		q.c.SetReadDeadline(time.Now().Add(12 * time.Second))
		if err := q.r.Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result.Status == "pending"
	})
	notice := origin.read("notice")
	take := chatFrame{Op: "take", Notice: notice.Notice}
	fork.call(take, "closed")
	q.call(ask, "not_sent") // occupied slot
	msg := origin.call(take, "ok")
	if msg.Text != ask.Text || msg.Member != "dev_client" || msg.Reply == "" {
		t.Fatal("missing attributed body")
	}
	origin.call(take, "closed")
	q.read("handed")
	q.call(bad, "not_sent")
	answer := chatFrame{Op: "send", Reply: msg.Reply, Text: "build 7"}
	fork.call(answer, "needs_context")
	origin.call(answer, "pending")
	got := q.call(chatFrame{Op: "take", Notice: q.read("notice").Notice}, "ok")
	if got.Text != answer.Text {
		t.Fatal("wrong answer")
	}
	q.read("answered")
	origin.read("handed")
	origin.call(answer, "needs_context")
	for turn := 3; turn <= 6; turn++ {
		q.call(chatFrame{Op: "send", Reply: got.Reply, Text: "follow-up"}, "pending")
		got = origin.call(chatFrame{Op: "take", Notice: origin.read("notice").Notice}, "ok")
		if (got.Reply == "") != (turn == 6) {
			t.Fatalf("incorrect return address at turn %d", turn)
		}
		origin.read("answered")
		q.read("handed")
		q, origin = origin, q
	}
	bad = ask
	bad.Text = strings.Repeat("x", 8193)
	q.call(bad, "not_sent")
	if err := daemon.Proxy(daemon.StateDir(a), "target.om", strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("messaging granted SSH")
	}
	// Three earlier wakes in this direction. The seventh must fail even
	// on a different chat. Reserve the last wake for off before take.
	for range 2 {
		q.call(ask, "pending")
		origin.call(chatFrame{Op: "take", Notice: origin.read("notice").Notice}, "ok")
		q.read("handed")
	}
	q.call(ask, "pending")
	late := origin.read("notice")
	other := newChat(t, b)
	ask.Contact = other.call(issue, "ok").Contact
	q.call(ask, "not_sent")
	if s := setting(t, b, "off"); s.Teams[0].Enabled {
		t.Fatal("local off delayed")
	}
	origin.call(chatFrame{Op: "take", Notice: late.Notice}, "closed")
	q.read("not_sent")
}
