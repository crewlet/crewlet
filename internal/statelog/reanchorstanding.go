package statelog

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/words"
)

// reanchorStanding refuses a reanchor by a node that is evicted, and answers the evictions
// its generation record carries onto a log built again ([DecidedGates.Evicted]).
//
// FENCE 0's QUESTION, since that record is an append: every applier drops an evicted node's,
// so the reanchor would leave a node whose every write applies nowhere. ASKED OF THE LOG AS
// WELL AS OF THE ROWS: an eviction written after these rows stopped is only there. Judged as
// the log stands, and again as it will be read once this node's record is on it, which makes
// some gates void.
func reanchorStanding(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	guard ReanchorGuard) ([]CarriedEviction, error) {

	g, gated := gateReaderOf(d.Domain, spec, standing{VerifiedReader: d.Stream, StandingReads: d.Stream})
	if !gated || plan.Case == ReanchorRestored {
		return nil, d.rowsStand(ctx)
	}
	if plan.Case != ReanchorRecreated {
		if err := d.rowsStand(ctx); err != nil {
			return nil, err
		}
		return nil, d.standsPast(ctx, g, plan, "")
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return nil, unreadStanding(err, d, spec.Name)
	}
	carried := gates.carried()
	if !gates.alone() {
		if err = d.rowsStand(ctx); err != nil {
			return nil, err
		}
		rows, readErr := d.evictions(ctx)
		if readErr != nil {
			return nil, readErr
		}
		for _, row := range rows {
			if _, said := gates.standing[g.subject(row.NodeID)]; !said && !row.Back {
				carried = append(carried, CarriedEviction{Node: row.NodeID, By: row.By, At: row.At})
			}
		}
		sortCarried(carried)
	}
	// FORCED OVER A LOG NOBODY CAN PUT IN ORDER, only what its record leaves counts: no node
	// at the new generation is left to readmit this one.
	if self := gates.standing[g.subject(d.NodeID)]; self.evicts && (!guard.Force || !in.goesOn() || !in.Trimmed) {
		return nil, evictedOnLog(d.NodeID, spec.Name, self, "")
	}
	events := gates.events
	if !opens(events, plan.Generation, d.NodeID) {
		events = append(events[:len(events):len(events)], gateEvent{opens: true,
			standingRecord: standingRecord{seq: in.LastSeq + 1, gen: plan.Generation, writer: d.NodeID},
			decided:        Decided{From: in.Through, Gates: DecidedGates{Above: plan.From, Evicted: carried}}})
	}
	after := gates.replay(events, false)
	self, out := after.dropped[plan.Generation]
	if !out {
		self = after.standing[g.subject(d.NodeID)]
	}
	if self.evicts {
		return nil, evictedOnLog(d.NodeID, spec.Name, self, "")
	}
	return carried, nil
}

// stillStands refuses to go on where this node was evicted while it re-anchored: its record
// opened at sequence opened then applies nowhere, or everything it writes after it.
func stillStands(ctx context.Context, d ReanchorDeps, spec StreamSpec, plan ReanchorPlan, opened uint64) error {
	g, gated := gateReaderOf(d.Domain, spec, standing{VerifiedReader: d.Stream, StandingReads: d.Stream})
	if !gated || plan.Case == ReanchorRestored {
		return nil
	}
	open := fmt.Sprintf(" This node's generation %d is open at sequence %d, and nothing else is committed.",
		plan.Generation, opened)
	if plan.Case != ReanchorRecreated {
		return d.standsPast(ctx, g, plan, open)
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return stoppedReanchor(err, "%s's generation %d is open at sequence %d, and whether this node was "+
			"evicted meanwhile couldn't be read. Nothing else is committed; re-run the reanchor",
			d.Domain.Name(), plan.Generation, opened)
	}
	if self := gates.standing[g.subject(d.NodeID)]; self.evicts {
		return evictedOnLog(d.NodeID, spec.Name, self, open)
	}
	if _, out := gates.dropped[plan.Generation]; out {
		return refuseReanchor("this node was evicted from %s when its record opened generation %d at sequence %d, "+
			"so every node drops that record, and readmitted since. Nothing else is committed; re-run the reanchor, "+
			"which opens the next one", spec.Name, plan.Generation, opened)
	}
	return nil
}

// opens is whether node's record opening gen is among events.
func opens(events []gateEvent, gen uint32, node string) bool {
	for _, e := range events {
		if e.opens && e.gen == gen && e.writer == node {
			return true
		}
	}
	return false
}

