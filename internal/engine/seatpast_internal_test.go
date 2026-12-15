package engine

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A SEAT'S STOPS ARE ITS PAUSES AND PARKS, EACH FROM ITS FIRST EVENT TO ITS END
// (ADR-0162).
//
// The flow backfill reads a seat's past from the events the fleet keeps: a
// park is announced again at each probe that meets the limit, which extends
// the stop rather than beginning one; a stop still on reads with no end; and
// an end whose beginning has aged out of the history ends a stop that began
// before the floor, rather than leaving the seat read as free.
func TestASeatsStopsAreItsPausesAndParks(t *testing.T) {
	t.Parallel()
	floor := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return floor.Add(time.Duration(h) * time.Hour) }
	marks := []seatMark{
		{at: at(9), cause: worklet.FlowCauseLimit, stops: true},
		{at: at(2), cause: worklet.FlowCausePaused, stops: false},
		{at: at(5), cause: worklet.FlowCauseLimit, stops: true},
		{at: at(3), cause: worklet.FlowCauseLimit, stops: true},
		{at: at(6), cause: worklet.FlowCauseLimit, stops: false},
		{at: at(7), cause: worklet.FlowCausePaused, stops: true},
	}
	got := seatStops(marks, floor)
	want := []worklet.SeatStop{
		{Cause: worklet.FlowCausePaused, From: floor, To: at(2)},
		{Cause: worklet.FlowCauseLimit, From: at(3), To: at(6)},
		{Cause: worklet.FlowCausePaused, From: at(7)},
		{Cause: worklet.FlowCauseLimit, From: at(9)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the seat's stops are %+v, want %+v", got, want)
	}
}

// A SEAT'S PAST COVERS EXACTLY THE FLOOR IT WAS READ AT: one reading of the
// fleet's time, at its earliest edge, floors every page and is the coverage
// claimed. So the backfill never claims a stretch below what was read, and
// never begins later than the history does. Here the measure's error is a
// minute, and a release stamped at the floor itself is read.
//
// Mutation: floor at the reading's latest edge, and the coverage begins two
// minutes late and the release at the floor is lost.
func TestASeatsPastCoversExactlyTheFloorItWasReadAt(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, browserWaitCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	truth := time.Now().UTC().Truncate(time.Microsecond)
	const within = time.Minute
	e := &Engine{history: eventfan.Solo("node-a", db.Events(), fleettime.New(
		func() time.Time { return truth },
		func() (time.Duration, time.Duration, bool) { return 0, within, true }))}
	e.epoch.current.Store(c)
	floor := truth.Add(-within - store.EventHistory)
	if err := db.Events().Append(t.Context(), store.EventRecord{
		ID: "released", Type: types.SeatProviderReleased{}.EventType(), Category: "agent",
		Time: floor, Tags: map[string]string{"agent_id": derivedAgentID(c, "dev")},
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatal(err)
	}

	got, err := seatPast{engine: e}.SeatPast(t.Context(), "dev", floor, truth)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Covered.Equal(floor) {
		t.Errorf("covered from %s, want the floor read at the earliest edge, %s", got.Covered, floor)
	}
	if len(got.Stops) != 1 || got.Stops[0].Cause != worklet.FlowCauseLimit ||
		!got.Stops[0].From.Equal(floor) || !got.Stops[0].To.Equal(floor) {
		t.Errorf("stops = %+v, want the release at the floor read, ending a limit there", got.Stops)
	}
}
