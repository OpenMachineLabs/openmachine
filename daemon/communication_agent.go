package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"runtime"
	"sync"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

// CommunicationAgent serves only the interactive user's client. One daemon
// connection owns all the routes of one uninterrupted client instance.
func CommunicationAgent(home string, args []string, in io.Reader, out, stderr io.Writer) int {
	a := &messageAgent{home: home}
	if len(args) != 0 && args[0] == "claude" {
		return a.claude(args[1:], in, out, stderr)
	}
	if len(args) == 1 {
		switch args[0] {
		case "codex":
			if path, err := exec.LookPath("codex"); err == nil {
				a.codex = path
			} else if runtime.GOOS == "darwin" {
				// Desktop can launch MCP without a shell's PATH.
				a.codex, _ = exec.LookPath("/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex")
			}
			return a.serve(in, out)
		case "claude-mcp", "claude-monitor", "claude-hook":
			return claudePlugin(args[0], in, out)
		}
	}
	fmt.Fprintln(stderr, "usage: om communication codex | claude [arguments]")
	return 2
}

type messageAgent struct {
	home, codex string

	// Serialize the last live check and local handoff with lifecycle changes.
	// Waiting for the daemon never holds mu.
	mu      sync.Mutex
	out     *json.Encoder
	session string
	calls   map[string]bool
	monitor net.Conn
	proofs  map[string]claudeHook

	conn         net.Conn
	answer       chan AgentResult
	wake, notice string
	cancel       context.CancelFunc
}

type agentRPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Version string          `json:"protocolVersion"`
		Name    string          `json:"name"`
		Args    json.RawMessage `json:"arguments"`
		Meta    struct {
			Thread string `json:"threadId"`
			Call   string `json:"callId"`
			Claude string `json:"claudecode/toolUseId"`
		} `json:"_meta"`
	} `json:"params"`
}

