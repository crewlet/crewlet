package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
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
// THE ROWS ANSWER ONLY FOR THIS NODE'S OWN EVICTION: their positions name the deleted
// stream. What stands, and the expectation, come off the live log ([gateReader.fold]).
//
// STAMPED GENERATION 0, never the rows' own: no reanchor of this log abandons 0, and a
// deleted stream's number could fall among those a later one does.
//
// It answers [OutcomePending] ([Result.AfterReanchor]): this node applies the record once
// it is re-anchored, and the reanchor's own guards read it off the log.
func (p *Publisher) gateRebuilt(ctx context.Context, req Request, rebuilt error) (Result, error) {
	if err := p.checkEvicted(ctx); err != nil {
		return Result{}, err
	}
	gates, err := p.gateReader().fold(ctx)
	if err != nil {
		return Result{}, err
	}
	subject := p.subjectOf(req.Subject)
	word, held := gates.standing[subject]
	if gates.whole && held && word.opID == req.OpID && gates.lasts(word) {
		return p.afterReanchor(req, word, true), nil
	}
	if err = p.standsOnRebuilt(req, gates, rebuilt); err != nil {
		return Result{}, err
	}
	if held && word.opID != req.OpID && p.decidedSince(req.OpID, word) {
		return Result{}, p.supersededBy(req, word)
	}

	// NO OPERATION IS LOOKED UP: the ledger's rows are of the deleted stream, and one of them
	// would answer for a record this log never held.
	snap, err := p.rows.Snapshot(ctx, req.Subject, req.Scope, "", nil,
		func(tx *sql.Tx, _ Position) (Decision, error) {
			return req.Decide(tx, p.stampAt(Position{Stream: p.stream}))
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

// standsOnRebuilt refuses a gate this node may not write on the live log: it is evicted
// there, so every node on it would drop the record, or nobody can say. Force changes
// neither.
func (p *Publisher) standsOnRebuilt(req Request, gates foldedGates, rebuilt error) error {
	const instead = "Run the same gesture on a node that isn't evicted there. If there's none, start a " +
		"data node under another id with an empty database and run it there"
	if self := gates.standing[p.gateReader().subject(p.nodeID)]; self.evicts {
		return &Unavailable{
			Reason: ReasonEvicted,
			Detail: fmt.Sprintf("%s was built again, and %s evicted this node from it at sequence %d, so no "+
				"node on it applies what this one writes. "+instead, p.stream, self.writer, self.seq),
			OpID: req.OpID, Cause: rebuilt,
		}
	}
	if !gates.whole {
		return &Unavailable{
			Reason: ReasonWrongStream,
			Detail: fmt.Sprintf("%s was built again and no longer holds its first records, so whether this "+
				"node is evicted on it isn't known. "+instead, p.stream),
			OpID: req.OpID, Cause: rebuilt,
		}
	}
	return nil
}

// decidedSince is whether the gate that stands on the subject came after operation opID was
// asked for, so that writing it now would undo a later decision.
//
// ONLY AN OPERATION OLDER THAN THE DUPLICATE WINDOW IS HELD TO THE CLOCK. Until then the
// broker answers a repeat with the first record's sequence, and [Publisher.settleRebuilt]
// sees whether another gate followed it. The window is also the margin for two clocks that
// disagree, and a refusal it makes in error costs one new request.
func (p *Publisher) decidedSince(opID string, word standingRecord) bool {
	minted, _ := OpMintedAt(opID)
	return time.Since(minted) > p.duplicates && word.at.After(minted.Add(-p.duplicates))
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
	case held && seq > 0 && word.seq > seq, held && f == faultRejected && word.opID != req.OpID:
		return Result{}, p.supersededBy(req, word)
	case seq > 0:
		return p.droppedOnRebuilt(ctx, req, seq)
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

// droppedOnRebuilt refuses an operation whose record at seq applies nowhere, its writer
// being evicted: this node, evicted as it wrote, or another whose copy the broker collapsed
// this one onto ([Unavailable.CopyWriter]).
func (p *Publisher) droppedOnRebuilt(ctx context.Context, req Request, seq uint64) (Result, error) {
	rec, _, found, err := p.gateReader().at(ctx, seq)
	if err != nil || !found {
		//nolint:nilerr // The record is on the log whatever this read says: `unknown`, never a failure.
		return Result{Outcome: OutcomeUnknown, OpID: req.OpID}, nil
	}
	refusal := &Unavailable{
		Reason: ReasonEvicted,
		Detail: fmt.Sprintf("the record at sequence %d of %s is %s's, which is evicted there, so it applies "+
			"nowhere. The broker holds the operation id for %s from when it landed", seq, p.stream, rec.writer,
			p.duplicates),
		Position: Position{Stream: p.stream, Generation: rec.gen, Seq: seq},
		OpID:     req.OpID,
		Dropped:  true,
	}
	if rec.writer != p.nodeID {
		refusal.CopyWriter, refusal.RetryAfter = rec.writer, p.duplicates
	}
	return Result{}, refusal
}
