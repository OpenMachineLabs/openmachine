package daemon

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

// One of each kind of source imports: a SKILL.md, a .zip, a .skill, a .tar.gz, a .tgz, a
// .tar and a folder, with the skill's folder at an archive's top and with SKILL.md there.
func TestSkillsImportsEachKind(t *testing.T) {
	s := skHome(t)
	body := func(name string) string { return skMD(name, "# "+name+"\n") }
	sources := map[string]string{
		"alone":    s.write("src/alone/SKILL.md", body("alone")),
		"zipped":   s.write("src/a.zip", string(skZip(t, skEntry{name: "zipped/SKILL.md", text: body("zipped")}, skEntry{name: "zipped/notes.txt", text: "notes\n"}))),
		"packed":   s.write("src/b.skill", string(skZip(t, skEntry{name: "SKILL.md", text: body("packed")}, skEntry{name: "docs/more.md", text: "more\n"}))),
		"tarred":   s.write("src/c.tar.gz", string(skTar(t, true, skEntry{name: "tarred/SKILL.md", text: body("tarred")}))),
		"short":    s.write("src/d.tgz", string(skTar(t, true, skEntry{name: "SKILL.md", text: body("short")}))),
		"plain":    s.write("src/e.tar", string(skTar(t, false, skEntry{name: "./plain/SKILL.md", text: body("plain")}))),
		"foldered": s.skill("src/foldered", "scripts/note.txt", "a note\n"),
	}
	from := map[string]string{"alone": "a file", "foldered": "a folder"}
	for name, source := range sources {
		kind := from[name]
		if kind == "" {
			kind = "an archive"
		}
		out := s.ok("", "add", source)
		if !strings.HasPrefix(out, name+" from "+kind+" on this machine\n") || !strings.Contains(out, "No findings. Checks catch obvious problems only.\n") {
			t.Errorf("add %s printed:\n%s", source, out)
		}
		s.ok("", "add", source, "--yes", "--version", s.version(out))
		// Agents read the skill's folder through each link, never its SKILL.md alone.
		for _, folder := range []string{".agents/skills/", ".claude/skills/"} {
			if got := s.read(folder + name + "/SKILL.md"); got != body(name) {
				t.Errorf("%s%s/SKILL.md holds %q", folder, name, got)
			}
			if to := s.link(folder + name); to != s.path(".openmachine/skills/personal/"+name) {
				t.Errorf("%s%s links to %q", folder, name, to)
			}
		}
	}
	if got := s.read(".agents/skills/packed/docs/more.md") + s.read(".agents/skills/zipped/notes.txt"); got != "more\nnotes\n" {
		t.Errorf("the archives' other files hold %q", got)
	}
	// The store is the person's alone, and so is the lock.
	for name, want := range map[string]os.FileMode{".openmachine/skills": 0o700, ".openmachine/skills.lock": 0o600} {
		if info, err := os.Stat(s.path(name)); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v", name, info.Mode().Perm(), err)
		}
	}
	// The same version again is already added, from whatever source.
	if out := s.ok("", "add", sources["zipped"]); !strings.HasPrefix(out, "zipped version ") || !strings.HasSuffix(out, " is already added.\n") {
		t.Errorf("adding it again printed %q", out)
	}
}

