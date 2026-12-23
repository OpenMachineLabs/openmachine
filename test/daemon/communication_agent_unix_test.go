//go:build !windows

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// Exercise the user-facing stdio adapter against a disposable daemon socket.
// Fake only the client commands. In particular, never queue a real prompt.
type agentFixture struct {
	t         *testing.T
	home      string
	listener  *net.UnixListener
	client    net.Conn
	responses *json.Decoder
	next      int
}

func messageFixture(t *testing.T, command, body string) *agentFixture {
	home := newHome(t)
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("OM_COMMUNICATION_TEAM", "red")
	t.Setenv("OM_COMMUNICATION_WORK", filepath.Join(home, "project tool"))
	if err := os.WriteFile(filepath.Join(home, command), []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	dir := daemon.StateDir(home)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, socketFile), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return &agentFixture{t: t, home: home, listener: ln}
}

// The space in the executable path and the argument count check the direct
// invocation of the project tool with one fixed action.
func (f *agentFixture) project(body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.home, "project tool"), []byte("#!/bin/sh\n[ \"$#\" -eq 1 ] || exit 1\n"+body), 0700); err != nil {
		f.t.Fatal(err)
	}
}

func (f *agentFixture) start(command string) net.Conn {
	c, server := net.Pipe()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	f.t.Cleanup(func() { c.Close() })
	go func() {
		defer server.Close()
		daemon.Communication(f.home, []string{command}, server, server, io.Discard)
	}()
	return c
}

