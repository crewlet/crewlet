package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A HERMES AGENT THAT MET ITS STEP LIMIT LEAVES THE RUN'S SPEND SHORT: Hermes
// then asks the model for a summary whose usage it states nowhere, the main
// agent's at the run's cap (100,021 tokens of its run's 311,200) as a
// sub-agent's at its own. A run that met neither is whole.
//
// Mutations, each red: mark neither limit, or only one; count a sub-agent's
// turns as the main agent's, and a capped run with sub-agents is no capped run.
func TestAHermesRunIsShortOfTheSummaryAStepLimitAsksFor(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		input  int
		capped bool
		gap    types.SpendGap
		why    types.SpendGapWhy
	}{
		{"two", 0, false, "", ""},
		{"capped", 211179, true, types.SpendCut, types.SpendWhySummaryUnstated},
		{"childcapped", 306111, false, types.SpendCut, types.SpendWhySummaryUnstated},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			lines := subagentLines(t, Hermes{}, "0.23.3", run.name)
			dec := Hermes{}.Events()
			for _, line := range lines {
				dec.Line([]byte(line))
			}
			spent, _ := dec.(runSpender).runSpend()
			gap, why := dec.(spendGapper).spendGap()
			if spent.input != run.input || gap != run.gap || why != run.why {
				t.Errorf("charged %d, %q (%q); want %d, %q (%q)", spent.input, gap, why, run.input, run.gap, run.why)
			}
			if res := (Hermes{}).Parse([]byte(strings.Join(lines, "\n"))); res.StoppedAtCap != run.capped {
				t.Errorf("the run reads as capped %v (%s), want %v", res.StoppedAtCap, res.Error, run.capped)
			}
		})
	}
}