// Several skills in one source are listed and none installs unless named or --all; one
// refused among them is listed with its sentence and cannot be chosen.
func TestSkillsSeveral(t *testing.T) {
	s := skHome(t)
	s.skill("src/many/alpha")
	s.skill("src/many/deep/beta", "run.sh", "#!/bin/sh\necho beta\n")
	s.skill("src/many/old-tools")
	s.skill("src/many/old-tools/extra")
	s.write("src/many/.claude-plugin/plugin.json", "{}")
	dir := s.path("src/many")
	out := s.ok("", "add", dir)
	want := "2 skills in a folder on this machine. None installed; name the ones to add:\n" +
		"  alpha  beta\n" +
		"  cannot be added: old-tools: old-tools/extra holds another SKILL.md; a skill cannot hold a skill.\n" +
		"  /x/bin/om skills add " + dir + " --skill alpha --skill beta      or --all\n"
	if out != want {
		t.Fatalf("add printed:\n%s\nwant:\n%s", out, want)
	}
	if s.exists(".openmachine/skills.lock") {
		t.Fatal("listing several skills wrote the lock")
	}
	s.refused("old-tools/extra holds another SKILL.md; a skill cannot hold a skill.", "add", dir, "--skill", "old-tools")
	s.refused("No skill named gamma in a folder on this machine.", "add", dir, "--skill", "gamma")
	if code, _, _ := s.run("", "add", dir, "--skill", "alpha", "--all"); code != 2 {
		t.Errorf("--skill with --all: exit %d", code)
	}
	// --all takes every skill that can be chosen: one with no finding waits for the yes, and
	// one with a finding is held for review. A plugin's other parts are not taken, and it says so.
	out = s.ok("", "add", dir, "--all")
	alpha := s.version(out)
	for _, want := range []string{
		"  cannot be added: old-tools: old-tools/extra holds another SKILL.md; a skill cannot hold a skill.\n",
		"This is a plugin: only its skills are taken, not its hooks, commands or MCP servers.\n",
		"alpha from a folder on this machine\n",
		"beta from a folder on this machine\n",
		"    script   run.sh\n",
		"Not installed. Show the person the lines above; after their yes:\n  /x/bin/om skills add " + dir + " --all --yes --version alpha@" + alpha + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("add --all printed:\n%s\nwithout %q", out, want)
		}
	}
	s.ok("", "add", dir, "--all", "--yes", "--version", "alpha@"+alpha)
	l := s.lock()
	if l.Skills["personal/alpha"].Digest == nil || l.Skills["personal/beta"].Digest != nil || l.Skills["personal/beta"].Review == nil || l.Skills["personal/old-tools"] != nil {
		t.Errorf("the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	if !s.exists(".agents/skills/alpha") || s.exists(".agents/skills/beta") || s.exists(".agents/skills/old-tools") {
		t.Error("the links are not alpha's alone")
	}
}

