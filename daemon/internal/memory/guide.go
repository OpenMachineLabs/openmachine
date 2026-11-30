package memory

import (
	_ "embed"
	"fmt"
	"strings"
)

// guideText teaches an agent the store and its commands. It is all an agent is told:
// one line in its instructions has it run brief, whose last line names the guide.
//
//go:embed guide.md
var guideText string

// guide is om memory guide: the text, each command under the name om was started by,
// then what each domain holds.
func (c *command) guide() error {
	c.load(nil, c.stderr)
	fmt.Fprint(c.stdout, strings.ReplaceAll(guideText, "om memory ", c.self+" memory "))
	for i, domain := range c.domains {
		records, conclusions, waiting := 0, 0, 0
		for _, d := range c.docs {
			switch {
			case d.domain != domain:
			case d.standing == "pending":
				waiting++
			case shown(d) && d.folder == "records":
				records++
			case shown(d):
				conclusions++
			}
		}
		if i == 0 {
			fmt.Fprintln(c.stdout)
		}
		fmt.Fprintf(c.stdout, "%s: %d records, %d conclusions standing", domain, records, conclusions)
		if waiting > 0 {
			fmt.Fprintf(c.stdout, ", %d waiting for the person", waiting)
		}
		fmt.Fprintln(c.stdout)
	}
	c.updates()
	return nil
}
