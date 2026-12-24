package turn_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
)

// A HAND-OVER ENDS THE TURN WITH NO REVIEW, whatever it still owes and whatever it did:
// the run named owes the answer, and that run's own review judges the work. The turn
// ends on the decision, the run and the run's own summary, no guard having ended it.
//
// Mutation: send it to the reviewer, correct it for what the turn owes, or end it as a
// skip, and a case goes red.
func TestAHandOverEndsTheTurnWithoutAReview(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]turn.Reply{
		"nobody waits":   turn.NoReply(),
		"somebody waits": turn.ToolReply(""),
		"a pickup":       pickupReply(),
		"a meet waits":   turn.MeetReply(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fake{works: []turn.Work{{Outcome: turn.OutcomeHandedOver, HandedTo: "run-2",
				Summary: "the other run is on the same page", Calls: []ledger.Call{{Name: "slack_post"}}}},
				surfaces: []turn.Surface{slackSurface()}, reviews: []turn.Review{{Decision: phase.Done}}}
			res, err := turn.Run(t.Context(), f, settings(), turn.Input{RunID: "t1", Reply: reply})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Decision != phase.HandedOver || res.HandedTo != "run-2" || res.Breach != nil ||
				res.Artifact != "the other run is on the same page" {
				t.Errorf("the turn ended %q to %q on %q (%+v), want it handed over to run-2 on its own summary",
					res.Decision, res.HandedTo, res.Artifact, res.Breach)
			}
			if f.workRounds != 1 || f.revRounds != 0 {
				t.Errorf("%d executor rounds and %d reviews, want one and none", f.workRounds, f.revRounds)
			}
		})
	}
}
