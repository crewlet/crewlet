package engine

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RUN THAT CAN'T BE CLOSED IS READ FROM THE STATUS RECORD OF THE NODE HOLDING ITS SEAT, whichever
// node reads: the alarm sums the fleet's and names the one failing longest, and the seats' live state
// is given each run. A live node whose record is not counted keeps its last word in the alarm and has
// none in the live state.
//
// Mutations: read this node's own memory alone; keep an uncounted record's runs in the live state;
// name the newest.
func TestARunThatCannotBeClosedIsReadFromItsHoldersStatusRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	backend, fleet := coordtest.NewFaulty(coordmem.New()), coordmem.NewFleet()
	say := func(node string, stuck *coord.EndingsStuck) *coord.Lease {
		t.Helper()
		lease, _, err := backend.TryAcquire(ctx, coord.NodeResource(node), coord.AcquireOptions{
			Owner: node + ":1", TTL: time.Hour, Preferred: node, Ungated: true,
			Meta: map[string]any{"roles": []string{"seats"}},
		})
		if err != nil || lease == nil {
			t.Fatalf("%s's presence: %v", node, err)
		}
		if err := coordtest.PutNodeStatus(ctx, fleet, coord.NodeStatusRecord{Node: node, Epoch: lease.Epoch, At: now,
			Endings: stuck}); err != nil {
			t.Fatalf("%s's record: %v", node, err)
		}
		return lease
	}
	say("core-1", nil)
	sat1 := say("sat-1", &coord.EndingsStuck{Runs: 2, Turns: []string{"t-1", "t-2"}, Seat: "swe",
		Since: now.Add(-40 * time.Minute), Error: "no answer"})
	say("sat-2", &coord.EndingsStuck{Runs: 1, Turns: []string{"t-3"}, Seat: "ops",
		Since: now.Add(-12 * time.Minute), Error: "refused"})
	e := &Engine{backends: &Backends{Coord: backend, Fleet: fleet}, testNode: "core-1"}
	check := func(step string, turns ...string) {
		t.Helper()
		var got statelog.Reading
		e.executorReading(ctx, now, &got)
		want := statelog.Reading{ExecutorEndingsStuck: 3, ExecutorEndingStuckSeat: "swe",
			ExecutorEndingStuckNode: "sat-1", ExecutorEndingStuckFor: 40 * time.Minute,
			ExecutorEndingStuckError: "no answer"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the alarm reads %+v, want %+v", step, got, want)
		}
		stuck, err := e.EndingsStuck(ctx)
		if named := slices.Sorted(maps.Keys(stuck)); err != nil || !slices.Equal(named, turns) {
			t.Errorf("%s: the live state is given %v (%v), want %v", step, named, err, turns)
		}
	}
	check("two satellites' runs", "t-1", "t-2", "t-3")
	if err := fleet.DeleteNodeStatus(ctx, "sat-1", sat1.Epoch); err != nil {
		t.Fatalf("remove sat-1's record: %v", err)
	}
	check("a satellite whose record is not counted", "t-3")
	backend.Break(nil)
	if _, err := e.EndingsStuck(ctx); err == nil {
		t.Error("a listing that failed reads as no run stuck")
	}
}

// EVERY SEAT A NODE CAN HOLD IS COVERED BEFORE ONE SEAT'S OTHER RUNS, at the record's bound: a store
// that doesn't answer keeps the endings of them all, and a seat left out would read as at work.
//
// Mutation: name the runs in their own order, and a seat past the bound is missing.
func TestTheStuckEndingsNameEverySeatFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	since := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	var stuck []sandbox.EndingStuck
	first := map[string]bool{}
	for i := range coord.MaxEndingsStuck {
		for run := range 2 {
			turn := uuid.NewString()
			first[turn] = run == 0
			stuck = append(stuck, sandbox.EndingStuck{TurnID: turn, Seat: fmt.Sprintf("seat-%d", i),
				Since: since, Error: "no answer"})
		}
	}
	fleet := coordmem.NewFleet()
	if err := coordtest.PutNodeStatus(ctx, fleet, coord.NodeStatusRecord{Node: "n1", Epoch: 1, At: since,
		Endings: endingsSaid(stuck)}); err != nil {
		t.Fatal(err)
	}
	records, err := fleet.NodeStatusRecords(ctx, coord.NodeStatusRead{Endings: true})
	if err != nil || len(records) != 1 || records[0].Endings == nil {
		t.Fatalf("read back %+v (%v)", records, err)
	}
	got := records[0].Endings
	if got.Runs != len(stuck) || len(got.Turns) != coord.MaxEndingsStuck {
		t.Fatalf("the record counts %d runs and names %d, want %d and %d", got.Runs, len(got.Turns),
			len(stuck), coord.MaxEndingsStuck)
	}
	for _, turn := range got.Turns {
		if !first[turn] {
			t.Fatalf("the record names a seat's second run %s, and so leaves a seat out", turn)
		}
	}
}
