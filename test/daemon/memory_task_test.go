package daemon

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A note says what kind of task it was, how it ended and the skill it followed; an experiment
// only the skill. Each is checked when written, and a workload has one spelling.
func TestMemoryTaskKeys(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.dir = m.home
	m.strict = true
	note := func(changes ...string) string { return memDoc(memNote, changes...) }
	id := m.new(note(`workload: "ios-testflight-release"`, `outcome: "verified"`, `skill: "ios-release"`), "record")
	got := m.ok("", "get", id)
	for _, line := range []string{`workload: "ios-testflight-release"`, `outcome: "verified"`, `skill: "ios-release"`} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("get prints %q, without %s", got, line)
		}
	}
	for _, filter := range []string{"workload=ios-testflight-release", "outcome=verified", "skill=ios-release"} {
		if ids := memIDs(m.ok("", "query", "records", filter)); len(ids) != 1 || ids[0] != id {
			t.Errorf("query records %s finds %v, want %s", filter, ids, id)
		}
	}
	// Each key is optional, and the same workload is used again.
	for _, changes := range [][]string{nil, {`workload: "ios-testflight-release"`}, {`outcome: "failed"`}, {`skill: "ios-release"`, `outcome: "corrected"`},
		{`workload: "batch_inference"`, `outcome: "unverified"`}, {`workload: ""`}} {
		m.new(note(changes...), "record")
	}
	for want, changes := range map[string][]string{
		`outcome must be "verified", "failed", "corrected" or "unverified"`:             {`outcome: "passed"`},
		"outcome must be \"verified\", \"failed\", \"corrected\" or \"unverified\"\x00": {`outcome: true`},
		"workload must be a string":                                                                      {`workload: 3`},
		"workload must be 1 to 64 of a-z, 0-9, _ and -":                                                  {`workload: "iOS release"`},
		"workload must be 1 to 64 of a-z, 0-9, _ and -\x00":                                              {`workload: "` + strings.Repeat("a", 65) + `"`},
		"skill must be a skill's name: 1 to 64 of a-z, 0-9 and -":                                        {`skill: "iOS_release"`},
		"skill must be a skill's name: 1 to 64 of a-z, 0-9 and -\x00":                                    {`skill: "` + strings.Repeat("a", 65) + `"`},
		"skill must be a skill's name: 1 to 64 of a-z, 0-9 and -\x00\x00":                                {`skill: "-release"`},
		`workload "ios_testflight_release" is written "ios-testflight-release" here: write that`:         {`workload: "ios_testflight_release"`},
		`workload "iostestflight-release" is written "ios-testflight-release" here: write that`:          {`workload: "iostestflight-release"`},
		`workload "batch-inference" is written "batch_inference" here: write that`:                       {`workload: "batch-inference"`},
		"workload \"ios_testflight_release\" is written \"ios-testflight-release\" here: write that\x00": {`workload: "ios_testflight_release"`, "--new-name"},
	} {
		args := []string{"record"}
		if changes[len(changes)-1] == "--new-name" {
			changes, args = changes[:len(changes)-1], append(args, "--new-name", "ios_testflight_release")
		}
		m.refused(strings.TrimRight(want, "\x00"), note(changes...), args...)
	}
	// A note that no longer stands does not keep its spelling from another.
	old := m.new(note(`workload: "css_layout"`), "record")
	m.ok("", "mark", "archive", old, "--author", "claude", "--reason", "a wrong name")
	m.new(note(`workload: "css-layout"`), "record")

	// An experiment takes the skill it followed, and otherwise is as before: its workload is
	// its own words, and a key of its own is kept as written.
	m.strict = false
	run := m.new(memDoc(memExperiment, `workload: "Batch inference, 200 files"`, `skill: "ios-release"`, `outcome: "as planned"`), "record")
	if got := m.ok("", "get", run); !strings.Contains(got, "\nskill: \"ios-release\"\n") || !strings.Contains(got, "\noutcome: \"as planned\"\n") {
		t.Errorf("get prints %q", got)
	}
	m.refused("skill must be a skill's name: 1 to 64 of a-z, 0-9 and -", memDoc(memExperiment, `skill: "iOS release"`), "record")
}

