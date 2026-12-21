package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
)

// kept says whether the log still holds id, read at an instant whose floor
// lies below every row these cases write, so only the purge decides it.
func kept(t *testing.T, log *store.EventLog, id string, at time.Time) bool {
	t.Helper()
	_, err := log.ByID(t.Context(), id, at.Add(-store.EventRetention))
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		return false
	}
	t.Fatalf("read %s: %v", id, err)
	return false
}

// A ROW EXACTLY A RETENTION OLD ON THE FLEET'S TIME IS KEPT, and one a
// microsecond older goes: the sweep's cut is strict, and counted from the
// clock it is handed, never this node's.
func TestThePurgeKeepsARowExactlyARetentionOldOnTheFleetsTime(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	// A fleet time a day past this node's clock: a sweep cut on the node's
	// own clock would keep both rows.
	at := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	edge := at.Add(-store.EventRetention)
	seedEvent(t, log, "edge", edge, "system", "node-0")
	seedEvent(t, log, "past", edge.Add(-time.Microsecond), "system", "node-0")

	if _, err := log.Purge(t.Context(), fleettime.New(func() time.Time { return at }, nil)); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if !kept(t, log, "edge", at) {
		t.Error("the purge took a row exactly a retention old")
	}
	if kept(t, log, "past", at) {
		t.Error("the purge kept a row a microsecond past retention")
	}
}

// A NODE WHOSE CLOCK RUNS FAST, MEASURED, NEVER PURGES EARLY: its cut is the
// earliest the fleet's time may be, so a row the slowest reader may still be
// owed stays, and the measure's error is all the sweep gives up.
func TestAMeasuredFastNodeNeverPurgesEarlierThanTheFleetsTime(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	truth := time.Now().UTC().Truncate(time.Microsecond)
	const within = 5 * time.Second
	fast := fleettime.New(func() time.Time { return truth.Add(time.Hour) },
		func() (time.Duration, time.Duration, bool) { return time.Hour, within, true })
	cut := truth.Add(-within - store.EventRetention)
	seedEvent(t, log, "at-the-cut", cut, "system", "node-0")
	seedEvent(t, log, "under-it", cut.Add(-time.Microsecond), "system", "node-0")

	if _, err := log.Purge(t.Context(), fast); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if !kept(t, log, "at-the-cut", truth) {
		t.Error("a node an hour fast purged a row its fleet time still keeps")
	}
	if kept(t, log, "under-it", truth) {
		t.Error("the purge kept a row past the fleet's earliest edge of retention")
	}
}

// A SETTLED CUSTODY BATCH AGES ON THIS NODE'S OWN CLOCK: this node stamped its
// settle, and a redelivery days later must still find it settled, whatever the
// fleet's time says.
func TestASettledCustodyBatchAgesOnThisNodesOwnClock(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	b := custodyBatch("settled-here", time.Now().UTC().Add(-time.Hour))
	if err := log.WriteCustody(t.Context(), b, time.Now()); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := log.SettleCustody(t.Context(), b.ID, true); err != nil {
		t.Fatalf("settle: %v", err)
	}
	ahead := time.Now().UTC().Add(store.EventRetention + 24*time.Hour)
	if _, err := log.Purge(t.Context(), fleettime.New(func() time.Time { return ahead }, nil)); err != nil {
		t.Fatalf("purge: %v", err)
	}
	// The batch's rows are past the fleet's retention and gone; its settle
	// is not, so the redelivery writes nothing back.
	if err := log.WriteCustody(t.Context(), b, time.Now()); err != nil {
		t.Fatalf("write again: %v", err)
	}
	if n := related(t, log); n != 0 {
		t.Errorf("a redelivered batch settled here wrote %d rows back after a purge "+
			"on a fleet time ahead of this node", n)
	}
}

// EVERY HISTORY READ IS REFUSED UNPINNED, naming the edge it lacks: the store
// reads no clock for one, so an asker that pinned nothing would otherwise be
// floored at the epoch.
func TestEveryHistoryReadIsRefusedUnpinned(t *testing.T) {
	t.Parallel()
	log := open(t).Events()
	ctx := t.Context()
	at := time.Now().UTC()
	var zero time.Time
	for name, read := range map[string]func() error{
		"List":  func() error { _, err := log.List(ctx, store.ListQuery{}); return err },
		"ByID":  func() error { _, err := log.ByID(ctx, "x", zero); return err },
		"Trace": func() error { _, err := log.Trace(ctx, "x", zero); return err },
		"TraceRows": func() error {
			_, err := log.TraceRows(ctx, []string{"x"}, 1, zero)
			return err
		},
		"Turn":            func() error { _, _, err := log.Turn(ctx, "x", 0, zero); return err },
		"TurnEventCount":  func() error { _, err := log.TurnEventCount(ctx, "x", zero); return err },
		"TurnTraces":      func() error { _, err := log.TurnTraces(ctx, "x", zero); return err },
		"TurnNodes":       func() error { _, err := log.TurnNodes(ctx, "x", zero); return err },
		"TraceEventCount": func() error { _, err := log.TraceEventCount(ctx, "x", zero); return err },
		"TurnClosing":     func() error { _, err := log.TurnClosing(ctx, "x", 1, 0, zero); return err },
		"Meet":            func() error { _, _, err := log.Meet(ctx, "x", 0, zero); return err },
		"MeetEventCount":  func() error { _, err := log.MeetEventCount(ctx, "x", zero); return err },
		"AgentPhases":     func() error { _, _, err := log.AgentPhases(ctx, "x", 0, nil, zero); return err },
		"Phases":          func() error { _, _, err := log.Phases(ctx, "x", 1, 0, nil, zero); return err },
		"Turns":           func() error { _, err := log.Turns(ctx, store.TurnQuery{At: at}); return err },
		"Turns without At": func() error {
			_, _, err := log.TurnPartials(ctx, store.TurnQuery{FloorAt: at})
			return err
		},
		"TurnShares":  func() error { _, err := log.TurnShares(ctx, store.TurnQuery{}); return err },
		"ListedTurns": func() error { _, err := log.ListedTurns(ctx, store.TurnQuery{}); return err },
		"Histogram": func() error {
			_, err := log.Histogram(ctx, store.HistogramQuery{ListQuery: store.ListQuery{FloorAt: at},
				Bucket: store.BucketHour})
			return err
		},
		"PhaseTokens": func() error {
			_, err := log.PhaseTokens(ctx, store.PhaseTokenQuery{At: at})
			return err
		},
		"ToolCalls": func() error {
			_, err := log.ToolCalls(ctx, store.ToolCallQuery{Server: "x", FloorAt: at})
			return err
		},
		"NotificationOutcomes": func() error {
			_, err := log.NotificationOutcomes(ctx, store.OutcomeQuery{At: at})
			return err
		},
	} {
		if err := read(); !errors.Is(err, store.ErrUnasked) {
			t.Errorf("%s asked at no instant = %v, want store.ErrUnasked", name, err)
		}
	}
}
