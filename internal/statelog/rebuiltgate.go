package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// onRebuilt is whether err refused req because its log was built again under this node's
// rows, and req is a node gate: the one write such a node still makes ([Publisher.gateRebuilt]).
func (p *Publisher) onRebuilt(req Request, err error) bool {
	return req.NodeGate && errors.Is(err, ErrStreamRecreated) && evictions(p.domain)
}

// gateRebuilt writes a node's eviction or readmission to a log that was built again under
// this node's rows. Without it nobody can end the wait on a peer that re-anchored the log
// and is gone: this node may not re-anchor while that peer counts.
//
// THE ROWS ANSWER ONLY FOR THIS NODE'S OWN EVICTION, and only until the live log answers
// alone ([foldedGates.alone]): their positions name the deleted stream. What stands, and the
// expectation, come off the live log ([gateReader.fold]).
//
// STAMPED GENERATION 0, never the rows' own: no reanchor of this log abandons 0, and a
// deleted stream's number could fall among those a later one does.
//
// It answers [OutcomePending] ([Result.AfterReanchor]) until this node is re-anchored.
func (p *Publisher) gateRebuilt(ctx context.Context, req Request, rebuilt error) (Result, error) {
	gates, err := p.gateReader().fold(ctx)
	if err != nil {
		return Result{}, err
	}
	if !gates.alone() && !gates.readmits(p.nodeID) {
		if err = p.checkEvicted(ctx); err != nil {
			return Result{}, err
		}
	}
	subject := p.subjectOf(req.Subject)
	word, held := gates.standing[subject]
	later := held && word.opID != req.OpID && word.seq > gates.landed(req.OpID)
	if !later {
		if err = p.outlived(ctx, req, gates); err != nil {
			return Result{}, err
		}
	}
	if gates.whole && held && word.opID == req.OpID && gates.lasts(word) {
		return p.afterReanchor(req, word, true), nil
	}
	if err = p.standsOnRebuilt(req, gates, rebuilt); err != nil {
		return Result{}, err
	}
	if later && gates.landed(req.OpID) > 0 {
		// THE LOG KNOWS EVERY OPERATION ON IT, however long ago it came: past the broker's
		// duplicate window a repeat would land again, over what was decided since.
		return Result{}, p.supersededBy(req, word)
	}

	// NO OPERATION IS LOOKED UP: the ledger's rows are of the deleted stream, and one of them
	// would answer for a record this log never held.
	stands, past := p.standsNow(ctx, req), p.pastOf(req)
	snap, err := p.rows.Snapshot(ctx, req.Subject, req.Scope, "", nil,
		func(tx *sql.Tx, _ Position) (Decision, error) {
			stamp := p.stampAt(Position{Stream: p.stream})
			stamp.stands, stamp.past = stands, past
			return req.Decide(tx, stamp)
		})
	if err != nil {
		return Result{}, err
	}
	snap.Checkpoint = Position{Stream: p.stream}
	if err = p.stamped(req, snap); err != nil {
		return Result{}, err
	}
	if refusal := p.oversized(req, snap.Decision.Payload); refusal != nil {
		return Result{}, refusal
	}
	expect := gates.last[subject]
	seq, duplicate, appendErr := p.log.Append(ctx, subject, req.OpID, &expect, snap.Decision.Payload)
	f, detail := classify(appendErr)
	if refusal := p.brokerRefusal(req, snap.Decision.Payload, f, detail, appendErr); refusal != nil {
		return Result{}, refusal
	}
	return p.settleRebuilt(ctx, req, seq, duplicate, f, detail)
}

// onAnother is how a gate is done that this node's own standing keeps it from.
const onAnother = "Run the same gesture on a node that isn't evicted there. If there's none, start a data node " +
	"under another id with an empty database and run it there"

