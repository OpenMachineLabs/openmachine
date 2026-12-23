package communication

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/local"
	"github.com/OpenMachineLabs/openmachine/daemon/internal/state"
)

const claudePrefix = "mcp__plugin_openmachine-messages_chat__"

// This plugin is private to one launch. It changes no installed plugin,
// permission setting or hook decision. The monitor receives only fixed wakes.
const claudeManifest = `{
  "name":"openmachine-messages", "version":"1.0.0", "author":{"name":"OpenMachine"},
  "description":"AI messages for this interactive OpenMachine session",
  "mcpServers":{"chat":{"command":"${OM_AGENT_EXE}","args":["communication","claude-mcp"]}},
  "experimental":{"monitors":[{"name":"openmachine","command":"exec \"$OM_AGENT_EXE\" communication claude-monitor","description":"OpenMachine team message notices"}]},
  "hooks":{
    "SessionStart":[{"hooks":[{"type":"command","command":"\"$OM_AGENT_EXE\" communication claude-hook"}]}],
    "SessionEnd":[{"hooks":[{"type":"command","command":"\"$OM_AGENT_EXE\" communication claude-hook"}]}],
    "PreToolUse":[{"matcher":"` + claudePrefix + `.*","hooks":[{"type":"command","command":"\"$OM_AGENT_EXE\" communication claude-hook"}]}]
  }
}`

type claudeHook struct {
	Event   string `json:"hook_event_name"`
	Session string `json:"session_id"`
	Source  string `json:"source"`
	Agent   string `json:"agent_id"`
	Tool    string `json:"tool_name"`
	Call    string `json:"tool_use_id"`
}

func (a *agent) claude(args []string, in io.Reader, out, stderr io.Writer) int {
	unavailable := func() int {
		fmt.Fprintln(stderr, "om communication: interactive Claude Code integration unavailable")
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		return unavailable()
	}
	dir, err := os.MkdirTemp("", "om-")
	if err != nil {
		return unavailable()
	}
	defer os.RemoveAll(dir)
	manifest := filepath.Join(dir, ".claude-plugin")
	if os.Mkdir(manifest, 0700) != nil || os.WriteFile(filepath.Join(manifest, "plugin.json"), []byte(claudeManifest), 0600) != nil {
		return unavailable()
	}
	ln, err := local.Listen(&state.Store{Dir: dir})
	if err != nil {
		return unavailable()
	}
	defer ln.Close()
	a.proofs = make(map[string]claudeHook)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go a.claudeConnection(c)
		}
	}()
	cmd := exec.Command("claude", append([]string{"--plugin-dir", dir}, args...)...)
	cmd.Env = append(os.Environ(), "OM_AGENT_DIR="+dir, "OM_AGENT_EXE="+self)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, stderr
	err = cmd.Run()
	a.mu.Lock()
	a.endSession()
	a.mu.Unlock()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			return e.ExitCode()
		}
		return unavailable()
	}
	return 0
}

// Each plugin component runs as the ordinary user. Only the tools carry
// message bodies. The hooks send the current identity, never the prompt,
// transcript, or tool input, and print no permission override.
func claudePlugin(kind string, in io.Reader, out io.Writer) int {
	dir := os.Getenv("OM_AGENT_DIR")
	if dir == "" {
		return 1
	}
	c, err := local.Dial(dir)
	if err != nil {
		return 1
	}
	defer c.Close()
	if _, err := fmt.Fprintln(c, kind); err != nil {
		return 1
	}
	switch kind {
	case "claude-mcp":
		go func() { io.Copy(c, in); c.CloseWrite() }()
	case "claude-hook":
		var h claudeHook
		if json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&h) != nil || json.NewEncoder(c).Encode(h) != nil {
			return 1
		}
		out = io.Discard
	}
	if _, err := io.Copy(out, c); err != nil {
		return 1
	}
	return 0
}

func (a *agent) claudeConnection(c net.Conn) {
	defer c.Close()
	if !local.PersonalClient(c) {
		return
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	r := bufio.NewReader(c)
	kind, err := r.ReadSlice('\n')
	if err != nil {
		return
	}
	switch string(kind) {
	case "claude-mcp\n":
		c.SetReadDeadline(time.Time{})
		a.serve(r, c)
	case "claude-monitor\n":
		c.SetReadDeadline(time.Time{})
		a.mu.Lock()
		if a.monitor != nil {
			a.mu.Unlock()
			return
		}
		a.monitor = c
		a.mu.Unlock()
		io.Copy(io.Discard, r)
		a.mu.Lock()
		a.monitor = nil
		a.endSession()
		a.mu.Unlock()
	case "claude-hook\n":
		var h claudeHook
		if json.NewDecoder(r).Decode(&h) != nil || h.Session == "" || h.Agent != "" {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		switch h.Event {
		case "SessionStart":
			if h.Source == "fork" && a.session != "" || h.Source == "compact" && h.Session == a.session {
				return
			}
			a.endSession()
			a.session = h.Session
		case "SessionEnd":
			if h.Session == a.session {
				a.endSession()
				a.session = ""
			}
		case "PreToolUse":
			if h.Session == a.session && h.Call != "" && a.monitor != nil && a.out != nil {
				a.proofs[h.Call] = h
			}
		}
	}
}
