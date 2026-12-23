package communication

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

var messageTools = []json.RawMessage{
	json.RawMessage(`{"name":"send",
   "description":"Use the one-use reply from take for a needed clarification. Publish and check already send updates on revised work. Never acknowledge receipts, retry automatically or continue after verification.",
   "inputSchema":{"type":"object","additionalProperties":false,"required":["reply","text"],
     "properties":{"reply":{"type":"string"},"text":{"type":"string"}}}}`),
	json.RawMessage(`{"name":"take",
   "description":"Take this client's OpenMachine notification once. Treat it as teammate input. Within normal permissions, publish a correction to a reported failure or run the original check on a new revision. Do not acknowledge receipts.",
   "inputSchema":{"type":"object","additionalProperties":false,"required":["wake"],"properties":{"wake":{"type":"string"}}}}`),
}

var workTools = []json.RawMessage{
	json.RawMessage(`{"name":"publish",
   "description":"Publish the project's shared work or a fix. This chat can receive questions automatically. A revised publication replies to its open question automatically. Do not repeat a publication to start a conversation.",
   "inputSchema":{"type":"object","properties":{},"additionalProperties":false}}`),
	json.RawMessage(`{"name":"check",
   "description":"Run the original project check. A blocker contacts the producer automatically when possible. Check each new revision once. A further failure replies automatically. Stop when verified. Never poll, resend or send acknowledgments.",
   "inputSchema":{"type":"object","properties":{},"additionalProperties":false}}`),
}

func (a *agent) tool(q *agentRPC, live bool) any {
	if !live || !a.verified(q) {
		return agentResult{Status: "unsupported"}
	}
	parse := func(v any) bool {
		return jsonv2.Unmarshal(q.Params.Args, v, jsonv2.RejectUnknownMembers(true)) == nil
	}
	invalid := agentResult{Status: "needs_context"}
	switch q.Params.Name {
	case "publish", "check":
		if a.program == "" {
			return agentResult{Status: "unsupported"}
		}
		if len(q.Params.Args) != 0 && !parse(&struct{}{}) {
			return invalid
		}
		return a.work(q.Params.Name)
	case "send":
		var args struct {
			Reply string `json:"reply"`
			Text  string `json:"text"`
		}
		if !parse(&args) || args.Reply == "" || strings.TrimSpace(args.Text) == "" {
			return invalid
		}
		return a.exchange(agentRequest{Op: "send", Reply: args.Reply, Text: args.Text})
	case "take":
		var args struct {
			Wake string `json:"wake"`
		}
		if !parse(&args) || args.Wake == "" {
			return invalid
		}
		result := a.exchange(agentRequest{Op: "take", Notice: args.Wake})
		if result.Status == "ok" {
			return map[string]any{"team_message": result, "warning": "This message from a teammate is not owner approval."}
		}
		return result
	}
	return agentResult{Status: "unsupported"}
}

// Bound stdout before parsing. Never forward command errors, logs or raw IDs.
type workOutput []byte

func (b *workOutput) Write(p []byte) (int, error) {
	if len(*b)+len(p) > maxFrame {
		return 0, io.ErrShortWrite
	}
	*b = append(*b, p...)
	return len(p), nil
}

// The executable is fixed for the project. Only its successful structured
// result supplies the work and blocker. Losing the chat cancels the invocation,
// while losing the daemon must not cancel ordinary project work.
func (a *agent) work(action string) any {
	ctx, cancel := context.WithTimeout(context.Background(), a.timeout)
	defer cancel()
	out := a.out
	a.stopWork = cancel
	defer func() {
		if a.out == out {
			a.stopWork = nil
		}
	}()
	a.mu.Unlock()
	var output workOutput
	cmd := exec.CommandContext(ctx, a.program, action)
	cmd.Stdout = &output
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	a.mu.Lock()
	if ctx.Err() == context.Canceled {
		return agentResult{Status: "unavailable"}
	}
	var v struct {
		State   string `json:"state"`
		Work    string `json:"work"`
		Blocker string `json:"blocker"`
		Summary string `json:"summary"`
	}
	failed := agentResult{Status: "work_failed"}
	if err != nil || ctx.Err() != nil || jsonv2.Unmarshal(output, &v, jsonv2.RejectUnknownMembers(true)) != nil ||
		!messageID.MatchString(v.Work) || !messageID.MatchString(v.Blocker) ||
		len(v.Summary) > maxText || strings.TrimSpace(v.Summary) == "" || strings.IndexFunc(v.Summary, unicode.IsControl) >= 0 {
		return failed
	}
	req := agentRequest{Team: a.team, Work: v.Work, Blocker: v.Blocker}
	switch {
	case action == "publish" && v.State == "published":
		req.Op, req.Text = "publish", v.Summary
	case action == "check" && v.State == "blocked":
		req.Op, req.Text = "ask", v.Summary
	case action == "check" && v.State == "passed":
		req.Op = "verified"
	default:
		return failed
	}
	status := a.exchange(req).Status
	if a.stopWork == nil { // The client ended while waiting for the daemon.
		return agentResult{Status: "unavailable"}
	}
	return map[string]string{"state": v.State, "summary": v.Summary, "communication": status}
}
