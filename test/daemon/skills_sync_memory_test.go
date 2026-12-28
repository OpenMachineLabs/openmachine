package daemon

import (
	"path/filepath"
	"testing"
	"time"
)

// A skill from memory syncs as any other: a new version approved from a draft is this
// machine's own and proposed, as update's is, and the Console taking the skill off this
// machine is a rejection of its workloads, as remove is.
func TestSkillsSyncFromMemory(t *testing.T) {
	t.Parallel()
	n := skNetwork(t)
	a, b := n.a, n.add("dev_2")
	g := &grow{sk: a.sk, m: &mem{t: t, home: a.home, store: filepath.Join(a.home, ".openmachine", "memory"), self: "/x/bin/om", dir: filepath.Join(a.home, "app"), now: a.host().Now}}
	g.m.repo(g.m.dir, "https://github.com/alice/app.git")
	g.m.use("app")
	g.m.ok("", "project", "link", "app", g.m.dir)
	a.dir = g.m.dir
	const w = "ios-testflight-release"
	for i, outcome := range []string{"failed", "corrected", "verified"} {
		g.note(a.now.Add(time.Duration(12*i-72)*time.Hour), w, outcome)
	}
	approve := func(text string, args ...string) string {
		t.Helper()
		g.draft(text, args...)
		g.approve("ios-release", "--scope", "all")
		digest := "sha256:" + growID(g.read(".openmachine/skills/personal/ios-release/SKILL.md"))
		a.waitForReport("ios-release", digest)
		n.settle()
		return digest
	}
	v1 := approve(growMD("ios-release"), "--workload", w)
	n.cloud.target("ios-release", "*")
	n.settle()
	if !b.has("ios-release", v1) {
		t.Fatalf("B has no ios-release:\n%s", b.tree())
	}

	v2 := approve(growMD("ios-release", "- The build is not listed -> it is still processing -> wait."), "--update", "ios-release", "--asked")
	if pin := a.entry("ios-release").Pin; !a.has("ios-release", v2) || pin == nil || pin.Digest != v2 || pin.Base == nil || *pin.Base != v1 ||
		!b.has("ios-release", v1) || n.cloud.proposedBy("ios-release", "dev_1") != v2 {
		t.Fatalf("after its new version was approved A has %s, B %s, A's proposal is %q:\n%s", a.digest("ios-release"), b.digest("ios-release"),
			n.cloud.proposedBy("ios-release", "dev_1"), a.read(".openmachine/skills.lock"))
	}

	n.cloud.target("ios-release", "dev_2")
	n.settle()
	all := g.rejected()
	if a.lock().Skills["personal/ios-release"] != nil || len(all) != 1 || all[0]["workload"] != w || all[0]["name"] != "ios-release" || all[0]["reason"] != "removed" {
		t.Fatalf("after the Console took A off it, A's rejections are %v:\n%s", all, a.tree())
	}
}
