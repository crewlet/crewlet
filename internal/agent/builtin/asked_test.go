package builtin_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
)

// NO TEXT OF WHAT A TURN WAS ASKED TAKES MORE THAN ITS SHARE of the state that a parked turn
// has on its run's record, whatever signs it is of: a long thread that a turn was woken in
// would else end that turn as it parks, with nothing done.
//
// Mutation: count a text's own bytes, and signs that JSON writes in six take six times the share.
func TestNoTextOfAnAskOutgrowsItsShareOfTheRecord(t *testing.T) {
	t.Parallel()
	signs := strings.Repeat("<", types.MaxTurnAsked)
	turn := &turnctx.Turn{}
	asked := builtin.AskedOf(turn, builtin.Woke{Ours: signs, Others: signs},
		prefetch.Heard{Asker: signs, Own: signs, Others: signs}, nil)
	later := builtin.AskedOf(turn, builtin.Woke{}, prefetch.Heard{}, &types.FollowUpFire{Task: signs, SetAt: time.Unix(1, 0)})
	for name, text := range map[string]string{
		"proposed": asked.Proposed, "others": asked.Others, "note": later.Note, "order": asked.Order,
	} {
		wire, err := json.Marshal(text)
		if err != nil {
			t.Fatal(err)
		}
		// The order says who gave it as well, in a line.
		if n := len(wire); n < types.MaxTurnAsked*9/10 || n > types.MaxTurnAsked+1<<10 {
			t.Errorf("%s takes %d bytes, want at most %d and little less", name, n, types.MaxTurnAsked)
		}
	}
}
