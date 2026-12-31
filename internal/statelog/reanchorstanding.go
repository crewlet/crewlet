package statelog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// reanchorStanding refuses a reanchor by a node that is evicted, and answers what its
// generation record says of who is ([DecidedGates]).
//
// FENCE 0's QUESTION, since that record is an append: every applier drops an evicted node's,
// so the reanchor would leave a node whose every write applies nowhere. ASKED OF THE LOG AS
// WELL AS OF THE ROWS: an eviction written after these rows stopped is only there. Judged as
// the log will be read once this node's record is on it, which makes some gates void, and on
// a log built again as it stands too.
//
// stays is who of those it goes past as counted is evicted once it is done. reopen is whether an earlier attempt's record stands under the plan's number and this node was
// evicted since, on a log over which this run says that it counts.
func reanchorStanding(ctx context.Context, d ReanchorDeps, spec StreamSpec, in ReanchorInputs, plan ReanchorPlan,
	guard ReanchorGuard) (says DecidedGates, stays []EvictedThere, reopen bool, err error) {

	g, gated := d.gates(spec)
	if !gated {
		return says, nil, false, d.rowsStand(ctx, aloneThere(in.FirstSeq, false, true))
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return says, nil, false, unreadStanding(err, d, spec.Name)
	}
	if plan.Case == ReanchorRecreated || plan.Opens {
		// FORCED OVER A LOG NOBODY CAN PUT IN ORDER, only what its record leaves counts: no
		// node at the new generation is left to readmit this one.
		self, past := gates.standing[g.subject(d.NodeID)], in.forcedPast(plan.Case, plan.Opens, gates.whole)
		if self.evicts && (!guard.Force || !past) {
			return says, nil, false, evictedOnLog(d.NodeID, spec.Name, self, "", aloneThere(gates.first, past, in.handsOn(plan.Case)))
		}
		if !gates.whole && !guard.Force {
			_, evicts := gates.unplaced[d.NodeID]
			return says, nil, false, in.lostBeginning(d.NodeID, evicts)
		}
		if plan.Opens {
			says = in.Followed.gatesOf(gates)
		} else {
			says.Evicted, err = d.carries(ctx, gates)
		}
		says.Back = !gates.whole
	} else {
		says, err = d.stood(ctx, gates, in, plan)
		// ALONE PAST A LOG NOBODY CAN PUT IN ORDER, as on one built again: a restore can take
		// the record by which this node counted, and leave the eviction it answered.
		says.Back = guard.Force && in.forcedPast(plan.Case, plan.Opens, gates.whole)
	}
	if err != nil {
		return says, nil, false, err
	}
	if says.Back {
		says.Evicted = slices.DeleteFunc(says.Evicted, func(c CarriedEviction) bool { return c.Node == d.NodeID })
	}
	events, back := gates.events, says.Back
	own, held := opens(events, plan.Generation, d.NodeID)
	if held {
		says.Back = own.decided.Gates.Back
	} else {
		events = append(events[:len(events):len(events)], opening(d.NodeID, in, plan, says))
	}
	after := gates.replay(events, false)
	stays = after.keepOut(g, plan.GivenUp)
	self, out := after.dropped[plan.Generation]
	if !out {
		self = after.standing[g.subject(d.NodeID)]
	}
	// UNTOLD, an eviction the trimmed log can't place, is for a trim that lands between the two reads: normally
	// the rule for a generation nobody finished ([Followed]) has opened the next number by then.
	if _, untold := after.unplaced[d.NodeID]; held && back && (self.evicts || untold) {
		return says, nil, true, nil // evicted since that record, which these rows would apply after it
	}
	if !self.evicts {
		return says, stays, false, nil
	}
	alone := aloneThere(gates.first, !guard.Force && in.forcedPast(plan.Case, plan.Opens, gates.whole), in.handsOn(plan.Case))
	if self.listed && self.writer == d.NodeID {
		// ITS OWN ROWS SAY SO, and name who did it.
		if err = d.rowsStand(ctx, alone); err != nil {
			return says, nil, false, err
		}
	}
	return says, nil, false, evictedOnLog(d.NodeID, spec.Name, self, "", alone)
}