func (f *agentFixture) mcp(command string) {
	f.client = f.start(command)
	f.responses = json.NewDecoder(f.client)
	fmt.Fprintln(f.client, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	var reply struct {
		Result struct{ ProtocolVersion string }
	}
	if f.responses.Decode(&reply) != nil || reply.Result.ProtocolVersion != "2025-11-25" {
		f.t.Fatal("MCP initialization")
	}
}

func (f *agentFixture) call(meta map[string]string, name string, args any) {
	f.t.Helper()
	f.next++
	if err := json.NewEncoder(f.client).Encode(map[string]any{
		"jsonrpc": "2.0", "id": f.next, "method": "tools/call",
		"params": map[string]any{"_meta": meta, "name": name, "arguments": args},
	}); err != nil {
		f.t.Fatal(err)
	}
}

type agentOutput struct {
	chatFrame
	State, Summary, Communication string
	Message                       chatFrame `json:"team_message"`
}

func (f *agentFixture) result(want string) agentOutput {
	f.t.Helper()
	var r struct {
		ID     int
		Result struct{ Content []struct{ Text string } }
	}
	if err := f.responses.Decode(&r); err != nil {
		f.t.Fatal(err)
	}
	var v agentOutput
	if r.ID != f.next || len(r.Result.Content) != 1 || json.Unmarshal([]byte(r.Result.Content[0].Text), &v) != nil || v.Status != want {
		f.t.Fatalf("got %#v, want %q", r, want)
	}
	return v
}

func (f *agentFixture) connection() (net.Conn, *json.Decoder) {
	f.t.Helper()
	f.listener.SetDeadline(time.Now().Add(3 * time.Second))
	c, err := f.listener.Accept()
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	if line, _ := r.ReadString('\n'); line != "communication-agent\n" {
		f.t.Fatal("missing agent handshake")
	}
	return c, json.NewDecoder(r)
}

func (f *agentFixture) disconnected(dec *json.Decoder) {
	f.t.Helper()
	if err := dec.Decode(new(chatFrame)); err != io.EOF {
		f.t.Fatalf("adapter still connected: %v", err)
	}
}

const (
	codexID       = "12345678-1234-1234-1234-123456789abc"
	publicationID = "123456789abcdef0123456789abcdef0"
	blockerID     = "abcdef0123456789abcdef0123456789"
	published     = `{"state":"published","work":"` + publicationID + `","blocker":"` + blockerID + `","summary":"New build"}`
)

func TestCodexAgentWorkAndWake(t *testing.T) {
	f := messageFixture(t, "codex", `printf '%s\n' "$@" > "$HOME/queue"`)
	f.project(`case "$1" in
 publish) echo '` + published + `';;
 check) echo '{"state":"blocked","work":"` + publicationID + `","blocker":"` + blockerID + `","summary":"Incompatible schema"}';;
 *) exit 1;;
esac`)
	f.mcp("codex")
	meta := map[string]string{"threadId": codexID, "callId": "published"}
	f.call(meta, "publish", struct{}{})
	c, d := f.connection()
	var issued chatFrame
	if d.Decode(&issued) != nil || issued != (chatFrame{Op: "publish", Team: "red", Work: publicationID, Blocker: blockerID, Text: "New build"}) {
		t.Fatal("publication did not bind the project-supplied IDs")
	}
	e := json.NewEncoder(c)
	e.Encode(chatFrame{Status: "ok"})
	if v := f.result(""); v.State != "published" || v.Summary != "New build" || v.Communication != "ok" || v.Work != "" || v.Blocker != "" {
		t.Fatal("unexpected publication result")
	}
	meta["callId"] = "check"
	f.call(meta, "check", struct{}{})
	var q chatFrame
	if d.Decode(&q) != nil || q != (chatFrame{Op: "ask", Team: "red", Work: publicationID, Blocker: blockerID, Text: "Incompatible schema"}) {
		t.Fatal("check did not ask about the affected publication")
	}
	e.Encode(chatFrame{Status: "pending", ID: "first"})
	if v := f.result(""); v.State != "blocked" || v.Communication != "pending" {
		t.Fatal("missing check status")
	}
	meta["callId"] = "forged"
	f.call(meta, "send", map[string]string{"work": publicationID, "text": "question"})
	f.result("needs_context")

	e.Encode(chatFrame{Event: true, Status: "notice", Notice: "internal", Text: "private"})
	e.Encode(chatFrame{Event: true, Status: "handed", ID: "first"})
	var receipt struct {
		Method string
		Params struct{ Data chatFrame }
	}
	if f.responses.Decode(&receipt) != nil || receipt.Method != "notifications/message" || receipt.Params.Data.Status != "handed" {
		t.Fatal("no local receipt")
	}
	argv, _ := os.ReadFile(filepath.Join(f.home, "queue"))
	wake := regexp.MustCompile(`wake ([a-f0-9]{32})`).FindSubmatch(argv)
	if len(wake) != 2 || !strings.HasPrefix(string(argv), "queue\n--thread\n"+codexID+"\n--message\n") || strings.Contains(string(argv), "--resume") || strings.Contains(string(argv), "private") || strings.Contains(string(argv), "internal") {
		t.Fatal("unsafe queue arguments")
	}
	args := map[string]string{"wake": string(wake[1])}
	f.call(map[string]string{"threadId": "00000000-0000-0000-0000-000000000001", "callId": "fork"}, "take", args)
	f.result("unsupported")
	f.call(meta, "take", args) // an already used call ID
	f.result("unsupported")
	meta["callId"] = "take"
	f.call(meta, "take", args)
	var take chatFrame
	if d.Decode(&take) != nil || take.Op != "take" || take.Notice != "internal" {
		t.Fatal("notice mismatch")
	}
	e.Encode(chatFrame{Status: "ok", Team: "red", Device: "mac", Member: "writer", Text: "private", Reply: "next"})
	if m := f.result("").Message; m.Text != "private" || m.Reply != "next" || m.Member != "writer" {
		t.Fatal("missing labeled message")
	}
	meta["callId"] = "again"
	f.call(meta, "take", args)
	f.result("closed")
	meta["callId"] = "reply"
	f.call(meta, "send", map[string]string{"reply": "next", "text": "answer"})
	var reply chatFrame
	if d.Decode(&reply) != nil || reply != (chatFrame{Op: "send", Reply: "next", Text: "answer"}) {
		t.Fatal("wrong reply route")
	}
	e.Encode(chatFrame{Status: "pending"})
	f.result("pending")
	const changed = "456789abcdef0123456789abcdef0123"
	f.project(`echo '{"state":"passed","work":"` + changed + `","blocker":"` + blockerID + `","summary":"Compatible"}'`)
	meta["callId"] = "after-fix"
	f.call(meta, "check", struct{}{})
	var passed chatFrame
	if d.Decode(&passed) != nil || passed != (chatFrame{Op: "verified", Team: "red", Work: changed, Blocker: blockerID}) {
		t.Fatal("passed revision did not verify the original blocker")
	}
	f.client.Close()
	f.disconnected(d)
}

func TestCodexAgentRejectsInvalidWork(t *testing.T) {
	f := messageFixture(t, "codex", "exit 1")
	f.project("exit 1")
	f.mcp("codex")
	meta := map[string]string{"threadId": codexID, "callId": "injected"}
	f.call(meta, "publish", map[string]string{"command": "other", "team": "elsewhere", "work": publicationID})
	f.result("needs_context")
	for i, body := range []string{
		`echo '` + published + `'; exit 1`,
		`echo '` + strings.Replace(published, "published", "blocked", 1) + `'`,
		`echo '` + strings.Replace(published, blockerID, "unknown", 1) + `'`,
		`echo '` + strings.Replace(published, `{"state"`, `{"extra":"raw log","state"`, 1) + `'`,
	} {
		meta["callId"] = fmt.Sprint(i)
		f.project(body)
		f.call(meta, "publish", struct{}{})
		if v := f.result("work_failed"); v.Summary != "" || v.Text != "" || v.Communication != "" {
			t.Fatal("exposed invalid result")
		}
	}
	// Work still runs when the daemon is unavailable.
	f.listener.Close()
	f.project(`echo '` + published + `'`)
	meta["callId"] = "local"
	f.call(meta, "publish", struct{}{})
	if v := f.result(""); v.State != "published" || v.Summary != "New build" || v.Communication != "unavailable" {
		t.Fatal("lost local work result")
	}
}

func TestClaudeAgentCurrentHookAndMonitor(t *testing.T) {
	f := messageFixture(t, "claude", `[ "$1" = "--plugin-dir" ] && [ -r "$2/.claude-plugin/plugin.json" ] || exit 1
echo "$OM_AGENT_DIR"
read -r done`)
	f.project(`echo '` + published + `'`)
	launch := f.start("claude")
	line, err := bufio.NewReader(launch).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(line)
	t.Setenv("OM_AGENT_DIR", dir)
	monitor, err := dialSocket(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer monitor.Close()
	fmt.Fprintln(monitor, "claude-monitor")
	monitor.SetDeadline(time.Now().Add(5 * time.Second))
	f.mcp("claude-mcp")
	hook := func(event, session, call string) {
		t.Helper()
		in := fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"tool_use_id":%q,"tool_name":"mcp__plugin_openmachine-messages_chat__publish"}`, event, session, call)
		var out strings.Builder
		if daemon.Communication(f.home, []string{"claude-hook"}, strings.NewReader(in), &out, io.Discard) != 0 || out.Len() != 0 {
			t.Fatal("hook failed or changed approvals")
		}
	}
	hook("SessionStart", "original", "")
	hook("PreToolUse", "original", "one")
	publish := func(id string) {
		f.call(map[string]string{"claudecode/toolUseId": id}, "publish", struct{}{})
	}
	publish("wrong")
	f.result("unsupported")
	publish("one")
	c, d := f.connection()
	var req chatFrame
	if d.Decode(&req) != nil || req.Op != "publish" {
		t.Fatal("no publication")
	}
	e := json.NewEncoder(c)
	e.Encode(chatFrame{Status: "ok"})
	f.result("")
	e.Encode(chatFrame{Event: true, Status: "notice", Notice: "internal"})
	wake, _ := bufio.NewReader(monitor).ReadString('\n')
	if !strings.Contains(wake, "wake ") || strings.Contains(wake, "internal") {
		t.Fatal("monitor missing or exposed notice")
	}
	hook("PreToolUse", "original", "stale")
	hook("PreToolUse", "original", "running")
	f.project(`: > "$HOME/started"
exec /bin/sleep 10`)
	publish("running")
	waitFor(t, time.Second, "project tool started", func() bool { _, err := os.Stat(filepath.Join(f.home, "started")); return err == nil })
	hook("SessionEnd", "original", "")
	f.disconnected(d)
	f.result("unavailable")
	hook("SessionStart", "cleared", "")
	f.project(`echo '` + published + `'`)
	publish("stale")
	f.result("unsupported")
	hook("PreToolUse", "cleared", "two")
	publish("two")
	_, d = f.connection()
	if d.Decode(&req) != nil {
		t.Fatal("no fresh binding")
	}
	monitor.Close()
	f.disconnected(d)
	if v := f.result("unavailable"); v.Summary != "" {
		t.Fatal("monitor loss released an old result")
	}
}
