package executordomain

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// AN END THAT SAYS WHY ITS SESSION WAS LOST NEEDS A BUILD THAT READS IT: an end
// naming its unkept capture's loss or its runs' verdicts needs that field, so a
// build that does not read it retains the end rather than say a session was lost
// with no reason; an end naming neither needs nothing.
//
// Mutation: drop either versioned field's row, and its case goes red.
func TestAnEndsVerdictsNeedABuildThatReadsThem(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	turn := newTurn()
	for name, c := range map[string]struct {
		ending executorkeep.Ending
		want   []string
	}{
		"an unkept capture's loss": {executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
			Unkept: &executorkeep.Unkept{LaunchSeq: 1, CaptureSeq: 1, Loss: executorkeep.LossTooLarge,
				Reason: "past its bound"}}, []string{"End.Ending.Unkept.Loss"}},
		"its runs' verdicts": {executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted,
			NotContinued: []executorkeep.NotContinued{{Loss: executorkeep.LossTooLarge,
				Instead: executorkeep.InsteadFresh}}}, []string{"End.Ending.NotContinued"}},
		"neither": {completedEnding, nil},
	} {
		got := statedNeeds(t, e.encode(ConversationSubject(servedSeat, servedChat, turn), OpEnd,
			seatScope(servedSeat), ending(servedSeat, servedChat, turn, "", c.ending)))
		if !slices.Equal(got, c.want) {
			t.Errorf("an end naming %s needs %q, want %q", name, got, c.want)
		}
	}
}
