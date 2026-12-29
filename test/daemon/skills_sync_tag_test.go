package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// asks are the version asks for name in every report device sent, answered or not: each
// version and the update tag it carried, "" for none.
func (c *stubCloud) asks(device, name string) map[string][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	asks := map[string][]string{}
	for _, body := range c.machine(device).sent {
		var r struct {
			Proposals []struct {
				Kind, Key string
				UpdateTag *string `json:"update_tag"`
				Version   struct{ Digest string }
			}
		}
		json.Unmarshal(body, &r)
		for _, p := range r.Proposals {
			if p.Kind == "version" && p.Key == "personal/"+name {
				tag := "<none>"
				if p.UpdateTag != nil {
					tag = *p.UpdateTag
				}
				asks[p.Version.Digest] = append(asks[p.Version.Digest], tag)
			}
		}
	}
	return asks
}

// bind makes device the source the account gives update tags of name to.
func (n *skNet) bind(name, device string) {
	s := n.cloud.skill(name)
	n.cloud.do(func() { s.bound = device })
	n.settle()
}

// sentOnly reports whether every ask of version carried tag, "<none>" for no tag, and how many were sent.
func sentOnly(asks map[string][]string, version, tag string) (bool, int) {
	for _, got := range asks[version] {
		if got != tag {
			return false, len(asks[version])
		}
	}
	return len(asks[version]) > 0, len(asks[version])
}

// The machine the account takes for a skill's source sends the account's update tag with an
// update approved here on the account's version: a folder refresh, sent again unchanged when
// a report fails, and an edit kept. A rollback, an edit not kept, an edit over a rollback
// and another machine's kept edit carry none, nor does a later sync add one.
func TestSkillsUpdateTag(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	v1 := n.shared("pdf", "# PDF 1\n")
	n.bind("pdf", "dev_1")
	if got := a.entry("pdf").Cloud.UpdateTag; got != scUpdateTag("dev_1", v1) {
		t.Fatalf("A holds the update tag %q:\n%s", got, a.read(".openmachine/skills.lock"))
	}
	if got := b.entry("pdf").Cloud.UpdateTag; got != "" {
		t.Fatalf("B holds the update tag %q", got)
	}

	// A folder refresh, whose first report fails while B is stopped.
	b.halt()
	a.write("src/pdf/SKILL.md", skMD("pdf", "# PDF 2\n"))
	version := a.version(a.ok("", "update", "pdf"))
	n.settle()
	n.cloud.set(func() { n.cloud.statuses = []int{503} })
	a.ok("", "update", "pdf", "--yes", "--version", version)
	v2 := a.digest("pdf")
	if p := a.lock().Proposals; len(p) != 1 || p[0].Digest != v2 || p[0].UpdateTag != scUpdateTag("dev_1", v1) {
		t.Fatalf("A's proposal of its refresh: %+v", p)
	}
	n.settle()
	if ok, sent := sentOnly(n.cloud.asks("dev_1", "pdf"), v2, scUpdateTag("dev_1", v1)); !ok || sent < 2 {
		t.Fatalf("A's refresh was sent %d times, as %v", sent, n.cloud.asks("dev_1", "pdf")[v2])
	}
	b.start()
	n.cloud.install("pdf", v2)
	n.settle()
	if got := a.entry("pdf").Cloud.UpdateTag; !a.has("pdf", v2) || got != scUpdateTag("dev_1", v2) {
		t.Fatalf("after Install A holds the update tag %q:\n%s", got, a.read(".openmachine/skills.lock"))
	}

	// An edit not kept is not proposed; once kept, it is, with the tag.
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# PDF 3\n"))
	if out := a.ok("", "update", "pdf"); !strings.Contains(out, "Not installed.") {
		t.Fatalf("update without --yes printed\n%s", out)
	}
	n.settle()
	if p := a.lock().Proposals; len(p) != 0 || len(n.cloud.asks("dev_1", "pdf")) != 1 {
		t.Fatalf("an edit not kept was proposed: %+v %v", p, n.cloud.asks("dev_1", "pdf"))
	}
	v3 := a.update("pdf")
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "pdf"), v3, scUpdateTag("dev_1", v2)); !ok {
		t.Fatalf("A's kept edit was sent as %v", n.cloud.asks("dev_1", "pdf")[v3])
	}

	// A second confirmed edit supersedes the first while it still waits on the same base.
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# PDF 4\n"))
	v4 := a.update("pdf")
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "pdf"), v4, scUpdateTag("dev_1", v2)); !ok {
		t.Fatalf("A's edit over its own version was sent as %v", n.cloud.asks("dev_1", "pdf")[v4])
	}

	// A rollback from the account's version.
	n.cloud.install("pdf", v4)
	n.settle()
	if got := a.entry("pdf").Cloud.UpdateTag; got != scUpdateTag("dev_1", v4) || a.pinned("pdf") != "" {
		t.Fatalf("after Install A holds the update tag %q:\n%s", got, a.read(".openmachine/skills.lock"))
	}
	earlier := len(n.cloud.asks("dev_1", "pdf")[v3])
	a.ok("", "rollback", "pdf", "--yes", "--to", short(v3)[:7])
	if p := a.lock().Proposals; len(p) != 1 || p[0].Digest != v3 || p[0].UpdateTag != "" {
		t.Fatalf("A's proposal of its rollback: %+v", p)
	}
	n.settle()
	if rolled := n.cloud.asks("dev_1", "pdf")[v3][earlier:]; len(rolled) == 0 || slices.ContainsFunc(rolled, func(tag string) bool { return tag != "<none>" }) {
		t.Fatalf("A's rollback was sent as %v", rolled)
	}

	// An edit on top of that rollback must still wait for review.
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# After rollback\n"))
	edited := a.update("pdf")
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "pdf"), edited, "<none>"); !ok {
		t.Fatal("the edit on top of the rollback must stay manual")
	}

	// Another machine's edit kept on the account's version.
	if !b.has("pdf", v4) {
		t.Fatalf("B has %s", b.digest("pdf"))
	}
	b.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# PDF 5\n"))
	v5 := b.update("pdf")
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_2", "pdf"), v5, "<none>"); !ok || n.cloud.proposedBy("pdf", "dev_2") != v5 {
		t.Fatalf("B's kept edit was sent as %v", n.cloud.asks("dev_2", "pdf")[v5])
	}
}

