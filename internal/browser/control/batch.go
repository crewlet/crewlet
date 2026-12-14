package control

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// batchRecord is one batch of a person's input the job queued for its box
// (the package doc's "A person's input on the seat's holder"): done closed
// once the box answered it, its outcome then, or once the job let it go
// unanswered, outcome nil; and the number of the command it was last queued
// as. Its job's mu guards it, done's close publishing outcome.
type batchRecord struct {
	done    chan struct{}
	outcome *browser.Outcome
	command int64
}

// answered reports whether the box answered r.
func (r *batchRecord) answered() bool { return r.outcome != nil }

// landing is the next read of a job's lease to land, which a batch waiting
// for a fresh word on its tenure waits for: done closed as it lands, failed
// where the store did not answer it.
type landing struct {
	done   chan struct{}
	failed bool
}

// batchAnswer is the job's word on a person's batch: the holder's result, why
// in the engine's words and never the batch's, the box's outcome where it
// answered, and for too_fast the wait before the batch is sent again.
type batchAnswer struct {
	result  InputResult
	why     string
	outcome *browser.Outcome
	wait    time.Duration
}

// Batch plays a person's batch b under owner's tenure at epoch, in the order
// the package doc gives: owner, bucket, record, phase, plays, fresh, queue,
// wait, keeping latency, their panel's figures for the epoch's earlier
// batches, once the owner step passes (latency.go). ctx is the share of the
// asker's wait the holder may spend: past it a batch queued is pending, its
// outcome unknown, and one waiting for a fresh read of the lease is
// unavailable, nothing queued.
//
//nolint:contextcheck // ctx bounds the batch's wait alone: a read of the lease it asks lands for the whole job (every batch waiting on it, the hold), so it runs on the job's own lifetime (j.life), as every read the job asks
func (j *Job) Batch(ctx context.Context, owner coord.BrowserControlOwner, epoch int64, b browser.Batch,
	latency []browser.LatencySample) batchAnswer {
	j.mu.Lock()
	a := j.ownsLocked(owner, epoch)
	if a.result == "" {
		for _, s := range latency {
			j.latency[epoch].take(s.Seq, measureKeyToPaint, s.KeyToPaintMS)
		}
		// A RETRY PAYS AS A BATCH: the bucket bounds what a person's panel
		// sends, and a retry crossing a slow answer is the burst's to carry.
		if refused := j.controls.inputs.Take(inputScope, j.launchID, 1); refused != nil {
			a = batchAnswer{result: InputTooFast, why: "past the job's or the node's batches a second",
				wait: refused.RetryAfter}
		}
	}
	for a.result == "" {
		before := j.saidLocked()
		r, placed, next := j.placeLocked(epoch, b)
		wake := j.movedLocked(before)
		j.mu.Unlock()
		if wake != nil {
			wake()
		}
		switch {
		case r != nil:
			return j.waitFor(ctx, r)
		case next == nil:
			return placed
		}
		select {
		case <-next.done:
		case <-ctx.Done():
			return batchAnswer{result: InputUnavailable, why: "who controls the browser was not read again " +
				"within the wait, so nothing was queued"}
		}
		j.mu.Lock()
		if a = j.ownsLocked(owner, epoch); a.result == "" && next.failed {
			a = batchAnswer{result: InputUnavailable, why: "the store did not answer the read of who controls " +
				"the browser, so nothing was queued"}
		}
	}
	j.mu.Unlock()
	return a
}

// ownsLocked is the owner step: an empty answer where owner holds the tenure
// at epoch as the job last read it live; unavailable while the job's word on
// its lease is unread or spent, a hand-back being written, the job closed,
// or the epoch newer than its reads, which it asks a read for; otherwise
// control_not_held. Under mu.
func (j *Job) ownsLocked(owner coord.BrowserControlOwner, epoch int64) batchAnswer {
	switch {
	case j.closed:
		return batchAnswer{result: InputUnavailable, why: "the job's control has closed: its seat moved, or " +
			"its run ended"}
	case !j.read || j.unread:
		return batchAnswer{result: InputUnavailable, why: "who controls the job's browser is not read yet, or " +
			"its word is spent"}
	case j.handing != 0:
		return batchAnswer{result: InputUnavailable, why: "a hand-back of the job's browser is being written"}
	case j.live != nil && j.live.Epoch == epoch && j.live.Owner == owner:
		return batchAnswer{}
	case epoch > j.newest:
		j.askLocked(time.Now())
		return batchAnswer{result: InputUnavailable, why: "the epoch is newer than every read of the job's " +
			"lease; it is read again"}
	}
	return batchAnswer{result: InputControlNotHeld, why: "the tenure at the epoch is not the actor's live one"}
}

