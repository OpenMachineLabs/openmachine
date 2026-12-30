package daemon

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestSkillsShare shares a synced skill with the team through a running daemon, which signs each request.
func TestSkillsShare(t *testing.T) {
	c, srv := codeCloud(t)
	account := newStubCloud(t)
	signed := account.Config.Handler
	account.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/code") {
			srv.Config.Handler.ServeHTTP(w, r)
			return
		}
		signed.ServeHTTP(w, r)
	})
	account.keys["dev_1"] = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)

	id := strings.Repeat("ab", 32)
	role, status := "admin", "ready"
	var loseReply bool
	var posts []string
	account.share = func(w http.ResponseWriter, body []byte) {
		var asked map[string]any
		json.Unmarshal(body, &asked)
		posts = append(posts, fmt.Sprint(asked))
		if asked["confirm"] == id {
			if loseReply {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			status = map[string]string{"admin": "shared", "member": "pending"}[role]
		}
		reply := map[string]string{"team": "Atlas Lab", "role": role, "status": status}
		if status == "ready" {
			reply["confirm"] = id
		} else {
			reply["version"] = asked["version"].(string)
		}
		json.NewEncoder(w).Encode(reply)
	}
	sent := func(what string, want ...string) {
		t.Helper()
		account.set(func() {
			if !slices.Equal(posts, want) {
				t.Fatalf("%s sent %q, want %q", what, posts, want)
			}
			posts = nil
		})
	}
	says := func(out string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			if !strings.Contains(out, text) {
				t.Fatalf("no %q in:\n%s", text, out)
			}
		}
	}

	home := runDaemon(t, account.URL, "dev_1", "exit 1")
	s := &sk{t: t, home: home, skHost: &skHost{now: time.Now(), git: "git"}}
	s.install(s.skill("src/pdf", "ref.md", "one\n"))
	version := *s.lock().Skills["personal/pdf"].Digest
	p := c.presence()
	lease := frame(p.renewal(), "r1", 60000, granted())
	lease["account"] = json.RawMessage(`{"login":"alice","principal_id":"acct_one","provider":"github"}`)
	lease["devices"] = json.RawMessage(`[{"device_id":"dev_1","name":"Alice's Mac","mode":"full_access","alias":"mac-1","state":"online","last_seen_at":1,"core_version":null}]`)
	lease["skills"] = account.tagNow()
	p.write(lease)
	p.applied(t, "r1")
	waitFor(t, 20*time.Second, "the account to take pdf", func() bool {
		e := s.lock().Skills["personal/pdf"]
		return e.Cloud != nil && e.Cloud.Version != nil && *e.Cloud.Version == version
	})
	preview := "map[name:pdf v:1 version:" + version + "]"
	confirmed := "map[confirm:" + id + " name:pdf v:1 version:" + version + "]"

	// An agent is shown what would be shared and the exact command to run after the person's yes.
	says(s.ok("", "share", "pdf"), "SKILL.md", "ref.md", version[7:23], "Atlas Lab", "/x/bin/om skill share pdf --confirm "+id)
	sent("a preview", preview)
	if exit, _, _ := s.run("", "share", "pdf", "--confirm", strings.Repeat("cd", 32)); exit != 1 {
		t.Fatalf("another ID exited %d", exit)
	}
	sent("another ID", preview)
	says(s.ok("", "share", "pdf", "--confirm", id), "Atlas Lab")
	sent("the exact ID", preview, confirmed)
	says(s.ok("", "share", "pdf", "--confirm", id), version[7:23])
	sent("a share already made", preview)

	// At a terminal the default is no.
	account.set(func() { role, status = "member", "ready" })
	s.terminal = true
	_, out, _ := s.run("\n", "share", "pdf")
	says(out, "Atlas Lab", "[y/N]")
	sent("no answer", preview)
	says(s.ok("yes\n", "share", "pdf"), "Review")
	sent("a yes", preview, confirmed)

	// A missing answer is not a refusal and never triggers a second submission.
	account.set(func() { status, loseReply = "ready", true })
	exit, _, message := s.run("y\n", "share", "pdf")
	if exit != 1 || !strings.Contains(message, "may have gone through") {
		t.Fatalf("lost answer: %d %s", exit, message)
	}
	sent("lost answer", preview, confirmed)

	// A copy edited here is refused before Cloud is asked.
	s.write(".agents/skills/pdf/ref.md", "edited\n")
	if exit, _, _ := s.run("yes\n", "share", "pdf"); exit != 1 {
		t.Fatalf("an edited copy exited %d", exit)
	}
	sent("an edited copy")
}
