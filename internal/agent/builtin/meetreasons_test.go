package builtin_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/meet"
)

// EVERY REASON A SEAT IS OUT OF A MEET IS SAID. A seat that cannot join, or
// left, is named with why in the model's own words, never Crewlet's fallback
// for a reason it does not know.
//
// Mutation: drop a reason's sentence, or key it to the empty reason, and this
// goes red.
func TestEveryReasonASeatIsOutOfAMeetIsSaid(t *testing.T) {
	t.Parallel()
	// A reason no build has, never "": a sentence keyed to the empty reason
	// would then be the fallback every reason is held apart from.
	unknown := builtin.ReasonSaid("not_a_reason")
	for _, r := range meet.Reasons {
		if said := builtin.ReasonSaid(r); said == unknown || said == "" {
			t.Errorf("%s is said as %q", r, said)
		}
	}
	if len(meet.Reasons) < 16 {
		t.Fatalf("read %d reasons, so this certifies nothing", len(meet.Reasons))
	}
}
