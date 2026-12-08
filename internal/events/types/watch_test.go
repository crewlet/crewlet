package types_test

import (
	"encoding/json"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// A WATCH IS NEVER ONE OF ITS RUN'S TURN ROWS: the store promotes a payload's
// `turn_id` to the row's turn, and a person's watch of a seat's browser is no
// part of the turn it watched, so its record names the run `run_turn_id` and
// carries no `turn_id` key at all, on its start and on its end. It does name
// the seat by `agent_id`, which the store promotes too, so the Audit log names
// whose browser was watched.
//
// Mutation: tag the run `turn_id`, and every watch becomes a row of the run's
// turn.
func TestAWatchIsNeverOneOfItsRunsTurnRows(t *testing.T) {
	t.Parallel()
	for _, phase := range []types.WatchPhase{types.WatchStarted, types.WatchEnded} {
		raw, err := json.Marshal(types.ExecutorBrowserWatched{ActorName: "jane-founder", ActorKind: "human",
			Phase: phase, Session: "s1", Agent: "a1", AgentHandle: "eng", RunTurnID: "t1", LaunchID: "l1"})
		if err != nil {
			t.Fatal(err)
		}
		tags := store.ExtractTags(raw)
		if _, tagged := tags["turn_id"]; tagged {
			t.Errorf("a %s record is tagged turn_id %q: a watch is no row of its run's turn", phase,
				tags["turn_id"])
		}
		if tags["agent_id"] != "a1" {
			t.Errorf("a %s record is tagged agent_id %q, want the seat's", phase, tags["agent_id"])
		}
	}
}
