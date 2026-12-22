package runstep_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/runstep"
)

// A MARK'S REASON IS KEPT AS A STEP'S LINES ARE: with no secret the review
// quoted, on one line, and within its bound.
//
// Mutations, each red: keep it as it came; cut it before it is redacted; leave
// its line ends in it.
func TestAMarksReasonIsKeptAsAStepsLinesAre(t *testing.T) {
	t.Parallel()
	step := runstep.Step{Tool: "Bash", Made: 1, Failed: 1, At: 1, Of: 1}
	if got := runstep.NewMark(step, runstep.CauseSetup, " gh is\nmissing "); got != (runstep.Mark{Step: step,
		Cause: runstep.CauseSetup, Why: "gh is missing"}) {
		t.Errorf("the mark is %+v", got)
	}
	for _, s := range redacttest.Shapes() {
		// ACROSS THE BOUND, where a cut made first leaves a head no rule knows.
		got := runstep.NewMark(step, runstep.CauseSetup, s.Across(runstep.WhyLimit)).Why
		if len(got) > runstep.WhyLimit || s.In(got) {
			t.Errorf("%s: the reason keeps %d bytes, ending %q", s.Name, len(got), got[max(0, len(got)-60):])
		}
	}
}
