package docsgate

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// TestEverySettingsProcedureIsWritten holds each setting the engine doesn't change itself to the page and
// the heading its refusal sends a person to, and Ask Crewlet, which reads the pages this build carries.
func TestEverySettingsProcedureIsWritten(t *testing.T) {
	t.Parallel()
	c := load(t)
	pointed := 0
	for setting, rule := range config.SettingRules() {
		if rule.How == "" {
			continue
		}
		pointed++
		path, heading, _ := strings.Cut(rule.How, "#")
		page, ok := c.byRel[path]
		switch {
		case !ok:
			t.Errorf("%s is changed as %s says, and there is no such page", setting, path)
		case !page.anchors[heading]:
			t.Errorf("%s is changed as %s says, and that page has no heading with the slug %q", setting, path, heading)
		}
	}
	if pointed < 20 {
		t.Fatalf("checked only %d settings — this gate is asserting nothing", pointed)
	}
}
