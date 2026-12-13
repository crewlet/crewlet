package livestate

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/seat"
)

// AN ENDED RUN IS HELD TO ITS HORIZON AND NO LONGER: the lease in force plus
// the broker's repeat window, the shipped lease when none is given, held at
// the bound itself and gone a nanosecond past it, when the next put evicts it.
//
// Mutation: hold the key for the repeat window alone, or evict at the bound,
// and this fails.
func TestAnEndedRunIsHeldToItsHorizonAndNoLonger(t *testing.T) {
	t.Parallel()
	if got, want := endedRunHorizon(0), seat.SeatLeaseTTL+queue.EventRepeatWindow; got != want {
		t.Errorf("horizon with no lease given = %v, want the shipped lease's %v", got, want)
	}
	const lease = 3 * time.Minute
	horizon := endedRunHorizon(lease)
	if horizon != lease+queue.EventRepeatWindow {
		t.Fatalf("horizon = %v, want the lease plus the repeat window", horizon)
	}
	ended := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	runs := newExpiringSet(horizon)
	runs.put("tn-1/l-1", ended)
	if !runs.has("tn-1/l-1", ended.Add(horizon)) {
		t.Error("the ending is forgotten at its horizon, where a repeat may still arrive")
	}
	past := ended.Add(horizon + time.Nanosecond)
	if runs.has("tn-1/l-1", past) {
		t.Error("the ending is held past its horizon")
	}
	runs.put("tn-2/l-1", past)
	if _, held := runs.at["tn-1/l-1"]; held || len(runs.order) != 1 {
		t.Errorf("held %v after a put past the horizon, want the first ending evicted", runs.order)
	}
}
