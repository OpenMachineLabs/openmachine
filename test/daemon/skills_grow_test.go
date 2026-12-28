package daemon

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A grow is one test's home with both a memory store and skills: om memory and om skill
// run in the same folder, the repository app, at the time now. Its records are put in the
// store at instants the test chooses, as an om of that day wrote them.
type grow struct {
	*sk
	m       *mem
	n       int
	project string // of the records put, app for ""
}

func growHome(t *testing.T) *grow {
	t.Helper()
	s := skHome(t)
	g := &grow{sk: s, m: &mem{t: t, home: s.home, store: filepath.Join(s.home, ".openmachine", "memory"), self: "/x/bin/om", dir: filepath.Join(s.home, "app"), now: s.host().Now}}
	g.m.repo(g.m.dir, "https://github.com/alice/app.git")
	g.m.use("app")
	g.m.ok("", "project", "link", "app", g.m.dir)
	s.dir, s.now = g.m.dir, growAt(20, 12)
	return g
}

// growAt is hour o'clock on a day of December 2026, in this machine's time zone.
func growAt(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.Local) }

// growDay is t's date as brief prints it.
func growDay(t time.Time) string { return t.In(time.Local).Format("2006-01-02") }

// put writes a record of the project at the instant at, with the lines given.
func (g *grow) put(prefix string, at time.Time, lines ...string) string {
	g.t.Helper()
	g.n++
	id := fmt.Sprintf("%s-%s-%08x", prefix, at.UTC().Format("20060102T150405.000000Z"), g.n)
	p := cmp.Or(g.project, "app")
	memPut(g.t, g.m.store, p, "records", id, "created: \""+at.UTC().Format("2006-01-02T15:04:05.000000Z")+"\"\nom_tool: \"test-tool\"\nom_version: \"0.0.0\"\nproject: \""+p+"\"\n"+strings.Join(lines, "\n")+"\n")
	return id
}

// note puts a note of workload that ended as outcome, "" for none.
func (g *grow) note(at time.Time, workload, outcome string, more ...string) string {
	g.t.Helper()
	lines := []string{`kind: "note"`, `author: "claude"`, `title: "A run of it"`, `source: "agent"`, `workload: "` + workload + `"`}
	if outcome != "" {
		lines = append(lines, `outcome: "`+outcome+`"`)
	}
	return g.put("NOTE", at, append(lines, more...)...)
}

// experiment puts a measured run with the workload and the correctness given.
func (g *grow) experiment(at time.Time, workload, correctness string, more ...string) string {
	g.t.Helper()
	return g.put("EXP", at, append([]string{`kind: "experiment"`, `task: "asr"`, `workload: "` + workload + `"`, `change: "A change"`, `correctness: "` + correctness + `"`, `status: "adopted"`}, more...)...)
}

// three puts what makes workload a candidate: three notes on two dates, the first and the
// last over 8 hours apart, the last verified. It returns their IDs.
func (g *grow) three(workload string, day int) []string {
	g.t.Helper()
	return []string{g.note(growAt(day, 9), workload, "failed"), g.note(growAt(day, 15), workload, "corrected"), g.note(growAt(day+1, 10), workload, "verified")}
}

// brief reads the full skill suggestions in dir, without the project's skills above them.
func (g *grow) brief(dir string) string {
	g.t.Helper()
	was := g.m.dir
	g.m.dir = dir
	defer func() { g.m.dir = was }()
	args := []string{"brief", "--skill"}
	if dir == was {
		args = append(args, "--for", "project:app")
	}
	lines := strings.Split(strings.TrimSuffix(g.m.ok("", args...), "\n"), "\n")
	return strings.Join(slices.DeleteFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "Skills for this project")
	}), "\n")
}

func (g *grow) incompleteBrief() string {
	g.t.Helper()
	code, out, errs := g.m.run("", "brief", "--skill", "--for", "project:app")
	if code != 0 || !strings.Contains(errs, "skill list may be incomplete") {
		g.t.Fatalf("expected an incomplete catalogue warning, got %d %q %q", code, out, errs)
	}
	return out
}

// growMD is a draft's SKILL.md for name, with pitfalls under Known pitfalls.
func growMD(name string, pitfalls ...string) string {
	if pitfalls == nil {
		pitfalls = []string{"- The upload fails with an old team ID -> the export options are stale -> generate them again."}
	}
	return "---\nname: " + name + "\ndescription: Use when a build goes to testers.\n---\n# " + name + "\n\n## When to use\nA build for testers, not one for the store.\n\n" +
		"## Steps\n1. Raise the build number in <PROJECT>.\n2. Archive, then upload.\n\n## Known pitfalls\n" + strings.Join(pitfalls, "\n") + "\n\n## How to check\nThe build is listed for testers.\n"
}

// draft saves text as a draft with the flags given, and returns what om printed.
func (g *grow) draft(text string, args ...string) string {
	g.t.Helper()
	return g.ok("", append([]string{"draft", "--file", g.write("work/skill.md", text)}, args...)...)
}

// version is the 16 characters a draft's output names its version by.
func growVersion(t *testing.T, out string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, " saved: version ")
	if !ok || len(rest) < 16 {
		t.Fatalf("no version in %q", out)
	}
	return rest[:16]
}

const growGuide = "/x/bin/om memory guide skill"

// A new skill suggestion must not displace even the last decision or cut off its own
// instructions. Long names still lead to the full suggestions.
func TestSkillsBriefRoom(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	memPut(t, g.m.store, "app", "knowledge", "K-20261130T000000.000000Z-00000000",
		"created: \"2026-11-30T00:00:00Z\"\nproject: \"app\"\ntopic: \"fact\"\nbasis: \"experiment\"\nclaim: \"A result.\"\n")
	for i := range 120 {
		memPut(t, g.m.store, "app", "knowledge", fmt.Sprintf("K-20261201T000000.%06dZ-00000000", i),
			fmt.Sprintf("created: \"2026-12-01T00:00:00Z\"\nproject: \"app\"\ntopic: \"t-%02d\"\nbasis: \"user_stated\"\nclaim: \"Use tabs for indentation and preserve the alignment of continuation lines.\"\n", i))
	}
	base := g.m.ok("", "brief", "--for", "project:app")
	before, _, _ := strings.Cut(base, memFound)
	_, tail, _ := strings.Cut(base[len(before):], memDecided)
	check := func(want string) {
		t.Helper()
		out := g.m.ok("", "brief", "--for", "project:app")
		checkScopedBlocks(t, out)
		if !strings.HasPrefix(out, before+memFound) || !strings.HasSuffix(out, memDecided+tail) || strings.Count(out, "- t-") != 120 || !strings.Contains(out, want+"\n") {
			t.Fatalf("decisions changed or missing %q in %d bytes", want, len(out))
		}
	}
	g.three("windows", 5)
	g.three("memory-share", 7)
	check("For memory-share (new skill) or windows (new skill), run " + growGuide + " before replying if the user is present.")
	for i, ch := range []string{"a", "b", "c"} {
		g.three(strings.Repeat(ch, 64), 10+2*i)
	}
	check("3 skill suggestions. If the user is present, check /x/bin/om memory brief --skill --for project:app before replying.")
	details := g.m.ok("", "brief", "--skill", "--for", "project:app")
	if strings.Count(details, growGuide+" before your final message.\n") != 3 || strings.Contains(details, "K-") {
		t.Fatalf("skill details printed %q", details)
	}
}