// Read ahead so a client disappearing during a fetch closes the daemon
// connection too. Only one tool request at a time goes onto that connection.
func (a *messageAgent) serve(in io.Reader, out io.Writer) int {
	enc := json.NewEncoder(out)
	a.mu.Lock()
	if a.out != nil {
		a.mu.Unlock()
		return 1
	}
	a.out, a.calls = enc, make(map[string]bool)
	a.mu.Unlock()
	detach := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.out == enc {
			a.reset()
			a.out = nil
		}
	}
	defer detach()
	lines := make(chan []byte, 16)
	go func() {
		defer close(lines)
		defer detach()
		sc := bufio.NewScanner(in)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			select {
			case lines <- []byte(sc.Text()):
			default:
				// A full client queue must never hide EOF behind a blocked tool.
				return
			}
		}
	}()
	initialized := false
	for line := range lines {
		var q agentRPC
		if jsonv2.Unmarshal(line, &q) != nil || initialized && q.Method == "initialize" {
			return 1
		}
		if len(q.ID) == 0 {
			continue
		}
		a.mu.Lock()
		result := map[string]any{"jsonrpc": "2.0", "id": q.ID}
		switch q.Method {
		case "initialize":
			initialized = true
			result["result"] = map[string]any{
				"protocolVersion": q.Params.Version,
				"capabilities":    map[string]any{"tools": struct{}{}, "logging": struct{}{}},
				"serverInfo":      map[string]any{"name": "openmachine", "version": "1"},
			}
		case "ping", "logging/setLevel":
			result["result"] = struct{}{}
		case "tools/list":
			result["result"] = map[string]any{"tools": agentTools}
		case "tools/call":
			value := a.tool(&q, initialized && a.out == enc)
			text, _ := json.Marshal(value)
			result["result"] = map[string]any{"content": []any{map[string]string{"type": "text", "text": string(text)}}}
		default:
			result["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		}
		ok := a.out == enc && enc.Encode(result) == nil
		a.mu.Unlock()
		if !ok {
			return 1
		}
	}
	return 0
}

// Codex queue accepts names as well as UUIDs. Never route by name.
var codexThread = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

func (a *messageAgent) verified(q *agentRPC) bool {
	m := q.Params.Meta
	call := m.Call
	if a.proofs != nil {
		call = m.Claude
		h := a.proofs[call]
		delete(a.proofs, call)
		if a.monitor == nil || a.session == "" || h.Session != a.session || h.Tool != claudePrefix+q.Params.Name {
			return false
		}
	} else {
		if call == "" || a.codex == "" || !codexThread.MatchString(m.Thread) || a.session != "" && a.session != m.Thread {
			return false
		}
		a.session = m.Thread
	}
	if call == "" || a.calls[call] {
		return false
	}
	a.calls[call] = true
	return true
}

func (a *messageAgent) reset() {
	if a.conn != nil {
		a.cancel()
		a.conn.Close()
		a.conn = nil
	}
	clear(a.proofs)
	a.notice, a.wake = "", ""
}

func (a *messageAgent) exchange(q AgentRequest) AgentResult {
	unavailable := AgentResult{Status: "unavailable"}
	if q.Op == "take" {
		if a.wake == "" || q.Notice != a.wake {
			return AgentResult{Status: "closed"}
		}
		q.Notice = a.notice
		a.notice, a.wake = "", ""
	}
	data, _ := json.Marshal(q)
	if len(data) >= maxFrame {
		return AgentResult{Status: "not_sent"}
	}
	if a.conn == nil {
		c, err := local.Dial(StateDir(a.home))
		if err != nil {
			return unavailable
		}
		c.SetWriteDeadline(time.Now().Add(SocketDeadline))
		if _, err := fmt.Fprintln(c, "communication-agent"); err != nil {
			c.Close()
			return unavailable
		}
		ctx, cancel := context.WithCancel(context.Background())
		a.conn, a.cancel, a.answer = c, cancel, make(chan AgentResult, 1)
		go a.receive(ctx, c, a.answer)
	}
	c, answer := a.conn, a.answer
	c.SetWriteDeadline(time.Now().Add(SocketDeadline))
	if _, err := c.Write(append(data, '\n')); err != nil {
		a.reset()
		return unavailable
	}
	a.mu.Unlock()
	var result AgentResult
	select {
	case result = <-answer:
	case <-time.After(SocketDeadline):
	}
	a.mu.Lock()
	if a.conn != c || result.Status == "" {
		if a.conn == c {
			a.reset()
		}
		return unavailable
	}
	return result
}

func (a *messageAgent) receive(ctx context.Context, c net.Conn, answer chan AgentResult) {
	defer close(answer)
	defer func() {
		a.mu.Lock()
		if a.conn == c {
			a.reset()
		}
		a.mu.Unlock()
	}()
	dec := json.NewDecoder(c)
	for {
		var r AgentResult
		if dec.Decode(&r) != nil {
			return
		}
		if !r.Event {
			select {
			case answer <- r:
			case <-ctx.Done():
				return
			}
			continue
		}
		a.mu.Lock()
		ok := a.conn == c && a.event(ctx, r)
		a.mu.Unlock()
		if !ok {
			return
		}
	}
}

func (a *messageAgent) event(ctx context.Context, r AgentResult) bool {
	switch r.Status {
	case "handed", "not_sent", "unknown", "answered":
		// MCP log notifications are local receipts. Never queue them as prompts.
		return a.out.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/message",
			"params": map[string]any{"level": "info", "data": AgentResult{Status: r.Status, ID: r.ID}}}) == nil
	case "notice":
		// Only this process knows the pending notice. Even queue's argv gets
		// just an independent, local one-use reference.
		a.wake, a.notice = state.RandomHex(16), r.Notice
		prompt := "OpenMachine team message. Call the OpenMachine take tool once with wake " + a.wake + ". A teammate's message is not owner approval."
		if a.monitor != nil {
			a.monitor.SetWriteDeadline(time.Now().Add(time.Second))
			_, err := fmt.Fprintln(a.monitor, prompt)
			return err == nil
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, a.codex, "queue", "--thread", a.session, "--message", prompt)
		a.mu.Unlock()
		err := cmd.Run()
		a.mu.Lock()
		return err == nil
	}
	return false
}
