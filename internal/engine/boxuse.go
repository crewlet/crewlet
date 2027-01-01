package engine

import (
	"cmp"
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// WHAT A SEAT'S LAST BOXES USED IS KEPT for its next ones (ADR-0194), per seat in
// the coordination store, so every node knows it: a kubernetes box asks for it, a
// node's own next run is judged by it, and the seats are spread over the nodes by
// what it comes to on average. A removed seat's record goes with it, so a handle used
// again starts at the default size.

// kubeUses is where the kubernetes backend keeps what each seat's boxes used:
// the fleet's store, nil on a node with none (which runs no box).
func (e *Engine) kubeUses() sandbox.KubeUses {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return e.backends.Fleet
}

// keepRunUses keeps, for its seat's next runs, what each run used whose box on this
// node's machine a reading found it over in. One nothing was read of adds nothing,
// and a run of a seat the company no longer has is nobody's.
//
// A STORE THAT DOES NOT ANSWER costs these runs their record, and the reading after
// this one no more than an interval's wait.
func (e *Engine) keepRunUses(ctx context.Context, over []machine.RunUse) {
	uses, seats := e.kubeUses(), cmp.Or(e.Company(), &Company{}).Org
	if uses == nil || seats == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, coord.ReconcileInterval)
	defer cancel()
	for _, run := range over {
		seat, is := seats.AgentIDFor(seats.AgentSeatByHandle(run.Agent))
		used := boxUseOf(run)
		if !is || used == (coord.BoxUse{}) {
			continue
		}
		if err := sandbox.KeepSeatUse(ctx, uses, seat, used, spentBy(run)); err != nil {
			log.WarnContext(ctx, "run_use_unkept", "agent", run.Agent, "turn_id", run.TurnID, "error", err.Error(),
				"detail", "what the agent's next runs may need is judged by its runs before this one")
		}
	}
}

// boxUseOf is run in the whole millicores and MiB a seat's record keeps, rounded
// down as a kubernetes box's are.
func boxUseOf(run machine.RunUse) coord.BoxUse {
	used := coord.BoxUse{MemoryMiB: run.MostMemory >> 20}
	if run.MostCores != nil {
		used.CPUMillicores = int64(*run.MostCores * 1000)
	}
	if run.Cores != nil {
		used.CPUAverageMillicores = int64(*run.Cores * 1000)
	}
	return used
}

// spentBy is what run took of the machine in all.
func spentBy(run machine.RunUse) sandbox.RunSpent {
	return sandbox.RunSpent{CPUSeconds: run.Spent.Seconds(), MemoryMiBSeconds: run.Held / (1 << 20)}
}

// seatLoads is how much of a machine each seat's runs keep busy on average, by the
// seat's id: what the seats are spread over the nodes by ([seat.Config].Loads). A seat
// it says nothing of has had no run on a node's own machine.
func (e *Engine) seatLoads(ctx context.Context) (map[uuid.UUID]placement.Load, error) {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil, nil
	}
	all, err := e.backends.Fleet.ListSeatBoxUses(ctx)
	if err != nil {
		return nil, err
	}
	loads, now := make(map[uuid.UUID]placement.Load, len(all)), time.Now()
	for _, u := range all {
		if cpu, memory := sandbox.SeatLoad(u.Runs, now); cpu > 0 || memory > 0 {
			loads[u.Seat] = placement.Load{CPU: cpu, Memory: memory}
		}
	}
	return loads, nil
}

// seatsRoom is the room this node has for its seats' runs, as its presence says it
// ([seat.Config].Room); none where it runs no box on its own machine.
func (e *Engine) seatsRoom() placement.Load {
	kept := e.boxMemory.Load()
	if kept == nil {
		return placement.Load{}
	}
	return placement.Load{CPU: kept.room.CPU, Memory: kept.room.Memory >> 20}
}

// clearRemovedBoxUses drops the box uses of every seat next no longer has;
// only the fleet's company clears.
func (e *Engine) clearRemovedBoxUses(ctx context.Context, pass *clearing) {
	next := pass.next
	if next == nil || next.Org == nil || e.backends == nil || e.backends.Fleet == nil {
		return
	}
	if !pass.current(ctx) {
		return
	}
	all, err := e.backends.Fleet.ListSeatBoxUses(ctx)
	if pass.unanswered(err) {
		return
	}
	if err != nil {
		log.WarnContext(ctx, "box_uses_not_swept", "error", err.Error(),
			"detail", "a removed seat's box uses are dropped by the next apply")
		return
	}
	for _, u := range all {
		if next.Org.AgentSeatByID(u.Seat) != nil {
			continue
		}
		if err := e.backends.Fleet.DeleteSeatBoxUse(ctx, u.Seat); pass.unanswered(err) {
			return
		} else if err != nil {
			log.WarnContext(ctx, "box_use_not_dropped", "seat", u.Seat.String(), "error", err.Error())
		}
	}
}
