package memory

import (
	_ "embed"
	"fmt"
	"strings"
)

// guideText teaches an agent the store and its commands, and experimentText how to keep a
// measured run. An agent is told no more: one line in its instructions has it run brief,
// whose last line names the guide, which names the measuring page.
var (
	//go:embed guide.md
	guideText string
	//go:embed experiment.md
	experimentText string
)

// guide is om memory guide: the text, or the measuring page, each command of om memory and
// om skills under the name om was started by. It reads nothing.
func (c *command) guide(experiment bool) error {
	text := guideText
	if experiment {
		text = experimentText
	}
	fmt.Fprint(c.stdout, strings.NewReplacer("om memory ", c.self+" memory ", "om skills ", c.self+" skills ").Replace(text))
	return nil
}
