package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// The guide ends with how an agent adds a skill the person gives it, the command by the
// name om was started by.
func TestSkillsGuide(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	var out, errs strings.Builder
	code := daemon.Memory("/x/bin/om", m.home, m.dir, []string{"guide"}, m.now, strings.NewReader(""), &out, &errs)
	want := "\nSKILLS\n" +
		"A skill is how to do a kind of task that comes back, and where it goes wrong;\n" +
		"agents read it when a task matches its description. One memory taught is for its\n" +
		"project unless the person chose a group or every project. Look up a procedure\n" +
		"with /x/bin/om memory brief --skill --text WORDS and read it with /x/bin/om skill show NAME SKILL.md.\n" +
		"- brief, or om after a write, names a skill candidate and your task was of\n" +
		"  that kind, or the person asks you to make a skill: /x/bin/om memory guide skill\n" +
		"- the person gives you a skill to add (a link or a file): /x/bin/om skill add SOURCE\n" +
		"  and show them what it prints; after their yes, run the command its last\n" +
		"  lines give. If it says the skill waits for review, they review it in the\n" +
		"  Console; you cannot.\n"
	if code != 0 || errs.Len() != 0 || !strings.HasSuffix(out.String(), want) {
		t.Errorf("guide: exit %d, %q\n%s", code, errs.String(), out.String())
	}
}

// setup lets Claude Code's sandbox write memory, scratch and drafts, never the skills every
// agent reads: there om skill fails until the person lets it run outside the sandbox.
func TestSkillsSandboxCannotWrite(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"", `{"sandbox": {"filesystem": {"allowWrite": ["~/.openmachine"]}}}`} {
		m := memSetup(t, "Claude Code")
		if held != "" {
			// What an earlier om gave is taken back.
			m.put(".claude/settings.json", held)
		}
		m.all("on", nil)
		var settings struct {
			Sandbox struct {
				Filesystem struct {
					AllowWrite []string `json:"allowWrite"`
				} `json:"filesystem"`
			} `json:"sandbox"`
		}
		if err := json.Unmarshal([]byte(m.get(".claude/settings.json")), &settings); err != nil {
			t.Fatal(err)
		}
		write := settings.Sandbox.Filesystem.AllowWrite
		if !slices.Equal(write, []string{"~/.openmachine/memory", "~/.openmachine/scratch", "~/.openmachine/drafts"}) {
			t.Errorf("setup lets the sandbox write %v", write)
		}
		for _, folder := range write {
			for _, kept := range []string{"~/.openmachine/skills", "~/.openmachine/skills.lock", "~/.openmachine/skills.lock.lck"} {
				if kept == folder || strings.HasPrefix(kept, strings.TrimSuffix(folder, "/")+"/") {
					t.Errorf("setup lets the sandbox write %s, which holds %s", folder, kept)
				}
			}
		}
	}
}
