package memory

import (
	_ "embed"
	"fmt"
	"strings"
)

// guideText teaches an agent the store and its commands, experimentText how to keep a
// measured run, and skillText how to draft a skill from what was noted. An agent is told no
// more: one line in its instructions, or its program's hook, has it read brief, which ends
// by naming the guide, which names the two pages.
var (
	//go:embed guide.md
	guideText string
	//go:embed experiment.md
	experimentText string
	//go:embed skill.md
	skillText string
)

// guide is om memory guide: the text, or the page named, each command of om memory and
// om skills under the name om was started by. It reads nothing.
func (c *command) guide(page string) error {
	text := guideText
	switch page {
	case "experiment":
		text = experimentText
	case "skill":
		text = skillText
	}
	fmt.Fprint(c.stdout, strings.NewReplacer("om memory ", c.self+" memory ", "om skills ", c.self+" skills ").Replace(text))
	return nil
}
