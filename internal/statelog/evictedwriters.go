package statelog

import (
	"context"
	"time"
)

// evictedWriters says of a record whether everybody refused it, since its writer stood evicted.
//
// SILENCE NEEDS PROOF, AND DOUBT ASKS. Only an eviction that the log shows, and shows to have applied, proves it. These rows'
// own word doesn't: they keep a node's last eviction alone, which may be of another history than the log, and a trim may have
// taken the readmission after it. Nor does an instant: what a node wrote long after its eviction is most likely accepted,
// since an evicted node soon stops writing.
type evictedWriters struct {
	// gates are each node's on the log that are known to have applied, in its order.
	gates map[string][]standingRecord

	// since is since when these rows hold each evicted, and read what the gates on the log make of that for them.
	since map[string]time.Time
	read  map[string][]standingRecord

	// stands is up to where these rows have read. What they lack below it is asked about by itself ([Regained]).
	stands uint64
}

// evictedWritersOf reads it, where own is the reanchors that these rows stand after.
func evictedWritersOf(ctx context.Context, d Domain, spec StreamSpec, log StandingLog, in ReanchorInputs,
	own reanchorRows) (evictedWriters, error) {

	w := evictedWriters{gates: map[string][]standingRecord{}, since: in.evictedSince(), stands: in.Position}
	g, gated := gateReaderOf(d, spec, log)
	if !gated {
		return w, nil
	}
	f, err := g.fold(ctx, nil)
	if err != nil {
		return w, err
	}
	w.gates, w.read = f.appliedByNode(), f.readBy(w.since, in.Generation, own)
	return w, nil
}

// readBy is each node's gates on the log that rows apply which stand in generation gen, after the reanchors own, and hold
// those of since evicted: none of a later generation, nor of one that a reanchor of theirs made void. THEY MAY JUDGE A GATE
// OTHERWISE THAN THE LOG DOES: one written by a node that they hold evicted does nothing to them.
func (f foldedGates) readBy(since map[string]time.Time, gen uint32, own reanchorRows) map[string][]standingRecord {
	out, read := map[string]bool{}, map[string][]standingRecord{}
	for node := range since {
		out[node] = true
	}
	for _, e := range f.events {
		if _, void := own.voids(e.gen, e.seq, true); e.opens || out[e.writer] || e.gen > gen || void {
			continue
		}
		out[e.node], read[e.node] = e.evicts, append(read[e.node], e.standingRecord)
	}
	return read
}

// appliedByNode is each node's gates on the log that are known to have applied, in its order.
func (f foldedGates) appliedByNode() map[string][]standingRecord {
	gates := map[string][]standingRecord{}
	for _, e := range f.events {
		if !e.opens && f.applied[e.seq] && !f.void[e.gen] {
			gates[e.node] = append(gates[e.node], e.standingRecord)
		}
	}
	return gates
}

// evictedSince is since when these rows hold each node evicted, without this one where a reanchor took it back.
func (in ReanchorInputs) evictedSince() map[string]time.Time {
	since := map[string]time.Time{}
	for _, row := range in.Reanchors.evicted {
		if !row.Back {
			since[row.NodeID] = row.At
		}
	}
	return since
}

// below is the last of gates below seq.
func below(gates []standingRecord, seq uint64) (last standingRecord, found bool) {
	for _, gate := range gates {
		if gate.seq < seq {
			last, found = gate, true
		}
	}
	return last, found
}

// refused is whether everybody refused the record env at seq. IN ITS EVICTION'S OWN GENERATION ALONE: a node that writes in a
// later one stands where that eviction was left out, and what it wrote in an earlier one counts for whoever goes past the
// eviction's.
func (w evictedWriters) refused(env Envelope, seq uint64) bool {
	gate, found := below(w.gates[env.Writer], seq)
	return found && gate.evicts && env.Gen == gate.gen
}

// drops is whether these rows, which haven't read up to the record, hold its writer evicted, and read no readmission of it
// below the record: whoever goes on from them drops it, though it may have been accepted ([evictedWriters.refused] is asked first).
func (w evictedWriters) drops(env Envelope, seq uint64) bool {
	_, evicted := w.since[env.Writer]
	gate, decided := below(w.read[env.Writer], seq)
	return seq > w.stands && evicted && (!decided || gate.evicts)
}
