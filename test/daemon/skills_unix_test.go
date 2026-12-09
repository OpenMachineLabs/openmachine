//go:build !windows

package daemon

import (
	"archive/tar"
	"bytes"
	"io"
	"slices"
	"testing"
)

// A version made before names Windows cannot store were refused still loads and exports:
// only a new version is refused.
func TestSkillsUnstorableVersionLoads(t *testing.T) {
	s := skHome(t)
	md := skMD("pdf", "# PDF\n")
	id := skID("644", "SKILL.md", md, "644", "a:b.md", "x\n")
	s.write(".openmachine/skills/personal/.versions/pdf/"+id+"/SKILL.md", md)
	s.write(".openmachine/skills/personal/.versions/pdf/"+id+"/a:b.md", "x\n")
	code, out, errs := s.run("", "export", "pdf@sha256:"+id)
	var names []string
	for r := tar.NewReader(bytes.NewReader([]byte(out))); ; {
		h, err := r.Next()
		if err != nil {
			if err != io.EOF {
				t.Error(err)
			}
			break
		}
		names = append(names, h.Name)
	}
	if code != 0 || errs != "" || !slices.Equal(names, []string{"pdf/SKILL.md", "pdf/a:b.md"}) {
		t.Errorf("export of a version holding a:b.md: exit %d, %q, files %q", code, errs, names)
	}
}
