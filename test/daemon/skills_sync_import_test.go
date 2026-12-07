package daemon

import (
	"encoding/base64"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// hosted starts the test's Git host and web server, and lets the daemons' own fetches reach
// it, though it is on this computer: Git trusts its certificate from the environment, since
// a daemon reads no configuration of the person's, and its address is taken as public. It
// returns the server and its address, https://127.0.0.1 and a port.
func (n *skNet) hosted() (*skServer, string) {
	n.t.Helper()
	v := n.a.server()
	n.t.Setenv("GIT_SSL_CAINFO", n.a.path("ca.pem"))
	n.a.public = func(netip.Addr) bool { return true }
	n.a.resolve = func(host string) ([]netip.Addr, error) {
		if host == "example.com" {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return nil, errors.New("no such host")
	}
	n.restart()
	return v, v.URL
}

// restart starts every machine's sync again, as their daemons restarting does.
func (n *skNet) restart() {
	n.mu.Lock()
	machines := slices.Clone(n.machines)
	n.mu.Unlock()
	for _, m := range machines {
		m.start()
	}
}

// imported asks the machine to check an import, waits for its result and returns it.
func (m *skMachine) imported(job map[string]any, file ...[]byte) (string, map[string]any) {
	m.t.Helper()
	id := m.n.cloud.ask(m.id, job, file...)
	m.frame(false)
	m.n.until("the import's result", func() bool { return m.n.cloud.result(m.id, id) != nil })
	return id, m.n.cloud.result(m.id, id)
}

// failed fails the test unless an import's result is a failure with code.
func failedWith(t *testing.T, what string, result map[string]any, code string) {
	t.Helper()
	if result["state"] != "failed" || result["code"] != code {
		t.Errorf("%s: the import's result is %v, want it failed with %s", what, result, code)
	}
}

// TestSkillsConsoleImports is acceptance 6's imports.
func TestSkillsConsoleImports(t *testing.T) {
	n := skNetwork(t)
	a := n.a
	v, origin := n.hosted()
	local := a.added("pdf", "# PDF, from a folder\n")
	n.settle()
	const repo = "git.example.com/team/skills.git"
	commit := v.commit(repo, "main", "skills/pdf/SKILL.md", skMD("pdf", "# PDF, from the host\n"), "skills/docs/SKILL.md", skMD("docs", "# Docs\n"), "README.md", "skills\n")

	t.Run("a link is fetched into .staged and reported", func(t *testing.T) {
		id, result := a.imported(map[string]any{"kind": "link", "link": origin + "/git/" + repo})
		if result["state"] != "ready" {
			t.Fatalf("the link's result: %v", result)
		}
		docs, pdf := n.cloud.found("dev_1", id, "docs"), n.cloud.found("dev_1", id, "pdf")
		if docs == nil || pdf == nil || !a.staged("docs", docs.Digest) || !a.staged("pdf", pdf.Digest) {
			t.Fatalf("the link's result: %v\n%s", result, a.tree())
		}
		var source struct{ Type, URL, Ref, Commit, Path string }
		if err := jsonInto(docs.Source, &source); err != nil || source.Type != "git" || source.URL != origin+"/git/"+repo || source.Commit != commit || source.Path != "skills/docs" {
			t.Fatalf("docs came from %s", docs.Source)
		}
		// One this machine lacks carries no changes; one it has at another version, changes against it.
		if docs.Changes != nil || pdf.Changes == nil || pdf.Changes.Base == nil || *pdf.Changes.Base != local || !slices.Equal(pdf.Changes.Changed, []string{"SKILL.md"}) || pdf.Changes.Compare != nil {
			t.Fatalf("changes: docs %+v, pdf %+v", docs.Changes, pdf.Changes)
		}
		// Nothing staged is installed until the account names it.
		if a.digest("docs") != "" || !a.has("pdf", local) || a.linked("docs") {
			t.Fatalf("an import installed a skill:\n%s", a.tree())
		}
		n.cloud.take("dev_1", id, "docs", "dev_1")
		n.settle()
		if e := a.entry("docs"); !a.has("docs", docs.Digest) || e.Approved == nil || e.Approved.Via != "web" || e.Source["type"] != "git" || e.Source["commit"] != commit {
			t.Fatalf("docs after Install:\n%s", a.read(".openmachine/skills.lock"))
		}
	})

	t.Run("an uploaded file likewise", func(t *testing.T) {
		archives := map[string][]byte{
			"my skills.zip": skZip(t, skEntry{name: "xlsx/SKILL.md", text: skMD("xlsx", "# Sheets\n")}, skEntry{name: "xlsx/ref.md", text: "ref\n"}),
			"folder.tar.gz": skTar(t, true, skEntry{name: "slides/SKILL.md", text: skMD("slides", "# Slides\n")}),
			"SKILL.md":      []byte(skMD("single", "# One file\n")),
		}
		for file, name := range map[string]string{"my skills.zip": "xlsx", "folder.tar.gz": "slides", "SKILL.md": "single"} {
			id, result := a.imported(map[string]any{"kind": "upload"}, []byte(file), archives[file])
			found := n.cloud.found("dev_1", id, name)
			if result["state"] != "ready" || found == nil || string(found.Source) != `{"type":"upload"}` || found.Changes != nil || !a.staged(name, found.Digest) || a.digest(name) != "" {
				t.Fatalf("%s: the upload's result: %v\n%s", file, result, a.tree())
			}
			if file == "my skills.zip" {
				n.cloud.take("dev_1", id, name, "dev_1")
				n.settle()
				if e := a.entry(name); !a.has(name, found.Digest) || e.Source["type"] != "upload" || a.read(".claude/skills/xlsx/ref.md") != "ref\n" {
					t.Fatalf("%s after Install:\n%s", name, a.read(".openmachine/skills.lock"))
				}
				a.says(name, "from a file uploaded in the Console")
			}
		}
		_, result := a.imported(map[string]any{"kind": "upload"}, []byte("notes.txt"), []byte("not a skill"))
		failedWith(t, "a file that is neither", result, "file_unreadable")
		// An upload Cloud no longer holds has no result of this machine's.
		gone := n.cloud.ask("dev_1", map[string]any{"kind": "upload"})
		n.settle()
		if result := n.cloud.result("dev_1", gone); result != nil {
			t.Fatalf("an upload that is gone has the result %v", result)
		}
	})

	t.Run("a link that is a download", func(t *testing.T) {
		v.files["tools.zip"] = skZip(t, skEntry{name: "tools/SKILL.md", text: skMD("tools", "# Tools\n")})
		id, result := a.imported(map[string]any{"kind": "link", "link": origin + "/files/tools.zip"})
		if found := n.cloud.found("dev_1", id, "tools"); result["state"] != "ready" || found == nil || string(found.Source) != `{"type":"url","url":"`+origin+`/files/tools.zip"}` {
			t.Fatalf("the download's result: %v", result)
		}
	})
}

// TestSkillsDaemonFetchRules is acceptance 6's rules for what a daemon fetches.
func TestSkillsDaemonFetchRules(t *testing.T) {
	t.Run("an address that is not public", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		a.resolve = func(host string) ([]netip.Addr, error) {
			if address, ok := map[string]string{"inside.example": "10.0.0.1", "mapped.example": "::ffff:127.0.0.1", "local.example": "127.0.0.1",
				"printer.local": "198.18.0.2", "intranet": "198.18.0.3", "proxied.example": "198.18.0.4"}[host]; ok {
				return []netip.Addr{netip.MustParseAddr(address)}, nil
			}
			return nil, errors.New("no such host")
		}
		a.start()
		for _, link := range []string{"https://127.0.0.1/x.git", "https://10.0.0.1/x.git", "https://0.0.0.0/x.git", "https://[::ffff:127.0.0.1]/x.git", "https://[::1]/x.git",
			"https://169.254.169.254/x.git", "https://100.64.0.1/x.git", "https://192.168.1.1/skill.zip", "https://[fd00::1]/x.git", "https://[64:ff9b::7f00:1]/x.git",
			"https://inside.example/x.git", "https://mapped.example/x.git", "https://local.example/skill.zip",
			"https://198.18.0.1/skill.zip", "https://printer.local/skill.zip", "https://intranet/skill.zip"} {
			_, result := a.imported(map[string]any{"kind": "link", "link": link})
			failedWith(t, link, result, "not_public")
		}
		// A proxy's fake address, resolved from a public name, is tried: the proxy connects to the name.
		if _, result := a.imported(map[string]any{"kind": "link", "link": "https://proxied.example/skill.zip"}); result["code"] == "not_public" {
			t.Errorf("a public name at a proxy's fake address: the import's result is %v", result)
		}
		for _, link := range []string{"/Users/someone/skills", "~/skills", "file:///Users/someone/skills", "git@github.com:example/skills.git", "ssh://git@github.com/example/skills.git",
			"http://github.com/example/skills"} {
			_, result := a.imported(map[string]any{"kind": "link", "link": link})
			failedWith(t, link, result, "not_https")
		}
	})

	t.Run("no proxy, no configuration of the person's and no credentials", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		v, origin := n.hosted()
		const repo = "git.example.com/team/skills.git"
		v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs\n"))
		v.files["tools.zip"] = skZip(t, skEntry{name: "tools/SKILL.md", text: skMD("tools", "# Tools\n")})
		// A proxy that answers nobody, an agent, a helper that would ask, and a rewrite of the host to an address that answers nobody.
		for _, name := range []string{"https_proxy", "HTTPS_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
			t.Setenv(name, "http://127.0.0.1:9")
		}
		t.Setenv("SSH_AUTH_SOCK", a.path("agent.sock"))
		t.Setenv("GIT_ASKPASS", a.write("ask.sh", "#!/bin/sh\necho asked >> "+a.path("asked")+"\necho secret\n"))
		// And Git variables that would turn TLS checks off, send a client certificate or trace to a file.
		t.Setenv("GIT_SSL_NO_VERIFY", "1")
		t.Setenv("GIT_SSL_CERT", a.path("client.pem"))
		t.Setenv("GIT_TRACE", a.path("trace.log"))
		a.write(".gitconfig", a.read(".gitconfig")+"[url \"https://127.0.0.1:9/\"]\n\tinsteadOf = "+origin+"/\n[credential]\n\thelper = store\n")
		// A git that writes down how it was started, then runs.
		a.git = a.write("git.sh", "#!/bin/sh\n{ echo \"ARGS $*\"; env | grep -iE '^(HOME|XDG_CONFIG_HOME|SSH_AUTH_SOCK|GIT_[A-Z_]*|[a-z_]*proxy)='; echo END; } >> "+a.path("git.log")+"\nexec git \"$@\"\n")
		a.start()

		// The person's own Git follows the rewrite: the link cannot be added by hand.
		if code, _, _ := a.run("", "add", origin+"/git/"+repo); code == 0 {
			t.Fatal("the person's Git did not follow the rewrite: the test proves nothing")
		}
		os.Remove(a.path("git.log"))
		id, result := a.imported(map[string]any{"kind": "link", "link": origin + "/git/" + repo})
		if result["state"] != "ready" || n.cloud.found("dev_1", id, "docs") == nil {
			t.Fatalf("the link's result: %v", result)
		}
		id, result = a.imported(map[string]any{"kind": "link", "link": origin + "/files/tools.zip"})
		if result["state"] != "ready" || n.cloud.found("dev_1", id, "tools") == nil {
			t.Fatalf("the download's result: %v", result)
		}
		// How the daemon started Git: each command with nothing of the person's.
		port := strings.TrimPrefix(origin, "https://127.0.0.1:")
		runs := strings.Split(a.read("git.log"), "END\n")
		fetched := 0
		for _, run := range runs[:len(runs)-1] {
			lines := strings.Split(strings.TrimSpace(run), "\n")
			args, env := lines[0], lines[1:]
			if strings.HasPrefix(args, "ARGS version") {
				continue
			}
			for _, want := range []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0", "GIT_SSL_CAINFO=" + a.path("ca.pem")} {
				if !slices.Contains(env, want) {
					t.Errorf("git ran without %s:\n%s", want, run)
				}
			}
			for _, line := range env {
				name, value, _ := strings.Cut(line, "=")
				lower := strings.ToLower(name)
				if strings.HasSuffix(lower, "proxy") || name == "SSH_AUTH_SOCK" || name == "GIT_ASKPASS" || name == "GIT_SSL_NO_VERIFY" || name == "GIT_SSL_CERT" || name == "GIT_TRACE" ||
					(name == "HOME" || name == "XDG_CONFIG_HOME") && (value == a.home || strings.HasPrefix(value, a.home+"/")) {
					t.Errorf("git ran with %s:\n%s", line, run)
				}
			}
			for _, want := range []string{"-c credential.helper=", "-c http.proxy=http://127.0.0.1:", "-c core.askPass="} {
				if !strings.Contains(args, want) {
					t.Errorf("git ran without %s:\n%.300s", want, args)
				}
			}
			if strings.Contains(args, " ls-remote ") || strings.Contains(args, " fetch ") || strings.Contains(args, " clone ") {
				fetched++
			}
		}
		if fetched == 0 {
			t.Fatalf("the daemon's Git fetched nothing:\n%s", a.read("git.log"))
		}

		// A name is resolved by the daemon, not by Git: example.com is this computer to it alone.
		_, result = a.imported(map[string]any{"kind": "link", "link": "https://example.com:" + port + "/git/" + repo})
		if result["state"] != "ready" {
			t.Fatalf("a named host's result: %v", result)
		}

		// A private repository fails, and nothing asks for a password.
		start := time.Now()
		_, result = a.imported(map[string]any{"kind": "link", "link": origin + "/private/" + repo})
		if result["state"] != "failed" || result["code"] == "" || time.Since(start) > 15*time.Second || a.exists("asked") || a.exists(".git-credentials") {
			t.Fatalf("a private repository's result: %v after %v", result, time.Since(start))
		}
	})

	t.Run("a redirect is followed to a public address only", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		v, origin := n.hosted()
		const repo = "git.example.com/team/skills.git"
		v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs\n"))
		v.files["tools.zip"] = skZip(t, skEntry{name: "tools/SKILL.md", text: skMD("tools", "# Tools\n")})
		a.public = func(address netip.Addr) bool { return address.IsLoopback() }
		a.resolve = func(host string) ([]netip.Addr, error) {
			if address, ok := map[string]string{"example.com": "127.0.0.1", "inside.example": "10.0.0.1"}[host]; ok {
				return []netip.Addr{netip.MustParseAddr(address)}, nil
			}
			return nil, errors.New("no such host")
		}
		a.start()
		// 5 redirects are followed, and no more; a repository that moved, to its new host.
		for _, link := range []string{origin + "/hops/5/tools.zip", origin + "/moved/example.com/git/" + repo} {
			if _, result := a.imported(map[string]any{"kind": "link", "link": link}); result["state"] != "ready" {
				t.Errorf("%s: the import's result is %v", link, result)
			}
		}
		_, result := a.imported(map[string]any{"kind": "link", "link": origin + "/hops/6/tools.zip"})
		failedWith(t, "6 redirects", result, "redirect")
		// A redirect to an address that is not public reaches nothing, a download's or Git's.
		for _, link := range []string{origin + "/moved/inside.example/files/tools.zip", origin + "/moved/inside.example/git/" + repo} {
			_, result := a.imported(map[string]any{"kind": "link", "link": link})
			failedWith(t, link, result, "not_public")
		}
	})

	t.Run("a Git older than 2.29 fetches nothing", func(t *testing.T) {
		n := skNetwork(t)
		a := n.a
		v, origin := n.hosted()
		const repo = "git.example.com/team/skills.git"
		v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs\n"))
		a.git = a.write("git.sh", "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'git version 2.28.0'; exit 0; fi\necho \"$*\" >> "+a.path("git.log")+"\nexec git \"$@\"\n")
		a.start()
		_, result := a.imported(map[string]any{"kind": "link", "link": origin + "/git/" + repo})
		failedWith(t, "a link, with Git 2.28", result, "old_git")
		var git bool
		n.cloud.set(func() { git = n.cloud.machine("dev_1").last.Git })
		if git || a.exists("git.log") {
			t.Fatalf("with Git 2.28 the report says git %v, and Git ran:\n%s", git, a.read("git.log"))
		}
	})
}

