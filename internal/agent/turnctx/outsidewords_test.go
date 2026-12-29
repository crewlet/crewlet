package turnctx_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
)

// WHOSE WORDS ARE IN A TURN'S WORK is what its carrier brought and what it was shown since, for every phase of it.
// Two outsiders' are nobody's in particular, and the outsider's own turn has none beside their own. A turn that
// can't be shown any has what its carrier brought, and no turn has none.
//
// Mutations, each red: read the carrier alone, or what the turn was shown alone; keep a cell of its own for a phase.
func TestWhoseWordsAreInATurnsWork(t *testing.T) {
	t.Parallel()
	her, his := uuid.New(), uuid.New()
	hers, theOther := types.EmailConversation(her), types.EmailConversation(his)
	lenas := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena"}
	for name, tc := range map[string]struct {
		carrier *types.WorkingFor
		shown   string
		want    string
	}{
		"none":                          {lenas, "", ""},
		"brought":                       {types.WithWords(lenas, "", hers), "", hers},
		"shown":                         {lenas, hers, hers},
		"shown, in the seat's own work": {nil, hers, hers},
		"the same twice":                {types.WithWords(lenas, "", hers), hers, hers},
		"of two":                        {types.WithWords(lenas, "", theOther), hers, types.WordsUntold},
		"in the outsider's own work":    {types.OutsiderOf(her), hers, ""},
	} {
		turn := &turnctx.Turn{RunID: "run-1", WorkingFor: tc.carrier, OutsideWords: turnctx.NewOutsideWords()}
		phase := turn.InPhase(types.PhaseExecute)
		if tc.shown != "" {
			phase.OutsideWords.Came(tc.shown)
		}
		if got, in := turn.WordsOf(), phase.WordsOf(); got != tc.want || in != tc.want {
			t.Errorf("%s: the work has the words of %q, and in a phase of %q, want %q", name, got, in, tc.want)
		}
	}
	nowhere := &turnctx.Turn{WorkingFor: types.WithWords(lenas, "", hers)}
	nowhere.OutsideWords.Came(theOther)
	if got := nowhere.WordsOf(); got != hers {
		t.Errorf("a turn with nowhere to note any has the words of %q, want those that it brought", got)
	}
	if got := (*turnctx.Turn)(nil).WordsOf(); got != "" {
		t.Errorf("no turn has the words of %q", got)
	}
}
