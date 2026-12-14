package eventfan

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// AN UNPINNED QUESTION IS ASKED AT BOTH EDGES OF ONE READING: floored back
// from the earliest the fleet's time may be, so no row a slower node's reader
// is still owed is hidden, and capped at the latest, so no row stamped at the
// true time is past the window. Here the measure's error is a minute.
//
// Mutation: floor at the latest edge, and the row at the floor is hidden; cap
// at the earliest, and the spend stamped now is past the window.
func TestAnUnpinnedQuestionIsAskedAtBothEdgesOfOneReading(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	truth := time.Now().UTC().Truncate(time.Microsecond)
	const within = time.Minute
	fleet := Solo("node-a", db.Events(), fleettime.New(func() time.Time { return truth },
		func() (time.Duration, time.Duration, bool) { return 0, within, true }))
	floorAt, at := truth.Add(-within), truth.Add(within)

	for _, rec := range []store.EventRecord{
		{ID: "at-the-floor", Type: "x", Category: "task", Time: floorAt.Add(-store.EventHistory)},
		{ID: "stamped-now", Type: "agent_phase_completed", Category: "task", Time: truth,
			Tags:  map[string]string{"turn_id": "t-1"},
			Spend: &store.Spend{Phase: "execute", TurnID: "t-1", TotalTokens: 5}},
	} {
		rec.Payload = json.RawMessage(`{}`)
		if err := db.Events().Append(t.Context(), rec); err != nil {
			t.Fatal(err)
		}
	}

	listing, _, err := fleet.List(t.Context(), store.ListQuery{Type: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !listing.FloorAt.Equal(floorAt) || !listing.At.Equal(at) {
		t.Errorf("listing asked at (%s, %s), want the reading's edges (%s, %s)",
			listing.FloorAt, listing.At, floorAt, at)
	}
	if len(listing.Rows) != 1 {
		t.Errorf("the listing holds %d rows, want the row at the earliest edge's floor", len(listing.Rows))
	}
	records, _, err := fleet.PhaseTokens(t.Context(), store.PhaseTokenQuery{SinceDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Errorf("the spend window holds %d records, want the one stamped at the true time", len(records))
	}
}
