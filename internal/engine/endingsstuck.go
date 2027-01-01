package engine

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE RUNS WHOSE ENDING CAN'T BE FINISHED, ACROSS THE FLEET. The node holding the
// seat judges it ([sandbox.Coordinator.EndingsStuck]) and says so in its status
// record ([coord.NodeStatusRecord.Endings]). Two read it there, this node's own
// from its memory: the executor_ending_waits alarm, on every data node, and every
// node's live state of the seats ([Engine.EndingsStuck]).

// endingsByNode is what each node of records says of them, this node from its memory.
func (e *Engine) endingsByNode(records map[string]coord.NodeStatusRecord) map[string]*coord.EndingsStuck {
	said := make(map[string]*coord.EndingsStuck, len(records)+1)
	for node, r := range records {
		said[node] = r.Endings
	}
	said[e.selfNode()] = e.endingsStuck()
	return said
}

// endingsReading fills the alarm reading's half: how many runs, and the one failing
// longest, by its seat, the node holding it, for how long as of now, and why.
func endingsReading(said map[string]*coord.EndingsStuck, now time.Time, out *statelog.Reading) {
	var oldest *coord.EndingsStuck
	for _, node := range slices.Sorted(maps.Keys(said)) {
		s := said[node]
		if s == nil {
			continue
		}
		out.ExecutorEndingsStuck += s.Runs
		if oldest == nil || s.Since.Before(oldest.Since) {
			oldest, out.ExecutorEndingStuckNode = s, node
		}
	}
	if oldest == nil {
		return
	}
	out.ExecutorEndingStuckSeat = oldest.Seat
	out.ExecutorEndingStuckFor = max(now.Sub(oldest.Since), 0)
	out.ExecutorEndingStuckError = oldest.Error
}

// EndingsStuck is the turns of the runs whose ending can't be finished, across the
// fleet, for the live state of the seats. A LIVE NODE WHOSE RECORD IS NOT COUNTED
// SAYS NOTHING HERE, unlike in the alarm: a seat is called stopped only on its
// holder's word of now.
func (e *Engine) EndingsStuck(ctx context.Context) (map[string]bool, error) {
	_, records, err := e.liveStatuses(ctx, coord.NodeStatusRead{Endings: true})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, s := range e.endingsByNode(records) {
		if s == nil {
			continue
		}
		for _, turn := range s.Turns {
			out[turn] = true
		}
	}
	return out, nil
}

// endingStuckOf reports whether a run of the seat can't be closed, so that its inbox is
// held. Its runs are listed only where some node says any.
func (e *Engine) endingStuckOf(ctx context.Context, seat uuid.UUID) (bool, error) {
	stuck, err := e.EndingsStuck(ctx)
	if err != nil || len(stuck) == 0 {
		return false, err
	}
	runs, err := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime).ListActiveForSeatID(ctx, seat)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return stuck[run.TurnID]
	}), nil
}

// endingsStuck is what this node says of the runs of its seats, read from the
// published runtime each time as [Engine.resumesBlocked] is; nil for none.
func (e *Engine) endingsStuck() *coord.EndingsStuck {
	rt := e.sandbox.Load()
	if rt == nil || rt.coordinator == nil {
		return nil
	}
	return endingsSaid(rt.coordinator.EndingsStuck())
}

// endingsSaid is stuck, the longest first, as the record carries it: ONE TURN OF EVERY
// SEAT FIRST, so that its bound covers seats before it covers one seat's other runs.
func endingsSaid(stuck []sandbox.EndingStuck) *coord.EndingsStuck {
	if len(stuck) == 0 {
		return nil
	}
	oldest := stuck[0]
	out := &coord.EndingsStuck{Runs: len(stuck), Seat: oldest.Seat, Since: oldest.Since,
		Error: redact.Secrets(oldest.Error)}
	var others []string
	seats := map[string]bool{}
	for _, s := range stuck {
		if seats[s.Seat] {
			others = append(others, s.TurnID)
			continue
		}
		seats[s.Seat] = true
		out.Turns = append(out.Turns, s.TurnID)
	}
	out.Turns = append(out.Turns, others...)
	return out
}
