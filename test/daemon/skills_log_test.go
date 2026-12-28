package daemon

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// skillsLogHome returns a home, a short path under /tmp, whose skills.lock is lock; "" leaves it without one.
func skillsLogHome(t *testing.T, lock string) string {
	t.Helper()
	home, err := os.MkdirTemp(shortTemp, "om")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if lock != "" {
		if err := os.MkdirAll(filepath.Join(home, ".openmachine"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".openmachine", "skills.lock"), []byte(lock), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestLogNamesAnExportedSkill(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("0123456789abcdef", 4)
	skill := "pdf@sha256:" + id
	export := "om skill export " + skill
	syncs := skillsLogHome(t, `{"format":1,"skills":{},"account":{"code":null},"recovered":null}`)

	t.Run("an exec of exactly the export, on a machine that syncs skills", func(t *testing.T) {
		if got := daemon.ExportedSkill("exec", "om skills export "+skill, syncs); got != skill {
			t.Fatalf("older export no longer recognized: %q", got)
		}
		long := strings.Repeat("a", 64)
		for _, name := range []string{"pdf", "a-b", "7zip", "a", long} {
			want := name + "@sha256:" + id
			if got := daemon.ExportedSkill("exec", "om skill export "+want, syncs); got != want {
				t.Errorf("%s: skill %q, want %q", name, got, want)
			}
		}
	})
	t.Run("any other command names none", func(t *testing.T) {
		for _, command := range []string{
			"/usr/bin/om skill export " + skill,
			"./om skill export " + skill,
			export + " extra",
			export + " ",
			export + "\n",
			" " + export,
			"om  skill export " + skill,
			"om skill export '" + skill + "'",
			"om skill export " + skill + "; id",
			"om skill show " + skill,
			"om skill export pdf@" + id,
			"om skill export pdf@sha256:" + id[:63],
			"om skill export pdf@sha256:" + id + "0",
			"om skill export pdf@sha256:" + strings.ToUpper(id),
			"om skill export -pdf@sha256:" + id,
			"om skill export pdf-@sha256:" + id,
			"om skill export a--b@sha256:" + id,
			"om skill export Pdf@sha256:" + id,
			"om skill export @sha256:" + id,
			"om skill export " + strings.Repeat("a", 65) + "@sha256:" + id,
		} {
			if got := daemon.ExportedSkill("exec", command, syncs); got != "" {
				t.Errorf("%q: skill %q, want none", command, got)
			}
		}
	})
	t.Run("a shell and SFTP name none", func(t *testing.T) {
		for _, kind := range []string{"shell", "sftp"} {
			for _, command := range []string{"", export} {
				if got := daemon.ExportedSkill(kind, command, syncs); got != "" {
					t.Errorf("%s %q: skill %q, want none", kind, command, got)
				}
			}
		}
	})
	t.Run("a machine that does not sync skills names none", func(t *testing.T) {
		for name, lock := range map[string]string{
			"no lock":            "",
			"no account":         `{"format":1,"skills":{},"recovered":null}`,
			"a null account":     `{"format":1,"skills":{},"account":null,"recovered":null}`,
			"signed out":         `{"format":1,"skills":{},"account":{"code":"signed_out"},"recovered":null}`,
			"an empty code":      `{"format":1,"skills":{},"account":{"code":""},"recovered":null}`,
			"no code":            `{"format":1,"skills":{},"account":{"active":true},"recovered":null}`,
			"an account of text": `{"format":1,"skills":{},"account":"code","recovered":null}`,
			"a damaged lock":     `{"format":1,"skills":{},"account":{"code":null}`,
		} {
			if got := daemon.ExportedSkill("exec", export, skillsLogHome(t, lock)); got != "" {
				t.Errorf("%s: skill %q, want none", name, got)
			}
		}
	})
	t.Run("it is read as each record is written", func(t *testing.T) {
		home := skillsLogHome(t, `{"format":1,"skills":{},"account":{"code":"signed_out"},"recovered":null}`)
		if got := daemon.ExportedSkill("exec", export, home); got != "" {
			t.Fatalf("signed out: skill %q, want none", got)
		}
		if err := os.WriteFile(filepath.Join(home, ".openmachine", "skills.lock"), []byte(`{"format":1,"skills":{},"account":{"code":null},"recovered":null}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := daemon.ExportedSkill("exec", export, home); got != skill {
			t.Errorf("signed in again: skill %q, want %q", got, skill)
		}
	})

	// No test here drives a session of OM SSH, so these write the records as a session's
	// launch does: its start, or its block, with the skill ExportedSkill names.
	_, key, _ := ed25519.GenerateKey(nil)
	l := daemon.OpenLog(filepath.Join(t.TempDir(), "log"), "dev_target", key)
	t.Cleanup(l.Stop)
	l.Start()
	source, s := lease(1)
	visit := l.Enter(source, s, "")
	written := func(r daemon.Record) (daemon.Record, string) {
		t.Helper()
		r.Session, r.Kind, r.Skill = strings.Repeat("a", 24), "exec", daemon.ExportedSkill("exec", export, syncs)
		if err := visit.Write(r); err != nil {
			t.Fatal(err)
		}
		f, _ := l.Frame()
		line := f.Records[len(f.Records)-1]
		var got daemon.Record
		if err := json.Unmarshal(line, &got); err != nil {
			t.Fatal(err)
		}
		if got.Sign(key) != got.Sig {
			t.Errorf("%s is not signed with its skill", line)
		}
		return got, string(line)
	}
	t.Run("a start holds it where commands are not recorded", func(t *testing.T) {
		got, line := written(daemon.Record{Type: "start"})
		if got.Skill != skill || got.Command != "" || !strings.Contains(line, `"kind":"exec","skill":"`+skill+`","sig":`) {
			t.Errorf("recorded %s", line)
		}
	})
	t.Run("a start holds it and the command where they are", func(t *testing.T) {
		got, line := written(daemon.Record{Type: "start", Command: export})
		if got.Skill != skill || got.Command != export || !strings.Contains(line, `"command":"`+export+`","skill":"`+skill+`","sig":`) {
			t.Errorf("recorded %s", line)
		}
	})
	t.Run("a block holds it", func(t *testing.T) {
		got, line := written(daemon.Record{Type: "block", Rule: "lock"})
		if got.Type != "block" || got.Skill != skill || !strings.Contains(line, `"kind":"exec","skill":"`+skill+`","rule":"lock","sig":`) {
			t.Errorf("recorded %s", line)
		}
		got, line = written(daemon.Record{Type: "block", Command: export, Rule: "No skills"})
		if got.Skill != skill || !strings.Contains(line, `"command":"`+export+`","skill":"`+skill+`","rule":"No skills","sig":`) {
			t.Errorf("recorded %s", line)
		}
	})
}

func TestRecordSignsSkillAndMemoryBetweenCutAndExit(t *testing.T) {
	t.Parallel()
	_, key := readLogVectors(t)
	exit := 0
	r := daemon.Record{Queue: "q", N: 1, At: "2026-11-16T08:40:00.000Z", Type: "start", Device: "dev_target", Kind: "exec",
		Command: "c", Cut: 1, Skill: "pdf@sha256:" + strings.Repeat("0", 64), Memory: "export", Exit: &exit, Rule: "lock"}
	signed := "om-log-v1\nqueue:1:q\nn:1:1\nat:24:2026-11-16T08:40:00.000Z\ntype:5:start\ndevice:10:dev_target\nkind:4:exec\ncommand:1:c\ncut:1:1\n" +
		"skill:75:" + r.Skill + "\nmemory:6:export\nexit:1:0\nrule:4:lock\n"
	if sig, _ := base64.RawURLEncoding.DecodeString(r.Sign(key)); !ed25519.Verify(key.Public().(ed25519.PublicKey), []byte(signed), sig) {
		t.Errorf("the record does not sign %q", signed)
	}
	line, _ := json.Marshal(r)
	if !strings.Contains(string(line), `"cut":1,"skill":"`+r.Skill+`","memory":"export","exit":0,`) {
		t.Errorf("the record is written as %s", line)
	}
}