// A refresh from a skill's repository takes the account's update tag; an edit kept of it
// is no refresh from there, and takes none.
func TestSkillsUpdateTagOfARepository(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	v, origin := n.hosted()
	const repo = "git.example.com/team/skills.git"
	v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# 1\n"))
	a.install(origin+"/git/"+repo, "--skill", "docs")
	v1 := a.digest("docs")
	n.settle()
	n.bind("docs", "dev_1")
	v.commit(repo, "main", "skills/docs/SKILL.md", skMD("docs", "# 2\n"))
	// A daily check of the same version between preview and confirmation keeps the approval valid.
	preview := a.version(a.ok("", "update", "docs"))
	checked := a.entry("docs").Upstream.CheckedAt
	a.halt()
	a.now = a.now.Add(time.Hour)
	n.cloud.do(func() { n.cloud.skills["personal/docs"].check = true })
	a.times.Day = 300 * time.Millisecond
	a.start()
	n.until("a daily check after the preview", func() bool { return a.entry("docs").Upstream.CheckedAt != checked })
	n.cloud.do(func() { n.cloud.skills["personal/docs"].check = false })
	a.ok("", "update", "docs", "--yes", "--version", preview)
	v2 := a.digest("docs")
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "docs"), v2, scUpdateTag("dev_1", v1)); !ok {
		t.Fatalf("the refresh was sent as %v:\n%s", n.cloud.asks("dev_1", "docs"), a.read(".openmachine/skills.lock"))
	}
	n.cloud.install("docs", v2)
	n.settle()
	a.write(".openmachine/skills/personal/docs/SKILL.md", skMD("docs", "# 3\n"))
	v3 := a.update("docs")
	n.settle()
	if got := a.entry("docs").Cloud; got == nil || got.UpdateTag != scUpdateTag("dev_1", v2) {
		t.Fatalf("A's account entry: %+v", got)
	}
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "docs"), v3, "<none>"); !ok {
		t.Fatalf("the kept edit was sent as %v", n.cloud.asks("dev_1", "docs")[v3])
	}
}

// The source still offers v2 but the account changed after the preview.
func TestSkillsUpdateTagStalePreview(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	n.shared("pdf", "# PDF 1\n")
	n.bind("pdf", "dev_1")
	a.write("src/pdf/SKILL.md", skMD("pdf", "# PDF 2\n"))
	preview := a.version(a.ok("", "update", "pdf"))
	b.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# Another edit\n"))
	other := b.update("pdf")
	n.settle()
	n.cloud.install("pdf", other)
	n.settle()
	if !a.has("pdf", other) {
		t.Fatal("the account's new version did not arrive")
	}
	a.ok("", "update", "pdf", "--yes", "--version", preview)
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "pdf"), a.digest("pdf"), "<none>"); !ok {
		t.Fatal("a preview made against an older version must stay manual")
	}
}

// An edit previewed against v1 and confirmed after another edit was put in use stays manual.
func TestSkillsUpdateTagStaleEditPreview(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a := n.a
	n.shared("pdf", "# PDF 1\n")
	n.bind("pdf", "dev_1")
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# A\n"))
	preview := a.version(a.ok("", "update", "pdf"))
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# B\n"))
	b := a.update("pdf")
	n.settle()
	n.cloud.install("pdf", b)
	n.settle()
	if got := a.entry("pdf").Cloud.UpdateTag; got != scUpdateTag("dev_1", b) {
		t.Fatalf("after Install A holds the update tag %q", got)
	}
	a.write(".openmachine/skills/personal/pdf/SKILL.md", skMD("pdf", "# A\n"))
	a.ok("", "update", "pdf", "--yes", "--version", preview)
	n.settle()
	if ok, _ := sentOnly(n.cloud.asks("dev_1", "pdf"), a.digest("pdf"), "<none>"); !ok {
		t.Fatalf("an edit previewed against an older version was sent as %v", n.cloud.asks("dev_1", "pdf")[a.digest("pdf")])
	}
}