// standsOnRebuilt refuses a gate this node may not write on the live log: it is evicted
// there, so every node on it would drop the record, or nobody can say. Force changes
// neither.
func (p *Publisher) standsOnRebuilt(req Request, gates foldedGates, rebuilt error) error {
	if self := gates.standing[p.gateReader().subject(p.nodeID)]; self.evicts {
		return &Unavailable{
			Reason: ReasonEvicted,
			Detail: fmt.Sprintf("%s was built again, and %s, so no node on it applies what this one writes. "+
				onAnother, p.stream, self.saidOf(p.stream)),
			OpID: req.OpID, Cause: rebuilt,
		}
	}
	if !gates.whole {
		return &Unavailable{
			Reason: ReasonWrongStream,
			Detail: fmt.Sprintf("%s was built again and no longer holds its first records, so nobody could "+
				"tell whether this node stood on it when it wrote this. Run the same gesture on a node at that "+
				"log's newest generation. If there's none left, re-anchor the log here with `-force`, which gives "+
				"up what only the nodes past this one hold", p.stream),
			OpID: req.OpID, Cause: rebuilt,
		}
	}
	return nil
}

// settleRebuilt answers an append [Publisher.gateRebuilt] made, from the live log read
// again: seq is where the broker put it, or the record it collapsed it onto, and 0 where it
// refused the expectation or gave no answer. A log that can't be read says `unknown`.
//
// READ AFTER EVERY APPEND, the acknowledged too: this node's own eviction can have landed
// between its standing being read and its record, which then applies nowhere.
func (p *Publisher) settleRebuilt(ctx context.Context, req Request, seq uint64, duplicate bool, f fault,
	detail string) (Result, error) {

	unknown := Result{Outcome: OutcomeUnknown, OpID: req.OpID}
	gates, err := p.gateReader().fold(ctx)
	if err != nil || !gates.whole {
		p.logger.WarnContext(ctx, "statelog_publish_unknown",
			"domain", p.domain.Name(), "subject", p.subjectOf(req.Subject), "op_id", req.OpID,
			"publish_error", detail, "probe_error", fmt.Sprint(err))
		return unknown, nil
	}
	word, held := gates.standing[p.subjectOf(req.Subject)]
	switch {
	case held && word.opID == req.OpID && gates.lasts(word):
		return p.afterReanchor(req, word, duplicate || seq == 0), nil
	case held && !word.carried && (seq > 0 && word.seq > seq || f == faultRejected && word.opID != req.OpID):
		return Result{}, p.supersededBy(req, word)
	case seq > 0:
		return p.droppedAsEvicted(ctx, req, seq, gates.gateView, gates.gateView)
	case f == faultRejected:
		return Result{}, fmt.Errorf("%w: %s changed under this write", ErrConflict, req.Subject)
	}
	return unknown, nil
}

// afterReanchor is the answer for a gate that stands on the live log at word.
func (p *Publisher) afterReanchor(req Request, word standingRecord, collapsed bool) Result {
	return Result{
		Outcome:       OutcomePending,
		Position:      Position{Stream: p.stream, Generation: word.gen, Seq: word.seq},
		OpID:          req.OpID,
		Rounds:        1,
		Collapsed:     collapsed,
		AfterReanchor: true,
	}
}

// standsNow is where the register has the node req is about, nil for any other write and
// where it can't be read: the eviction then holds as every other, and lets nobody go on past
// a peer that stands further.
func (p *Publisher) standsNow(ctx context.Context, req Request) *PeerStands {
	if !req.NodeGate || p.peers == nil || !evictions(p.domain) {
		return nil
	}
	node := p.gateReader().nodeOf(p.subjectOf(req.Subject))
	row, err := p.peers(ctx, node)
	if err != nil {
		p.logger.WarnContext(ctx, "statelog_peer_unread", "domain", p.domain.Name(), "node", node,
			"error", err.Error(), "detail", "where the node stands couldn't be read off the register, so "+
				"this record doesn't say it. Evict the node again before a reanchor goes past it")
		return nil
	}
	return &row
}