// read asks the machine for a file as the Console does: the read, then its changed with reads.
func (m *skMachine) asked(name, version, file string, base *string) map[string]any {
	m.t.Helper()
	id := m.n.cloud.read(m.id, name, version, file, base)
	m.n.mu.Lock()
	s := m.sync
	m.n.mu.Unlock()
	s.Frame(daemon.SkillsFrame{Reads: true})
	m.n.until("the read's answer", func() bool { return m.n.cloud.answer(id) != nil })
	return m.n.cloud.answer(id)
}

func decoded(t *testing.T, field any) string {
	t.Helper()
	text, _ := field.(string)
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatalf("%v is not base64", field)
	}
	return string(data)
}

// TestSkillsReads is acceptance 6's reads.
func TestSkillsReads(t *testing.T) {
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	a.write("src/pdf/ref.md", "the first reference\n")
	v1 := n.shared("pdf", "# PDF 1\n")
	a.write("src/pdf/ref.md", "the second reference\n")
	v2 := a.updated("pdf", "# PDF 2\n")
	held := a.updated("pdf", skFinding1) // with findings: held in .staged
	n.settle()
	if !a.keeps("pdf", v1) || !a.has("pdf", v2) || !a.staged("pdf", held) {
		t.Fatalf("A's versions:\n%s", a.tree())
	}

	// From the version's copy in .versions, with what the file was before.
	answer := a.asked("pdf", v2, "ref.md", &v1)
	if decoded(t, answer["text"]) != "the second reference\n" || decoded(t, answer["before"]) != "the first reference\n" {
		t.Fatalf("the read's answer: %v", answer)
	}
	if answer := a.asked("pdf", v1, "SKILL.md", nil); decoded(t, answer["text"]) != skMD("pdf", "# PDF 1\n") || answer["before"] != nil {
		t.Fatalf("the read's answer: %v", answer)
	}
	// From .staged.
	if answer := a.asked("pdf", held, "SKILL.md", &v2); decoded(t, answer["text"]) != skMD("pdf", skFinding1) || decoded(t, answer["before"]) != skMD("pdf", "# PDF 2\n") {
		t.Fatalf("the read's answer: %v", answer)
	}
	// Never the working copy: an edit there is not what the version holds.
	a.editCopy("pdf", "# edited in place\n")
	if answer := a.asked("pdf", v2, "SKILL.md", nil); decoded(t, answer["text"]) != skMD("pdf", "# PDF 2\n") {
		t.Fatalf("the read's answer: %v", answer)
	}
	// Never a path outside the version's files, a link, or a version it does not hold.
	a.write("secret.txt", "a secret\n")
	if err := os.Symlink(a.path("secret.txt"), a.path(".openmachine/skills/personal/.versions/pdf/"+strings.TrimPrefix(v1, "sha256:")+"/link.md")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"../../../../../secret.txt", "/etc/hosts", "missing.md", "link.md", "", ".", "../" + strings.TrimPrefix(v2, "sha256:") + "/SKILL.md"} {
		if answer := a.asked("pdf", v1, file, nil); answer["text"] != nil || answer["code"] != "not_file" && answer["code"] != "not_held" {
			t.Errorf("a read of %q was answered %v", file, answer)
		}
	}
	if answer := a.asked("pdf", "sha256:"+strings.Repeat("0", 64), "SKILL.md", nil); answer["code"] != "not_held" {
		t.Errorf("a read of a version A does not hold was answered %v", answer)
	}
	if answer := a.asked("other", v1, "SKILL.md", nil); answer["code"] != "not_held" {
		t.Errorf("a read of a skill A does not have was answered %v", answer)
	}

	// Even mid-pass: B's pass waits on a fetch while it answers.
	notes := a.added("notes", "# Notes\n")
	n.settle()
	gate := make(chan struct{})
	a.set(func() { a.gate = gate })
	n.cloud.target("notes", "*")
	b.frame(false)
	n.until("B to ask A for notes", func() bool { return slices.Contains(a.exports(), "notes@"+notes) })
	start := time.Now()
	if answer := b.asked("pdf", v1, "ref.md", nil); decoded(t, answer["text"]) != "the first reference\n" || time.Since(start) > 30*time.Second || b.digest("notes") != "" {
		t.Fatalf("B's answer mid-pass: %v after %v", answer, time.Since(start))
	}
	close(gate)
	n.settle()
}