// forcedPast is whether [ReanchorGuard.Force] takes this node past its own eviction in the case which, which opens a generation over
// the followed one or not: only where the log lost its beginning (whole is that it didn't), so that nobody can place who wrote that.
// EVERY SENTENCE THAT NAMES THE FLAG FOR IT ASKS THIS, or it sends an operator to what is refused.
func (in ReanchorInputs) forcedPast(which ReanchorCase, opens, whole bool) bool {
	if which == ReanchorRecreated || opens {
		return in.goesOn() && in.Trimmed
	}
	return in.goesOn() && !whole && (in.offLog() || which == ReanchorPassed)
}

// handsOn is whether a new node may take a snapshot of these rows in the case which: they go on from the log as it is, and ask
// nothing. Any other node offers none ([SkipReason]).
func (in ReanchorInputs) handsOn(which ReanchorCase) bool {
	return which != ReanchorRecreated && !in.offLog() && !in.below() && !in.lostRead()
}

// takesOver is how a new node comes to readmit one on a log that lost its beginning, and rowsEnd what is left where none can.
const (
	takesOver = "start a data node under another id with an empty database for it, once that has taken this node's snapshot: it can't " +
		"follow a log without its beginning. If it takes none, this node's rows can't go on, so keep a copy of its database"
	rowsEnd = "Its rows can't go on otherwise, so keep a copy of its database"
)

// aloneThere is what is left to do about this node's eviction where no node that counts is left to readmit it, on a log that begins
// at first: the force flag where that takes it past, and else a new node, WHICH CAN'T FOLLOW A LOG WITHOUT ITS BEGINNING, so that it
// needs a snapshot of these rows, where they give one (hands).
func aloneThere(first uint64, forced, hands bool) string {
	switch {
	case forced:
		return "If no node that counts is left to do that, re-run with the force flag"
	case first <= 1:
		return "If there's none, start a data node under another id with an empty database and do it there. What " +
			"only this node's rows hold is lost if that one has to re-anchor the log first"
	}
	if hands {
		return "If there's none, " + takesOver
	}
	return rowsEnd
}

// keepOut is which of peers an eviction in v keeps out. NOBODY EVICTED THEM FOR THIS REANCHOR, which passes them by a flag:
// a restore can take the readmission and leave the eviction it answered, for rows that read the log from there. THE ROWS
// TAKE ONE THAT A TRIMMED LOG CAN'T PLACE as well, though it releases nobody.
func (v gateView) keepOut(g gateReader, peers []GivenUp) (out []EvictedThere) {
	for _, peer := range peers {
		word, untold := v.unplaced[peer.Node]
		if !untold {
			word = v.standing[g.subject(peer.Node)]
		}
		if word.evicts {
			out = append(out, EvictedThere{Node: word.node, By: word.writer, Seq: word.seq})
		}
	}
	return out
}

// gates reads the node gates off d's log, and is false for a domain that keeps none, or no
// generation record to say anything of them in.
func (d ReanchorDeps) gates(spec StreamSpec) (gateReader, bool) {
	g, gated := gateReaderOf(d.Domain, spec, standing{VerifiedReader: d.Stream, StandingReads: d.Stream})
	if gated {
		_, gated = g.probe.Generations().GenerationSubject(1)
	}
	return g, gated
}

// opening is node's generation record of plan as the log's next one.
func opening(node string, in ReanchorInputs, plan ReanchorPlan, says DecidedGates) gateEvent {
	return gateEvent{opens: true,
		standingRecord: standingRecord{seq: in.LastSeq + 1, gen: plan.Generation, writer: node},
		decided:        Decided{From: in.Through, Gates: says}}
}

