package chatlet_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// NOTHING IS WRITTEN FROM ROWS THAT A RESTORED LOG LOST, between the restore and the next beat. a had read the room at 3,
// which the copy ends below, and b goes on over it: the log ends past a's checkpoint again and holds another record there.
// What a writes at zero then would land after b's, decided from a room that nobody else has.
//
// Mutation: ask the log for its ends alone.
func TestNothingIsWrittenFromRowsARestoredLogLost(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	b.sync()
	a.opensRoom(3)
	a.sync()
	w.restored(2)
	b.build()
	b.opensRoom(4)
	b.opensRoom(5)
	if at := a.stands().seq; at != 3 || len(w.log.recs) != 4 {
		w.fails("a stands at %d on a log that ends at %d, want 3 and 4", at, len(w.log.recs))
	}
	_, err := a.gates("c", false, w.op())
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonWrongStream || !errors.Is(err, statelog.ErrLogDiverged) {
		w.fails("a's write = %v, want it refused %s over the record at its checkpoint", err, statelog.ReasonWrongStream)
	}
	if len(w.log.recs) != 4 {
		w.fails("the log ends at %d, want 4: a's write landed on it", len(w.log.recs))
	}
}
