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

func (f *agentFixture) start(command string) net.Conn {
	c, server := net.Pipe()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	f.t.Cleanup(func() { c.Close() })
	go func() {
		defer server.Close()
		daemon.CommunicationAgent(f.home, []string{command}, server, server, io.Discard)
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
	daemon.AgentResult
	Report  json.RawMessage
	Message daemon.AgentResult `json:"team_message"`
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
	if err := dec.Decode(new(daemon.AgentRequest)); err != io.EOF {
		f.t.Fatalf("adapter still connected: %v", err)
	}
}

func TestCodexAgentPrivateReportAndWake(t *testing.T) {
	f := messageFixture(t, "codex", `printf '%s\n' "$@" > "$HOME/queue"`)
	f.mcp("codex")
	const thread = "12345678-1234-1234-1234-123456789abc"
	meta := map[string]string{"threadId": thread, "callId": "export"}
	export := map[string]any{"title": "Check", "outcome": "pass", "team": "red"}
	f.call(meta, "export_report", export)
	c, d := f.connection()
	var issued daemon.AgentRequest
	if d.Decode(&issued) != nil || issued.Op != "contact" || issued.Team != "red" || len(issued.Work) != 32 {
		t.Fatal("missing automatic contact")
	}
	addr := daemon.MessageContact{V: 1, Team: "red", Member: "writer", Device: "mac", Route: strings.Repeat("1", 32)}
	e := json.NewEncoder(c)
	e.Encode(daemon.AgentResult{Status: "ok", Contact: &addr})
	report := f.result("ok").Report
	meta["callId"] = "ask"
	f.call(meta, "send", map[string]any{"report": report, "text": "question"})
	var q daemon.AgentRequest
	if d.Decode(&q) != nil || q.Op != "send" || q.Work != issued.Work || q.Contact == nil || *q.Contact != addr || q.Member != addr.Member || q.Text != "question" {
		t.Fatal("reader did not use the attached origin")
	}
	e.Encode(daemon.AgentResult{Status: "pending", ID: "first"})
	f.result("pending")
	export["public"] = true
	meta["callId"] = "public"
	f.call(meta, "export_report", export)
	public := string(f.result("public").Report)
	if strings.Contains(public, "om_contact") || strings.Contains(public, issued.Work) {
		t.Fatal("public export retained private metadata")
	}
	meta["callId"] = "conflict"
	f.call(meta, "send", map[string]any{"report": report, "reply": "also", "text": "question"})
	f.result("needs_context")

	e.Encode(daemon.AgentResult{Event: true, Status: "notice", Notice: "internal", Text: "private"})
	e.Encode(daemon.AgentResult{Event: true, Status: "handed", ID: "first"})
	var receipt struct {
		Method string
		Params struct{ Data daemon.AgentResult }
	}
	if f.responses.Decode(&receipt) != nil || receipt.Method != "notifications/message" || receipt.Params.Data.Status != "handed" {
		t.Fatal("no local receipt")
	}
	argv, _ := os.ReadFile(filepath.Join(f.home, "queue"))
	wake := regexp.MustCompile(`wake ([a-f0-9]{32})`).FindSubmatch(argv)
	if len(wake) != 2 || !strings.HasPrefix(string(argv), "queue\n--thread\n"+thread+"\n--message\n") || strings.Contains(string(argv), "--resume") || strings.Contains(string(argv), "private") || strings.Contains(string(argv), "internal") {
		t.Fatal("unsafe queue arguments")
	}
	args := map[string]string{"wake": string(wake[1])}
	f.call(map[string]string{"threadId": "00000000-0000-0000-0000-000000000001", "callId": "fork"}, "take", args)
	f.result("unsupported")
	f.call(meta, "take", args) // an already used call ID
	f.result("unsupported")
	meta["callId"] = "take"
	f.call(meta, "take", args)
	var take daemon.AgentRequest
	if d.Decode(&take) != nil || take.Op != "take" || take.Notice != "internal" {
		t.Fatal("notice mismatch")
	}
	e.Encode(daemon.AgentResult{Status: "ok", Team: "red", Device: "mac", Member: "writer", Text: "private", Reply: "next"})
	if m := f.result("").Message; m.Text != "private" || m.Reply != "next" || m.Member != "writer" {
		t.Fatal("missing labeled message")
	}
	meta["callId"] = "again"
	f.call(meta, "take", args)
	f.result("closed")
	meta["callId"] = "reply"
	f.call(meta, "send", map[string]string{"reply": "next", "text": "answer"})
	var reply daemon.AgentRequest
	if d.Decode(&reply) != nil || reply.Reply != "next" || reply.Contact != nil {
		t.Fatal("wrong reply route")
	}
	f.client.Close()
	f.disconnected(d)
}

func TestClaudeAgentCurrentHookAndMonitor(t *testing.T) {
	f := messageFixture(t, "claude", `[ "$1" = "--plugin-dir" ] && [ -r "$2/.claude-plugin/plugin.json" ] || exit 1
echo "$OM_AGENT_DIR"
read -r done`)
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
		in := fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"tool_use_id":%q,"tool_name":"mcp__plugin_openmachine-messages_chat__export_report"}`, event, session, call)
		var out strings.Builder
		if daemon.CommunicationAgent(f.home, []string{"claude-hook"}, strings.NewReader(in), &out, io.Discard) != 0 || out.Len() != 0 {
			t.Fatal("hook failed or changed approvals")
		}
	}
	hook("SessionStart", "original", "")
	hook("PreToolUse", "original", "one")
	export := func(id string) {
		f.call(map[string]string{"claudecode/toolUseId": id}, "export_report", map[string]string{"title": "test", "outcome": "pass", "team": "red"})
	}
	export("wrong")
	if strings.Contains(string(f.result("unsupported").Report), "om_contact") {
		t.Fatal("unverified contact")
	}
	export("one")
	c, d := f.connection()
	var req daemon.AgentRequest
	if d.Decode(&req) != nil || req.Op != "contact" {
		t.Fatal("no contact")
	}
	e := json.NewEncoder(c)
	e.Encode(daemon.AgentResult{Status: "unavailable"})
	f.result("unavailable")
	e.Encode(daemon.AgentResult{Event: true, Status: "notice", Notice: "internal"})
	wake, _ := bufio.NewReader(monitor).ReadString('\n')
	if !strings.Contains(wake, "wake ") || strings.Contains(wake, "internal") {
		t.Fatal("monitor missing or exposed notice")
	}
	hook("PreToolUse", "original", "stale")
	hook("SessionEnd", "original", "")
	f.disconnected(d)
	hook("SessionStart", "cleared", "")
	export("stale")
	f.result("unsupported")
	hook("PreToolUse", "cleared", "two")
	export("two")
	_, d = f.connection()
	if d.Decode(&req) != nil {
		t.Fatal("no fresh binding")
	}
	monitor.Close()
	f.disconnected(d)
	f.result("unavailable")
}