// carries is the evictions brought onto a log built again: those of a log deleted before that
// still stand on it, or the rows' own while no generation record does. OVER A LOG that lost its
// beginning, which takes the force flag, a node its own rows hold evicted goes on too: it may be
// the only one.
func (d ReanchorDeps) carries(ctx context.Context, gates foldedGates) ([]CarriedEviction, error) {
	carried := gates.carried()
	if gates.opened > 0 {
		return carried, nil
	}
	if gates.readmits(d.NodeID) {
		// SINCE THE EVICTION ITS ROWS HOLD, which is of the deleted log.
	} else if err := d.rowsStand(ctx, aloneThere(gates.first, false, true)); err != nil {
		var no *Unavailable
		if out := errors.As(err, &no) && no.Reason == ReasonEvicted; !out || gates.whole {
			return nil, err
		}
	}
	rows, err := d.evictions(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, said := gates.standing[gates.reader.subject(row.NodeID)]; !said && !row.Back {
			carried = append(carried, CarriedEviction{Node: row.NodeID, By: row.By, At: row.At})
		}
	}
	sortCarried(carried)
	return carried, nil
}

// stood is what this node's rows say on a log that wasn't built again: the generations they went
// through, the sequence from which they follow it, and who stands evicted before that
// ([DecidedGates.Since]), which is the rows' own where they go on from their checkpoint.
//
// OF A RESTORED LOG, which they follow from its end, also what its gates say that they never
// read: whoever wrote one was told it's taken. Those are judged by who stood on THAT log, so
// not by an eviction of the writer that it had lost ([CarriedEviction.Lost]).
func (d ReanchorDeps) stood(ctx context.Context, gates foldedGates, in ReanchorInputs, plan ReanchorPlan) (
	DecidedGates, error) {

	g, restored := gates.reader, plan.Case == ReanchorRestored
	says := DecidedGates{Since: plan.Cursor + 1}
	if restored {
		says.Since = in.LastSeq + 1
	}
	rows, err := d.evictions(ctx)
	if err != nil {
		return says, err
	}
	read := &Standings{gated: true, db: d.DB, tables: tables{stream: g.stream}}
	if read.cp, read.reanchors, read.held, err = reanchoredCheckpoint(ctx, d.DB, g.stream); err != nil {
		return says, err
	}
	for gen := uint32(1); gen <= plan.From; gen++ {
		if _, void := read.reanchors.voids(gen, 0, true); !void {
			says.Through = append(says.Through, gen)
		}
	}
	view := newGateView()
	for _, row := range rows {
		if row.Back {
			continue
		}
		from := Unpack(g.stream, int64(row.From))
		lost, older, err := gates.brought(ctx, row.NodeID, from.Seq, read.hasRead)
		if err != nil {
			return says, err
		}
		view.standing[g.subject(row.NodeID)] = standingRecord{node: row.NodeID, by: row.By, seq: from.Seq, at: row.At,
			gen: from.Generation, evicts: true, carried: older, lost: restored && lost}
	}
	if restored {
		void := passedBy(opening(d.NodeID, in, plan, says), gates.events)
		for _, e := range gates.events {
			if e.opens || e.seq >= says.Since || void[e.gen] {
				continue
			}
			known, err := read.settled(ctx, e.standingRecord)
			if err != nil {
				return says, err
			}
			if !known {
				g.apply(&view, e, true)
			}
		}
	}
	for _, word := range view.standing {
		if word.evicts {
			says.Evicted = append(says.Evicted, CarriedEviction{Node: word.node, By: word.by, At: AppliedInstant(word.at),
				Lost: word.lost, Older: word.carried})
		}
	}
	sortCarried(says.Evicted)
	return says, nil
}