// A link that names no repository is downloaded over https, and read as an archive by its
// first bytes or as a SKILL.md by its front matter.
func TestSkillsDownloads(t *testing.T) {
	s := skHome(t)
	v := s.server()
	v.files["SKILL.md"] = []byte(skMD("fetched", "# fetched\n"))
	v.files["skills.zip"] = skZip(t, skEntry{name: "bundled/SKILL.md", text: skMD("bundled", "# bundled\n")})
	v.files["page.html"] = []byte("<!doctype html><title>a page</title>")
	v.files["hopped.md"] = []byte(skMD("hopped", "# hopped\n"))
	for name, file := range map[string]string{"fetched": "/files/SKILL.md", "bundled": "/files/skills.zip"} {
		if out := s.ok("", "add", v.URL+file); !strings.HasPrefix(out, name+" from "+v.URL+file+"\n") {
			t.Errorf("add %s printed:\n%s", file, out)
		}
		s.install(v.URL + file)
		if l := s.lock(); l.Skills["personal/"+name].Source["type"] != "url" || l.Skills["personal/"+name].Source["url"] != v.URL+file {
			t.Errorf("%s has the source %v", name, l.Skills["personal/"+name].Source)
		}
	}
	// 5 redirects are followed, and no more.
	if out := s.ok("", "add", v.URL+"/hops/5/hopped.md"); !strings.HasPrefix(out, "hopped from "+v.URL+"/hops/5/hopped.md\n") {
		t.Errorf("after 5 redirects add printed:\n%s", out)
	}
	s.refused(v.URL+"/hops/6/hopped.md redirects too many times.", "add", v.URL+"/hops/6/hopped.md")
	// The same version from another link is the one already here.
	if out := s.ok("", "add", v.URL+"/hops/1/SKILL.md"); !strings.HasPrefix(out, "fetched version ") || !strings.HasSuffix(out, " is already added.\n") {
		t.Errorf("the same version from another link printed:\n%s", out)
	}
	s.refused(v.URL+"/files/page.html is not a skill archive or a SKILL.md.", "add", v.URL+"/files/page.html")
	s.refused("Could not fetch "+v.URL+"/files/none: the server answered 404 Not Found.", "add", v.URL+"/files/none")
	s.refused("Could not fetch http://example.com/SKILL.md: only https links are fetched.", "add", "http://example.com/SKILL.md")
	// A link's user and password are recorded, so that update fetches it again, and never
	// shown: only the command to run again repeats the link as it was given.
	secret := strings.Replace(v.URL, "https://", "https://someone:secret@", 1)
	v.files["private.md"] = []byte(skMD("private", "# private\n"))
	s.refused("Could not fetch "+v.URL+"/locked/private.md: the server answered 401 Unauthorized.", "add", v.URL+"/locked/private.md")
	s.refused("Could not fetch "+v.URL+"/locked/none: the server answered 404 Not Found.", "add", secret+"/locked/none")
	out := s.ok("", "add", secret+"/locked/private.md")
	if !strings.HasPrefix(out, "private from "+v.URL+"/locked/private.md\n") || strings.Count(out, "secret") != 1 || !strings.Contains(out, "\n  /x/bin/om skills add "+secret+"/locked/private.md --yes ") {
		t.Errorf("add of a link with a password printed:\n%s", out)
	}
	s.ok("", "add", secret+"/locked/private.md", "--yes", "--version", s.version(out))
	if l := s.lock(); l.Skills["personal/private"].Source["url"] != secret+"/locked/private.md" {
		t.Errorf("the lock holds:\n%s", s.read(".openmachine/skills.lock"))
	}
	v.files["private.md"] = []byte(skMD("private", "# private, changed\n"))
	for _, args := range [][]string{{"list"}, {"show", "private"}, {"update", "private"}} {
		if out := s.ok("", args...); strings.Contains(out, "secret") || args[0] == "update" && !strings.Contains(out, "against version ") {
			t.Errorf("%v printed:\n%s", args, out)
		}
	}
	// Another user or password for the same link is the same source.
	v.files["rotated.md"] = []byte(skMD("rotated", "# rotated\n"))
	s.install(strings.Replace(v.URL, "https://", "https://someone:old@", 1) + "/files/rotated.md")
	v.files["rotated.md"] = []byte(skMD("rotated", "# rotated, changed\n"))
	if out := s.ok("", "add", strings.Replace(v.URL, "https://", "https://other:new@", 1)+"/files/rotated.md"); !strings.Contains(out, "against version ") {
		t.Errorf("add with a new password printed:\n%s", out)
	}
	// A host's tarball of a repository, as git archive writes it.
	tree := s.path("tree")
	s.write("tree/archived/SKILL.md", skMD("archived", "# archived\n"))
	s.gitIn(tree, "init", "-q", ".")
	s.gitIn(tree, "add", "-A")
	s.gitIn(tree, "commit", "-q", "-m", "archived")
	s.gitIn(tree, "archive", "--format=tar.gz", "--prefix=repo-main/", "-o", s.path("repo.tar.gz"), "HEAD")
	v.files["repo.tar.gz"] = []byte(s.read("repo.tar.gz"))
	s.install(v.URL + "/files/repo.tar.gz")
	if s.read(".agents/skills/archived/SKILL.md") != skMD("archived", "# archived\n") {
		t.Error("the tarball git archive wrote is not installed")
	}
	// The lock and the links are as the installs left them.
	if l := s.lock(); len(l.Skills) != 5 {
		t.Errorf("the lock holds %d skills", len(l.Skills))
	}
}

// skMany is n entries of an archive's skill folder, each a file of text under a name made
// by name.
func skMany(n int, name func(i int) string, text string) []skEntry {
	entries := make([]skEntry, n)
	for i := range entries {
		entries[i] = skEntry{name: name(i), text: text}
	}
	return entries
}

