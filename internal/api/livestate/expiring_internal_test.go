package livestate

import (
	"fmt"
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

// A CHARGE THE COUNT CAP TOOK IS COUNTED ONCE WHEN IT IS PUBLISHED AGAIN. The
// cap drops the window's oldest records with their ids; a repeat of one, the
// ledger's retry of the same sealed event, stamped with the records the window
// still holds, would be placed among them and push out another. Its id is held
// until its stamp ages out, and no longer.
//
// Mutation: forget a capped record's id with it, and the repeat is counted
// again while another charge is dropped.
func TestAChargeTheCountCapTookIsCountedOnceWhenPublishedAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	s := New(WithClock(func() time.Time { return now }))
	fresh := now.Format(time.RFC3339Nano)
	for i := range SpendRecordLimit + 1 {
		s.foldSpend(Envelope{ID: fmt.Sprintf("n%d", i), Timestamp: fresh}, map[string]any{"total_tokens": 1})
	}
	if _, held := s.spendIDs["n0"]; held {
		t.Fatal("set-up: the cap kept the first record")
	}
	if s.foldSpend(Envelope{ID: "n0", Timestamp: fresh}, map[string]any{"total_tokens": 1}) {
		t.Error("the capped record's repeat moved the window")
	}
	if _, held := s.spendIDs["n0"]; held || len(s.spend) != SpendRecordLimit {
		t.Errorf("the capped record's repeat was counted again (%d records held)", len(s.spend))
	}
	until := now.Add(LiveSpendWindow)
	if !s.spendRetired.has("n0", until.Add(-time.Nanosecond)) || s.spendRetired.has("n0", until) {
		t.Errorf("the capped record's id is not held exactly until its stamp ages out at %v", until)
	}
}
