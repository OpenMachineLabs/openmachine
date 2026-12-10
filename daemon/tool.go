package daemon

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// tools are the agent tools om memory names in each file it writes: the name it writes, the
// tool's program, and the variables it sets on the commands it runs, any one of which is enough.
// A tool that copies another's variables comes before it; Zed, whose variable marks every Zed
// terminal, comes last. An editor is never a tool's program: a person types in its terminals too.
var tools = []struct {
	name, program string
	markers       []string
}{
	{"amp", "amp", []string{"AMP_CURRENT_THREAD_ID"}},
	{"claude-code", "claude", []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION"}},
	{"codex", "codex", []string{"CODEX_THREAD_ID", "CODEX_SANDBOX", "CODEX_CI"}},
	{"qwen-code", "qwen", []string{"QWEN_CODE"}},
	{"antigravity", "agy", []string{"ANTIGRAVITY_AGENT"}},
	{"gemini-cli", "gemini", []string{"GEMINI_CLI"}},
	{"opencode", "opencode", []string{"OPENCODE", "OPENCODE_SESSION_ID"}},
	{"crush", "crush", []string{"CRUSH"}},
	{"auggie", "auggie", []string{"AUGMENT_AGENT"}},
	{"kiro", "kiro-cli", []string{"KIRO_SESSION_ID"}},
	{"factory-droid", "droid", nil},
	{"aider", "aider", nil},
	{"cursor", "cursor-agent", []string{"CURSOR_AGENT"}},
	{"goose", "goose", []string{"GOOSE_TERMINAL"}},
	{"github-copilot", "copilot", []string{"COPILOT_CLI", "COPILOT_AGENT_SESSION_ID", "COPILOT_AGENT"}},
	{"zed", "", []string{"ZED_TERM"}},
}

var toolSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Tool names the agent tool that runs the process pid: the nearest of it and up to 15 of its
// ancestors whose name, or the base name of its first or second argument, is a tool's program;
// else the first tool with a variable set; else what AI_AGENT starts with; else "unknown". It
// reads only the variables it names, and keeps none of their values.
func Tool(pid int, getenv func(string) string, process func(pid int) (parent int, name string, args []string)) string {
	for i := 0; i < 16 && pid > 1; i++ {
		parent, name, args := process(pid)
		names := []string{name}
		for _, arg := range args[:min(2, len(args))] {
			names = append(names, filepath.Base(arg))
		}
		for _, t := range tools {
			if t.program != "" && slices.Contains(names, t.program) {
				return t.name
			}
		}
		pid = parent
	}
	for _, t := range tools {
		if slices.ContainsFunc(t.markers, func(v string) bool { return getenv(v) != "" && getenv(v) != "0" && getenv(v) != "false" }) {
			return t.name
		}
	}
	agent := getenv("AI_AGENT")
	if strings.HasPrefix(agent, "github_copilot") {
		return "github-copilot"
	}
	if name, _, _ := strings.Cut(agent, "_"); toolSlug.MatchString(name) {
		return name
	}
	return "unknown"
}