// TestSkillsDailySourceCheck is acceptance 6's daily check, and 8's newer that clears: here a
// day is 300 milliseconds.
func TestSkillsDailySourceCheck(t *testing.T) {
	n := skNetwork(t)
	a := n.a
	v, origin := n.hosted()
	const repo = "git.example.com/team/skills.git"
	first := v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs 1\n"))
	a.install(origin+"/git/"+repo, "--skill", "docs")
	docs := a.digest("docs")
	n.settle()
	if e := a.entry("docs"); e.Source["commit"] != first || n.cloud.accountVersion("docs") != docs {
		t.Fatalf("docs:\n%s", a.read(".openmachine/skills.lock"))
	}
	n.cloud.do(func() { n.cloud.skills["personal/docs"].check = true })
	a.git = a.write("git.sh", "#!/bin/sh\necho \"$*\" >> "+a.path("git.log")+"\nexec git \"$@\"\n")
	a.times.Day = 300 * time.Millisecond
	a.start()

	// The head did not move: one ls-remote, and nothing fetched.
	n.until("two daily checks", func() bool { return strings.Count(a.read("git.log"), " ls-remote ") >= 2 })
	if log := a.read("git.log"); strings.Contains(log, " fetch ") || strings.Contains(log, " clone ") || a.entry("docs").Upstream.Newer != nil {
		t.Fatalf("a check whose head did not move ran:\n%s", log)
	}
	if e := n.cloud.last("dev_1", "docs"); e == nil || e.Newer != nil {
		t.Fatalf("A reported docs as %+v", e)
	}

	// The source moved: newer is reported, and nothing is installed.
	second := v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# Docs 2\n"))
	n.until("newer to be reported", func() bool { e := n.cloud.last("dev_1", "docs"); return e != nil && e.Newer != nil })
	newer := n.cloud.last("dev_1", "docs").Newer
	if newer.Commit == nil || *newer.Commit != second || newer.Digest == docs || !a.has("docs", docs) {
		t.Fatalf("newer is %+v", newer)
	}
	// The Console offers it as an update: list does not.
	if strings.Contains(a.line("docs"), "newer version") {
		t.Fatalf("list offers the newer version of a synced skill: %s", a.line("docs"))
	}

	// The account checks it as an update: fetched into .staged, with its changes against the account's version.
	var source map[string]any
	n.cloud.set(func() { jsonInto(n.cloud.skills["personal/docs"].source, &source) })
	id, result := a.imported(map[string]any{"kind": "update", "key": "personal/docs", "source": source})
	found := n.cloud.found("dev_1", id, "docs")
	if result["state"] != "ready" || found == nil || found.Digest != newer.Digest || found.Changes == nil || found.Changes.Base == nil || *found.Changes.Base != docs ||
		!slices.Equal(found.Changes.Changed, []string{"SKILL.md"}) || !a.staged("docs", newer.Digest) || !a.has("docs", docs) {
		t.Fatalf("the update's result: %v", result)
	}
	// Installed: newer clears once the account has its version.
	n.cloud.take("dev_1", id, "docs")
	n.until("docs to follow the account", func() bool { return a.has("docs", newer.Digest) })
	n.until("newer to clear", func() bool {
		e := n.cloud.last("dev_1", "docs")
		return e != nil && e.Newer == nil && e.Digest != nil && *e.Digest == newer.Digest
	})
	if e := a.entry("docs"); e.Upstream == nil || e.Upstream.Newer != nil || e.Source["commit"] != second || strings.Contains(a.line("docs"), "newer version") {
		t.Fatalf("docs after the update was installed:\n%s", a.read(".openmachine/skills.lock"))
	}
}