// stillStands refuses to go on where this node was evicted while it re-anchored: its record
// opened at sequence opened then applies nowhere, or everything it writes after it. It
// answers who stands evicted at that record, as every reader of the log will find it.
func stillStands(ctx context.Context, d ReanchorDeps, spec StreamSpec, plan ReanchorPlan, opened uint64) (
	[]EvictionRow, []takenGate, error) {

	g, gated := d.gates(spec)
	if !gated {
		return nil, nil, nil
	}
	gates, err := g.fold(ctx, nil)
	if err != nil {
		return nil, nil, stoppedReanchor(err, "%s's generation %d is open at sequence %d, and whether this node was "+
			"evicted meanwhile couldn't be read. Nothing else is committed; re-run the reanchor",
			d.Domain.Name(), plan.Generation, opened)
	}
	open := fmt.Sprintf(" This node's generation %d is open at sequence %d, and nothing else is committed.",
		plan.Generation, opened)
	if self := gates.standing[g.subject(d.NodeID)]; self.evicts {
		return nil, nil, evictedOnLog(d.NodeID, spec.Name, self, open, aloneThere(gates.first, false, true))
	}
	if _, out := gates.dropped[plan.Generation]; out {
		return nil, nil, refuseReanchor("this node was evicted from %s when its record opened generation %d at sequence "+
			"%d, so every node drops that record, and readmitted since. Nothing else is committed; re-run the "+
			"reanchor, which opens the next one", spec.Name, plan.Generation, opened)
	}
	return gates.evictedAt(opened), gates.takenBelow(plan.Cursor), nil
}

// evictedAt is who stands evicted once the record at seq is read, as rows hold them.
func (f foldedGates) evictedAt(seq uint64) []EvictionRow {
	var evicted []EvictionRow
	for _, word := range f.replay(f.through(seq), false).standing {
		if word.evicts {
			evicted = append(evicted, EvictionRow{NodeID: word.node, At: word.at, By: word.by,
				From: uint64(Position{Stream: f.reader.stream, Generation: word.gen, Seq: word.seq}.Packed())})
		}
	}
	slices.SortFunc(evicted, func(a, b EvictionRow) int { return strings.Compare(a.NodeID, b.NodeID) })
	return evicted
}

// takenBelow names every gate and generation record up to seq.
func (f foldedGates) takenBelow(seq uint64) []takenGate {
	var taken []takenGate
	for _, e := range f.through(seq) {
		taken = append(taken, takenGate{Seq: e.seq, StoredAt: encodeInstant(e.at)})
	}
	return taken
}

// through is the events up to seq.
func (f foldedGates) through(seq uint64) []gateEvent {
	upTo := slices.IndexFunc(f.events, func(e gateEvent) bool { return e.seq > seq })
	if upTo < 0 {
		upTo = len(f.events)
	}
	return f.events[:upTo]
}

// opens is node's record opening gen among events, false where there is none.
func opens(events []gateEvent, gen uint32, node string) (gateEvent, bool) {
	for _, e := range events {
		if e.opens && e.gen == gen && e.writer == node {
			return e, true
		}
	}
	return gateEvent{}, false
}