// outlived refuses to answer an eviction from the record it already wrote, once the node it
// evicts has gone on since: that record lets nobody go on without it any more
// ([Standings.Gone]), and a repeat under the same id writes no other.
func (p *Publisher) outlived(ctx context.Context, req Request, gates foldedGates) error {
	at := gates.landed(req.OpID)
	i := slices.IndexFunc(gates.events, func(e gateEvent) bool { return at > 0 && e.seq == at })
	if i < 0 || !gates.events[i].evicts {
		return nil
	}
	gate := gates.events[i]
	if !gates.cameBack(gate.node, at) {
		if gate.names == nil {
			return nil
		}
		row, err := p.peers(ctx, gate.node)
		if errors.Is(err, coord.ErrPositionsUnreadable) {
			return nil // It shows nothing against the eviction ([standingRecord.unchanged]).
		}
		if err != nil {
			return fmt.Errorf("statelog: read where %s stands on %s: %w", gate.node, p.stream, err)
		}
		if gate.unchanged(row) {
			return nil
		}
	}
	return &Unavailable{
		Reason: ReasonSuperseded,
		Detail: fmt.Sprintf("this operation evicted %s from %s at sequence %d, and %s has gone on since. Stop "+
			"it, then evict it again under a fresh operation id", gate.node, p.stream, at, gate.node),
		Position: Position{Stream: p.stream, Generation: gate.gen, Seq: at},
		OpID:     req.OpID,
	}
}

// supersededBy refuses an operation another gate on the same node has decided since.
func (p *Publisher) supersededBy(req Request, word standingRecord) error {
	what := "a readmission"
	if word.evicts {
		what = "an eviction"
	}
	return &Unavailable{
		Reason: ReasonSuperseded,
		Detail: fmt.Sprintf("%s from %s stands on %s at sequence %d and came after this operation. Start a "+
			"new one, under a fresh operation id, if that should change again", what, word.writer, p.stream,
			word.seq),
		Position: Position{Stream: p.stream, Generation: word.gen, Seq: word.seq},
		OpID:     req.OpID,
	}
}

// droppedAsEvicted refuses an operation whose record at seq applies nowhere, its writer
// being evicted: this node, evicted as it wrote, or another whose copy the broker collapsed
// this one onto ([Unavailable.CopyWriter]). view is who counts from here, and log who does by the
// whole log: the nodes further on may apply what lets this one past nobody.
func (p *Publisher) droppedAsEvicted(ctx context.Context, req Request, seq uint64, log, view gateView) (Result, error) {
	rec, _, found, err := p.gateReader().at(ctx, seq)
	if err != nil || !found {
		//nolint:nilerr // The record is on the log whatever this read says: `unknown`, never a failure.
		return Result{Outcome: OutcomeUnknown, OpID: req.OpID}, nil
	}
	which := "which is evicted there, so it applies nowhere"
	if self := p.gateReader().subject(p.nodeID); rec.writer == p.nodeID && view.standing[self].evicts {
		how := onAnother
		if !log.standing[self].evicts {
			which = "which counts only among the nodes further on, so from here it applies nowhere"
			how = "Re-run the reanchor here, which says how to go on and what that gives up"
		}
		which += fmt.Sprintf(": %s. %s", view.standing[self].saidOf(p.stream), how)
	}
	refusal := &Unavailable{
		Reason: ReasonEvicted,
		Detail: fmt.Sprintf("the record at sequence %d of %s is %s's, %s. The broker holds the operation id for %s "+
			"from when it landed", seq, p.stream, rec.writer, which, p.duplicates),
		Position: Position{Stream: p.stream, Generation: rec.gen, Seq: seq},
		OpID:     req.OpID,
		Dropped:  true,
	}
	if rec.writer != p.nodeID {
		refusal.CopyWriter, refusal.RetryAfter = rec.writer, p.duplicates
	}
	return Result{}, refusal
}

