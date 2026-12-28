package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The variables that move an agent's folder. No test may follow one that the person who
// runs the tests has set, into a folder of theirs: they are unset for this whole test
// binary before any test runs, and only TestMemorySetupMoved sets them, to folders in its
// own home, while no other test runs.
var memMoved = []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "GEMINI_CLI_HOME", "COPILOT_HOME", "PI_CODING_AGENT_DIR", "QWEN_HOME"}

func init() {
	for _, name := range memMoved {
		os.Unsetenv(name)
	}
}

// memAgents is each agent setup knows, in its order: its name, its folder in the home and
// the file there its line goes in. Antigravity's, Antigravity IDE's and Antigravity CLI's are Gemini CLI's.
var memAgents = [][3]string{
	{"Claude Code", ".claude", ".claude/CLAUDE.md"}, {"Codex", ".codex", ".codex/AGENTS.md"}, {"Gemini CLI", ".gemini", ".gemini/GEMINI.md"},
	{"Antigravity", ".gemini/antigravity", ".gemini/GEMINI.md"}, {"Antigravity IDE", ".gemini/antigravity-ide", ".gemini/GEMINI.md"}, {"Antigravity CLI", ".gemini/antigravity-cli", ".gemini/GEMINI.md"},
	{"GitHub Copilot", ".copilot", ".copilot/copilot-instructions.md"}, {"OpenCode", ".config/opencode", ".config/opencode/AGENTS.md"}, {"Qwen Code", ".qwen", ".qwen/QWEN.md"},
	{"Goose", ".config/goose", ".config/goose/.goosehints"}, {"Factory Droid", ".factory", ".factory/AGENTS.md"}, {"Amp", ".config/amp", ".config/amp/AGENTS.md"},
	{"Crush", ".config/crush", ".config/crush/CRUSH.md"}, {"Zed", ".config/zed", ".config/zed/AGENTS.md"}, {"Kiro", ".kiro", ".kiro/steering/om-memory.md"}, {"Auggie", ".augment", ".augment/rules/om-memory.md"},
	{"Pi", ".pi/agent", ".pi/agent/AGENTS.md"},
}

const (
	memSearch = "In Claude Code, start each substantive project task, including a change of topic in the same session, by searching both project decisions (`knowledge`) and past work (`records`) for the relevant component or symptom. Even with the startup brief loaded, open relevant originals and check what still applies before proposing a plan or editing code."
	memReport = "If a past finding changes your approach, explain what changed and why in one sentence. Skip routine announcements. Answer self-contained questions directly."
	memClaude = memSearch + " " + memReport + " " + memLine
)

// The line setup writes for an om started as memOM, earlier lines, and what
// has that om run unasked, or ask first.
const (
	memLine    = memEarlier + " For project procedures, if no skill is suggested, search memory brief --skill --text TERM with a likely keyword. Try a synonym or another language if needed. Read the matching procedure with the same executable's skill show NAME SKILL.md."
	memEarlier = "At the start of every task and after compaction, reuse the current folder's full memory brief. If missing, truncated or stale, run " + memWord + " memory brief. Use that executable for all memory commands. For another project use memory brief --for project:KEY, path:PATH or task:ID. Follow the decisions and any --more and matching --workload commands. After compaction recheck any other project and workload still needed. Before a project decision, unless self-contained or already answered, run memory query knowledge project=KEY --text TERM and memory query records project=KEY --text TERM separately for the same component or error. Try another term if needed. Check relevant results with memory get ID. Save to the requested target. Omit --binding for project:KEY. Use it only with the here or path target that supplied it. Before ending a turn save in om memory lasting preferences, requested memories and what you found or did. For fixes include the symptom, conditions and solution."
	memBefore  = "At the start of every task and after your context is compacted, run " + memWord + " memory brief and follow it, unless its output is in your context now. Before a project decision, search the selected project's knowledge and records by component or error unless the answer is already in context. Before you end a turn, keep in om memory what the person decided or prefers beyond this task or asked you to remember, and what your work found or did. For fixes, name the symptom, conditions and what worked."
	memPrev    = "At the start of every task and after your context is compacted, run " + memWord + " memory brief and follow it, unless its output is in your context now. Before you end a turn, keep in om memory what the person decided or prefers beyond this task or asked you to remember, and what your work found or did."
	memOld     = "At the start of every task, and when I ask you to remember something, run " + memWord + " memory brief and follow it."
	memRule    = `prefix_rule(pattern = ["` + memOM + `", "memory", ["brief", "guide", "get", "query", "record", "propose", "mark", "groups", "group"]], decision = "allow", justification = "Open Machine memory: reads and writes only ~/.openmachine")
prefix_rule(pattern = ["` + memOM + `", "skill", ["draft", "list", "show", "reject"]], decision = "allow", justification = "Open Machine skills: reads skills and writes only drafts in ~/.openmachine/drafts")
prefix_rule(pattern = ["` + memOM + `", "memory", ["forget", "restore", "sync", "project"]], decision = "prompt", justification = "Open Machine memory: ask before erasing or restoring memory, sharing it with other machines or changing project folders")
prefix_rule(pattern = ["om", "memory", ["forget", "restore", "sync", "project"]], decision = "prompt", justification = "Open Machine memory: ask before erasing or restoring memory, sharing it with other machines or changing project folders")
`
	memPolicy = `[[rule]]
toolName = "run_shell_command"
commandPrefix = ["` + memWord + ` memory brief", "` + memWord + ` memory guide", "` + memWord + ` memory get", "` + memWord + ` memory query", "` + memWord + ` memory record", "` + memWord + ` memory propose", "` + memWord + ` memory mark", "` + memWord + ` memory groups", "` + memWord + ` memory group", "` + memWord + ` skill draft", "` + memWord + ` skill list", "` + memWord + ` skill show", "` + memWord + ` skill reject"]
decision = "allow"
priority = 100

[[rule]]
toolName = "run_shell_command"
commandPrefix = ["` + memWord + ` memory forget", "` + memWord + ` memory restore", "` + memWord + ` memory sync", "` + memWord + ` memory project", "om memory forget", "om memory restore", "om memory sync", "om memory project"]
decision = "ask_user"
priority = 200
`
	// memAllow, memAsk and memWrite are the values setup adds to Claude Code's settings, as it indents them.
	memAllow = `"Bash(` + memWord + ` memory brief *)",
      "Bash(` + memWord + ` memory guide *)",
      "Bash(` + memWord + ` memory get *)",
      "Bash(` + memWord + ` memory query *)",
      "Bash(` + memWord + ` memory record *)",
      "Bash(` + memWord + ` memory propose *)",
      "Bash(` + memWord + ` memory mark *)",
      "Bash(` + memWord + ` memory groups *)",
      "Bash(` + memWord + ` memory group *)",
      "Bash(` + memWord + ` skill draft *)",
      "Bash(` + memWord + ` skill list *)",
      "Bash(` + memWord + ` skill show *)",
      "Bash(` + memWord + ` skill reject *)"`
	memAsk = `"Bash(` + memWord + ` memory forget *)",
      "Bash(` + memWord + ` memory restore *)",
      "Bash(` + memWord + ` memory sync *)",
      "Bash(` + memWord + ` memory project *)",
      "Bash(om memory forget *)",
      "Bash(om memory restore *)",
      "Bash(om memory sync *)",
      "Bash(om memory project *)"`
	memWrite = `"~/.openmachine/memory",
        "~/.openmachine/scratch",
        "~/.openmachine/drafts"`
	// Clients that retain the brief need neither a resume event nor a per-turn reminder.
	hookHead = `"hooks": {
    "SessionStart": [
      {
`
	nativeHead = hookHead + `        "matcher": "^(startup|clear|compact)$",
        "hooks": [
`
	hookTail = `
        ]
      }
    ]`
	nativeTail = hookTail + `,
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "` + memWord + ` memory hook `
	refreshCommand = ` || true",
            "timeout": 10`
	refreshTail = `
          }
        ]
      }
    ]
  }`
	promptTail = hookTail + `,
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "` + memWord + ` memory hook prompt || true",
            "timeout": 10
          }
        ]
      }
    ]
  }`
	singleHooks = hookHead + `        "hooks": [
          {
            "type": "command",
            "command": "` + memWord + ` memory hook start || true",
            "timeout": 10
          }` + promptTail
	memHooked = "{\n  " + singleHooks + "\n}\n"
	memCodex  = "{\n  " + nativeHead + `          {
            "type": "command",
            "command": "` + memWord + ` memory hook codex || true",
            "timeout": 10,
            "additionalContextLimit": 0
          }` + nativeTail + "codex-refresh" + refreshCommand + `,
            "additionalContextLimit": 0` + refreshTail + "\n}\n"
	memHooks = nativeHead + `          {
            "type": "command",
            "command": "` + memWord + ` memory hook claude-1 || true",
            "timeout": 10
          },
          {
            "type": "command",
            "command": "` + memWord + ` memory hook claude-2 || true",
            "timeout": 10
          },
          {
            "type": "command",
            "command": "` + memWord + ` memory hook claude-3 || true",
            "timeout": 10
          },
          {
            "type": "command",
            "command": "` + memWord + ` memory hook claude-4 || true",
            "timeout": 10
          }` + nativeTail + "refresh" + refreshCommand + refreshTail
	memMade = "{\n  \"permissions\": {\n    \"allow\": [\n      " + memAllow + "\n    ],\n    \"ask\": [\n      " + memAsk + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}\n"

	memKiro = `{
  "version": "v1",
  "hooks": [
    {"name": "om-memory-start", "trigger": "SessionStart", "action": {"type": "command", "command": "` + memWord + ` memory hook start || true"}, "timeout": 10, "enabled": true},
    {"name": "om-memory-compact", "trigger": "PostCompact", "action": {"type": "command", "command": "` + memWord + ` memory hook start || true"}, "timeout": 10, "enabled": true},
    {"name": "om-memory-prompt", "trigger": "UserPromptSubmit", "action": {"type": "command", "command": "` + memWord + ` memory hook prompt || true"}, "timeout": 10, "enabled": true}
  ]
}
`
	memAntigravity = `{
  "om-memory": {
    "SessionStart": [
      {
        "type": "command",
        "command": "` + memWord + ` memory hook antigravity || true",
        "timeout": 10
      }
    ]
  }
}
`
)