// lostBeginning is the refusal of a reanchor by node of a log built again that lost its first
// records: an eviction of node can be among them. These rows never had them, and whoever stands on
// that log does, but where they followed it into a generation ([ReanchorInputs.Followed]). evicts is
// whether the log still holds an eviction of node, by a writer nobody can place.
func (in ReanchorInputs) lostBeginning(node string, evicts bool) error {
	lost, never, wrote := "", "", ""
	gone := in.beginning()
	if in.Followed != nil {
		gone = in.Followed.gone()
	}
	if gone != nil {
		lost, never = fmt.Sprintf(" (%d to %d)", gone.From, gone.To), ", which this node's rows never had"
		wrote = ", and what the removed records wrote"
		if in.Followed.mayHold(in) {
			never = ", which this node's rows may lack"
		}
	}
	holds := fmt.Sprintf("lost its first records%s%s, and an eviction of this node can be "+
		"among them. If a node that counts there is left, start it, and let this one take its snapshot", never, lost)
	if evicts {
		holds = fmt.Sprintf("holds an eviction of this node, and lost its first records%s, so nobody can tell "+
			"whether who wrote it was evicted itself. If a node that counts there is left, start it: readmit this one "+
			"there (`crewlet retention readmit %s -confirm %s`), and this one takes its snapshot", lost, node, node)
	}
	if in.KeyedTo.IsZero() || in.Followed != nil {
		holds += ". " + in.putBack() // an empty database, or an older copy
	}
	return refuseReanchor("%s %s. `crewlet retention status` says who counts there: every node it lists on that log "+
		"with anything but `left gen`. If none is left, stop every other node and re-run with the force flag, which "+
		"gives up what only their rows hold, and what they were told is applied%s", in.Stream, holds, wrote)
}

// rowsStand refuses a node its own rows hold evicted, with alone as [readmitFirst] has it. A DOMAIN THAT KEEPS NO GATES keeps no
// evictions either, so its Evicted is nil: whoever this refuses is readmitted by a record on the log.
func (d ReanchorDeps) rowsStand(ctx context.Context, alone string) error {
	if d.Evicted == nil {
		return nil
	}
	evicted, err := d.Evicted(ctx)
	refusal := evictionRefusal(ctx, evicted, err)
	if refusal == nil || err != nil && ctx.Err() != nil {
		return refusal // nothing refuses, or the caller has gone
	}
	say := fmt.Sprintf("whether this node is evicted couldn't be read from its rows of %s, and every node drops what an evicted one "+
		"writes. Nothing was committed; re-run the reanchor", d.Spec.Name)
	if err == nil {
		say = readmitFirst(d.NodeID, "this node is evicted by its own rows of "+d.Spec.Name, "", alone)
	}
	return &Telling{Say: say, Err: fmt.Errorf("%w: %s: %w", ErrReanchorRefused, d.Domain.Name(), refusal)}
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
// It comes first in the text where this node can write no eviction before its record is on.
func (d ReanchorDeps) readable(ctx context.Context, in ReanchorInputs, record []byte, guard ReanchorGuard) error {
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
	gone := func(node string) string {
		if in.evicts(node) {
			return "or evict it if it's gone for good. Then re-run. The force flag goes on without waiting for it"
		}
		return "then re-run. If it's gone for good, re-run with the force flag, which goes on without it, and evict " +
			"it afterwards: until this log is re-anchored, this node can't evict it"
	}
	if node, lacks, short := readers.Short(env.Needs...); short {
		return refuseReanchor("%s runs an older build, which can't read this reanchor's record (%s) and would stop "+
			"there. Upgrade it first, %s", node, words.And(lacks), gone(node))
	}
	if node, unsaid := readers.Unsaid(); unsaid {
		return refuseReanchor("%s hasn't said whether its build can read this reanchor's record, and one that can't "+
			"would stop there. Start it on this node's build, %s", node, gone(node))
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
// what it says besides once the record is on the log, and alone what is left to do where no node
// that counts is ([aloneThere]).
func evictedOnLog(node, stream string, self standingRecord, open, alone string) error {
	said := self.saidOf(stream)
	return &Telling{Say: readmitFirst(node, said, open, alone),
		Err: fmt.Errorf("%w: %w", ErrReanchorRefused, &Unavailable{Reason: ReasonEvicted, Detail: said})}
}

// readmitFirst is what node, evicted as said says, is told: open and alone as [evictedOnLog] has them.
func readmitFirst(node, said, open, alone string) string {
	return fmt.Sprintf("%s, so every node would drop what this one writes there.%s Readmit it first, on a node that isn't "+
		"evicted there (`crewlet retention readmit %s -confirm %s`), and re-run. %s", said, open, node, node, alone)
}