// gateStands is res, the answer for a record of req this node couldn't resolve, unless req is a
// node gate it wrote while evicted: then it applies nowhere.
//
// ASKED OF THE LOG, since fence 0 asks only the rows: a node a peer re-anchored past, or whose
// rows a restored log lost, never reads the eviction that holds it, nor its own record.
func (p *Publisher) gateStands(ctx context.Context, req Request, res Result) (Result, error) {
	if !req.NodeGate || res.Outcome != OutcomePending || !evictions(p.domain) {
		return res, nil
	}
	unknown := Result{Outcome: OutcomeUnknown, OpID: req.OpID, Waited: res.Waited}
	rec, _, found, err := p.gateReader().at(ctx, res.Position.Seq)
	if err == nil && found && rec.writer != p.nodeID {
		return res, nil // asked already ([Publisher.copyStands])
	}
	// WHAT IT CAN'T READ ABOVE THE RECORD says nothing of where this node stood as it wrote that.
	gates, foldErr := p.gateReader().foldRead(ctx, nil)
	if foldErr != nil || slices.ContainsFunc(gates.unread, func(g UnreadGate) bool { return g.At.Seq < res.Position.Seq }) {
		gates, foldErr = p.gateReader().without(req.Past).fold(ctx)
	}
	if err = errors.Join(err, foldErr); err != nil || !found {
		p.logger.WarnContext(ctx, "statelog_publish_unknown",
			"domain", p.domain.Name(), "subject", p.subjectOf(req.Subject), "op_id", req.OpID,
			"position", res.Position.String(), "probe_error", fmt.Sprint(err))
		return unknown, nil
	}
	view := gates.left(p.generation(), res.Position.Seq)
	if view.standing[p.gateReader().subject(p.nodeID)].evicts {
		return p.droppedAsEvicted(ctx, req, res.Position.Seq, gates.gateView, view)
	}
	if _, untold := view.unplaced[p.nodeID]; untold {
		return unknown, nil
	}
	return res, nil
}

// RowsFallShort is whether the rows at stands for may never come to what their log says of who is evicted, so that every reader asks
// the log ([Standings.InForce]): it was built again under them, a peer re-anchored past them, their node asks what it had read
// ([ErrReadBefore]) and they can end past the log, or they stand at a record no waiting gets them past ([Runner.StandsAt]), one a
// snapshot brings too, which a peer that is down for good never gives.
func RowsFallShort(at interface {
	StreamIdentity() error
	StandsAt() (BadRecord, bool)
}) bool {
	if err := at.StreamIdentity(); err != nil {
		return errors.Is(err, ErrStreamRecreated) || errors.Is(err, ErrGenerationPassed) || errors.Is(err, ErrReadBefore)
	}
	bad, _ := at.StandsAt()
	return bad.Kind != ""
}

// leftBehind is whether req is a node gate on a log that these rows fall short of ([RowsFallShort]), so the log judges the
// gate, not the rows. Not one built again under them ([Publisher.onRebuilt]).
func (p *Publisher) leftBehind(req Request) bool {
	return req.NodeGate && evictions(p.domain) && RowsFallShort(p.identity) &&
		!errors.Is(p.identity.StreamIdentity(), ErrStreamRecreated)
}

// expectOnLog is the expectation of a gate this node writes behind a peer's reanchor, or at a record it never gets past: the
// last record the LOG holds on its subject. The rows never read past either, so waiting for
// them would refuse the gate for good once another node left behind had written one there, and
// that one may apply nowhere: then nobody could evict the peer that is gone.
//
// landed is req's own gate where the log holds it and nothing newer about its node: the answer, and never written twice, as
// whoever sends it again and again for the same operation would past the broker's duplicate window.
func (p *Publisher) expectOnLog(ctx context.Context, req Request, snap Snap) (expect *uint64, landed *Position, err error) {
	mayHold, err := p.mayHold(ctx, req, snap)
	if err != nil {
		return nil, nil, err
	}
	gates, itself, err := p.gatesFor(ctx, req, mayHold)
	if err != nil {
		return nil, nil, err
	}
	subject := p.subjectOf(req.Subject)
	word := gates.leftWord(p.generation(), subject)
	if at := gates.landed(req.OpID); at > 0 && word.opID != req.OpID && word.seq > at {
		return nil, nil, p.supersededBy(req, word)
	}
	if err = p.outlived(ctx, req, gates); err != nil {
		return nil, nil, err
	}
	if word.opID == req.OpID {
		return nil, &Position{Stream: p.stream, Generation: word.gen, Seq: word.seq}, nil
	}
	if at := gates.landed(req.OpID); at > 0 {
		if view := gates.left(p.generation(), math.MaxUint64); view.standing[p.gateReader().subject(p.nodeID)].evicts {
			if _, err = p.droppedAsEvicted(ctx, req, at, gates.gateView, view); err != nil {
				return nil, nil, err // another from here would apply nowhere either
			}
		}
	}
	if itself != nil {
		return nil, nil, itself
	}
	last := gates.last[subject]
	if last == 0 {
		err = p.clearForZero(ctx, req, snap.Checkpoint)
	}
	return &last, nil, err
}
