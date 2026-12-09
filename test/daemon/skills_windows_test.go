package daemon

import (
	"io/fs"
	"os"
	"testing"
)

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
