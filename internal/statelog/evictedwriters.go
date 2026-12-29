package statelog

import (
	"context"
	"time"
)

// evictedWriters says of a record whether its writer had been evicted when it wrote it, and so whether anybody ever accepted
// it: by that writer's eviction or readmission next below it on the log, else by these rows' word on that writer.
//
// THE ROWS KEEP A NODE'S LAST EVICTION ALONE. So of one that was evicted, readmitted and evicted again nobody can tell what
// it wrote while it was out the first time, nor of any after a clock that went back. Those count as accepted.
type evictedWriters struct {
	// gates are each node's on the log, in its order, and since when these rows hold it evicted.
	gates map[string][]standingRecord
	since map[string]time.Time
}

func evictedWritersOf(ctx context.Context, d Domain, spec StreamSpec, log StandingLog, in ReanchorInputs) (
	evictedWriters, error) {

	w := evictedWriters{gates: map[string][]standingRecord{}, since: map[string]time.Time{}}
	g, gated := gateReaderOf(d, spec, log)
	if !gated {
		return w, nil
	}
	for _, row := range in.Reanchors.evicted {
		if !row.Back {
			w.since[row.NodeID] = row.At
		}
	}
	err := g.each(ctx, g.probe.EvictionSubject("").Kind, func(seq uint64) error {
		gate, _, held, err := g.at(ctx, seq)
		if held {
			w.gates[gate.node] = append(w.gates[gate.node], gate)
		}
		return err
	})
	return w, err
}

// below is the last word on node that the log holds below seq.
func (w evictedWriters) below(node string, seq uint64) (last standingRecord, found bool) {
	for _, gate := range w.gates[node] {
		if gate.seq < seq {
			last, found = gate, true
		}
	}
	return last, found
}

// refused is whether everybody refused the record env at seq. A node that writes in a generation past its eviction's stands
// in one that left that eviction out, so there it counts.
func (w evictedWriters) refused(env Envelope, seq uint64, storedAt time.Time) bool {
	if gate, found := w.below(env.Writer, seq); found {
		return gate.evicts && env.Gen <= gate.gen
	}
	at, evicted := w.since[env.Writer]
	return evicted && !storedAt.Before(at)
}

// before is whether these rows hold its writer evicted since, and the log says nothing of that writer up to seq: whoever
// goes on from these rows drops it, though it was accepted. Only a restore brings that about.
func (w evictedWriters) before(env Envelope, seq uint64, storedAt time.Time) bool {
	at, evicted := w.since[env.Writer]
	_, decided := w.below(env.Writer, seq)
	return evicted && !decided && storedAt.Before(at)
}