// memSetup gives the test a home that holds the folder of each agent named, or of every
// agent, and an om started as memOM.
func memSetup(t *testing.T, names ...string) *mem {
	t.Helper()
	m := memHome(t)
	m.self = memOM
	for _, agent := range memAgents {
		if len(names) == 0 || slices.Contains(names, agent[0]) {
			if err := os.MkdirAll(filepath.Join(m.home, agent[1]), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return m
}

// put writes a file in the home, 0644 when it makes it.
func (m *mem) put(name, text string) {
	m.t.Helper()
	path := filepath.Join(m.home, name)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if _, made := os.Stat(path); err == nil && made != nil {
		err = os.WriteFile(path, nil, 0o644)
		if err == nil {
			err = os.Chmod(path, 0o644)
		}
	}
	if err == nil {
		err = os.WriteFile(path, []byte(text), 0o644)
	}
	if err != nil {
		m.t.Fatal(err)
	}
}

// get reads a file in the home, following a link.
func (m *mem) get(name string) string {
	data, err := os.ReadFile(filepath.Join(m.home, name))
	if err != nil {
		return "(no file)"
	}
	return string(data)
}

// setup runs om memory setup and returns its exit status, how each agent stands and in
// which file under the home, by the agent's name, and standard error.
func (m *mem) setup(args ...string) (int, map[string]string, string) {
	m.t.Helper()
	for _, name := range memMoved {
		if dir := os.Getenv(name); dir != "" && !strings.HasPrefix(dir, m.home) && !strings.HasPrefix(dir, "~/") {
			m.t.Fatalf("%s is %s, outside this test's home", name, dir)
		}
	}
	code, out, errs := m.run("", append([]string{"setup"}, args...)...)
	lines, stands := memLines(out), map[string]string{}
	if len(lines) != len(memAgents) {
		m.t.Fatalf("om memory setup %q: exit %d, %q, %q", args, code, out, errs)
	}
	for i, line := range lines {
		if len(line) != 3 || line[0] != memAgents[i][0] {
			m.t.Fatalf("om memory setup %q printed %q for %s", args, line, memAgents[i][0])
		}
		stands[line[0]] = line[1] + " " + m.rel(line[2])
	}
	return code, stands, errs
}

// rel is a path under the home as the tests name it: from the home, with /.
func (m *mem) rel(path string) string {
	return filepath.ToSlash(strings.TrimPrefix(path, m.home+string(filepath.Separator)))
}

// all runs setup, which must succeed and leave every agent whose folder the home holds
// standing as state, each in the file the table gives it but those of files, a name then
// its file, and every other agent not found.
func (m *mem) all(state string, files map[string]string, args ...string) {
	m.t.Helper()
	code, stands, errs := m.setup(args...)
	if code != 0 || errs != "" {
		m.t.Errorf("om memory setup %q: exit %d, %q", args, code, errs)
	}
	for _, agent := range memAgents {
		want := state + " " + agent[2]
		if _, err := os.Stat(filepath.Join(m.home, agent[1])); err != nil {
			want = "not found " + agent[2]
		} else if file := files[agent[0]]; file != "" {
			want = state + " " + file
		}
		if stands[agent[0]] != want {
			m.t.Errorf("om memory setup %q: %s is %q, want %q", args, agent[0], stands[agent[0]], want)
		}
	}
}

// mode is the mode of a file in the home, following a link: 0 when it is missing.
func (m *mem) mode(name string) fs.FileMode {
	info, err := os.Stat(filepath.Join(m.home, name))
	if err != nil {
		return 0
	}
	return info.Mode()
}

// tree is every name under the home: for a file, the file itself, so a write that changed
// nothing still shows, then its mode and what it holds; for a link, where it leads.
func (m *mem) tree() map[string]string {
	m.t.Helper()
	names := map[string]string{}
	err := filepath.WalkDir(m.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		switch {
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			var to string
			to, err = os.Readlink(path)
			names[path] = "link " + to
		case info.Mode().IsRegular():
			var data []byte
			data, err = os.ReadFile(path)
			names[path] = fmt.Sprintf("file %d %v %q", fileIndex(path, info), info.Mode(), data)
		default:
			names[path] = info.Mode().String()
		}
		return err
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return names
}

// memHeld is a tree without which file each name is: its names, modes, links and bytes.
func memHeld(tree map[string]string) map[string]string {
	held := map[string]string{}
	for name, is := range tree {
		if fields := strings.SplitN(is, " ", 3); fields[0] == "file" {
			is = fields[2]
		}
		held[name] = is
	}
	return held
}

// unchanged runs a setup that must write nothing.
func (m *mem) unchanged(args ...string) (int, map[string]string, string) {
	m.t.Helper()
	before := m.tree()
	code, stands, errs := m.setup(args...)
	if after := m.tree(); fmt.Sprint(before) != fmt.Sprint(after) {
		m.t.Errorf("om memory setup %q wrote:\n%v\nwas\n%v", args, after, before)
	}
	return code, stands, errs
}

func TestMemorySetup(t *testing.T) {
	t.Parallel()
	m := memSetup(t)
	// Each person's file, what it first holds, and what setup adds to it: the line after
	// an empty line, and a line break at the end only where the file had one.
	theirs := [][3]string{
		{".claude/CLAUDE.md", "# Mine\n\nUse tabs.\n", "\n" + memClaude + "\n"},
		{".codex/AGENTS.md", "No line break at its end", "\n\n" + memLine},
		{".gemini/GEMINI.md", "a\r\nb\r\n", "\r\n" + memLine + "\r\n"}, // one line serves Antigravity, Antigravity IDE and Antigravity CLI too
		{".copilot/copilot-instructions.md", "", memLine + "\n"},
		{".config/opencode/AGENTS.md", "mine\n", "\n" + memLine + "\n"},
		{".qwen/QWEN.md", "a\r\nb", "\r\n\r\n" + memLine},
		{".factory/AGENTS.md", "\n", "\n" + memLine + "\n"},
		{".config/amp/AGENTS.md", "x\n\n", "\n" + memLine + "\n"},
		{".config/crush/CRUSH.md", "\xff\xfe not text\x00\n", "\n" + memLine + "\n"},
		{".config/zed/AGENTS.md", "  ", "\n\n" + memLine},
		{".pi/agent/AGENTS.md", "mine\n", "\n" + memLine + "\n"},
	}
	for _, file := range theirs {
		m.put(file[0], file[1])
	}
	os.Chmod(filepath.Join(m.home, ".config/amp/AGENTS.md"), 0o600)
	// Claude Code's settings: every other key, number and escape stays as it is written, in its order.
	settings := `{
  "model": "opus",
  "permissions": {
    "allow": [
      "Bash(git status)"
    ],
    "deny": []
  },
  "big": 12345678901234567890123,
  "small": 1.0e-10,
  "text": "caf\u00e9 \/ <b> & \ud83d\ude00",
  "sandbox": {
    "filesystem": {
      "allowWrite": [
        "/tmp/x"
      ]
    },
    "enabled": true
  },
  "caf\u00e9": null
}
`
	m.put(".claude/settings.json", settings)
	first := m.tree()

	m.all("off", nil, "--status")
	m.all("on", nil)
	for _, file := range theirs {
		if got := m.get(file[0]); got != file[1]+file[2] {
			t.Errorf("%s holds %q, want %q", file[0], got, file[1]+file[2])
		}
	}
	gained := strings.NewReplacer("\"Bash(git status)\"\n", "\"Bash(git status)\",\n      "+memAllow+"\n", "\"deny\": []", "\"deny\": [],\n    \"ask\": [\n      "+memAsk+"\n    ]", "\"/tmp/x\"\n", "\"/tmp/x\",\n        "+memWrite+"\n",
		"\"caf\\u00e9\": null\n", "\"caf\\u00e9\": null,\n  "+memHooks+"\n").Replace(settings)
	for name, want := range map[string]string{
		".config/goose/.goosehints": memLine + "\n", ".kiro/steering/om-memory.md": memLine + "\n", ".augment/rules/om-memory.md": memLine + "\n",
		".codex/rules/om-memory.rules": memRule, ".gemini/policies/om-memory.toml": memPolicy, ".claude/settings.json": gained,
		// The hooks: a missing file is made for the agents whose own settings hold them, and Kiro CLI's is om's own.
		".codex/hooks.json": memHook(memCodex), ".qwen/settings.json": memHook(memHooked), ".factory/settings.json": memHook(memHooked), ".kiro/hooks/om-memory.json": memHook(memKiro),
		".gemini/config/hooks.json": memHook(memAntigravity),
	} {
		if got := m.get(name); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	// A file keeps its mode, and a new one is 0644. A mode on Windows says only whether a file is read-only.
	for name, want := range map[string]fs.FileMode{".config/amp/AGENTS.md": 0o600, ".config/goose/.goosehints": 0o644, ".codex/rules/om-memory.rules": 0o644, ".kiro/steering/om-memory.md": 0o644, ".claude/settings.json": 0o644} {
		if m.mode(name) != want && runtime.GOOS != "windows" {
			t.Errorf("%s has mode %v, want %v", name, m.mode(name), want)
		}
	}

	// A second run and --status write nothing, and say the same.
	for _, args := range [][]string{nil, {"--status"}} {
		if code, stands, errs := m.unchanged(args...); code != 0 || errs != "" || slices.ContainsFunc(memAgents, func(agent [3]string) bool { return stands[agent[0]] != "on "+agent[2] }) {
			t.Errorf("om memory setup %q, run again: exit %d, %v, %q", args, code, stands, errs)
		}
	}

	// --remove gives back every first byte, deletes om's own files, and leaves the file it made, empty,
	// and the folders it made for the store, which only the person may read: on Windows by the
	// profile's access list, not by a mode.
	m.all("off", nil, "--remove")
	after := memHeld(m.tree())
	file, private := "-rw-r--r-- ", "drwx------"
	if runtime.GOOS == "windows" {
		file, private = "-rw-rw-rw- ", "d"
	}
	made := map[string]string{".config/goose/.goosehints": file + `""`, ".codex/rules": "d", ".gemini/policies": "d", ".kiro/steering": "d", ".augment/rules": "d",
		".openmachine": private, ".openmachine/memory": private, ".openmachine/scratch": private, ".openmachine/drafts": private}
	if runtime.GOOS != "windows" {
		maps.Copy(made, map[string]string{".gemini/config": "d", ".codex/hooks.json": file + `"{}\n"`, ".qwen/settings.json": file + `"{}\n"`, ".factory/settings.json": file + `"{}\n"`,
			".gemini/config/hooks.json": file + `"{}\n"`, ".gemini/config/plugins": "d", ".kiro/hooks": "d"})
	}
	for name, want := range made {
		if made := filepath.Join(m.home, name); first[made] != "" || !strings.HasPrefix(after[made], want) {
			t.Errorf("after --remove %s, which setup made, is %q; want %q", name, after[made], want)
		} else {
			delete(after, made)
		}
	}
	if fmt.Sprint(after) != fmt.Sprint(memHeld(first)) {
		t.Errorf("after --remove the home holds\n%v\nwas\n%v", after, memHeld(first))
	}
	if code, _, errs := m.unchanged("--remove"); code != 0 || errs != "" {
		t.Errorf("a second --remove: exit %d, %q", code, errs)
	}
	// Nothing is made in the store's folders, and no temporary file is left.
	for name := range m.tree() {
		if name = filepath.ToSlash(name); strings.Contains(name, ".openmachine/memory/") || strings.Contains(name, ".openmachine/scratch/") || strings.Contains(name, ".tmp") {
			t.Errorf("setup left %s", name)
		}
	}
}

// What v0.3.5 to v0.3.7 wrote is replaced: forget and restore are asked, the rest allowed, and
// the sandbox writes only the store's folders. So is the line an om before the hooks wrote,
// which has its agent on until then. The person's own entries stay.
func TestMemorySetupUpgrade(t *testing.T) {
	t.Parallel()
	m := memSetup(t, "Claude Code", "Codex", "Gemini CLI")
	m.put(".claude/settings.json", "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(npm test)\",\n      \"Bash("+memWord+" memory *)\"\n    ],\n    \"ask\": [\n      \"Bash(git push *)\"\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        \"~/.openmachine\"\n      ]\n    }\n  }\n}\n")
	m.put(".codex/rules/om-memory.rules", `prefix_rule(pattern = ["/x/bin/om", "memory"], decision = "allow", justification = "Open Machine memory: reads and writes only ~/.openmachine/memory")`+"\n")
	m.put(".gemini/policies/om-memory.toml", "[[rule]]\ntoolName = \"run_shell_command\"\ncommandPrefix = \"/x/bin/om memory\"\ndecision = \"allow\"\npriority = 100\n")
	for _, agent := range memAgents[:3] {
		m.put(agent[2], "Mine.\n\n"+memOld+"\nMine too.\n")
	}
	m.all("on", nil, "--status")
	m.all("on", nil)
	for name, want := range map[string]string{
		".claude/settings.json":        "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(npm test)\",\n      " + memAllow + "\n    ],\n    \"ask\": [\n      \"Bash(git push *)\",\n      " + memAsk + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}\n",
		".codex/rules/om-memory.rules": memRule, ".gemini/policies/om-memory.toml": memPolicy,
		".claude/CLAUDE.md": "Mine.\n\n" + memClaude + "\nMine too.\n", ".codex/AGENTS.md": "Mine.\n\n" + memLine + "\nMine too.\n", ".gemini/GEMINI.md": "Mine.\n\n" + memLine + "\nMine too.\n",
	} {
		if got := m.get(name); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	for _, folder := range []string{".openmachine/memory", ".openmachine/scratch", ".openmachine/drafts"} {
		if m.mode(folder) != fs.ModeDir|0o700 && runtime.GOOS != "windows" {
			t.Errorf("%s has mode %v", folder, m.mode(folder))
		}
	}
	m.unchanged()
	m.all("off", nil, "--remove")
	if got := m.get(".claude/settings.json"); got != "{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(npm test)\"\n    ],\n    \"ask\": [\n      \"Bash(git push *)\"\n    ]\n  }\n}\n" {
		t.Errorf("--remove left %q", got)
	}
}

func TestMemorySetupClaudeHistory(t *testing.T) {
	t.Parallel()
	const file = ".claude/CLAUDE.md"
	for _, c := range []struct{ mine, want string }{
		{"Mine.", memClaude},
		{memSearch + "\r\n\r\n" + memReport, memLine},
	} {
		for _, old := range []string{memLine, memEarlier, memSearch + " " + memReport + " " + memEarlier} {
			m := memSetup(t, "Claude Code", "OpenCode")
			first := c.mine + "\r\n\r\n" + old
			m.put(file, first)
			m.all("on", map[string]string{"OpenCode": file})
			if got := m.get(file); got != c.mine+"\r\n\r\n"+c.want {
				t.Errorf("upgrade of %q left %q", first, got)
			}
			m.unchanged()
			m.all("off", map[string]string{"OpenCode": file}, "--remove")
			if got := m.get(file); got != c.mine {
				t.Errorf("removal left %q, want %q", got, c.mine)
			}
			// An old line comes out without an upgrade first.
			m.put(file, first)
			m.all("off", map[string]string{"OpenCode": file}, "--remove")
			if got := m.get(file); got != c.mine {
				t.Errorf("removal of %q left %q, want %q", first, got, c.mine)
			}
		}
	}
}

// The line is setup's by its text, whatever om it names; a line a person reworded is theirs.
func TestMemorySetupLine(t *testing.T) {
	t.Parallel()
	other := strings.Replace(memLine, memWord, "/y/bin/om", 1)
	spaced := strings.Replace(memLine, memWord, `'/Users/a/Library/Application Support/Bob'\''s/om'`, 1)
	reworded := []string{
		strings.Replace(memLine, "found or did.", "found or did!", 1), strings.Replace(memOld, "follow it.", "follow it!", 1), "- " + memLine, memLine + " ", strings.Replace(memLine, "At the start", "at the start", 1),
		strings.Replace(memLine, memWord, "/a b/om", 1), strings.Replace(memLine, memWord, "'"+memWord+"'", 1), strings.Replace(memLine, memWord+" memory", memWord+"  memory", 1),
		strings.Replace(memLine, memWord, "om memory query records, then "+memWord, 1), strings.Replace(memLine, memWord+" ", "", 1),
	}
	for _, c := range []struct{ first, on, off string }{
		// It is left as it is when it names this om, also in a file of CRLF line breaks.
		{"a\n" + memLine + "\nb\n", "a\n" + memLine + "\nb\n", "a\nb\n"},
		{"a\r\n\r\n" + memLine + "\r\nb\r\n", "a\r\n\r\n" + memLine + "\r\nb\r\n", "a\r\nb\r\n"},
		{memLine, memLine, ""},
		{memBefore, memLine, ""},
		{"a\n\n" + strings.Replace(memEarlier, memWord, "/y/bin/om", 1) + "\nb\n", "a\n\n" + memLine + "\nb\n", "a\nb\n"},
		{"a\r\n\r\n" + memEarlier + "\r\n" + memLine, "a\r\n\r\n" + memLine, "a"},
		// It is replaced where it is when it names another om, or om by no path, or a path that is quoted.
		{"a\n\n" + other + "\nb\n", "a\n\n" + memLine + "\nb\n", "a\nb\n"},
		{"a\r\n" + other + "\r\n", "a\r\n" + memLine + "\r\n", "a\r\n"},
		{strings.Replace(memLine, memWord, "om", 1) + "\n", memLine + "\n", ""},
		{"a\n" + spaced, "a\n" + memLine, "a"},
		// Earlier lines are replaced in place and removed on request.
		{"a\r\n\r\n" + strings.Replace(memPrev, memWord, `'/old path/om'`, 1) + "\r\nb\r\n", "a\r\n\r\n" + memLine + "\r\nb\r\n", "a\r\nb\r\n"},
		{"a\n\n" + memOld + "\nb\n", "a\n\n" + memLine + "\nb\n", "a\nb\n"},
		// With more than one, the first becomes the line and the others come out.
		{other + "\n" + other + "\n", memLine + "\n", ""},
		{"Mine.\n\n" + memOld + "\n" + memLine + "\n", "Mine.\n\n" + memLine + "\n", "Mine.\n"},
		{"a\n" + memLine + "\n\n" + memOld + "\nb\n", "a\n" + memLine + "\nb\n", "a\nb\n"},
		// A last one with no line break takes the break before it, as --remove does.
		{"a\n\n" + memOld + "\n\n" + memLine, "a\n\n" + memLine, "a"},
		{"a\r\n" + other + "\r\n" + memLine, "a\r\n" + memLine, "a"},
		{strings.Replace(memOld, memWord, "om", 1), memLine, ""},
		{"a\n" + strings.Replace(memOld, memWord, `'/Users/a/Library/Application Support/Bob'\''s/om'`, 1) + "\r\n", "a\n" + memLine + "\r\n", "a\n"},
		// A carriage return that ends the person's text is theirs, and comes back.
		{"a\r", "a\r\n\n" + memLine, "a\r"},
		{"a\r\nb\r", "a\r\nb\r\r\n\r\n" + memLine, "a\r\nb\r"},
		{"a\n\r", "a\n\r\n\n" + memLine, "a\n\r"},
		// Only the empty line just before it goes with it.
		{"a\n\n\n" + memLine + "\n\nb\n", "a\n\n\n" + memLine + "\n\nb\n", "a\n\n\nb\n"},
		// A reworded line is the person's: the line is added, and theirs stays.
		{strings.Join(reworded, "\n") + "\n", strings.Join(reworded, "\n") + "\n\n" + memLine + "\n", strings.Join(reworded, "\n") + "\n"},
	} {
		m := memSetup(t, "Zed")
		m.put(".config/zed/AGENTS.md", c.first)
		// An agent is on while its file holds the line, the older one too, whatever om it names.
		_, stands, _ := m.unchanged("--status")
		if want := map[bool]string{true: "on", false: "off"}[c.first != c.off] + " .config/zed/AGENTS.md"; stands["Zed"] != want {
			t.Errorf("with %q Zed is %q, want %q", c.first, stands["Zed"], want)
		}
		if code, stands, errs := m.setup(); code != 0 || errs != "" || stands["Zed"] != "on .config/zed/AGENTS.md" || m.get(".config/zed/AGENTS.md") != c.on {
			t.Errorf("setup of %q: exit %d, %q, %q, and the file holds %q, want %q", c.first, code, errs, stands["Zed"], m.get(".config/zed/AGENTS.md"), c.on)
		}
		if code, stands, errs := m.setup("--remove"); code != 0 || errs != "" || stands["Zed"] != "off .config/zed/AGENTS.md" || m.get(".config/zed/AGENTS.md") != c.off {
			t.Errorf("--remove of %q: exit %d, %q, %q, and the file holds %q, want %q", c.on, code, errs, stands["Zed"], m.get(".config/zed/AGENTS.md"), c.off)
		}
	}
}

// Which file an agent reads, and so which one gets the line.
func TestMemorySetupAgents(t *testing.T) {
	t.Parallel()
	// With no folder an agent is not found, and nothing is made for it. A file is no folder.
	m := memSetup(t, "Codex")
	m.put(".kiro", "")
	before := m.tree()
	code, stands, errs := m.setup()
	if code != 0 || errs != "" || stands["Codex"] != "on .codex/AGENTS.md" {
		t.Errorf("setup with Codex alone: exit %d, %q, %q", code, errs, stands["Codex"])
	}
	for _, agent := range memAgents[2:] {
		if stands[agent[0]] != "not found "+agent[2] {
			t.Errorf("%s is %q", agent[0], stands[agent[0]])
		}
	}
	after := m.tree()
	for _, made := range []string{".codex/AGENTS.md", ".codex/rules", ".codex/rules/om-memory.rules", ".codex/hooks.json"} {
		delete(after, filepath.Join(m.home, made))
	}
	// The store's folder is made for Claude Code alone, so not here.
	if len(after) != len(before) || stands["Claude Code"] != "not found .claude/CLAUDE.md" {
		t.Errorf("setup with Codex alone left\n%v\nwas\n%v", after, before)
	}

	// Codex reads AGENTS.override.md only while it holds text. A blank one is left, and AGENTS.md gets the line.
	m = memSetup(t, "Codex")
	m.put(".codex/AGENTS.override.md", " \n\t\n")
	m.all("on", nil)
	if m.get(".codex/AGENTS.md") != memLine+"\n" || m.get(".codex/AGENTS.override.md") != " \n\t\n" {
		t.Errorf("with a blank override: %q, %q", m.get(".codex/AGENTS.md"), m.get(".codex/AGENTS.override.md"))
	}
	// One that holds text gets it, and --remove also takes the line out of the file Codex no longer reads.
	m.put(".codex/AGENTS.override.md", "Mine.\n")
	if _, stands, _ := m.unchanged("--status"); stands["Codex"] != "off .codex/AGENTS.override.md" {
		t.Errorf("with an override that holds text, Codex is %q", stands["Codex"])
	}
	m.all("on", map[string]string{"Codex": ".codex/AGENTS.override.md"})
	if m.get(".codex/AGENTS.override.md") != "Mine.\n\n"+memLine+"\n" || m.get(".codex/AGENTS.md") != memLine+"\n" {
		t.Errorf("with an override that holds text: %q, %q", m.get(".codex/AGENTS.override.md"), m.get(".codex/AGENTS.md"))
	}
	m.all("off", map[string]string{"Codex": ".codex/AGENTS.override.md"}, "--remove")
	if m.get(".codex/AGENTS.override.md") != "Mine.\n" || m.get(".codex/AGENTS.md") != "" || m.get(".codex/rules/om-memory.rules") != "(no file)" {
		t.Errorf("after --remove: %q, %q", m.get(".codex/AGENTS.override.md"), m.get(".codex/AGENTS.md"))
	}
	m = memSetup(t, "Codex")
	m.put(".codex/AGENTS.override.md", "Mine.")
	m.all("on", map[string]string{"Codex": ".codex/AGENTS.override.md"})
	if m.get(".codex/AGENTS.override.md") != "Mine.\n\n"+memLine || m.get(".codex/AGENTS.md") != "(no file)" {
		t.Errorf("with an override alone: %q, %q", m.get(".codex/AGENTS.override.md"), m.get(".codex/AGENTS.md"))
	}

	// OpenCode reads Claude Code's file while it has none of its own: its file is made only with no ~/.claude/CLAUDE.md.
	m = memSetup(t, "OpenCode")
	m.all("on", nil)
	if m.get(".config/opencode/AGENTS.md") != memLine+"\n" {
		t.Errorf("OpenCode alone: %q", m.get(".config/opencode/AGENTS.md"))
	}
	for _, claude := range []string{"(no file)", "Mine.\n"} {
		m = memSetup(t, "OpenCode", "Claude Code")
		if claude != "(no file)" {
			m.put(".claude/CLAUDE.md", claude)
			if _, stands, _ := m.unchanged("--status"); stands["OpenCode"] != "off .claude/CLAUDE.md" {
				t.Errorf("OpenCode beside Claude Code is %q", stands["OpenCode"])
			}
		}
		m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"})
		if m.get(".config/opencode/AGENTS.md") != "(no file)" || !strings.HasSuffix(m.get(".claude/CLAUDE.md"), memClaude+"\n") {
			t.Errorf("OpenCode beside Claude Code: %q, %q", m.get(".config/opencode/AGENTS.md"), m.get(".claude/CLAUDE.md"))
		}
		m.all("off", map[string]string{"OpenCode": ".claude/CLAUDE.md"}, "--remove")
		if m.get(".config/opencode/AGENTS.md") != "(no file)" {
			t.Errorf("--remove made OpenCode's file")
		}
	}

	// Pi reads only the first of its files that is there, even a blank one, so the line goes there,
	// never in a new file that would hide the person's.
	m = memSetup(t, "Pi")
	os.Mkdir(filepath.Join(m.home, ".pi/agent/AGENTS.override.md"), 0o755) // a folder is no file
	m.put(".pi/agent/CLAUDE.md", "Mine.\n")
	m.all("on", map[string]string{"Pi": ".pi/agent/CLAUDE.md"})
	if m.get(".pi/agent/CLAUDE.md") != "Mine.\n\n"+memLine+"\n" || m.get(".pi/agent/AGENTS.md") != "(no file)" {
		t.Errorf("Pi with CLAUDE.md alone: %q, %q", m.get(".pi/agent/CLAUDE.md"), m.get(".pi/agent/AGENTS.md"))
	}
	m.all("off", map[string]string{"Pi": ".pi/agent/CLAUDE.md"}, "--remove")
	m.all("on", map[string]string{"Pi": ".pi/agent/CLAUDE.md"})
	os.Remove(filepath.Join(m.home, ".pi/agent/AGENTS.override.md"))
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		m.put(".pi/agent/"+name, "")
		if _, stands, _ := m.unchanged("--status"); stands["Pi"] != "off .pi/agent/"+name {
			t.Errorf("with a blank %s, Pi is %q", name, stands["Pi"])
		}
		m.all("on", map[string]string{"Pi": ".pi/agent/" + name})
		if m.get(".pi/agent/"+name) != memLine+"\n" {
			t.Errorf("Pi's blank %s holds %q", name, m.get(".pi/agent/"+name))
		}
	}
	// --remove also takes the line out of the files Pi no longer reads.
	m.all("off", map[string]string{"Pi": ".pi/agent/AGENTS.override.md"}, "--remove")
	for name, want := range map[string]string{"AGENTS.override.md": "", "AGENTS.md": "", "CLAUDE.md": "Mine.\n"} {
		if got := m.get(".pi/agent/" + name); got != want {
			t.Errorf("after --remove, Pi's %s holds %q, want %q", name, got, want)
		}
	}

	// An agent is on while its line is there, which is what has it use the store, even with an
	// entry missing; it is off once the line is gone. setup writes what is missing.
	m = memSetup(t)
	m.put(".claude/settings.json", `{"permissions": {"allow": ["Bash(`+memWord+` memory *)"]}}`)
	m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"})
	for agent, c := range map[string]struct {
		lose  func()
		state string
	}{
		"Claude Code": {func() {
			m.put(".claude/settings.json", strings.Replace(m.get(".claude/settings.json"), `"~/.openmachine/drafts"`, `"~/.openmachine"`, 1))
		}, "on"},
		"Codex": {func() { os.Remove(filepath.Join(m.home, ".codex/rules/om-memory.rules")) }, "on"},
		"Gemini CLI": {func() {
			m.put(".gemini/policies/om-memory.toml", strings.ReplaceAll(memPolicy, memWord, "/y/bin/om"))
		}, "on"},
		"Antigravity":   {func() { m.put(".gemini/config/hooks.json", "{}") }, "on"},
		"Factory Droid": {func() { m.put(".factory/settings.json", "{}") }, "on"},
		"Qwen Code":     {func() { m.put(".qwen/QWEN.md", "") }, "off"},
		"Kiro":          {func() { m.put(".kiro/steering/om-memory.md", memLine) }, "on"},
	} {
		c.lose()
		offs := map[string]int{"on": 0, "off": 1}[c.state]
		if code, stands, errs := m.unchanged("--status"); code != 0 || errs != "" || !strings.HasPrefix(stands[agent], c.state+" ") || strings.Count(fmt.Sprint(stands), ":off ") != offs {
			t.Errorf("with an entry of %s missing: exit %d, %q, %v; want it %s", agent, code, errs, stands, c.state)
		}
		m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"})
	}
	antigravity, factory := memAntigravity, memHooked
	if runtime.GOOS == "windows" {
		antigravity, factory = "{}\n", "{}\n" // setup there writes no hooks but Claude Code's
	}
	if m.get(".gemini/policies/om-memory.toml") != memPolicy || m.get(".gemini/config/hooks.json")+"\n" != antigravity || m.get(".kiro/steering/om-memory.md") != memLine+"\n" || m.get(".claude/settings.json")+"\n" != memMade || m.get(".factory/settings.json")+"\n" != factory {
		t.Errorf("setup did not write what was missing: %q, %q, %q, %q, %q", m.get(".gemini/policies/om-memory.toml"), m.get(".gemini/config/hooks.json"), m.get(".kiro/steering/om-memory.md"), m.get(".claude/settings.json"), m.get(".factory/settings.json"))
	}
}

// Claude Code's settings gain om's values and lose only those, and an older om's.
func TestMemorySetupSettings(t *testing.T) {
	t.Parallel()
	// memMade with its keys and values on lines of their own, and two values written otherwise.
	escaped := strings.NewReplacer("\n", "", "  ", "", memWord+" memory brief *", strings.Replace(memWord, "/", `\/`, 1)+` memory brief \u002a`, "openmachine/scratch", `openmachine\/scratch`).Replace(memMade) + "\n"
	// A person may remove or reorder individual Claude startup commands.
	const partial = `{"hooks":[{"type":"command","command":"` + memWord + ` memory hook claude-3 || true"},{"type":"command","command":"` + memWord + ` memory hook claude-1 || true"}]}`
	edited := strings.Replace(memMade, memHooks, `"hooks":{"SessionStart":[`+partial+`]}`, 1)
	for _, c := range []struct{ first, on, off string }{
		// A missing file is made, and --remove leaves it {}.
		{"(no file)", memMade, "{}\n"},
		// Upgrade the previous single startup handler in place.
		{strings.Replace(memMade, memHooks, singleHooks, 1), memMade, "{}\n"},
		{edited, memMade, "{}\n"},
		// Any indentation becomes two spaces; the file ends in a line break only if it did. --remove
		// drops what it leaves empty, a person's empty list on its way too.
		{"{\"model\":\t\"opus\" , \"sandbox\" : {\"enabled\":true,\n\"filesystem\":{ }},\"permissions\":{\"allow\":[ ],\"ask\":[\"Bash(rm *)\"]}}",
			"{\n  \"model\": \"opus\",\n  \"sandbox\": {\n    \"enabled\": true,\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  \"permissions\": {\n    \"allow\": [\n      " + memAllow + "\n    ],\n    \"ask\": [\n      \"Bash(rm *)\",\n      " + memAsk + "\n    ]\n  },\n  " + memHooks + "\n}",
			"{\n  \"model\": \"opus\",\n  \"sandbox\": {\n    \"enabled\": true\n  },\n  \"permissions\": {\n    \"ask\": [\n      \"Bash(rm *)\"\n    ]\n  }\n}"},
		// A value that is there is not added again, however it is written; a file that has them all is left as it is.
		{escaped, escaped, "{}\n"},
		// The entries for om skills become those for om skill. Another om's, and a command setup never allowed, are the person's.
		{`{"permissions":{"allow":["Bash(` + memWord + ` skills draft *)","Bash(` + memWord + ` skills list *)","Bash(/y/bin/om skills show *)","Bash(` + memWord + ` skills show *)","Bash(` + memWord + ` skills approve *)","Bash(` + memWord + ` skills reject *)"]}}`,
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(/y/bin/om skills show *)\",\n      \"Bash(" + memWord + " skills approve *)\",\n      " + memAllow + "\n    ],\n    \"ask\": [\n      " + memAsk + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(/y/bin/om skills show *)\",\n      \"Bash(" + memWord + " skills approve *)\"\n    ]\n  }\n}"},
		// Of a key written twice, the last is the one read. Another om's value is not this om's; this om's older ones go.
		{"{\"permissions\":{\"allow\":[\"a\"]},\"permissions\":{\"allow\":[\"Bash(/y/bin/om memory *)\",7,null,\"Bash(" + memWord + " memory *)\"]},\"sandbox\":{\"filesystem\":{\"allowWrite\":[\"~/.openmachine\"]}}}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(/y/bin/om memory *)\",\n      7,\n      null,\n      " + memAllow + "\n    ],\n    \"ask\": [\n      " + memAsk + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {\n    \"allow\": [\n      \"Bash(/y/bin/om memory *)\",\n      7,\n      null\n    ]\n  }\n}"},
		// An emptied key that was written twice stays, so the earlier one is still not read.
		{"{\"permissions\":{\"allow\":[\"a\"]},\"permissions\":{}}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {\n    \"allow\": [\n      " + memAllow + "\n    ],\n    \"ask\": [\n      " + memAsk + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {}\n}"},
		{"{\"permissions\":{\"allow\":[\"a\"]},\"permissions\":{\"ask\":[\"b\"],\"ask\":[]}}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {\n    \"ask\": [\n      \"b\"\n    ],\n    \"ask\": [\n      " + memAsk + "\n    ],\n    \"allow\": [\n      " + memAllow + "\n    ]\n  },\n  \"sandbox\": {\n    \"filesystem\": {\n      \"allowWrite\": [\n        " + memWrite + "\n      ]\n    }\n  },\n  " + memHooks + "\n}",
			"{\n  \"permissions\": {\n    \"allow\": [\n      \"a\"\n    ]\n  },\n  \"permissions\": {\n    \"ask\": [\n      \"b\"\n    ],\n    \"ask\": []\n  }\n}"},
	} {
		m := memSetup(t, "Claude Code")
		if c.first != "(no file)" {
			m.put(".claude/settings.json", c.first)
		}
		if _, stands, _ := m.unchanged("--status"); stands["Claude Code"] != "off .claude/CLAUDE.md" {
			t.Errorf("with settings %q Claude Code is %q", c.first, stands["Claude Code"])
		}
		m.all("on", nil)
		if got := m.get(".claude/settings.json"); got != c.on {
			t.Errorf("setup made of %q\n%s\nwant\n%s", c.first, got, c.on)
		}
		if code, _, errs := m.unchanged(); code != 0 || errs != "" {
			t.Errorf("a second setup of %q: exit %d, %q", c.first, code, errs)
		}
		m.all("off", nil, "--remove")
		if got := m.get(".claude/settings.json"); got != c.off {
			t.Errorf("--remove made of %q\n%s\nwant\n%s", c.on, got, c.off)
		}
	}
	m := memSetup(t, "Claude Code")
	m.put(".claude/settings.json", edited)
	m.all("off", nil, "--remove")
	if got := m.get(".claude/settings.json"); got != "{}\n" {
		t.Fatalf("left edited memory hooks installed: %s", got)
	}
	// A custom handler beside a generated one must survive without
	// causing setup to install a second copy of a startup block.
	const custom = `{"type":"command","command":"echo keep"}`
	mixed := `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[` + custom + `,{"type":"command","command":"` + memWord + ` memory hook claude-1 || true","timeout":10}]}]}}`
	m.put(".claude/settings.json", mixed)
	m.all("on", nil)
	if got := m.get(".claude/settings.json"); strings.Count(got, "memory hook claude-1 || true") != 1 || !strings.Contains(got, "echo keep") {
		t.Fatalf("duplicate or missing mixed handler: %s", got)
	}
	m.unchanged()
	m.all("off", nil, "--remove")
	var remaining bytes.Buffer
	if err := json.Compact(&remaining, []byte(m.get(".claude/settings.json"))); err != nil || remaining.String() != `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[`+custom+`]}]}}` {
		t.Fatalf("unexpected handlers after removal: %s", remaining.String())
	}
	// --remove of what holds neither value writes nothing, whatever its shape.
	for _, settings := range []string{"(no file)", "{ \"model\" : \"opus\" }", "[]", "{\"permissions\":[],\"sandbox\":{\"filesystem\":null}}"} {
		m := memSetup(t, "Claude Code")
		if settings != "(no file)" {
			m.put(".claude/settings.json", settings)
		}
		if code, _, errs := m.unchanged("--remove"); code != 0 || errs != "" {
			t.Errorf("--remove with settings %q: exit %d, %q", settings, code, errs)
		}
	}
}

// memHook is what a hook file other than Claude Code's holds once setup wrote want: on
// Windows, where setup only takes om's hooks out of them, nothing.
func memHook(want string) string {
	if runtime.GOOS == "windows" {
		return "(no file)"
	}
	return want
}

// Codex gains one startup group in the previous slot and updates the
// prompt group. Every other group, key and value stays in order.
func TestMemorySetupHooks(t *testing.T) {
	t.Parallel()
	const (
		start   = `{"matcher":"^(startup|clear|compact)$","hooks":[{"type":"command","command":"` + memWord + ` memory hook codex || true","timeout":10,"additionalContextLimit":0}]}`
		refresh = `{"hooks":[{"type":"command","command":"` + memWord + ` memory hook codex-refresh || true","timeout":10,"additionalContextLimit":0}]}`
		prompt  = `{"hooks":[{"type":"command","command":"` + memWord + ` memory hook prompt || true","timeout":10}]}`
		lint    = `"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"lint"}]}]`
		before  = `{"hooks":[{"type":"command","command":"echo before"}]}`
		after   = `{"matcher":"startup","hooks":[{"type":"command","command":"echo after","timeout":3}]}`
		each    = `{"hooks":[{"type":"command","command":"echo each"}]}`
		// Strip the old startup command even beside a custom handler. Keep
		// the other handlers, non-om commands and differently written words.
		mixed  = `{"hooks":[{"type":"command","command":"/x/bin/om memory hook start || true","timeout":10},{"type":"command","command":"date"}]},`
		kept   = `{"hooks":[{"type":"command","command":"date"}]},`
		theirs = `{"hooks":[{"type":"command","command":"/x/bin/omx memory hook start || true"}]},{"hooks":[{"type":"command","command":"cd /tmp && om memory hook start || true"}]},` +
			`{"hooks":[{"type":"command","command":"/x/bin/om memory hook start"}]},{"hooks":[{"type":"command","command":"'/x/bin/om' memory hook start || true"}]},` +
			`{"hooks":"om memory hook start || true"},"om memory hook start || true",7,null`
	)
	indented := func(text string) string {
		var b bytes.Buffer
		if err := json.Indent(&b, []byte(text), "", "  "); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	for _, c := range []struct{ first, on, off string }{
		// The person's hooks before and after om's stay where they are. Another om's group, with
		// its own timeout and matcher, is replaced where it is, and a second one of om's goes.
		{`{"description":"mine","hooks":{` + lint + `,"SessionStart":[` + before + `,{"matcher":"startup","hooks":[{"type":"command","command":"/y/bin/om memory hook start || true","timeout":5}]},` + after +
			`,{"hooks":[{"type":"command","command":"'/a b/om' memory hook start || true","timeout":10}]}],"UserPromptSubmit":[` + each + `,` + prompt + `]},"model":"x"}`,
			`{"description":"mine","hooks":{` + lint + `,"SessionStart":[` + before + `,` + start + `,` + after + `],"UserPromptSubmit":[` + each + `,` + refresh + `]},"model":"x"}`,
			`{"description":"mine","hooks":{` + lint + `,"SessionStart":[` + before + `,` + after + `],"UserPromptSubmit":[` + each + `]},"model":"x"}`},
		// What only looks like om's group is the person's.
		{`{"hooks":{"SessionStart":[` + mixed + theirs + `]}}`, `{"hooks":{"SessionStart":[` + kept + theirs + `,` + start + `],"UserPromptSubmit":[` + refresh + `]}}`, `{"hooks":{"SessionStart":[` + kept + theirs + `]}}`},
		// om's group for the other event, of an om found on PATH, is om's: --remove drops each list
		// and object it leaves empty, and a list the person left empty stays.
		{`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"om memory hook prompt || true"}]}]}}`, `{"hooks":{"SessionStart":[` + start + `],"UserPromptSubmit":[` + refresh + `]}}`, `{}`},
		{`{"hooks":{"Stop":[]}}`, `{"hooks":{"Stop":[],"SessionStart":[` + start + `],"UserPromptSubmit":[` + refresh + `]}}`, `{"hooks":{"Stop":[]}}`},
	} {
		// Each is written as setup indents it. On Windows setup leaves another om's hooks as they are, and --remove takes them out.
		m := memSetup(t, "Codex")
		want := indented(c.on)
		if runtime.GOOS == "windows" {
			want = strings.ReplaceAll(want, memWord, "/y/bin/om")
			c.first = want
		}
		m.put(".codex/hooks.json", c.first)
		m.unchanged("--status")
		m.all("on", nil)
		if got := m.get(".codex/hooks.json"); got != want {
			t.Errorf("setup made of %s\n%s\nwant\n%s", c.first, got, want)
		}
		if code, _, errs := m.unchanged(); code != 0 || errs != "" {
			t.Errorf("a second setup of %s: exit %d, %q", c.first, code, errs)
		}
		m.all("off", nil, "--remove")
		if got := m.get(".codex/hooks.json"); got != indented(c.off) {
			t.Errorf("--remove made of %s\n%s\nwant\n%s", c.on, got, indented(c.off))
		}
		// With none of om's, --remove leaves the file as the person wrote it.
		m.put(".codex/hooks.json", c.off)
		if code, _, errs := m.unchanged("--remove"); code != 0 || errs != "" {
			t.Errorf("--remove of %s: exit %d, %q", c.off, code, errs)
		}
	}

	// Each Antigravity surface installs the same handler; on Windows, keeps another om's.
	const handler = `{"type":"command","command":"` + memWord + ` memory hook antigravity || true","timeout":10}`
	const agy = `"om-memory":{"SessionStart":[` + handler + `]}`
	for _, agent := range []string{"Antigravity", "Antigravity IDE", "Antigravity CLI"} {
		m := memSetup(t, agent)
		want := memAntigravity
		if runtime.GOOS == "windows" {
			want = strings.ReplaceAll(want, memWord, "/y/bin/om")
			m.put(".gemini/config/hooks.json", want)
		}
		m.all("on", nil)
		if got := m.get(".gemini/config/hooks.json"); got != want {
			t.Errorf("%s alone wrote %q, want %q", agent, got, want)
		}
		m.all("off", nil, "--remove")
		if got := m.get(".gemini/config/hooks.json"); got != "{}\n" {
			t.Errorf("%s --remove left %q", agent, got)
		}
	}
	const (
		linter = `"lint":{"PostToolUse":[{"matcher":"run_command","hooks":[{"command":"./lint.sh"}]}]}`
		old    = `{"type":"command","command":"/y/bin/om memory hook antigravity || true"}`
		custom = `{"type":"command","command":"./my-start.sh"}`
		stop   = `"Stop":[{"command":"./save-notes.sh"}]`
	)
	for _, c := range []struct{ first, on, off string }{
		// Only the last value of a duplicate key is active. Preserve the person's settings in both.
		{`{` + linter + `,"om-memory":{` + stop + `},"other":{"Stop":[]},"om-memory":{"enabled":false,"SessionStart":[` + old + `]}}`,
			`{` + linter + `,"om-memory":{` + stop + `},"other":{"Stop":[]},"om-memory":{"enabled":false,"SessionStart":[` + handler + `]}}`,
			`{` + linter + `,"om-memory":{` + stop + `},"other":{"Stop":[]},"om-memory":{"enabled":false}}`},
		{`{"om-memory":{` + stop + `,"SessionStart":[` + custom + `]}}`,
			`{"om-memory":{` + stop + `,"SessionStart":[` + custom + `,` + handler + `]}}`,
			`{"om-memory":{` + stop + `,"SessionStart":[` + custom + `]}}`},
		{`{"om-memory":{"SessionStart":[` + old + `,` + custom + `,` + old + `]}}`,
			`{"om-memory":{"SessionStart":[` + handler + `,` + custom + `]}}`,
			`{"om-memory":{"SessionStart":[` + custom + `]}}`},
		{`{"om-memory":{"SessionStart":[]}}`, `{` + agy + `}`, `{}`},
	} {
		m := memSetup(t, "Antigravity")
		want := indented(c.on)
		if runtime.GOOS == "windows" {
			want = strings.ReplaceAll(want, memWord, "/y/bin/om")
			c.first = want
		}
		m.put(".gemini/config/hooks.json", c.first)
		m.unchanged("--status")
		m.all("on", nil)
		if got := m.get(".gemini/config/hooks.json"); got != want {
			t.Errorf("Antigravity setup made of %s\n%s\nwant\n%s", c.first, got, want)
		}
		if code, _, errs := m.unchanged(); code != 0 || errs != "" {
			t.Errorf("second Antigravity setup: exit %d, %q", code, errs)
		}
		m.all("off", nil, "--remove")
		if got := m.get(".gemini/config/hooks.json"); got != indented(c.off) {
			t.Errorf("Antigravity --remove made of %s\n%s\nwant\n%s", c.on, got, indented(c.off))
		}
		m.put(".gemini/config/hooks.json", c.off)
		if code, _, errs := m.unchanged("--remove"); code != 0 || errs != "" {
			t.Errorf("Antigravity --remove of %s: exit %d, %q", c.off, code, errs)
		}
	}
	// --remove on non-object JSON in Antigravity's hooks.json writes nothing.
	m := memSetup(t, "Antigravity")
	m.put(".gemini/config/hooks.json", "[]")
	if code, _, errs := m.unchanged("--remove"); code != 0 || errs != "" {
		t.Errorf("Antigravity --remove on []: exit %d, %q", code, errs)
	}

	// Kiro CLI's hooks file is om's own: setup rewrites another om's, except on Windows, and --remove deletes it.
	m = memSetup(t, "Kiro")
	other, want := strings.ReplaceAll(memKiro, memWord, "/y/bin/om"), memKiro
	if runtime.GOOS == "windows" {
		want = other
	}
	m.put(".kiro/hooks/om-memory.json", other)
	m.all("on", nil)
	if got := m.get(".kiro/hooks/om-memory.json"); got != want {
		t.Errorf("Kiro setup made of another om's hooks %q, want %q", got, want)
	}
	m.all("off", nil, "--remove")
	if got := m.get(".kiro/hooks/om-memory.json"); got != "(no file)" {
		t.Errorf("Kiro --remove left %q", got)
	}
}

const agyPlugin = ".gemini/config/plugins/openmachine-memory"

func TestMemorySetupAntigravityPrompt(t *testing.T) {
	t.Parallel()
	m := memSetup(t, "Antigravity CLI")
	m.all("on", nil)
	if runtime.GOOS == "windows" {
		if m.mode(agyPlugin) != 0 {
			t.Error("installed Antigravity prompt hook on Windows")
		}
		return
	}
	var manifest struct {
		Schema string `json:"$schema"`
		Name   string
	}
	const schema = "https://agent-plugins.org/schemas/1.1.0/"
	if err := json.Unmarshal([]byte(m.get(agyPlugin+"/plugin.json")), &manifest); err != nil || manifest.Schema != schema+"plugin.schema.json" || manifest.Name != "openmachine-memory" {
		t.Fatalf("Antigravity manifest: %+v, %v", manifest, err)
	}
	// The plugin receives a prompt on stdin. Its reply is the same reminder even
	// after setup moves to an om whose path needs shell and JSON quoting.
	for _, self := range []string{memOM, strings.Replace(memOM, "/x/bin", `/a 100% "user's" bin`, 1)} {
		m.self = self
		m.all("on", nil)
		var config struct {
			Schema string `json:"$schema"`
			Hooks  map[string][]struct {
				Command string
				Args    []string
			}
		}
		if err := json.Unmarshal([]byte(m.get(agyPlugin+"/hooks.json")), &config); err != nil || config.Schema != schema+"hooks.schema.json" || len(config.Hooks) != 1 || len(config.Hooks["UserPromptSubmit"]) != 1 {
			t.Fatalf("Antigravity hooks: %+v, %v", config, err)
		}
		h := config.Hooks["UserPromptSubmit"][0]
		if h.Command != "printf" {
			t.Fatalf("unexpected hook command %q", h.Command)
		}
		cmd := exec.Command(h.Command, h.Args...)
		cmd.Stdin = strings.NewReader(`{"prompt":"private"}`)
		out, err := cmd.Output()
		var reply map[string]string
		if err != nil || json.Unmarshal(out, &reply) != nil || len(reply) != 1 || reply["additional_context"] != strings.TrimSpace(m.ok("", "hook", "prompt")) {
			t.Fatalf("Antigravity prompt returned %q, %v", out, err)
		}
	}

	// A different plugin at this path belongs to the person, even on --remove.
	m.put(agyPlugin+"/plugin.json", `{"name":"mine"}`)
	m.put(agyPlugin+"/hooks.json", "{}")
	if code, _, errs := m.unchanged(); code != 1 || !strings.Contains(errs, "another plugin") {
		t.Fatalf("setup over another plugin: exit %d, %s", code, errs)
	}
	m.all("off", nil, "--remove")
	if m.get(agyPlugin+"/plugin.json") != `{"name":"mine"}` || m.get(agyPlugin+"/hooks.json") != "{}" {
		t.Error("--remove changed another plugin")
	}
}

// A shared hook can outlive the last Antigravity installation.
func TestMemorySetupRemoveAfterAntigravityUninstall(t *testing.T) {
	m := memSetup(t, "Antigravity IDE")
	t.Setenv("GEMINI_CLI_HOME", filepath.Join(m.home, "moved"))
	const hooks = ".gemini/config/hooks.json"
	m.put(hooks, `{"mine":{"Stop":[]},"om-memory":{"SessionStart":[{"type":"command","command":"/y/bin/om memory hook antigravity || true"}]}}`)
	if code, _, errs := m.setup(); code != 0 {
		t.Fatalf("setup: %s", errs)
	}
	if err := os.Remove(filepath.Join(m.home, ".gemini/antigravity-ide")); err != nil {
		t.Fatal(err)
	}
	if code, stands, errs := m.setup("--remove"); code != 0 || stands["Antigravity IDE"] != "not found .gemini/GEMINI.md" {
		t.Fatalf("--remove: exit %d, %v, %s", code, stands, errs)
	}
	if got := m.get(hooks); strings.Contains(got, "om-memory") || !strings.Contains(got, `"mine"`) {
		t.Errorf("after --remove, shared hooks hold %s", got)
	}
	if got := m.get(".gemini/GEMINI.md"); got != "" {
		t.Errorf("after --remove, shared instructions hold %q", got)
	}
	if m.mode(agyPlugin) != 0 {
		t.Error("--remove left the Antigravity plugin behind")
	}
}

// A file setup cannot write is named on standard error and left as it was; the other files
// and agents are written, and it exits 1.
func TestMemorySetupCannotWrite(t *testing.T) {
	t.Parallel()
	link := func(m *mem, to, name string) {
		if err := os.Symlink(to, filepath.Join(m.home, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		agent   string
		prepare func(m *mem)
		args    []string
		errs    string // each file it cannot write, under the home, and why
		after   string // how the agent then stands
	}{
		{"Claude Code", func(m *mem) { m.put(".claude/settings.json", "{\"model\": \"opus\",}\n") }, nil, ".claude/settings.json: not a JSON object", "on"},
		{"Claude Code", func(m *mem) { m.put(".claude/settings.json", "{\"model\": \"opus\",}\n") }, []string{"--remove"}, ".claude/settings.json: not a JSON object", "off"},
		{"Claude Code", func(m *mem) { m.put(".claude/settings.json", "") }, nil, ".claude/settings.json: not a JSON object", "on"},
		{"Claude Code", func(m *mem) { m.put(".claude/settings.json", "[\"Bash(/x/bin/om memory *)\"]") }, nil, ".claude/settings.json: not a JSON object", "on"},
		{"Claude Code", func(m *mem) { m.put(".claude/settings.json", "{\"permissions\": \"all\", \"sandbox\": {}}") }, nil, ".claude/settings.json: permissions is not a JSON object", "on"},
		{"Claude Code", func(m *mem) {
			m.put(".claude/settings.json", "{\"sandbox\": {\"filesystem\": {\"allowWrite\": null}}}")
		}, nil, ".claude/settings.json: sandbox.filesystem.allowWrite is not a JSON list", "on"},
		// Settings with a comment, as Qwen Code and Factory Droid read them, and a value where the
		// hooks go that is no object or list: the agent has its line, and no hooks.
		{"Qwen Code", func(m *mem) { m.put(".qwen/settings.json", "{\n  // mine\n  \"model\": \"x\"\n}\n") }, nil, ".qwen/settings.json: not a JSON object", "on"},
		{"Codex", func(m *mem) { m.put(".codex/hooks.json", "{\"hooks\": []}") }, nil, ".codex/hooks.json: hooks is not a JSON object", "on"},
		{"Factory Droid", func(m *mem) { m.put(".factory/settings.json", "{\"hooks\": {\"UserPromptSubmit\": {}}}") }, nil, ".factory/settings.json: hooks.UserPromptSubmit is not a JSON list", "on"},
		{"Antigravity", func(m *mem) { m.put(".gemini/config/hooks.json", "[]") }, nil, ".gemini/config/hooks.json: not a JSON object", "on"},
		// A file the person made read-only, and a folder om may not write in.
		{"Claude Code", func(m *mem) {
			m.put(".claude/CLAUDE.md", "Mine.\n")
			os.Chmod(filepath.Join(m.home, ".claude/CLAUDE.md"), 0o444)
		}, nil, ".claude/CLAUDE.md: permission denied", "off"},
		// Antigravity, Antigravity IDE and Antigravity CLI share Gemini CLI's file, which is named once.
		{"Gemini CLI", func(m *mem) { m.put(".gemini/GEMINI.md", "Mine.\n"); os.Chmod(filepath.Join(m.home, ".gemini"), 0o555) }, nil, ".gemini/GEMINI.md: permission denied\n.gemini/policies/om-memory.toml: permission denied\n.gemini/config/hooks.json: permission denied\n" + agyPlugin + ": permission denied", "off"},
		{"Gemini CLI", func(m *mem) { m.all("on", nil); os.Chmod(filepath.Join(m.home, ".gemini"), 0o555) }, []string{"--remove"}, ".gemini/GEMINI.md: permission denied", "on"},
		{"Kiro", func(m *mem) { m.all("on", nil); os.Chmod(filepath.Join(m.home, ".kiro/steering"), 0o555) }, []string{"--remove"}, ".kiro/steering/om-memory.md: permission denied", "on"},
		// A file where the store's folder goes: Claude Code is on all the same, and the file stays.
		{"Claude Code", func(m *mem) { m.put(".openmachine/memory", "mine") }, nil, ".openmachine/memory: not a directory", "on"},
		// A link to no file, to a folder, and a folder where a file goes: none is replaced.
		{"Codex", func(m *mem) { link(m, "nowhere/AGENTS.md", ".codex/AGENTS.md") }, nil, ".codex/AGENTS.md: it is a link that leads to no file", "off"},
		{"Qwen Code", func(m *mem) { link(m, "..", ".qwen/QWEN.md") }, nil, ".qwen/QWEN.md: it is not a file", "off"},
		{"Qwen Code", func(m *mem) { link(m, "..", ".qwen/QWEN.md") }, []string{"--remove"}, ".qwen/QWEN.md: it is not a file", "off"},
		{"Auggie", func(m *mem) { os.MkdirAll(filepath.Join(m.home, ".augment/rules/om-memory.md"), 0o755) }, nil, ".augment/rules/om-memory.md: it is not a file", "off"},
		{"Codex", func(m *mem) { m.put(".codex/rules", "") }, nil, ".codex/rules/om-memory.rules: not a directory", "on"},
		// An override om cannot read is not taken for a blank one.
		{"Codex", func(m *mem) { m.put(".codex/rules/x", ""); link(m, "rules", ".codex/AGENTS.override.md") }, nil, ".codex/AGENTS.override.md: it is not a file", "off"},
	} {
		if strings.Contains(c.errs, "permission denied") && (os.Getuid() == 0 || runtime.GOOS == "windows") {
			continue // root may write anywhere; Windows keeps a folder writable whatever its mode, and words a refusal otherwise
		}
		if hook, _, _ := strings.Cut(c.errs, ":"); runtime.GOOS == "windows" && len(c.args) == 0 &&
			slices.Contains([]string{".codex/hooks.json", ".qwen/settings.json", ".factory/settings.json", ".gemini/config/hooks.json"}, hook) {
			continue // setup on Windows does not read the hooks of agents other than Claude Code
		}
		m := memSetup(t)
		m.put(".config/opencode/AGENTS.md", "")
		c.prepare(m)
		t.Cleanup(func() {
			os.Chmod(filepath.Join(m.home, ".gemini"), 0o755)
			os.Chmod(filepath.Join(m.home, ".kiro/steering"), 0o755)
		})
		want := ""
		for _, file := range strings.Split(c.errs, "\n") {
			path, why, _ := strings.Cut(file, ": ")
			if why == "not a directory" && runtime.GOOS == "windows" {
				why = "The system cannot find the path specified" // Windows' words for it
			}
			want += "om: cannot write " + filepath.Join(m.home, path) + ": " + why + "\n"
		}
		name, _, _ := strings.Cut(c.errs, ":")
		first, link := m.get(name), ""
		if info, err := os.Lstat(filepath.Join(m.home, name)); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			link, _ = os.Readlink(filepath.Join(m.home, name))
		}
		code, stands, errs := m.setup(c.args...)
		if code != 1 || errs != want {
			t.Errorf("setup %q with %s: exit %d, %q; want 1 and %q", c.args, c.errs, code, errs, want)
		}
		others := map[bool]string{true: "off", false: "on"}[len(c.args) > 0]
		file := memAgents[slices.IndexFunc(memAgents, func(agent [3]string) bool { return agent[0] == c.agent })][2]
		for _, agent := range memAgents {
			if state, _, _ := strings.Cut(stands[agent[0]], " "); state != map[bool]string{true: c.after, false: others}[agent[2] == file] {
				t.Errorf("setup %q with %s: %s is %q", c.args, c.errs, agent[0], stands[agent[0]])
			}
		}
		if now, _ := os.Readlink(filepath.Join(m.home, name)); m.get(name) != first || now != link {
			t.Errorf("setup %q with %s changed the file: %q, a link to %q; was %q, %q", c.args, c.errs, m.get(name), now, first, link)
		}
		for path := range m.tree() {
			if strings.Contains(path, ".tmp") || strings.Contains(path, "nowhere") {
				t.Errorf("setup %q with %s left %s", c.args, c.errs, path)
			}
		}
	}

	// The agent's other file is still written, so it is on, and a run after the fault is mended writes the rest.
	m := memSetup(t, "Claude Code")
	m.put(".claude/settings.json", "not JSON")
	if code, stands, _ := m.setup(); code != 1 || stands["Claude Code"] != "on .claude/CLAUDE.md" || m.get(".claude/CLAUDE.md") != memClaude+"\n" || m.get(".claude/settings.json") != "not JSON" {
		t.Errorf("setup with settings that are not JSON: exit %d, %q, %q", code, stands["Claude Code"], m.get(".claude/CLAUDE.md"))
	}
	m.put(".claude/settings.json", "{}")
	m.all("on", nil)
}

// A linked file is written through the link, which stays a link, and a linked folder is a folder.
func TestMemorySetupLinks(t *testing.T) {
	t.Parallel()
	m := memSetup(t, "Claude Code", "Codex")
	m.put("dotfiles/claude/CLAUDE.md", "Mine.\n")
	m.put("dotfiles/settings.json", "{}\n")
	m.put("dotfiles/codex/AGENTS.md", "Mine too.")
	os.Chmod(filepath.Join(m.home, "dotfiles/claude/CLAUDE.md"), 0o640)
	os.Remove(filepath.Join(m.home, ".codex"))
	links := map[string]string{
		".claude/CLAUDE.md": "../dotfiles/claude/CLAUDE.md", ".claude/settings.json": "twice.json", ".claude/twice.json": filepath.Join(m.home, "dotfiles/settings.json"),
		".codex": "dotfiles/codex", "dotfiles/codex/rules": "../rules",
	}
	os.MkdirAll(filepath.Join(m.home, "dotfiles/rules"), 0o755)
	for name, to := range links {
		if err := os.Symlink(to, filepath.Join(m.home, name)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(claude, settings, codex, rule string) {
		t.Helper()
		for name, to := range links {
			if now, err := os.Readlink(filepath.Join(m.home, name)); err != nil || now != filepath.FromSlash(to) {
				t.Errorf("%s is a link to %q, %v; was to %q", name, now, err, to)
			}
		}
		for name, want := range map[string]string{"dotfiles/claude/CLAUDE.md": claude, "dotfiles/settings.json": settings, "dotfiles/codex/AGENTS.md": codex, "dotfiles/rules/om-memory.rules": rule} {
			if got := m.get(name); got != want {
				t.Errorf("%s holds %q, want %q", name, got, want)
			}
		}
		if m.mode("dotfiles/claude/CLAUDE.md") != 0o640 && runtime.GOOS != "windows" {
			t.Errorf("the linked file has mode %v", m.mode("dotfiles/claude/CLAUDE.md"))
		}
	}
	m.all("on", nil)
	check("Mine.\n\n"+memClaude+"\n", memMade, "Mine too.\n\n"+memLine, memRule)
	m.unchanged()
	m.all("off", nil, "--remove")
	check("Mine.\n", "{}\n", "Mine too.", "(no file)")

	// Both agents can also link their instructions to the same file.
	m = memSetup(t, "Claude Code", "Codex")
	m.put("shared", "Mine.\n")
	for _, file := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md"} {
		if err := os.Symlink("../shared", filepath.Join(m.home, file)); err != nil {
			t.Fatal(err)
		}
	}
	m.all("on", nil)
	if got := m.get("shared"); got != "Mine.\n\n"+memClaude+"\n" {
		t.Errorf("shared instructions hold %q", got)
	}
	m.unchanged()
	m.all("off", nil, "--remove")
	if got := m.get("shared"); got != "Mine.\n" {
		t.Errorf("removal left %q", got)
	}
}

// The line and the entries name om by its full path, each as its reader takes it.
func TestMemorySetupName(t *testing.T) {
	t.Parallel()
	// A path that is not one plain word is one shell word in the line, in Claude Code's
	// value and in Gemini CLI's prefix, which match a command as it is typed, and is itself
	// in Codex's pattern, which matches the word a shell made of it.
	m := memSetup(t)
	// in is memOM's file in another folder.
	in := func(folder string) string { return strings.Replace(memOM, "/x/bin", folder, 1) }
	m.self = in(`/Users/a/Library/Application Support/Bob's "om"`)
	word := "'" + in(`/Users/a/Library/Application Support/Bob'\''s "om"`) + "'"
	line := strings.Replace(memLine, memWord, word, 1)
	m.put(".claude/CLAUDE.md", "Mine.\n")
	m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"})
	for name, want := range map[string]string{
		".claude/CLAUDE.md": "Mine.\n\n" + strings.Replace(memClaude, memWord, word, 1) + "\n", ".kiro/steering/om-memory.md": line + "\n",
		".claude/settings.json":           strings.ReplaceAll(memMade, memWord, "'"+in(`/Users/a/Library/Application Support/Bob'\\''s \"om\"`)+"'"),
		".gemini/policies/om-memory.toml": strings.ReplaceAll(memPolicy, memWord, "'"+in(`/Users/a/Library/Application Support/Bob'\\''s \"om\"`)+"'"),
		".codex/rules/om-memory.rules":    strings.ReplaceAll(memRule, memOM, in(`/Users/a/Library/Application Support/Bob's \"om\"`)),
	} {
		if got := m.get(name); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	if code, _, errs := m.unchanged(); code != 0 || errs != "" {
		t.Errorf("a second setup: exit %d, %q", code, errs)
	}
	// Run as another om, its line is replaced and its files rewritten; its value in the settings stays.
	m.self = memOM
	// Its hooks are replaced where they are, and never added a second time.
	m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"}, "--status")
	m.all("on", map[string]string{"OpenCode": ".claude/CLAUDE.md"})
	if m.get(".claude/CLAUDE.md") != "Mine.\n\n"+memClaude+"\n" || m.get(".codex/rules/om-memory.rules") != memRule || !strings.Contains(m.get(".claude/settings.json"), `Bob'\\''s`) || !strings.Contains(m.get(".claude/settings.json"), `"Bash(`+memWord+` memory brief *)"`) ||
		!strings.HasSuffix(m.get(".claude/settings.json"), ",\n  "+memHooks+"\n}\n") || m.get(".codex/hooks.json") != memHook(memCodex) || m.get(".kiro/hooks/om-memory.json") != memHook(memKiro) || m.get(".gemini/config/hooks.json") != memHook(memAntigravity) {
		t.Errorf("as another om: %q, %q, %q, %q, %q", m.get(".claude/CLAUDE.md"), m.get(".codex/rules/om-memory.rules"), m.get(".claude/settings.json"), m.get(".codex/hooks.json"), m.get(".gemini/config/hooks.json"))
	}
	m.all("off", map[string]string{"OpenCode": ".claude/CLAUDE.md"}, "--remove")
	if m.get(".claude/CLAUDE.md") != "Mine.\n" {
		t.Errorf("--remove left %q", m.get(".claude/CLAUDE.md"))
	}

	// A name that is no full path, and one PATH does not have, is refused, and nothing is written.
	for self, want := range map[string]string{
		"bin/om":          "bin/om is not a full path a line can name: start om by its full path",
		"/x/bin\n/om":     `'/x/bin\n/om' is not a full path a line can name: start om by its full path`,
		"om-not-on-PATH":  "cannot find om-not-on-PATH on PATH: start om by its full path",
		"om not\ton PATH": `cannot find 'om not\ton PATH' on PATH: start om by its full path`,
	} {
		for _, args := range [][]string{{"setup"}, {"setup", "--remove"}, {"setup", "--status"}} {
			m := memSetup(t)
			m.self = self
			before := m.tree()
			if code, out, errs := m.run("", args...); code != 1 || out != "" || errs != "om: "+want+"\n" || fmt.Sprint(m.tree()) != fmt.Sprint(before) {
				t.Errorf("om memory %q as %q: exit %d, %q, %q", args, self, code, out, errs)
			}
		}
	}

	// A path om prints is on one line and in one field, whatever the folder is named; Windows
	// holds no such name.
	if runtime.GOOS == "windows" {
		return
	}
	m = memSetup(t)
	m.home = filepath.Join(m.home, "a\tb\nc\x1b[2J")
	m.put(".claude/settings.json", "[]")
	m.put(".codex/AGENTS.md", "")
	code, out, errs := m.run("", "setup")
	shown := strings.NewReplacer("\t", `\t`, "\n", `\n`, "\x1b", `\x1b`).Replace(m.home)
	if lines := memLines(out); code != 1 || len(lines) != len(memAgents) || len(lines[0]) != 3 || lines[0][2] != shown+"/.claude/CLAUDE.md" || lines[1][1] != "on" || lines[15][2] != shown+"/.augment/rules/om-memory.md" ||
		errs != "om: cannot write "+shown+"/.claude/settings.json: not a JSON object\n" {
		t.Errorf("setup in a folder of such a name: exit %d, %q, %q", code, out, errs)
	}
}

// A variable that an agent's folder follows moves its files, and om started by a bare name
// is named by where PATH has it. This test alone sets them, so it is not parallel.
func TestMemorySetupMoved(t *testing.T) {
	m := memSetup(t, "Claude Code", "Codex", "Gemini CLI", "GitHub Copilot", "Pi", "Qwen Code")
	bin := filepath.Join(m.home, "bin")
	self, om := memOnPath(t, bin)
	t.Setenv("PATH", bin)
	m.self = self
	moved := map[string]string{}
	for i, name := range memMoved {
		agent := memAgents[[]int{0, 1, 2, 6, 16, 8}[i]]
		dir := filepath.Join(m.home, "moved", agent[1])
		t.Setenv(name, dir)
		if name == "GEMINI_CLI_HOME" {
			dir = filepath.Join(dir, ".gemini")
		}
		if name == "PI_CODING_AGENT_DIR" { // Pi expands ~ itself
			t.Setenv(name, "~/moved/"+agent[1])
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		moved[agent[0]] = m.rel(dir) + "/" + filepath.Base(agent[2])
	}
	// A variable that is set and empty is not followed.
	t.Setenv("QWEN_HOME", "")
	delete(moved, "Qwen Code")
	m.put(".claude/CLAUDE.md", "Not read now.\n")
	usual := m.tree()

	line := strings.Replace(memLine, memOM, om, 1)
	code, stands, errs := m.setup()
	if code != 0 || errs != "" {
		t.Errorf("setup: exit %d, %q", code, errs)
	}
	for agent, file := range moved {
		want := line
		if agent == "Claude Code" {
			want = strings.Replace(memClaude, memOM, om, 1)
		}
		if stands[agent] != "on "+file || m.get(file) != want+"\n" {
			t.Errorf("%s is %q, and %s holds %q", agent, stands[agent], file, m.get(file))
		}
	}
	for name, want := range map[string]string{
		"moved/.codex/rules/om-memory.rules": strings.ReplaceAll(memRule, memOM, om), "moved/.gemini/.gemini/policies/om-memory.toml": strings.ReplaceAll(memPolicy, memOM, om),
		"moved/.claude/settings.json": strings.ReplaceAll(memMade, memOM, om), ".qwen/QWEN.md": line + "\n",
		"moved/.codex/hooks.json": memHook(strings.ReplaceAll(memCodex, memOM, om)), ".qwen/settings.json": memHook(strings.ReplaceAll(memHooked, memOM, om)),
	} {
		if got := m.get(name); got != want {
			t.Errorf("%s holds %q, want %q", name, got, want)
		}
	}
	// The usual folders of the agents that moved are as they were.
	after := m.tree()
	for name, was := range usual {
		if after[name] != was && !strings.Contains(name, ".qwen") && !strings.Contains(filepath.ToSlash(name), "/moved") {
			t.Errorf("%s is %s, was %s", name, after[name], was)
		}
	}
	for name := range after {
		if _, was := usual[name]; !was && !strings.Contains(filepath.ToSlash(name), "/moved/") && !strings.Contains(filepath.ToSlash(name), ".qwen/") && !strings.HasPrefix(name, filepath.Join(m.home, ".openmachine")) {
			t.Errorf("setup made %s", name)
		}
	}

	// OpenCode reads ~/.claude/CLAUDE.md wherever Claude Code's folder is, so its line goes there.
	os.MkdirAll(filepath.Join(m.home, ".config/opencode"), 0o755)
	if _, stands, _ := m.setup(); stands["OpenCode"] != "on .claude/CLAUDE.md" || m.get(".claude/CLAUDE.md") != "Not read now.\n\n"+line+"\n" || stands["Claude Code"] != "on "+moved["Claude Code"] {
		t.Errorf("OpenCode is %q, Claude Code %q, and ~/.claude/CLAUDE.md holds %q", stands["OpenCode"], stands["Claude Code"], m.get(".claude/CLAUDE.md"))
	}
	// Antigravity, Antigravity IDE and Antigravity CLI read ~/.gemini/GEMINI.md and ~/.gemini/config/hooks.json wherever Gemini CLI's folder is.
	os.MkdirAll(filepath.Join(m.home, ".gemini/antigravity"), 0o755)
	os.MkdirAll(filepath.Join(m.home, ".gemini/antigravity-ide"), 0o755)
	os.MkdirAll(filepath.Join(m.home, ".gemini/antigravity-cli"), 0o755)
	agyHooks := memHook(strings.ReplaceAll(memAntigravity, memOM, om))
	if _, stands, _ := m.setup(); stands["Antigravity"] != "on .gemini/GEMINI.md" || stands["Antigravity IDE"] != "on .gemini/GEMINI.md" || stands["Antigravity CLI"] != "on .gemini/GEMINI.md" ||
		m.get(".gemini/GEMINI.md") != line+"\n" || m.get(".gemini/config/hooks.json") != agyHooks || stands["Gemini CLI"] != "on "+moved["Gemini CLI"] {
		t.Errorf("Antigravity is %q, IDE %q, CLI %q, Gemini CLI %q, GEMINI.md %q, hooks %q", stands["Antigravity"], stands["Antigravity IDE"], stands["Antigravity CLI"], stands["Gemini CLI"], m.get(".gemini/GEMINI.md"), m.get(".gemini/config/hooks.json"))
	}
	if code, stands, errs := m.setup("--remove"); code != 0 || errs != "" || stands["OpenCode"] != "off .claude/CLAUDE.md" || m.get(".claude/CLAUDE.md") != "Not read now.\n" || m.get(moved["Codex"]) != "" ||
		stands["Antigravity"] != "off .gemini/GEMINI.md" || stands["Antigravity IDE"] != "off .gemini/GEMINI.md" || stands["Antigravity CLI"] != "off .gemini/GEMINI.md" ||
		m.get(".gemini/GEMINI.md") != "" || m.get(".gemini/config/hooks.json") != memHook("{}\n") {
		t.Errorf("--remove: exit %d, %q, %v", code, errs, stands)
	}
}
