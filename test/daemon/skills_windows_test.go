package daemon

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A skills.lock another program holds for a moment, as a daemon replacing it does, is read
// once it lets go, not taken as damaged.
func TestSkillsLockHeldAMoment(t *testing.T) {
	s := skHome(t)
	version := s.install(s.skill("src/pdf"))
	name, err := windows.UTF16PtrFromString(s.path(".openmachine/skills.lock"))
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(300 * time.Millisecond); windows.CloseHandle(held) }()
	if out := s.ok("", "list"); !strings.HasPrefix(out, "pdf  active  version "+version[:7]) {
		t.Errorf("list printed:\n%s", out)
	}
}

// A skill's links are directory junctions, which need no elevation.
func TestSkillsLinksAreJunctions(t *testing.T) {
	s := skHome(t)
	s.install(s.skill("src/pdf"))
	for _, name := range []string{".agents/skills/pdf", ".claude/skills/pdf"} {
		if info, err := os.Lstat(s.path(name)); err != nil || info.Mode().Type() != fs.ModeIrregular || s.link(name) != s.path(".openmachine/skills/personal/pdf") {
			t.Errorf("%s: %v, to %q; want a junction to the working copy", name, err, s.link(name))
		}
	}
}
