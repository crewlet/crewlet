package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A REMOVED SEAT'S BOX USES GO WITH IT, so a handle used again asks the
// default size for its first box; another seat's stay.
//
// Mutation: skip the sweep, or sweep every seat, and this goes red.
func TestARemovedSeatLeavesNoBoxUse(t *testing.T) {
	t.Parallel()
	e, fleet := boxedEngine(t)
	ctx := t.Context()
	for _, seat := range []string{"ceo", "ghost"} {
		if err := fleet.PutSeatBoxUse(ctx, coord.SeatBoxUse{Seat: seatOf(seat),
			Boxes: []coord.BoxUse{{MemoryMiB: 3000, At: time.Now()}}}); err != nil {
			t.Fatalf("PutSeatBoxUse: %v", err)
		}
	}
	origin := coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}
	activated, err := fleet.Activate(ctx, coord.ActivationRequest{RevisionID: "rev-1", Payload: []byte("{}"),
		At: time.Now(), Origin: origin})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	next := companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n")
	next.ActivatedAt = activated.At
	e.clearRemovedBoxUses(ctx, e.clearing(next))
	all, err := fleet.ListSeatBoxUses(ctx)
	if err != nil || len(all) != 1 || all[0].Seat != ceoSeat {
		t.Errorf("after the ghost seat left the box uses are %+v (%v), want ceo's alone", all, err)
	}
}

// WHAT A RUN USED IS KEPT FOR ITS AGENT'S NEXT ONES by the reading that finds it over,
// beside what the runs before it did, in whole millicores and MiB; one nothing was
// read of adds nothing, and one of an agent the company no longer has is nobody's.
//
// Mutation: keep one nothing was read of, and ten short runs in a row leave a next
// one that is judged by nothing; or read the machine and keep none.
func TestWhatARunUsedIsKeptForItsAgent(t *testing.T) {
	t.Parallel()
	e, fleet := boxedEngine(t)
	ctx := t.Context()
	e.epoch.current.Store(companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n"))
	e.keepRunUses(ctx, []machine.RunUse{
		{Agent: "ceo", TurnID: "t1", MostMemory: 3<<30 + 5, Cores: new(0.4567), MostCores: new(3.9999)},
		{Agent: "ghost", TurnID: "t2", MostMemory: 1 << 30},
		{Agent: "ceo", TurnID: "t3"},
	})
	boxes := []machine.CountedBox{{Box: machine.Box{ID: "b1", Agent: "ceo", TurnID: "t4"},
		Use: &procgroup.Use{Memory: 1 << 30}}}
	meter := machine.NewMeter(func() []machine.Dir { return nil },
		func(context.Context) (machine.Counted, error) { return machine.Counted{Boxes: boxes}, nil })
	unread := e.readMachine(ctx, meter, "")
	boxes = []machine.CountedBox{}
	e.readMachine(ctx, meter, unread)
	all, err := fleet.ListSeatBoxUses(ctx)
	if err != nil || len(all) != 1 || all[0].Seat != ceoSeat {
		t.Fatalf("kept %+v (%v), want ceo's alone", all, err)
	}
	for i := range all[0].Boxes {
		if at := all[0].Boxes[i].At; at.IsZero() {
			t.Errorf("a use is kept with no instant: %+v", all[0].Boxes[i])
		}
		all[0].Boxes[i].At = time.Time{}
	}
	want := []coord.BoxUse{{CPUMillicores: 3999, CPUAverageMillicores: 456, MemoryMiB: 3072}, {MemoryMiB: 1024}}
	if !slices.Equal(all[0].Boxes, want) {
		t.Errorf("ceo's runs are kept as %+v, want %+v", all[0].Boxes, want)
	}
}

// THE SEATS ARE SPREAD BY WHAT THEIR RUNS CAME TO, averaged over a day at the least
// and in the units a node says its own room in: two hours of processor time are 88
// thousandths of a processor, and 3 GiB held for an hour 134 MiB. A seat none of whose
// runs a node's own machine carried, and a node with no box of its own, say nothing.
//
// Mutation: hand over a run's peak, its bytes or its seconds, or a seat that used
// nothing, and this goes red.
func TestSeatsAreSpreadByWhatTheirRunsCameTo(t *testing.T) {
	t.Parallel()
	e, fleet := boxedEngine(t)
	ctx := t.Context()
	e.epoch.current.Store(companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n"))
	e.keepRunUses(ctx, []machine.RunUse{{Agent: "ceo", TurnID: "t1", MostMemory: 3 << 30, Cores: new(2.0),
		MostCores: new(4.0), Spent: 2 * time.Hour, Held: 3 * (1 << 30) * 3600}})
	if err := fleet.PutSeatBoxUse(ctx, coord.SeatBoxUse{Seat: seatOf("ghost"),
		Boxes: []coord.BoxUse{{MemoryMiB: 3000, At: time.Now()}}}); err != nil {
		t.Fatalf("PutSeatBoxUse: %v", err)
	}
	loads, err := e.seatLoads(ctx)
	if want := (placement.Load{CPU: 88, Memory: 134}); err != nil || len(loads) != 1 || loads[ceoSeat] != want {
		t.Errorf("the seats' loads are %+v (%v), want ceo's %+v alone", loads, err, want)
	}

	if room := e.seatsRoom(); room != (placement.Load{}) {
		t.Errorf("a node that runs no box says it has room for %+v", room)
	}
	e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: 3<<30 + 5, CPU: 4000}})
	if room, want := e.seatsRoom(), (placement.Load{CPU: 4000, Memory: 3072}); room != want {
		t.Errorf("the node says it has room for %+v, want %+v", room, want)
	}
}