// A note with the three keys is a file an older om reads and keeps: each key is one more
// "key: JSON string" line of a note, in the form every om's front matter has, and nothing
// else of the file changes. A note an older om wrote, which checked none of them, still reads.
func TestMemoryTaskKeysAcrossVersions(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.dir = m.home
	plain := m.new(memDoc(memNote), "record")
	keyed := m.new(memDoc(memNote, `workload: "ios-testflight-release"`, `outcome: "verified"`, `skill: "ios-release"`), "record")
	read := func(id string) string {
		found, _ := filepath.Glob(filepath.Join(m.store, "*", "records", id+".md"))
		if len(found) != 1 {
			t.Fatalf("%s is in %v", id, found)
		}
		b, _ := os.ReadFile(found[0])
		return string(b)
	}
	// The two files differ only in their ID, their instant and the three lines.
	strip := regexp.MustCompile(`(?m)^(id|created): .*\n`)
	with, without := strip.ReplaceAllString(read(keyed), ""), strip.ReplaceAllString(read(plain), "")
	if got := strings.Replace(with, "workload: \"ios-testflight-release\"\noutcome: \"verified\"\nskill: \"ios-release\"\n", "", 1); got != without {
		t.Errorf("the note with the keys is\n%s\nand without them\n%s", with, without)
	}
	// What an om before these keys asks of a note's front matter line: a key of a-z, 0-9 and
	// _, then JSON that is a string, a number, true, false or a list of strings.
	line := regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}: ("([^"\\]|\\.)*"|-?[0-9.]+|true|false|\[.*\])$`)
	front := strings.Split(strings.TrimPrefix(read(keyed), "---\n"), "\n---\n")[0]
	for _, l := range strings.Split(front, "\n") {
		if !line.MatchString(l) {
			t.Errorf("an older om does not read the line %q", l)
		}
	}
	if !strings.HasPrefix(keyed, "NOTE-") || !strings.Contains(front, "\nkind: \"note\"\n") || strings.Contains(front, "om_format") {
		t.Errorf("%s is not a note an older om knows:\n%s", keyed, front)
	}

	// An older om kept these keys unchecked: its notes are read, listed and counted as notes.
	older := "NOTE-20260101T000000.000000Z-00000001"
	memPut(t, m.store, "inference", "records", older, "created: \"2026-01-01T00:00:00Z\"\nkind: \"note\"\ntitle: \"Kept by an older om.\"\nproject: \"inference\"\n"+
		"workload: \"iOS release\"\noutcome: \"done\"\nskill: \"Not A Name\"\n")
	if out := m.ok("", "query", "records", "workload=iOS release"); len(memIDs(out)) != 1 || memIDs(out)[0] != older {
		t.Errorf("query finds %q, want the older note", out)
	}
	if got := m.ok("", "get", older); !strings.Contains(got, "workload: \"iOS release\"\noutcome: \"done\"\nskill: \"Not A Name\"\n") {
		t.Errorf("get prints %q", got)
	}
	m.ok("", "brief")
	// Its spelling is not one a new note must follow: only a workload of the key's form is.
	m.new(memDoc(memNote, `workload: "ios-release"`), "record")
}

// A task note is what one task did, kept for a search to find: a title, an author and a body
// of at most 4 KiB, with a note's task keys and neither its source nor an experiment's task.
// A later turn of the task replaces it, and it is forgotten as any record.
func TestMemoryTaskNote(t *testing.T) {
	t.Parallel()
	m := memHome(t)
	m.dir = m.home
	m.strict = true
	task := func(changes ...string) string {
		return memDoc(memNote, append([]string{`kind: "task"`, "source"}, changes...)...)
	}
	note := m.new(memDoc(memNote), "record")
	first := m.new(task(`workload: "ios-release"`, `outcome: "verified"`, `skill: "ios-release"`), "record")
	if got := m.ok("", "get", first); !strings.HasPrefix(first, "TASK-") || !strings.Contains(got, "\nkind: \"task\"\n") || !strings.HasSuffix(got, "\nThe body.\n") {
		t.Errorf("get %s prints %q", first, got)
	}
	// A query of records shows it, and of kind=task only task notes.
	listed := func(args ...string) []string {
		return memIDs(m.ok("", append([]string{"query", "records"}, args...)...))
	}
	if all, tasks := listed(), listed("kind=task"); !slices.Equal(all, []string{first, note}) || !slices.Equal(tasks, []string{first}) {
		t.Errorf("query records lists %v, and kind=task %v", all, tasks)
	}
	// A body of 4 KiB is kept, and a longer one refused.
	head := strings.TrimSuffix(task(), "The body.\n")
	m.new(head+strings.Repeat("x", 4<<10-1)+"\n", "record")
	for want, doc := range map[string]string{
		"a task note is a summary of at most 4 KiB: keep what matters and link the rest": head + strings.Repeat("x", 4<<10) + "\n",
		"a task note takes no source: remove it":                                         memDoc(memNote, `kind: "task"`),
		"a task note takes no task: remove it":                                           task(`task: "asr-pipeline"`),
		"missing title":                                                                  task("title"),
		"workload must be 1 to 64 of a-z, 0-9, _ and -":                                  task(`workload: "iOS release"`),
		"replaces " + note + " is not a task note":                                       task(`replaces: "` + note + `"`),
		"replaces " + first + " is not a note":                                           memDoc(memNote, `replaces: "`+first+`"`),
	} {
		m.refused(want, doc, "record")
	}
	// A later turn's replaces the task's: the older shows only with --history.
	second := m.new(task(`title: "The second turn"`, `replaces: "`+first+`"`), "record")
	if tasks, history := listed("kind=task", "--text", "turn"), listed("kind=task", "--history"); !slices.Equal(tasks, []string{second}) || !slices.Contains(history, first) {
		t.Errorf("after a second turn kind=task lists %v, and with --history %v", tasks, history)
	}
	// Forgotten, its stub is still a task note that replaces the first, which stays replaced.
	m.ok("", "forget", second, "--author", "person", "--reason", "r")
	stub, _ := os.ReadFile(m.path(second))
	if !strings.Contains(string(stub), "\nkind: \"task\"\nreplaces: \""+first+"\"\n") || slices.Contains(listed(), first) {
		t.Errorf("after forget the stub holds %q, and query records lists %v", stub, listed())
	}
}
