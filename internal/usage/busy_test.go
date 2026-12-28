package usage_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// A SEAT'S DAY KEEPS ITS EXACT BUSY TIME: applied, the sum of its turns'
// durations is on its head row and the seat-days read answers it to the
// millisecond; the fleet's join keeps the larger of two values of the day; a
// day whose record did not carry it reads as unmeasured, never as idle.
// Mutation: leave busy_ms out of the upsert, or read a missing value as zero
// measured, and a check fails.
func TestASeatsDayKeepsItsExactBusyTime(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	const day = "2026-09-23"
	read := func() usage.SeatDay {
		t.Helper()
		days, err := usage.SeatDays(t.Context(), db.Replicated(), usage.SpendQuery{From: day, To: day})
		if err != nil || len(days) != 1 {
			t.Fatalf("read the seat days: %+v, %v", days, err)
		}
		return days[0]
	}
	unmeasured := seatRecord("node-a", day, "seat-1", "m")
	if err := applyRecord(t.Context(), db, recordAt(t, unmeasured, 1)); err != nil {
		t.Fatalf("apply the unmeasured day: %v", err)
	}
	if got := read(); got.BusyMeasured || got.Busy != 0 {
		t.Errorf("a day whose record carried no busy time reads %s measured %v, want unmeasured", got.Busy, got.BusyMeasured)
	}
	busy := int64(5_400_123)
	measured := seatRecord("node-a", day, "seat-1", "m")
	measured.Turns.BusyMS = &busy
	if err := applyRecord(t.Context(), db, recordAt(t, measured, 2)); err != nil {
		t.Fatalf("apply the measured day: %v", err)
	}
	if got := read(); !got.BusyMeasured || got.Busy != 5_400_123*time.Millisecond {
		t.Errorf("the measured day reads %s measured %v, want 1h30m0.123s", got.Busy, got.BusyMeasured)
	}
	applied, held, err := usage.Applied(t.Context(), db.Replicated(), measured.Subject)
	if err != nil || !held || applied.Turns == nil || applied.Turns.BusyMS == nil || *applied.Turns.BusyMS != busy {
		t.Fatalf("the applied day holds %+v (%v, %v), want its busy time", applied.Turns, held, err)
	}
}

// A SEAT'S RECORD CARRIES THE BUSY TIME ITS DAY COUNTED, to the millisecond,
// whether its turns ended that day or not, and a day neither busy nor with a
// turn carries none, staying the format every build reads. Mutation: sum the
// ended turns' durations instead, and seat-1's figure is theirs.
func TestASeatsRecordCarriesTheBusyTimeItsDayCounted(t *testing.T) {
	t.Parallel()
	into := openStore(t)
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(nil, nil),
		Store: oneSeatDay{}, Log: &loopback{t: t, into: into, node: "node-a"}, Estate: into.Replicated(),
		NodeID: "node-a", Caught: caught, Generations: unseen,
		Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory, Records: intact("node-a"),
	})
	if err != nil {
		t.Fatal(err)
	}
	busy := 90*time.Minute + 41*time.Second + 7*time.Millisecond
	recs, err := p.Records("node-a", "2026-09-23", store.UsageDay{Seats: []store.UsageSeat{
		{AgentID: "seat-1", Turns: store.UsageTurns{Count: 1, Durations: []time.Duration{time.Minute}, Busy: busy}},
		{AgentID: "seat-2", Turns: store.UsageTurns{Busy: 333 * time.Millisecond}},
		{AgentID: "seat-3"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 || recs[0].Turns.BusyMS == nil || *recs[0].Turns.BusyMS != busy.Milliseconds() ||
		recs[1].Turns.BusyMS == nil || *recs[1].Turns.BusyMS != 333 || recs[2].Turns.BusyMS != nil {
		t.Fatalf("the records carry %v, %v and %v, want seat-1's %d ms, seat-2's 333 and none for seat-3",
			recs[0].Turns.BusyMS, recs[1].Turns.BusyMS, recs[2].Turns.BusyMS, busy.Milliseconds())
	}
}