// rowsStand refuses a node its own rows hold evicted.
func (d ReanchorDeps) rowsStand(ctx context.Context) error {
	if d.Evicted == nil {
		return nil
	}
	evicted, err := d.Evicted(ctx)
	if refusal := evictionRefusal(ctx, evicted, err); refusal != nil {
		return fmt.Errorf("%w: %s: %w", ErrReanchorRefused, d.Domain.Name(), refusal)
	}
	return nil
}

// evictions is what the rows hold of a gated domain's.
func (d ReanchorDeps) evictions(ctx context.Context) ([]EvictionRow, error) {
	if d.Evictions == nil {
		return nil, fmt.Errorf("statelog: a reanchor of %s has no reader of the evictions its rows hold, "+
			"and the log would lose them", d.Domain.Name())
	}
	rows, err := d.Evictions(ctx)
	if err != nil {
		return nil, fmt.Errorf("statelog: read the evictions %s's rows hold: %w", d.Domain.Name(), err)
	}
	return rows, nil
}

// readable refuses to publish a generation record that a node the log counts can't read: every
// node of an older build stops at it until it's upgraded. [ReanchorGuard.Force] accepts that.
func (d ReanchorDeps) readable(ctx context.Context, record []byte, guard ReanchorGuard) error {
	env, err := d.Domain.Envelope(record)
	if err != nil {
		return fmt.Errorf("statelog: decode %s's own generation record: %w", d.Domain.Name(), err)
	}
	if len(env.Needs) == 0 || guard.Force {
		return nil
	}
	if d.Readers == nil {
		return fmt.Errorf("statelog: a reanchor of %s writes a record that needs %s, and has no reader of who "+
			"reads that", d.Domain.Name(), words.And(env.Needs))
	}
	readers, err := d.Readers(ctx)
	if err != nil {
		return stoppedReanchor(err, "whether every other node can read this reanchor's record couldn't be read, "+
			"and one that can't stops there. Nothing was committed. Re-run in a minute, or with the force flag")
	}
	const then = "Then re-run. The force flag goes on without waiting for it"
	if node, lacks, short := readers.Short(env.Needs...); short {
		return refuseReanchor("%s runs an older build, which can't read this reanchor's record (%s) and would stop "+
			"there. Upgrade it first, or evict it if it's gone for good. "+then, node, words.And(lacks))
	}
	if node, unsaid := readers.Unsaid(); unsaid {
		return refuseReanchor("%s hasn't said whether its build can read this reanchor's record, and one that can't "+
			"would stop there. Start it on this node's build, or evict it if it's gone for good. "+then, node)
	}
	return nil
}

// standsPast refuses a reanchor whose checkpoint stays where the rows are, over a gate past
// it that evicts this node once it is applied. open is what a refusal past the append adds.
func (d ReanchorDeps) standsPast(ctx context.Context, g gateReader, plan ReanchorPlan, open string) error {
	rows, err := d.evictions(ctx)
	if err != nil {
		return err
	}
	view := newGateView()
	for _, row := range rows {
		if !row.Back {
			view.standing[g.subject(row.NodeID)] = standingRecord{node: row.NodeID, by: row.By, at: row.At,
				evicts: true}
		}
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return unreadStanding(err, d, g.stream)
	}
	for _, e := range gates.events {
		if e.seq > plan.Cursor && (e.gen <= plan.From || e.gen >= plan.Generation) {
			g.apply(&view, e, true)
		}
	}
	if self := view.standing[g.subject(d.NodeID)]; self.evicts {
		return evictedOnLog(d.NodeID, g.stream, self, open)
	}
	return nil
}

func unreadStanding(err error, d ReanchorDeps, stream string) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return stoppedReanchor(err, "whether %s evicts this node couldn't be read, and every node would drop what "+
		"it writes. Nothing was committed (%s); re-run the reanchor", stream, d.Domain.Name())
}

// evictedOnLog is the refusal of a reanchor by node, which self evicts on stream. open is
// what it says besides once the record is on the log.
func evictedOnLog(node, stream string, self standingRecord, open string) error {
	said := self.saidOf(stream)
	return &Telling{Say: fmt.Sprintf("%s, so every node would drop what this one writes there.%s Readmit it first, "+
		"on a node that isn't evicted there (`crewlet retention readmit %s -confirm %s`), and re-run", said, open,
		node, node), Err: fmt.Errorf("%w: %w", ErrReanchorRefused, &Unavailable{Reason: ReasonEvicted, Detail: said})}
}