// Each source a skill cannot come from, and each skill that cannot be one, is refused with
// its sentence, and nothing is written.
func TestSkillsRefused(t *testing.T) {
	s := skHome(t)
	v := s.server()
	md := skEntry{name: "skill/SKILL.md", text: skMD("skill", "# skill\n")}
	archive := func(name string, entries ...skEntry) string {
		return s.write("src/"+name+".zip", string(skZip(t, append([]skEntry{md}, entries...)...)))
	}
	long := strings.Repeat("a", 120) + "/" + strings.Repeat("b", 120) + "/"
	v.commit("github.com/example/linked", "main", "skills/linked/SKILL.md", skMD("linked", "# linked\n"), "skills/linked/also.md", "-> SKILL.md")
	s.skill("src/one/pdf")
	s.skill("src/two/pdf", "more.md", "more\n")
	s.install(s.path("src/one/pdf"))
	before := s.read(".openmachine/skills.lock")
	// A tar is read through an entry every skill leaves out, so its size counts: here one
	// that says it holds 400 MB, and stops.
	var ignored bytes.Buffer
	w := tar.NewWriter(&ignored)
	w.WriteHeader(&tar.Header{Name: md.name, Mode: 0o644, Size: int64(len(md.text))})
	w.Write([]byte(md.text))
	w.WriteHeader(&tar.Header{Name: "skill/.git/pack", Mode: 0o644, Size: 400 << 20})

	for _, c := range []struct {
		source, want string
	}{
		// Sources that are no skill's.
		{"npx skills add example/skills", "Paste the repository's link instead."},
		{"gh skill install example/skills pdf", "Paste the repository's link instead."},
		{"https://clawhub.ai/someone/a-skill", "ClawHub skills are not supported; if the page links a source repository, paste that."},
		{"https://skills.sh/example/skills/pdf", "Paste the GitHub link of the skill."},
		{"https://example.com/.well-known/agent-skills/pdf/SKILL.md", "Paste the GitHub link of the skill."},
		{s.write("src/empty/README.md", "nothing\n")[:len(s.path("src/empty"))], "No SKILL.md here; this may not be a skill."},
		{s.write("src/notes.txt", "notes\n"), s.path("src/notes.txt") + " is not a skill archive or a SKILL.md."},
		{s.path("src/missing"), s.path("src/missing") + " is not a file or a folder here, nor a link."},
		// The name.
		{s.write("src/Bad_Name/SKILL.md", skMD("Bad_Name", "")), "The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name."},
		{s.write("src/dashes/SKILL.md", skMD("a--b", "")), "The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name."},
		{s.write("src/long/SKILL.md", skMD(strings.Repeat("n", 65), "")), "The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name."},
		{s.skill("src/folder-name")[:len(s.path("src/folder-name"))], ""},
		{s.write("src/other-folder/SKILL.md", skMD("its-name", ""))[:len(s.path("src/other-folder"))], "The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name."},
		{s.skill("src/synced"), "The name synced is reserved by Claude Code; rename the skill."},
		{s.write("src/anthropic-skills/SKILL.md", skMD("anthropic-skills", "")), "The name anthropic-skills is reserved by Claude Code; rename the skill."},
		// The front matter.
		{s.write("src/bare/SKILL.md", "# no front matter\n"), "SKILL.md is not a skill's: it does not start with front matter between two --- lines."},
		{s.write("src/undescribed/SKILL.md", "---\nname: undescribed\n---\n"), "SKILL.md is not a skill's: it has no description."},
		{s.write("src/wordy/SKILL.md", "---\nname: wordy\ndescription: "+strings.Repeat("d", 1025)+"\n---\n"), "SKILL.md is not a skill's: its description is over 1024 characters."},
		{s.write("src/listed/SKILL.md", "---\nname: listed\ndescription: d\nmetadata: [a, b]\n---\n"), "SKILL.md is not a skill's: its metadata is not a map of strings."},
		// What a skill cannot hold.
		{s.skill("src/outer", "extra/SKILL.md", skMD("extra", "")), "extra holds another SKILL.md; a skill cannot hold a skill."},
		{archive("outside", skEntry{name: "../evil.txt", text: "x"}), "This archive holds a link, a device or a path outside it: ../evil.txt."},
		{archive("absolute", skEntry{name: "/etc/evil.txt", text: "x"}), "This archive holds a link, a device or a path outside it: /etc/evil.txt."},
		{archive("zip-link", skEntry{name: "skill/link", link: "SKILL.md"}), "This archive holds a link, a device or a path outside it: skill/link."},
		{s.write("src/tar-link.tar.gz", string(skTar(t, true, md, skEntry{name: "skill/link", link: "/etc/passwd"}))), "This archive holds a link, a device or a path outside it: skill/link."},
		{"https://github.com/example/linked/tree/main/skills/linked", "skills/linked/also.md is a link; a skill cannot hold links."},
		{archive("env", skEntry{name: "skill/.env", text: "A=1\n"}), "skill/.env looks like a credentials file; take it out of the skill."},
		{archive("env-local", skEntry{name: "skill/config/.env.local", text: "A=1\n"}), "skill/config/.env.local looks like a credentials file; take it out of the skill."},
		{archive("key", skEntry{name: "skill/SERVER.KEY", text: "key\n"}), "skill/SERVER.KEY looks like a credentials file; take it out of the skill."},
		{archive("aws", skEntry{name: "skill/.aws/config", text: "x\n"}), "skill/.aws/config looks like a credentials file; take it out of the skill."},
		{archive("newline", skEntry{name: "skill/a\nb.txt", text: "x"}), `skill/a\nb.txt cannot be a file name on every machine; rename it.`},
		{archive("delete", skEntry{name: "skill/a\x7fb.txt", text: "x"}), `skill/a\x7fb.txt cannot be a file name on every machine; rename it.`},
		{archive("not-utf8", skEntry{name: "skill/\xff.txt", text: "x"}), "skill/\ufffd.txt cannot be a file name on every machine; rename it."},
		{archive("case", skEntry{name: "skill/Notes.md", text: "x"}, skEntry{name: "skill/notes.md", text: "y"}), "skill/notes.md cannot be a file name on every machine; rename it."},
		{archive("form", skEntry{name: "skill/caf\u00e9.md", text: "x"}, skEntry{name: "skill/cafe\u0301.md", text: "y"}), "skill/caf\u00e9.md cannot be a file name on every machine; rename it."},
		{archive("long-path", skEntry{name: "skill/" + long + strings.Repeat("c", 20) + ".md", text: "x"}), "skill/" + long + strings.Repeat("c", 20) + ".md cannot be a file name on every machine; rename it."},
		{archive("elf", skEntry{name: "skill/bin/tool", text: "\x7fELF\x02\x01\x01\x00rest"}), "skill/bin/tool is a compiled program; a skill cannot hold one."},
		{archive("mach-o", skEntry{name: "skill/tool", text: "\xcf\xfa\xed\xfe\x0c\x00\x00\x01rest"}), "skill/tool is a compiled program; a skill cannot hold one."},
		{archive("exe", skEntry{name: "skill/setup.EXE", text: "not really"}), "skill/setup.EXE is a compiled program; a skill cannot hold one."},
		// Each limit, counted while reading.
		{archive("big-file", skEntry{name: "skill/big.bin", text: strings.Repeat("0", 1<<20+1)}), "skill/big.bin is over 1 MB."},
		{archive("big-skill", skMany(17, func(i int) string { return fmt.Sprintf("skill/part-%02d.txt", i) }, strings.Repeat("0", 1<<20))...), "This skill is over 16 MB."},
		{s.write("src/ignored.tar", ignored.String()), "This skill is over 16 MB."},
		{archive("many-files", skMany(512, func(i int) string { return fmt.Sprintf("skill/f/%03d.txt", i) }, "x")...), "This skill has more than 512 files."},
		{archive("long-names", skMany(511, func(i int) string {
			if i < 100 {
				return fmt.Sprintf("skill/%s%03d.sh", long, i)
			}
			return fmt.Sprintf("skill/%s%03d.txt", long, i)
		}, "x")...), "This skill's file names are too long to list."},
		{archive("findings", skMany(101, func(i int) string { return fmt.Sprintf("skill/run-%03d.sh", i) }, "echo\n")...), "Too many findings to review."},
		// A name another source has.
		{s.path("src/two/pdf"), "a skill named pdf from a folder on this machine is already here; remove it first"},
	} {
		if c.want == "" {
			// The folder's name is the skill's: this one is taken.
			if code, out, errs := s.run("", "add", c.source); code != 0 || !strings.HasPrefix(out, "folder-name from a folder") {
				t.Errorf("add %s: exit %d\n%s%s", c.source, code, out, errs)
			}
			continue
		}
		if code, out, errs := s.run("", "add", c.source, "--yes", "--version", strings.Repeat("0", 16)); code != 1 || errs != "om: "+c.want+"\n" || out != "" {
			t.Errorf("add %q: exit %d, stdout %q, stderr %q\nwant %q", c.source[max(0, len(c.source)-60):], code, out, errs, "om: "+c.want)
		}
	}
	// 512 files and 100 findings are within the limits.
	fits := archive("fits", skMany(100, func(i int) string { return fmt.Sprintf("skill/run-%03d.sh", i) }, "echo\n")...)
	if out := s.ok("", "add", fits); !strings.Contains(out, "101 files, ") || strings.Count(out, "    script   run-") != 100 {
		t.Errorf("a skill with 100 findings printed:\n%s", out[:min(len(out), 400)])
	}
	if s.read(".openmachine/skills.lock") == before {
		t.Error("the skill with findings was not held")
	}
	if l := s.lock(); len(l.Skills) != 2 || l.Skills["personal/skill"].Digest != nil {
		t.Errorf("the lock holds %d skills", len(l.Skills))
	}
}