// placeLocked is the record, phase, plays, fresh and queue steps for b at
// epoch: the record it joins, answered or its command still waiting; else,
// once the box holds the epoch and plays batch and the job's word on its
// lease is no older than coord.BrowserControlRenewEvery, the record it is
// queued as, new, or again where a poll passed its command and no outcome
// came; or the answer that refuses it; or the read it asked to land first.
// Under mu.
func (j *Job) placeLocked(epoch int64, b browser.Batch) (*batchRecord, batchAnswer, *landing) {
	records := j.batches[epoch]
	r := records[b.Seq]
	if r != nil && (r.answered() || j.commands.waits(r.command)) {
		return r, batchAnswer{}, nil
	}
	switch {
	case j.boxHeld != epoch:
		return nil, batchAnswer{result: InputArming, why: "the box has not said it holds the epoch"}, nil
	case !slices.Contains(j.plays, browser.PlayBatch) && !j.helperIn:
		return nil, batchAnswer{result: InputUnavailable, why: "the job's box has not checked in from its " +
			"helper, so what it plays is not known yet"}, nil
	case !slices.Contains(j.plays, browser.PlayBatch):
		return nil, batchAnswer{result: InputControlUnavailable, why: "the job's box names no batch among " +
			"what it plays"}, nil
	case time.Since(j.asked) > coord.BrowserControlRenewEvery:
		if j.next == nil {
			j.next = &landing{done: make(chan struct{})}
		}
		next := j.next
		j.askLocked(time.Now())
		return nil, batchAnswer{}, next
	}
	if r != nil {
		// QUEUED AGAIN, never as a new record: its waits stay joined, and a
		// retry restarts no idle clock.
		r.command = j.commands.batch(epoch, b)
		return r, batchAnswer{}, nil
	}
	if len(records) >= browser.MaxOutcomeRecords && !dropOldestAnswered(records) {
		return nil, batchAnswer{result: InputBusy, why: "as many of the epoch's batches wait for the box as it " +
			"keeps answers of"}, nil
	}
	if records == nil {
		records = map[int64]*batchRecord{}
		j.batches[epoch] = records
	}
	r = &batchRecord{done: make(chan struct{}), command: j.commands.batch(epoch, b)}
	records[b.Seq] = r
	j.latencyOf(epoch).queue(b.Seq)
	j.idleFrom = time.Now()
	stopTimer(&j.idle)
	j.idleEpoch = 0
	j.idleLocked()
	return r, batchAnswer{}, nil
}

// dropOldestAnswered drops the answered record of the lowest seq of records,
// reporting whether there was one.
func dropOldestAnswered(records map[int64]*batchRecord) bool {
	oldest := int64(0)
	for seq, r := range records {
		if r.answered() && (oldest == 0 || seq < oldest) {
			oldest = seq
		}
	}
	if oldest == 0 {
		return false
	}
	delete(records, oldest)
	return true
}

// waitFor waits within ctx for the box's answer to r: its outcome, or
// pending where the job let it go unanswered or the wait ran out first.
func (j *Job) waitFor(ctx context.Context, r *batchRecord) batchAnswer {
	select {
	case <-r.done:
	case <-ctx.Done():
		// AN ANSWER IN BY NOW IS STILL GIVEN: select picks at random among
		// ready cases, and a retry's spent wait would hide its record.
		select {
		case <-r.done:
		default:
			return batchAnswer{result: InputPending, why: "the box did not answer the batch within the wait"}
		}
	}
	o := r.outcome
	if o == nil {
		return batchAnswer{result: InputPending, why: "the job let the batch go unanswered: its tenure ended, " +
			"or the job closed"}
	}
	result := map[browser.BatchResult]InputResult{browser.BatchApplied: InputApplied,
		browser.BatchRefused: InputRefused, browser.BatchOutOfOrder: InputOutOfOrder}[o.Result]
	return batchAnswer{result: result, outcome: o}
}

// Outcome takes the box's outcome of a batch: the first for its epoch and seq
// answers every wait on it and every retry while its record is kept, an
// out_of_order as any other, since the box gave that seq up for good; and one
// the job holds no waiting record of, never queued here, answered already, or
// of an epoch whose end let its records go, is dropped. A copy of its command
// still waiting is withdrawn: the box would only answer it again from its
// record, a handing and a post the job drops. It never wakes the hub, whose
// call it is.
func (j *Job) Outcome(o browser.Outcome) {
	j.mu.Lock()
	defer j.mu.Unlock()
	r := j.batches[o.Epoch][o.Seq]
	if j.closed || r == nil || r.answered() {
		return
	}
	r.outcome = &o
	close(r.done)
	j.commands.withdraw(r.command)
}

// dropBatchesLocked lets go of every record of epoch, each waiting one's wait
// answered pending: its batch, still queued or passed to the box, may yet be
// applied; and of its latency. Under mu.
func (j *Job) dropBatchesLocked(epoch int64) {
	for _, r := range j.batches[epoch] {
		if !r.answered() {
			close(r.done)
		}
	}
	delete(j.batches, epoch)
	delete(j.latency, epoch)
}

// settleLocked answers every batch waiting for the next read of the lease to
// land, failed where the store did not answer it. Under mu.
func (j *Job) settleLocked(failed bool) {
	if j.next != nil {
		j.next.failed = failed
		close(j.next.done)
		j.next = nil
	}
}