// brief names a place's workloads, and a candidate only once its records are enough and
// where one of them is in the reading set; a temporary place gets neither.
func TestSkillsGrowBrief(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	// A task note counts toward no candidate, and names no workload.
	for i := range 3 {
		g.put("TASK", growAt(1+i, 9), `kind: "task"`, `author: "claude"`, `title: "A task"`, `workload: "task-notes"`, `outcome: "verified"`)
	}
	if got := g.brief(g.m.dir); got != "" {
		t.Errorf("with nothing noted brief printed %q", got)
	}
	// Three records on one date; three on two dates within 8 hours; three over 8 hours on two
	// dates, none verified: none is a candidate.
	g.note(growAt(1, 8), "one-date", "verified")
	g.note(growAt(1, 13), "one-date", "verified")
	g.note(growAt(1, 22), "one-date", "failed")
	g.note(growAt(2, 22), "two-dates-close", "verified")
	g.note(growAt(3, 1), "two-dates-close", "verified")
	g.note(growAt(3, 5), "two-dates-close", "verified")
	g.note(growAt(4, 8), "none-verified", "failed")
	g.note(growAt(4, 20), "none-verified", "unverified")
	g.note(growAt(5, 9), "none-verified", "")
	listed := "workloads noted here: none-verified, two-dates-close, one-date (reuse one when you note a task of that kind)"
	if got := g.brief(g.m.dir); got != listed {
		t.Errorf("brief printed %q, want %q", got, listed)
	}
	// Every condition met: one line, with its numbers.
	g.three("ios-testflight-release", 6)
	line := "A skill for ios-testflight-release is worth drafting (3 records since " + growDay(growAt(6, 9)) + ", 1 verified): when you finish a task of that kind with the person answering you, read " +
		growGuide + " before your final message."
	listed = strings.Replace(listed, "here: ", "here: ios-testflight-release, ", 1)
	if got := g.brief(g.m.dir); got != line+"\n"+listed {
		t.Errorf("brief printed %q, want %q", got, line+"\n"+listed)
	}
	// Only in a place whose reading set has a record of it.
	other := filepath.Join(g.home, "web")
	g.m.repo(other, "https://github.com/alice/web.git")
	if got := g.brief(other); got != "" {
		t.Errorf("in another project brief printed %q", got)
	}
	// A temporary place has a store of its own, and none of these lines.
	temporary, err := os.MkdirTemp(shortTemp, "omtmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(temporary) })
	if got := g.brief(temporary); got != "" {
		t.Errorf("in a temporary place brief printed %q", got)
	}
	// An experiment counts as a record: under a note's workload its own is near, verified with
	// correctness pass and failed with fail; else under its own, when that is a workload's name.
	g.note(growAt(8, 9), "batch_inference", "unverified")
	g.experiment(growAt(8, 20), "Batch Inference", "fail")
	g.experiment(growAt(9, 9), "batch-inference", "pass")
	g.experiment(growAt(9, 10), "Batch inference, 200 files", "pass")
	g.experiment(growAt(10, 9), "lora-finetune", "pass")
	g.experiment(growAt(10, 20), "lora-finetune", "not_run")
	g.experiment(growAt(11, 9), "lora-finetune", "fail")
	want := []string{
		"A skill for lora-finetune is worth drafting (3 records since " + growDay(growAt(10, 9)) + ", 1 verified): when you finish a task of that kind with the person answering you, read " + growGuide + " before your final message.",
		"A skill for batch_inference is worth drafting (3 records since " + growDay(growAt(8, 9)) + ", 1 verified): when you finish a task of that kind with the person answering you, read " + growGuide + " before your final message.",
		line,
		"workloads noted here: lora-finetune, batch_inference, ios-testflight-release, none-verified, two-dates-close, one-date (reuse one when you note a task of that kind)",
	}
	if got := g.brief(g.m.dir); got != strings.Join(want, "\n") {
		t.Errorf("brief printed\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	// At most three candidate lines, and the 8 newest workloads.
	g.three("fourth", 12)
	for i := 0; i < 4; i++ {
		g.note(growAt(14, 9+i), fmt.Sprintf("more-%d", i), "verified")
	}
	got := strings.Split(g.brief(g.m.dir), "\n")
	if len(got) != 4 || !strings.HasPrefix(got[0], "A skill for fourth is worth drafting ") || !strings.HasPrefix(got[2], "A skill for batch_inference is worth drafting ") ||
		got[3] != "workloads noted here: more-3, more-2, more-1, more-0, fourth, lora-finetune, batch_inference, ios-testflight-release (reuse one when you note a task of that kind)" {
		t.Errorf("brief printed\n%s", strings.Join(got, "\n"))
	}
	// Records over 90 days old count toward none; a lock that cannot be read leaves no candidate.
	g.now = growAt(6, 9).Add(91 * 24 * time.Hour)
	if got := g.brief(g.m.dir); strings.Contains(got, "skill for ios-testflight-release is") || !strings.Contains(got, "skill for fourth is") {
		t.Errorf("91 days on brief printed\n%s", got)
	}
	g.now = growAt(20, 12)
	g.write(".openmachine/skills.lock", "{")
	if code, out, errs := g.m.run("", "brief", "--skill", "--text", "release"); code != 0 || out != "" || !strings.Contains(errs, "skill list may be incomplete") {
		t.Errorf("unreadable search: %d %q %q", code, out, errs)
	}
	if got := g.incompleteBrief(); strings.Contains(got, "worth drafting") || !strings.HasPrefix(got, "workloads noted here: ") {
		t.Errorf("with a lock it cannot read brief printed\n%s", got)
	}
}

// record tells the agent of a candidate that the record it wrote concerns, in one more line
// after what it prints without one: a new skill for its workload, or a new version of the
// skill it names or that covers its workload.
func TestSkillsGrowRecord(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	// record writes at this moment, so the records before it are put from it.
	start := time.Now()
	g.now = start.Add(-time.Minute)
	ago := func(hours int) time.Time { return start.Add(-time.Duration(hours) * time.Hour) }
	w := "ios-testflight-release"
	// said is what record prints after the ID and the line of what it wrote.
	said := func(doc string) string {
		t.Helper()
		lines := strings.SplitAfterN(g.m.ok(doc, "record"), "\n", 3)
		if len(lines) != 3 || lines[1] != g.m.ok("", "query", "records", "id="+strings.TrimSpace(lines[0])) {
			t.Fatalf("record printed %q", lines)
		}
		return lines[2]
	}
	note := func(changes ...string) string {
		return memDoc(memNote, append([]string{`workload: "` + w + `"`, `outcome: "verified"`}, changes...)...)
	}
	draft := func(records, verified int) string {
		return fmt.Sprintf("om memory: a skill for %s is now worth drafting (%d records since %s, %d verified). If the person is answering you in this session, "+
			"then before your final message read %s and do as it says: draft, try, then ask them once. In a run nobody watches, do nothing.\n", w, records, growDay(ago(60)), verified, growGuide)
	}
	// Two records and a third none of which is verified are no candidate. The note that makes
	// one is told so, and after it a task note, which counts toward none, and an experiment
	// whose own words are near the workload; a record of another workload or of none is not.
	g.note(ago(60), w, "failed")
	g.note(ago(30), w, "corrected")
	for i, c := range []struct{ doc, want string }{
		{note("outcome"), ""},
		{note(), draft(4, 1)},
		{note(`workload: "another"`), ""},
		{note("workload"), ""},
		{note(`kind: "task"`, "source"), draft(4, 1)},
		{memDoc(memExperiment, `workload: "iOS TestFlight release"`, `machines: ["mac-1"]`), draft(5, 2)},
	} {
		if got := said(c.doc); got != c.want {
			t.Errorf("record %d printed %q after its line, want %q", i, got, c.want)
		}
	}
	// A temporary place has a store of its own, and no candidate.
	temporary, err := os.MkdirTemp(shortTemp, "omtmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(temporary) })
	app := g.m.dir
	g.m.dir = temporary
	g.m.target = ""
	first := g.m.new(note(), "record")
	files, _ := filepath.Glob(filepath.Join(g.home, ".openmachine", "scratch", "*", "*", "records", first+".md"))
	if len(files) != 1 {
		t.Fatalf("%s is in %v", first, files)
	}
	for _, at := range []time.Time{ago(60), ago(30)} {
		id := "NOTE-" + at.UTC().Format("20060102T150405.000000Z") + "-00000000"
		g.write(strings.TrimPrefix(filepath.Dir(files[0]), g.home)+"/"+id+".md", strings.ReplaceAll(g.read(strings.TrimPrefix(files[0], g.home)), first, id))
	}
	if got := said(note()); got != "" {
		t.Errorf("in a temporary place record printed %q after its line", got)
	}
	g.m.dir = app
	g.m.target = "app"
	// While a draft waits nothing is said; once it is installed its workload is no new candidate.
	g.draft(growMD("ios-release"), "--workload", w)
	if got := said(note()); got != "" {
		t.Errorf("while a draft waits record printed %q after its line", got)
	}
	g.ok("", "approve", "ios-release", "--version", growID(g.read(".openmachine/drafts/ios-release/SKILL.md"))[:16], "--author", "bella")
	if got := said(note()); got != "" {
		t.Errorf("with the skill installed record printed %q after its line", got)
	}
	// Records of its workload since it was approved, as a new candidate needs them: an update,
	// for a record of the workload and for one that names the skill. Two that name it as gone
	// wrong: a fix. It was approved as of a minute before this test's seven records.
	g.note(start.Add(30*time.Hour), w, "unverified")
	update := fmt.Sprintf("om memory: the skill ios-release has 7 more records of %s since %s. If the person is answering you in this session, "+
		"then before your final message read %s to propose an update, and ask them once. In a run nobody watches, do nothing.\n", w, growDay(g.now), growGuide)
	fix := fmt.Sprintf("om memory: the skill ios-release went wrong 2 times since %s. If the person is answering you in this session, "+
		"then before your final message read %s to propose a fix, and ask them once. In a run nobody watches, do nothing.\n", growDay(g.now), growGuide)
	for i, c := range []struct{ doc, want string }{
		{note(), update},
		{note("workload", `skill: "ios-release"`, `outcome: "failed"`), update},
		{note("workload", `skill: "ios-release"`, `outcome: "corrected"`), fix},
	} {
		if got := said(c.doc); got != c.want {
			t.Errorf("with the skill installed record %d printed %q after its line, want %q", i, got, c.want)
		}
	}
	// With another workload a candidate too: nothing from a store read only in part; then a
	// record that concerns both candidates is told of the first alone, and one of the
	// workload of that workload's.
	also := `workload: "android-play-upload"`
	g.note(ago(60), "android-play-upload", "failed")
	g.note(ago(30), "android-play-upload", "verified")
	memPut(t, g.m.store, "elsewhere", "records", "NOTE-20260101T000000.000000Z-00000000", "kind: \"note\"\ntitle: \"Another project's\"\nproject: \"elsewhere\"\n")
	locked := filepath.Join(g.m.store, "elsewhere", "records")
	os.Chmod(locked, 0)
	_, out, _ := g.m.run(note(also), "record")
	os.Chmod(locked, 0o700)
	if strings.Count(out, "\n") != 2 && os.Geteuid() != 0 && runtime.GOOS != "windows" { // root reads it all the same, and Windows keeps no mode
		t.Errorf("with a folder of the store it cannot read record printed %q", out)
	}
	if got, want := said(note(also, `skill: "ios-release"`))+said(note(also)), fix+strings.Replace(draft(5, 4), w, "android-play-upload", 1); got != want {
		t.Errorf("with two candidates the records printed %q after their lines, want %q", got, want)
	}

	// After the person turned the workload down, nothing until three more records.
	g = growHome(t)
	g.now = start.Add(-time.Minute)
	g.note(ago(60), w, "verified")
	g.note(ago(30), w, "failed")
	g.note(ago(10), w, "verified")
	g.ok("", "reject", "--workload", w, "--author", "bella", "--reason", "not worth it")
	if got := said(note()) + said(note()); got != "" {
		t.Errorf("two records after a rejection printed %q after their lines", got)
	}
	if got := said(note()); got != draft(6, 5) {
		t.Errorf("the third record after a rejection printed %q after its line, want %q", got, draft(6, 5))
	}
}

// growLock is the lock's entry of the skill name.
func (g *grow) entry(name string) map[string]any {
	g.t.Helper()
	var lock struct {
		Skills map[string]map[string]any `json:"skills"`
	}
	if err := json.Unmarshal([]byte(g.read(".openmachine/skills.lock")), &lock); err != nil {
		g.t.Fatalf("skills.lock: %v", err)
	}
	return lock.Skills["personal/"+name]
}

// growID is the version ID of a draft whose SKILL.md is text.
func growID(text string) string {
	file := sha256.Sum256([]byte(text))
	lines := sha256.Sum256([]byte("644 " + hex.EncodeToString(file[:]) + " SKILL.md\n"))
	return hex.EncodeToString(lines[:])
}

// kept lists every file under the home's .openmachine but those in drafts, with its size.
func (g *grow) kept() string {
	var all []string
	filepath.WalkDir(g.path(".openmachine"), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == "drafts" {
			return filepath.SkipDir
		} else if info, _ := os.Lstat(path); err == nil && info != nil && !info.IsDir() {
			all = append(all, fmt.Sprintf("%s %d", path, info.Size()))
		}
		return nil
	})
	return strings.Join(all, "\n")
}

// rejected reads drafts/rejected.json.
func (g *grow) rejected() []map[string]any {
	g.t.Helper()
	var all []map[string]any
	if text := g.read(".openmachine/drafts/rejected.json"); text != "" && json.Unmarshal([]byte(text), &all) != nil {
		g.t.Fatalf("rejected.json holds %q", text)
	}
	return all
}

// A draft is checked and saved in drafts/ only, asked about once, replaced by a new one for
// the same candidate, and installed by approve as the version the person saw.
func TestSkillsDraft(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w, also := "ios-testflight-release", "ios-appstore-release"
	file := g.write("work/skill.md", growMD("ios-release"))
	first := g.note(growAt(6, 9), w, "failed")
	g.refused("no candidate yet: "+w+" needs more records for a skill", "draft", "--file", file, "--workload", w)
	// The person may ask for one, but never from records none of which is verified.
	g.refused("no verified record yet: check the task worked, then note it", "draft", "--file", file, "--workload", w, "--asked")
	ids := []string{first, g.note(growAt(6, 15), w, "corrected"), g.note(growAt(7, 10), w, "verified")}
	more := g.three(also, 8)
	// A temporary place gets no draft, asked for or not.
	temporary, err := os.MkdirTemp(shortTemp, "omtmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(temporary) })
	g.dir = temporary
	g.refused("this is a temporary folder: run it in the project's folder", "draft", "--file", file, "--workload", w)
	g.refused("this is a temporary folder: run it in the project's folder", "draft", "--file", file, "--workload", w, "--asked")
	g.dir = g.m.dir
	g.refused("the workload css-layout-fix has no record: leave it out", "draft", "--file", file, "--workload", w+",css-layout-fix")

	// Saved: only drafts/ is written, with the keys om sets, and the question is printed.
	out := g.draft(growMD("ios-release"), "--workload", w+","+also)
	v1 := growVersion(t, out)
	saved := g.read(".openmachine/drafts/ios-release/SKILL.md")
	sources := strings.Join(append(append([]string{}, ids...), more...), ",")
	if want := strings.Replace(growMD("ios-release"), "testers.\n---\n", "testers.\nmetadata:\n  openmachine-workload: \""+w+","+also+"\"\n  openmachine-sources: \""+sources+"\"\n  openmachine-scope: \"project:app\"\n---\n", 1); saved != want {
		t.Errorf("the draft saved is\n%s\nwant\n%s", saved, want)
	}
	lines := fmt.Sprint(strings.Count(saved, "\n"))
	question := "  Make \"ios-release\" a skill for agents working in project app? Done 3 times since " + growDay(growAt(6, 9)) + "; 2 went wrong.\n" +
		"options: install; show me a summary first; I want to change it together\n"
	if want := "draft ios-release saved: version " + v1 + ", " + lines + " lines, 2 steps, 1 pitfall. Try it, then ask once, at the end of your final message:\n" + question +
		"install: /x/bin/om skill approve ios-release --version " + v1 + " --author PERSON\nonly if they want it wider: review om memory groups and add --scope group:NAME --members KEY1,KEY2, or --scope all for every project\n"; out != want || v1 != growID(saved)[:16] {
		t.Errorf("draft printed\n%s\nwant\n%s", out, want)
	}
	at := g.now.UTC().Format("2006-01-02T15:04:05Z")
	if got, want := g.read(".openmachine/drafts/ios-release/draft.json"), "{\n  \"update\": null,\n  \"asked\": false,\n  \"from\": [],\n  \"reason\": \"\",\n  \"at\": \""+at+"\"\n}\n"; got != want {
		t.Errorf("draft.json holds %q, want %q", got, want)
	}
	if g.exists(".openmachine/skills") || g.exists(".openmachine/skills.lock") || g.exists(".agents") || g.exists(".claude/skills") {
		t.Errorf("draft wrote the store, the lock or a link")
	}
	if got, want := g.ok("", "list"), "ios-release  draft: waits for your answer; for agents working in project app  version "+v1[:7]+"  from this machine's memory  saved "+strings.Split(at, "T")[0]+"\n"; got != want {
		t.Errorf("list printed %q, want %q", got, want)
	}
	if got, want := g.ok("", "show", "ios-release"), "ios-release draft, version "+v1+", not installed\nfor: "+w+", "+also+"\nscope: agents working in project app\nsaved: "+at+"\n\n"+saved; got != want {
		t.Errorf("show printed\n%s\nwant\n%s", got, want)
	}

	// While it waits brief names it and no candidate, so that a draft a run nobody watched
	// saved is asked about.
	workloads := "workloads noted here: " + also + ", " + w + " (reuse one when you note a task of that kind)"
	waits := "The draft of the skill ios-release waits for the person's answer: when you finish a task of its kind with the person answering you, read " + growGuide + " before your final message and ask them once.\n"
	if got := g.m.ok("", "brief", "--for", "project:app"); !strings.Contains(got, "Pending skill draft ios-release. If relevant and the user is here, read "+growGuide+" and ask once.\n") {
		t.Errorf("missing pending draft in %q", got)
	}
	if got := g.brief(g.m.dir); got != waits+workloads {
		t.Errorf("brief printed\n%s\nwant\n%s", got, waits+workloads)
	}
	// The machine still has only one draft slot. Another project and a
	// temporary folder get no reminder. The inventory still shows it.
	other := filepath.Join(g.home, "web")
	g.m.repo(other, "https://github.com/alice/web.git")
	if got := g.brief(other); got != "" {
		t.Errorf("in another project brief printed %q", got)
	}
	g.in("web", func() {
		if got := g.ok("", "list"); !strings.Contains(got, "ios-release  draft: waits for your answer; for agents working in project app") {
			t.Errorf("the machine inventory lost the draft: %s", got)
		}
	})
	temporary, err = os.MkdirTemp(shortTemp, "omtmp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(temporary) })
	if got := g.brief(temporary); got != "" {
		t.Errorf("in a temporary place brief printed %q", got)
	}

	// A draft for the same candidate replaces it under any name and keeps its 14 days; one
	// for another candidate is refused.
	g.now = g.now.Add(24 * time.Hour)
	text := growMD("testflight", "- The upload fails with an old team ID -> the export options are stale -> generate them again.", "- The build is not listed -> it is still processing -> wait, then look again.")
	v2 := growVersion(t, g.draft(text, "--workload", w+","+also))
	record := "{\n  \"update\": null,\n  \"asked\": false,\n  \"from\": [],\n  \"reason\": \"\",\n  \"at\": \"" + at + "\"\n}\n"
	if got := g.read(".openmachine/drafts/testflight/draft.json"); got != record || g.exists(".openmachine/drafts/ios-release") || v2 == v1 {
		t.Errorf("the draft that replaced it holds %q, want %q", got, record)
	}
	if got := g.ok("", "show", "testflight"); !strings.Contains(got, "\nsaved: "+at+"\n\n---\nname: testflight\n") {
		t.Errorf("show printed\n%s", got)
	}
	g.three("android-play-upload", 10)
	g.refused("the draft testflight waits: approve or reject it first", "draft", "--file", file, "--workload", "android-play-upload")

	// approve takes the version the person saw, of a draft that still passes every check.
	g.refused("Give the version as printed: 16 characters or more.", "approve", "testflight", "--version", v2[:12], "--author", "bella")
	g.refused("The draft testflight is no longer version "+v1+". Save it again with draft, and ask about the version that prints.", "approve", "testflight", "--version", v1, "--author", "bella")
	g.refused("no draft waits as ios-release", "approve", "ios-release", "--version", v1, "--author", "bella")
	good := g.read(".openmachine/drafts/testflight/SKILL.md")
	byHand := strings.Replace(good, "## How to check\n", "## How to check\nIt worked on 2026-12-01.\n", 1)
	g.write(".openmachine/drafts/testflight/SKILL.md", byHand)
	g.refused("The draft testflight is no longer version "+v2+". Save it again with draft, and ask about the version that prints.", "approve", "testflight", "--version", v2, "--author", "bella")
	g.refused(fmt.Sprintf("SKILL.md line %d holds a date: a skill says how to do the task, not when it was done", strings.Count(strings.Split(byHand, "It worked")[0], "\n")+1),
		"approve", "testflight", "--version", growID(byHand)[:16], "--author", "bella")
	g.write(".openmachine/drafts/testflight/SKILL.md", good)
	if g.exists(".openmachine/skills.lock") || g.exists(".openmachine/skills/personal") {
		t.Errorf("a refused approve installed something")
	}

	// The person's yes installs it for its project, on a machine that never synced skills too.
	// What it rests on was checked when it was saved: a record archived since, or a temporary
	// folder, does not stop it; a file put beside its SKILL.md is not installed.
	g.m.ok("", "mark", "archive", ids[2], "--author", "bella", "--reason", "a wrong run")
	g.write(".openmachine/drafts/testflight/run.txt", "more")
	g.dir = temporary
	if got, want := g.ok("", "approve", "testflight", "--version", v2, "--author", "bella"), "installed testflight for agents working in project app\n"; got != want {
		t.Errorf("approve printed %q, want %q", got, want)
	}
	g.dir = g.m.dir
	e := g.entry("testflight")
	approved, _ := e["approved"].(map[string]any)
	if fmt.Sprint(e["digest"]) != "sha256:"+growID(good) || fmt.Sprint(e["source"]) != "map[type:promoted]" || fmt.Sprint(approved) != "map[at:"+g.now.UTC().Format("2006-01-02T15:04:05Z")+" by:bella flags:[] via:draft]" {
		t.Errorf("the lock holds %v", e)
	}
	if g.read(".openmachine/skills/personal/testflight/SKILL.md") != good || g.exists(".agents/skills/testflight") ||
		g.exists(".claude/skills/testflight") || g.exists(".openmachine/drafts/testflight") || g.exists(".openmachine/skills/personal/testflight/run.txt") {
		t.Errorf("approve did not install the draft and delete it")
	}
	if got := g.ok("", "list"); got != "testflight  active; for agents working in project app  version "+v2[:7]+"  from this machine's memory  approved from a draft "+g.now.UTC().Format("2006-01-02")+"\n" {
		t.Errorf("list printed %q", got)
	}
	if got := g.ok("", "show", "testflight"); !strings.Contains(got, "\napproved: version "+v2[:7]+" from a draft by bella at ") {
		t.Errorf("show printed\n%s", got)
	}
	// Neither workload it names is a new candidate now; the third still is.
	if got := g.brief(g.m.dir); strings.Contains(got, "skill for "+w+" is") || strings.Contains(got, "skill for "+also+" is") || !strings.HasPrefix(got, "A skill for android-play-upload is worth drafting (3 records since ") || strings.Contains(got, "skill draft") {
		t.Errorf("after approve brief printed\n%s", got)
	}
	g.refused("no candidate yet: the skill testflight covers "+w+": draft its new version with --update testflight", "draft", "--file", file, "--workload", w)
	g.refused("the skill testflight covers "+w+": use --update testflight --asked", "draft", "--file", file, "--workload", w, "--asked")
	g.refused("the skill testflight covers the workload "+also+": leave it out", "draft", "--file", file, "--workload", "android-play-upload,"+also)

	// Removing a skill from memory is a rejection of its workloads.
	g.ok("", "remove", "testflight", "--yes")
	all := g.rejected()
	if len(all) != 2 || fmt.Sprint(all[0]) != "map[at:"+g.now.UTC().Format("2006-01-02T15:04:05Z")+" author: name:testflight reason:removed scope:project:app workload:"+w+"]" || all[1]["workload"] != also {
		t.Errorf("after remove rejected.json holds %v", all)
	}
	if got := g.brief(g.m.dir); strings.Contains(got, "skill for "+w+" is") || strings.Contains(got, "skill for "+also+" is") {
		t.Errorf("after remove brief printed\n%s", got)
	}
}

// show says who the version it prints is for, not who the one in use is for; list says it of
// the one in use and of a draft. A team's copy has no scope, whatever its versions say.
func TestSkillsShowScope(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	const project, all = "agents working in project app", "every agent on this computer"
	const work = ".openmachine/skills/personal/app-release/"
	id := func(digest any) string { return strings.TrimPrefix(fmt.Sprint(digest), "sha256:") }
	// edit keeps text and the file beside it as a new version, held when that file is a script.
	edit := func(text, name, data string) {
		t.Helper()
		g.write(work+"SKILL.md", text)
		g.write(work+name, data)
		g.terminal = true
		g.ok("y\n", "update", "app-release")
		g.terminal = false
	}
	check := func(want, state, version string, file ...string) {
		t.Helper()
		got := g.ok("", append([]string{"show", "app-release@" + version}, file...)...)
		if !strings.HasPrefix(got, "app-release version "+version[:16]+", "+state+"\n") || !strings.Contains(got, "\nscope: "+want+"\n") {
			t.Errorf("show of version %s %v printed\n%s\nwant it %s, for %s", version[:7], file, got, state, want)
		}
	}

	g.three("release", 6)
	g.draft(growMD("app-release"), "--workload", "release")
	scoped := g.read(".openmachine/drafts/app-release/SKILL.md")
	first := growID(scoped)
	g.ok("", "approve", "app-release", "--version", first[:16], "--author", "bella")
	global := strings.Replace(scoped, "  openmachine-scope: \"project:app\"\n", "", 1)

	edit(global, "notes.md", "For everyone.\n")
	second := id(g.entry("app-release")["digest"])
	check(project, "kept", first)
	check(all, "in use", second)
	if got := g.ok("", "list"); !strings.HasPrefix(got, "app-release  active; for "+all+"  version "+second[:7]) {
		t.Errorf("list printed %q", got)
	}

	edit(scoped, "notes.md", "For the project.\n")
	third := id(g.entry("app-release")["digest"])
	check(project, "in use", third, "notes.md")
	check(all, "kept", second)
	check(all, "kept", second, "notes.md")

	edit(global, "run.sh", "echo done\n")
	review, _ := g.entry("app-release")["review"].(map[string]any)
	held := id(review["digest"])
	check(all, "waiting for review", held)
	check(all, "waiting for review", held, "run.sh")
	check(project, "in use", third)

	g.write(".openmachine/skills.lock", strings.Replace(g.read(".openmachine/skills.lock"), `"promoted"`, `"team"`, 1))
	for _, version := range []string{first, second, third, held} {
		if got := g.ok("", "show", "app-release@"+version); strings.Contains(got, "\nscope: ") {
			t.Errorf("show of a team's version %s printed\n%s", version[:7], got)
		}
	}
	if got := g.ok("", "list"); strings.Contains(got, "; for ") {
		t.Errorf("list of a team's skill printed %q", got)
	}
}

func TestSkillsDraftReplacement(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	const w, dir = "ios-release-upload", ".openmachine/drafts/"
	g.three(w, 10)
	g.draft(growMD("ios-release"), "--workload", w)
	original := g.ok("", "show", "ios-release")
	text := g.read(dir + "ios-release/SKILL.md")
	record := g.read(dir + "ios-release/draft.json")
	file := g.write("work/next.md", growMD("testflight"))

	// A name change must not cost the person either the draft or an unrelated folder.
	other := g.write(dir+"testflight/notes", "keep")
	g.refused("cannot write ~/.openmachine/drafts here", "draft", "--file", file, "--workload", w)
	if g.ok("", "show", "ios-release") != original || g.read(dir+"testflight/notes") != "keep" {
		t.Fatal("the failed replacement changed a file")
	}
	if err := os.RemoveAll(filepath.Dir(other)); err != nil {
		t.Fatal(err)
	}

	// A stop before publication leaves the original available even to read-only brief.
	const previous = dir + ".previous-ios-release"
	if err := os.Rename(g.path(dir+"ios-release"), g.path(previous)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.m.ok("", "brief", "--for", "project:app"), "Pending skill draft ios-release.") || g.ok("", "show", "ios-release") != original || !g.exists(previous) {
		t.Fatal("reading an interrupted replacement lost or moved the original")
	}
	g.now = g.now.Add(time.Hour)
	g.ok("", "draft", "--file", file, "--workload", w)
	if g.exists(previous) || g.read(dir+"testflight/draft.json") != record {
		t.Fatal("replacing the recovered draft left a copy or reset its deadline")
	}

	// A stop after publication must not let the earlier version reappear after an answer.
	g.write(previous+"/SKILL.md", text)
	g.write(previous+"/draft.json", record)
	g.refused("no draft waits as ios-release", "approve", "ios-release", "--version", growID(text)[:16], "--author", "bella")
	g.ok("", "reject", "testflight", "--author", "bella")
	if g.exists(previous) || strings.Contains(g.ok("", "list"), "draft:") {
		t.Fatal("the answered draft returned")
	}
}

// Agents that draft at the same moment leave one draft: the others are told it waits, as if
// they had come after it, and two that draft the same skill both save it.
func TestSkillsDraftTogether(t *testing.T) {
	t.Parallel()
	names := []string{"ios-release", "android-release", "web-release"}
	for round := range 5 {
		g := growHome(t)
		for i, name := range names {
			g.three(name+"-upload", 10+2*i)
		}
		type result struct {
			name, errs string
			code       int
		}
		results := make(chan result)
		for i := 0; i < 2*len(names); i++ {
			name := names[i%len(names)]
			file := g.write(fmt.Sprintf("work/%d/skill.md", i), growMD(name))
			go func() {
				code, _, errs := g.run("", "draft", "--file", file, "--workload", name+"-upload")
				results <- result{name, errs, code}
			}()
		}
		var all []result
		for range 2 * len(names) {
			all = append(all, <-results)
		}
		var saved []string
		entries, _ := os.ReadDir(g.path(".openmachine/drafts"))
		for _, e := range entries {
			if e.IsDir() {
				saved = append(saved, e.Name())
			}
		}
		if len(saved) != 1 {
			t.Fatalf("round %d left the drafts %v, want one", round, saved)
		}
		for _, r := range all {
			if want := "om: the draft " + saved[0] + " waits: approve or reject it first\n"; r.name == saved[0] && (r.code != 0 || r.errs != "") || r.name != saved[0] && (r.code != 1 || r.errs != want) {
				t.Errorf("round %d: the draft of %s beside %s: exit %d, stderr %q", round, r.name, saved[0], r.code, r.errs)
			}
		}
	}
}

// reject records that the person wants no skill for a workload, or not this draft, and
// writes only drafts/: the workload is a candidate again after three more records. A draft
// nobody answers for 14 days counts as rejected.
func TestSkillsReject(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w := "android-play-upload"
	g.three(w, 6)
	file := g.write("work/skill.md", growMD("play-upload"))
	before := g.kept()
	if got, want := g.ok("", "reject", "--workload", w, "--author", "bella", "--reason", "not worth it"), "recorded: no skill for "+w+" for now, for agents working in project app\n"; got != want {
		t.Errorf("reject printed %q, want %q", got, want)
	}
	stamp := func() string { return g.now.UTC().Format("2006-01-02T15:04:05Z") }
	if all := g.rejected(); len(all) != 1 || fmt.Sprint(all[0]) != "map[at:"+stamp()+" author:bella name: reason:not worth it scope:project:app workload:"+w+"]" || g.kept() != before {
		t.Errorf("after reject rejected.json holds %v, and beside drafts/ there is\n%s\nwas\n%s", all, g.kept(), before)
	}
	// Two more records: not yet. A third: a candidate again, and draft says why it was turned down.
	g.note(growAt(21, 9), w, "verified")
	g.note(growAt(21, 10), w, "failed")
	rejectedOn := growDay(g.now)
	g.now = growAt(22, 12)
	if got := g.brief(g.m.dir); strings.Contains(got, "worth drafting") {
		t.Errorf("two records after a rejection brief printed\n%s", got)
	}
	g.refused("no candidate yet: "+w+" needs more records for a skill", "draft", "--file", file, "--workload", w)
	g.note(growAt(21, 11), w, "verified")
	if got := g.brief(g.m.dir); !strings.HasPrefix(got, "A skill for "+w+" is worth drafting (6 records since "+growDay(growAt(6, 9))+", 3 verified): ") {
		t.Errorf("three records after a rejection brief printed\n%s", got)
	}
	if got := g.ok("", "draft", "--file", file, "--workload", w); !strings.HasPrefix(got, "rejected before ("+rejectedOn+"): not worth it\ndraft play-upload saved: version ") {
		t.Errorf("draft printed\n%s", got)
	}
	// reject NAME deletes that draft; with none saved, and no skill from memory of the name, it is refused.
	before = g.kept()
	if got, want := g.ok("", "reject", "play-upload", "--author", "bella"), "rejected the draft play-upload: it is deleted\n"; got != want {
		t.Errorf("reject printed %q, want %q", got, want)
	}
	if all := g.rejected(); len(all) != 2 || fmt.Sprint(all[1]) != "map[at:"+stamp()+" author:bella name:play-upload reason: scope:project:app workload:"+w+"]" || g.kept() != before || g.exists(".openmachine/drafts/play-upload") {
		t.Errorf("after reject rejected.json holds %v", all)
	}
	g.refused("no draft waits as play-upload, and no skill from memory has that name", "reject", "play-upload", "--author", "bella")
	for _, args := range [][]string{{"reject", "play-upload"}, {"reject", "--author", "bella"}, {"reject", "play-upload", "--workload", w, "--author", "bella"}, {"approve", "play-upload", "--version", strings.Repeat("a", 16)},
		{"approve", "play-upload", "--author", "bella"}, {"draft"}, {"draft", "--file", file}, {"draft", "--file", file, "--workload", w, "--update", "x"}, {"draft", "--file", file, "--workload", w, "--reason", "r"},
		{"draft", "--file", file, "--workload", w, "--from", "NOTE-1"}, {"draft", "--file", file, "--asked"}} {
		if code, out, errs := g.run("", args...); code != 2 || out != "" || !strings.HasPrefix(errs, "usage: om skill add ") {
			t.Errorf("om skill %v: exit %d, %q, %q", args, code, out, errs)
		}
	}

	// A draft waits 14 days from its save; then it counts as rejected, and the next om skill
	// command records that and deletes it.
	g.note(growAt(23, 9), w, "verified")
	g.note(growAt(23, 10), w, "verified")
	g.note(growAt(23, 11), w, "verified")
	g.now = growAt(24, 12)
	saved := g.now
	if got := g.ok("", "draft", "--file", file, "--workload", w); !strings.HasPrefix(got, "rejected before ("+growDay(growAt(22, 12))+"): no reason given\ndraft play-upload saved: version ") {
		t.Errorf("draft printed\n%s", got)
	}
	g.now = saved.Add(14*24*time.Hour - time.Second)
	if got := g.brief(g.m.dir); !strings.HasPrefix(got, "The draft of the skill play-upload waits ") || strings.Contains(got, "worth drafting") || !g.exists(".openmachine/drafts/play-upload") {
		t.Errorf("a second before 14 days brief printed\n%s", got)
	}
	g.now = saved.Add(14 * 24 * time.Hour)
	if got := g.brief(g.m.dir); strings.Contains(got, "skill") || !g.exists(".openmachine/drafts/play-upload") || len(g.rejected()) != 2 {
		t.Errorf("after 14 days brief printed\n%s", got)
	}
	g.now = g.now.Add(time.Hour)
	if got, want := g.ok("", "list"), "No skills on this machine. Add one: /x/bin/om skill add SOURCE\n"; got != want {
		t.Errorf("list printed %q, want %q", got, want)
	}
	if all := g.rejected(); len(all) != 3 || fmt.Sprint(all[2]) != "map[at:"+saved.Add(14*24*time.Hour).UTC().Format("2006-01-02T15:04:05Z")+" author: name:play-upload reason:unanswered scope:project:app workload:"+w+"]" || g.exists(".openmachine/drafts/play-upload") {
		t.Errorf("after 14 days rejected.json holds %v", all)
	}
}

// draft refuses each thing a draft may not be, naming the line or the part missing, and
// remarks on what is only worth a second look.
func TestSkillsDraftChecks(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w := "ios-testflight-release"
	ids := g.three(w, 6)
	md := growMD("ios-release")
	lineOf := func(text, part string) int { return strings.Count(strings.Split(text, part)[0], "\n") + 1 }
	refuse := func(want, text string, args ...string) {
		t.Helper()
		g.refused(want, append([]string{"draft", "--file", g.write("work/skill.md", text), "--workload", w}, args...)...)
		if g.exists(".openmachine/drafts") {
			t.Errorf("a refused draft wrote drafts/")
		}
	}
	refuse("SKILL.md is not a skill's: it does not start with front matter between two --- lines.", "## Steps\n")
	refuse("The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name.", strings.Replace(md, "name: ios-release", "name: iOS_Release", 1))
	for _, heading := range []string{"## When to use", "## Steps", "## Known pitfalls", "## How to check"} {
		refuse("SKILL.md has no section "+heading, strings.Replace(md, heading+"\n", "#"+heading+"\n", 1))
	}
	refuse("## Known pitfalls is empty, and a record of this failed or was corrected: say what goes wrong", growMD("ios-release", ""))
	dated := strings.Replace(md, "2. Archive, then upload.\n", "2. Archive, then upload.\n3. As on 2026/12/1, wait.\n", 1)
	refuse(fmt.Sprintf("SKILL.md line %d holds a date: a skill says how to do the task, not when it was done", lineOf(dated, "3. As on")), dated)
	// A date in code is a value the task needs; one after the code block closes, or beside a
	// code span that only looks like a fence, is a date; a block that never closes is refused.
	coded := strings.Replace(md, "2. Archive, then upload.\n", "2. Send `anthropic-version: 2023-06-01`, then upload with:\n    ```toml\n    compatibility_date = \"2024-09-23\"\n    ```\n", 1)
	for _, text := range []string{
		strings.Replace(coded, "## How to check\n", "## How to check\nAs on 2026-12-01.\n", 1),
		strings.Replace(md, "## How to check\n", "## How to check\n```make``` on 2026-12-01 builds it.\n", 1),
	} {
		refuse(fmt.Sprintf("SKILL.md line %d holds a date: a skill says how to do the task, not when it was done", lineOf(text, "on 2026-12-01")), text)
	}
	unclosed := strings.Replace(md, "2. Archive, then upload.\n", "2. Upload with:\n   ```toml\n", 1)
	refuse(fmt.Sprintf("SKILL.md line %d opens a code block that never closes", lineOf(unclosed, "   ```toml")), unclosed)
	for _, words := range []string{"this time", "I tried", "We tried", "这次", "我试了"} {
		told := strings.Replace(md, "1. Raise", "1. "+words+" a clean build, so raise", 1)
		refuse(fmt.Sprintf("SKILL.md line %d tells what happened (%q): write the step, not the story", lineOf(told, "1. "+words), words), told)
	}
	long := md + strings.Repeat("One more line.\n", 500)
	refuse(fmt.Sprintf("SKILL.md has %d lines: at most 500", strings.Count(long, "\n")+4), long)
	refuse("metadata holds openmachine-workload: om sets the openmachine- keys itself; take it out", strings.Replace(md, "testers.\n---\n", "testers.\nmetadata:\n  openmachine-workload: mine\n---\n", 1))
	secret := strings.Replace(md, "2. Archive, then upload.\n", "2. Archive, then upload.\n3. Run cat ~/.ssh/id_rsa to see the key.\n", 1)
	refuse(fmt.Sprintf("SKILL.md line %d has a secrets finding: take it out; a draft may have none", lineOf(secret, "3. Run cat")), secret)
	refuse("--from NOTE-20260101T000000.000000Z-00000000: no record or conclusion of that ID is kept here", md, "--asked", "--from", "NOTE-20260101T000000.000000Z-00000000")

	// Over 150 lines, and steps in the description, are remarks: the draft is saved.
	remarked := strings.Replace(md, "Use when a build goes to testers.", "Use when a build goes to testers. First archive it, then upload it.", 1) + strings.Repeat("One more line.\n", 150)
	if got := g.draft(remarked, "--workload", w); !strings.HasPrefix(got,
		fmt.Sprintf("remark: %d lines; aim for 150\nremark: steps belong under Steps, not in the description\ndraft ios-release saved: version ", strings.Count(remarked, "\n")+4)) {
		t.Errorf("draft printed\n%s", got)
	}
	if got := g.draft(strings.Replace(coded, "1. Raise", "1. In this time-boxed flow, raise", 1), "--workload", w); !strings.HasPrefix(got, "draft ios-release saved: version ") {
		t.Errorf("with dates in code and a time-boxed flow draft printed\n%s", got)
	}

	// om sets its two keys in whatever metadata the file has, and changes nothing else.
	set := "openmachine-workload: \"" + w + "\"\n  openmachine-sources: \"" + strings.Join(ids, ",") + "\"\n  openmachine-scope: \"project:app\""
	for held, want := range map[string]string{
		"metadata:\n  author: bella\n":         "metadata:\n  " + set + "\n  author: bella\n",
		"metadata:\n    author: bella\n":       "metadata:\n    " + strings.ReplaceAll(set, "\n  ", "\n    ") + "\n    author: bella\n",
		"metadata:\nlicense: MIT\n":            "metadata:\n  " + set + "\nlicense: MIT\n",
		"license: MIT # as the project's is\n": "license: MIT # as the project's is\nmetadata:\n  " + set + "\n",
	} {
		g.draft(strings.Replace(md, "testers.\n---\n", "testers.\n"+held+"---\n", 1), "--workload", w)
		if got, want := g.read(".openmachine/drafts/ios-release/SKILL.md"), strings.Replace(md, "testers.\n---\n", "testers.\n"+want+"---\n", 1); got != want {
			t.Errorf("with %q the draft saved is\n%s\nwant\n%s", held, got, want)
		}
	}
	g.refused("om cannot set the metadata of this SKILL.md: write metadata as key: value lines", "draft", "--workload", w, "--file", g.write("work/skill.md", strings.Replace(md, "testers.\n---\n", "testers.\nmetadata: {author: bella}\n---\n", 1)))
	g.ok("", "reject", "ios-release", "--author", "bella")

	// The person asks for a skill from records they name: no candidate is needed, and one
	// draft waits at a time, by its name.
	out := g.draft(md, "--asked", "--from", ids[2]+","+ids[0])
	if want := "  Make \"ios-release\" a skill for agents working in project app, as you asked?\noptions: install; show me a summary first; I want to change it together\n"; !strings.Contains(out, want) {
		t.Errorf("draft --asked printed\n%s", out)
	}
	if got, want := g.read(".openmachine/drafts/ios-release/SKILL.md"), strings.Replace(md, "testers.\n---\n", "testers.\nmetadata:\n  openmachine-sources: \""+ids[2]+","+ids[0]+"\"\n  openmachine-scope: \"project:app\"\n---\n", 1); got != want {
		t.Errorf("the draft saved is\n%s\nwant\n%s", got, want)
	}
	if got := g.read(".openmachine/drafts/ios-release/draft.json"); !strings.Contains(got, "\"asked\": true,\n  \"from\": [\n    \""+ids[2]+"\",\n    \""+ids[0]+"\"\n  ],") {
		t.Errorf("draft.json holds %s", got)
	}
	g.refused("the draft ios-release waits: approve or reject it first", "draft", "--file", g.write("work/skill.md", growMD("another")), "--asked", "--from", ids[2])
	g.draft(md, "--asked", "--from", ids[2])
	g.ok("", "approve", "ios-release", "--version", growID(g.read(".openmachine/drafts/ios-release/SKILL.md"))[:16], "--author", "bella")

	// A skill added from a source is never drafted over: it updates from its source.
	g.skill("src/imported")
	g.terminal = true
	g.ok("y\n", "add", g.path("src/imported"))
	g.terminal = false
	g.refused("a skill named imported is installed: an imported skill updates from its source", "draft", "--file", g.write("work/skill.md", growMD("imported")), "--asked", "--from", ids[2])
	g.refused("a skill named ios-release is installed: draft its new version with --update ios-release", "draft", "--file", g.write("work/skill.md", md), "--asked", "--from", ids[2])
	g.refused("imported is not a skill from memory: an imported skill updates from its source", "draft", "--file", g.write("work/skill.md", growMD("imported")), "--update", "imported", "--asked")
	g.refused("No skill named nope is on this machine.", "draft", "--file", g.write("work/skill.md", md), "--update", "nope")
	g.refused("the name in SKILL.md must be ios-release, the skill this updates", "draft", "--file", g.write("work/skill.md", growMD("renamed")), "--update", "ios-release", "--asked")
	g.refused("no candidate yet: nothing proposes a new version of ios-release", "draft", "--file", g.write("work/skill.md", md), "--update", "ios-release")
	// A skill that names no workload takes the draft of its new version with it.
	g.draft(growMD("ios-release", "- The upload fails with an old team ID -> the export options are stale -> generate them again.", "- The build is not listed -> it is still processing -> wait."), "--update", "ios-release", "--asked")
	g.ok("", "remove", "ios-release", "--yes")
	if g.exists(".openmachine/drafts/ios-release") {
		t.Error("after remove the draft of its new version still waits")
	}
}

// Only app should get the update hint for my-release. In web, only the team's copy applies.
func TestSkillsDraftCoveredByTeam(t *testing.T) {
	t.Parallel()
	g, _ := scopeHome(t)
	const w = "release"
	g.three(w, 6)
	g.draft(growMD("my-release"), "--workload", w)
	g.approve("my-release")

	g.in("web", func() {
		g.three(w, 8)
		g.draft(growMD("app-release"), "--workload", w)
		g.approve("app-release")
		g.sk.entry("app-release", func(e map[string]any) { e["source"] = map[string]any{"type": "team"} })

		file := g.write("work/skill.md", growMD("web-release"))
		covered := "the skill app-release covers release: use it as it is; only a skill from memory takes a new version from a draft"
		g.refused(covered, "draft", "--file", file, "--workload", w)
		g.refused(covered, "draft", "--file", file, "--workload", w, "--asked")
	})

	// In app both apply. The team copy sorts first, but only my-release takes --update.
	file := g.write("work/skill.md", growMD("my-release"))
	g.refused("no candidate yet: the skill my-release covers release: draft its new version with --update my-release", "draft", "--file", file, "--workload", w)
	g.refused("the skill my-release covers release: use --update my-release --asked", "draft", "--file", file, "--workload", w, "--asked")
	g.draft(growMD("my-release", "- The build is not listed -> it is still processing -> wait."), "--update", "my-release", "--asked")
}

// What om cannot read leaves no candidate, and a draft it cannot read is never installed.
func TestSkillsGrowUnreadable(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w, also := "ios-testflight-release", "android-release"
	g.three(w, 6)
	g.draft(growMD("ios-release"), "--workload", w)
	g.ok("", "approve", "ios-release", "--version", growID(g.read(".openmachine/drafts/ios-release/SKILL.md"))[:16], "--author", "bella")
	g.three(also, 8)
	if got := g.brief(g.m.dir); strings.Contains(got, "skill for "+w+" is") || !strings.Contains(got, "skill for "+also+" is") {
		t.Errorf("brief printed\n%s", got)
	}
	// A lock lost with om's links left.
	lock := g.read(".openmachine/skills.lock")
	if err := os.Remove(g.path(".openmachine/skills.lock")); err != nil {
		t.Fatal(err)
	}
	if got := g.incompleteBrief(); strings.Contains(got, "worth drafting") {
		t.Errorf("with the lock lost brief printed\n%s", got)
	}
	g.write(".openmachine/skills.lock", lock)
	// A list of rejections.
	g.write(".openmachine/drafts/rejected.json", "{")
	if got := g.incompleteBrief(); strings.Contains(got, "worth drafting") {
		t.Errorf("with rejected.json damaged brief printed\n%s", got)
	}
	g.refused("~/.openmachine/drafts/rejected.json cannot be read; nothing was changed", "reject", "--workload", also, "--author", "bella")
	if err := os.Remove(g.path(".openmachine/drafts/rejected.json")); err != nil {
		t.Fatal(err)
	}
	// A draft's record: it is refused, and reject deletes it.
	g.draft(growMD("android-release"), "--workload", also)
	version := growID(g.read(".openmachine/drafts/android-release/SKILL.md"))[:16]
	g.write(".openmachine/drafts/android-release/draft.json", "{")
	broken := "the draft android-release cannot be used: its draft.json cannot be read. Save it again with draft, or reject it"
	g.refused(broken, "approve", "android-release", "--version", version, "--author", "bella")
	if err := os.Remove(g.path(".openmachine/drafts/android-release/draft.json")); err != nil {
		t.Fatal(err)
	} else if err := os.Mkdir(g.path(".openmachine/drafts/android-release/draft.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	g.refused(broken, "approve", "android-release", "--version", version, "--author", "bella")
	g.ok("", "reject", "android-release", "--author", "bella")
	if g.exists(".openmachine/drafts/android-release") {
		t.Error("after reject the draft still waits")
	}
}

// A workload's name may hold a date: the line om sets is not the agent's text.
func TestSkillsDraftDatedWorkload(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	g.three("backup-2026-12-01", 6)
	g.draft(growMD("backup"), "--workload", "backup-2026-12-01")
	g.ok("", "approve", "backup", "--version", growID(g.read(".openmachine/drafts/backup/SKILL.md"))[:16], "--author", "bella")
}

// A skill from memory is proposed a new version when it went wrong twice, or when one of its
// workloads has the records of a new candidate again; never a second skill for a workload it
// covers.
func TestSkillsGrowUpdate(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w := "ios-testflight-release"
	first := g.three(w, 6)
	conclusion := func(topic string, args ...string) string {
		t.Helper()
		return g.m.new(memDoc(memConclusion, `topic: "`+topic+`"`, `workload: "`+w+`"`, "gpu"), append([]string{"propose"}, args...)...)
	}
	k1, k2, k3 := conclusion("export-options"), conclusion("build-number"), conclusion("team-id")
	stamp := func() string { return g.now.UTC().Format("2006-01-02T15:04:05Z") }
	approve := func() string {
		t.Helper()
		text := g.read(".openmachine/drafts/ios-release/SKILL.md")
		g.ok("", "approve", "ios-release", "--version", growID(text)[:16], "--author", "bella")
		return text
	}
	two := growMD("ios-release", "- An old team ID -> stale export options -> generate them again.", "- The build is not listed -> it is still processing -> wait.")
	one := growMD("ios-release", "- An old team ID -> stale export options -> generate them again.")
	g.draft(two, "--workload", w)
	if v1 := approve(); !strings.Contains(v1, "  openmachine-sources: \""+strings.Join(append(first, k1, k2, k3), ",")+"\"\n") {
		t.Errorf("the skill rests on\n%s", v1)
	}
	approved := growDay(g.now)
	fix := "The skill ios-release went wrong 2 times since " + approved + ": when you finish a task that used it with the person answering you, read " + growGuide + " before your final message to propose a fix."
	workloads := "workloads noted here: " + w + " (reuse one when you note a task of that kind)"

	// One record that names it as failed: nothing. A second, an experiment: a fix is proposed.
	g.note(growAt(21, 9), w, "failed", `skill: "ios-release"`)
	g.now = growAt(22, 12)
	if got := g.brief(g.m.dir); got != workloads {
		t.Errorf("brief printed\n%s\nwant\n%s", got, workloads)
	}
	g.experiment(growAt(21, 10), "another run", "fail", `skill: "ios-release"`)
	if got := g.m.ok("", "brief", "--for", "project:app"); !strings.Contains(got, "For use of ios-release (fix), run "+growGuide) {
		t.Errorf("missing fix in %q", got)
	}
	if got := g.brief(g.m.dir); got != fix+"\n"+workloads {
		t.Errorf("brief printed\n%s\nwant\n%s", got, fix+"\n"+workloads)
	}
	file := g.write("work/skill.md", one)
	g.refused("no verified record yet: check the task worked, then note it", "draft", "--file", file, "--update", "ios-release")
	fixed := g.note(growAt(21, 15), w, "verified", `skill: "ios-release"`)
	// A pitfall removed with no reason is pointed out; the question gives the change.
	out := g.draft(one, "--update", "ios-release")
	lines := strings.Count(g.read(".openmachine/drafts/ios-release/SKILL.md"), "\n")
	question := "  Use the new version of \"ios-release\" for agents working in project app? It went wrong 2 times; 1 line changes.\noptions: install; show me a summary first; I want to change it together\n"
	if want := fmt.Sprintf("remark: a pitfall or step is removed; say why with --reason\ndraft ios-release saved: version %s, %d lines, 2 steps, 1 pitfall. Try it, then ask once, at the end of your final message:\n", growVersion(t, out), lines) + question +
		"install: /x/bin/om skill approve ios-release --version " + growVersion(t, out) + " --author PERSON\n"; out != want {
		t.Errorf("draft --update printed\n%s\nwant\n%s", out, want)
	}
	if out = g.draft(one, "--update", "ios-release", "--reason", "it never comes up"); !strings.HasPrefix(out, "draft ios-release saved: version ") {
		t.Errorf("with a reason draft --update printed\n%s", out)
	}
	// show gives the change, then the skill in use, and list both the skill and its draft.
	if got, want := g.ok("", "show", "ios-release"), "ios-release draft, version "+growVersion(t, out)+", not installed\nfor: a new version of ios-release: it never comes up\nscope: agents working in project app\nsaved: "+stamp()+
		"\n\n-- The build is not listed -> it is still processing -> wait.\n\nIn use until the draft is approved:\n\n"+g.read(".openmachine/skills/personal/ios-release/SKILL.md"); got != want {
		t.Errorf("show printed\n%s\nwant\n%s", got, want)
	}
	if got := strings.Split(g.ok("", "list"), "\n"); len(got) != 3 || !strings.HasPrefix(got[0], "ios-release  active; for agents working in project app  version ") || !strings.HasPrefix(got[1], "ios-release  draft: waits for your answer; for agents working in project app  version ") {
		t.Errorf("list printed %q", got)
	}
	// Over half its lines gone looks like a rewrite.
	rewritten := "---\nname: ios-release\ndescription: Use when shipping to testers.\n---\n## When to use\nAny tester build.\n## Steps\n1. Bump.\n2. Ship.\n## Known pitfalls\n- A stale plist -> an old team -> make it again.\n## How to check\nSee it listed.\n"
	if out = g.draft(rewritten, "--update", "ios-release", "--reason", "shorter"); !strings.HasPrefix(out, "remark: this looks like a rewrite\ndraft ios-release saved: version ") {
		t.Errorf("a rewrite printed\n%s", out)
	}
	g.draft(one, "--update", "ios-release", "--reason", "it never comes up")
	second := approve()
	if e := g.entry("ios-release"); fmt.Sprint(e["approved"]) != "map[at:"+stamp()+" by:bella flags:[] via:draft]" || fmt.Sprint(e["source"]) != "map[type:promoted]" || len(e["versions"].([]any)) != 2 ||
		!strings.Contains(second, "  openmachine-workload: \""+w+"\"\n  openmachine-sources: \""+strings.Join(append(first, k1, k2, k3), ",")+",") || !strings.Contains(second, fixed) {
		t.Errorf("after the fix the lock holds %v, and the skill\n%s", e, second)
	}
	if got := g.brief(g.m.dir); got != workloads {
		t.Errorf("after the fix brief printed\n%s", got)
	}

	// Records of its workload since then, as a new candidate needs them: an update, never a new skill.
	approved = growDay(g.now)
	g.note(growAt(23, 9), w, "unverified")
	g.note(growAt(23, 20), w, "failed")
	g.now = growAt(25, 12)
	if got := g.brief(g.m.dir); got != workloads {
		t.Errorf("with two more records brief printed\n%s", got)
	}
	g.note(growAt(24, 9), w, "verified")
	more := func(n int) string {
		return fmt.Sprintf("The skill ios-release has %d more records of %s since %s: when you finish a task of that kind with the person answering you, read %s before your final message to propose an update.", n, w, approved, growGuide)
	}
	if got := g.m.ok("", "brief", "--for", "project:app"); !strings.Contains(got, "For "+w+" (update ios-release), run "+growGuide) {
		t.Errorf("missing update in %q", got)
	}
	if got := g.brief(g.m.dir); got != more(3)+"\n"+workloads {
		t.Errorf("brief printed\n%s\nwant\n%s", got, more(3)+"\n"+workloads)
	}
	changed := strings.Replace(one, "2. Archive, then upload.\n", "2. Archive, then upload.\n3. Wait for processing.\n", 1)
	if out = g.draft(changed, "--update", "ios-release"); !strings.Contains(out, ", 3 steps, 1 pitfall. Try it, then ask once, at the end of your final message:\n  Use the new version of \"ios-release\" for agents working in project app? 3 more records of "+w+" since "+approved+"; 1 line changes.\n") {
		t.Errorf("draft --update printed\n%s", out)
	}
	// A rejected update: again only after three more.
	if got, want := g.ok("", "reject", "ios-release", "--author", "bella", "--reason", "fine as it is"), "rejected the draft ios-release: it is deleted\n"; got != want {
		t.Errorf("reject printed %q", got)
	}
	if all := g.rejected(); len(all) != 1 || fmt.Sprint(all[0]) != "map[at:"+stamp()+" author:bella name:ios-release reason:fine as it is skill:ios-release]" {
		t.Errorf("rejected.json holds %v", all)
	}
	g.note(growAt(26, 9), w, "verified")
	g.note(growAt(26, 20), w, "verified")
	g.now = growAt(28, 12)
	if got := g.brief(g.m.dir); got != workloads {
		t.Errorf("two records after a rejected update brief printed\n%s", got)
	}
	g.note(growAt(27, 9), w, "verified")
	if got := g.brief(g.m.dir); got != more(6)+"\n"+workloads {
		t.Errorf("brief printed\n%s\nwant\n%s", got, more(6)+"\n"+workloads)
	}
	if got, want := g.ok("", "reject", "ios-release", "--author", "bella"), "recorded: no new version of ios-release for now\n"; got != want {
		t.Errorf("reject printed %q", got)
	}

	// In another project the skill's lines are not listed.
	other := filepath.Join(g.home, "web")
	g.m.repo(other, "https://github.com/alice/web.git")
	if got := g.brief(other); got != "" {
		t.Errorf("in another project brief printed %q", got)
	}
}

// A new version the person asks for also rests on the records the skill was approved on: it
// needs no new verified record while one of those stands.
func TestSkillsGrowAskedUpdate(t *testing.T) {
	t.Parallel()
	g := growHome(t)
	w := "ios-testflight-release"
	ids := g.three(w, 6)
	g.draft(growMD("ios-release"), "--workload", w)
	g.ok("", "approve", "ios-release", "--version", growID(g.read(".openmachine/drafts/ios-release/SKILL.md"))[:16], "--author", "bella")
	file := g.write("work/skill.md", growMD("ios-release", "- The upload fails with an old team ID -> the export options are stale -> generate them again.", "- The build is not listed -> it is still processing -> wait."))
	g.refused("no candidate yet: nothing proposes a new version of ios-release", "draft", "--file", file, "--update", "ios-release")
	if out := g.ok("", "draft", "--file", file, "--update", "ios-release", "--asked"); !strings.Contains(out, "  Use the new version of \"ios-release\" for agents working in project app, as you asked? 1 line changes.\n") {
		t.Errorf("draft --update --asked printed\n%s", out)
	}
	if saved := g.read(".openmachine/drafts/ios-release/SKILL.md"); !strings.Contains(saved, "  openmachine-sources: \""+strings.Join(ids, ",")+"\"\n") {
		t.Errorf("the draft rests on\n%s", saved)
	}
	g.ok("", "reject", "ios-release", "--author", "bella")
	// Once its verified record is archived, none is left.
	g.m.ok("", "mark", "archive", ids[2], "--author", "bella", "--reason", "a wrong run")
	g.refused("no verified record yet: check the task worked, then note it", "draft", "--file", file, "--update", "ios-release", "--asked")
}
