package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// replacedStore is a read store whose file is replaced right before a read of it opens: what a
// read meets that waited, or took its place, before the swap.
type replacedStore struct {
	inner interface {
		Read(context.Context, func(*sql.Tx) error) error
	}
	opens   atomic.Uint64
	reads   atomic.Int64
	replace func(read int64) bool
}

func (s *replacedStore) Opening() uint64 { return s.opens.Load() }

func (s *replacedStore) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.replace(s.reads.Add(1)) {
		s.opens.Add(1)
	}
	return s.inner.Read(ctx, fn)
}

// movedWaiter is a runner whose place a replaced file moves, with no loop to move it on.
type movedWaiter struct {
	at     atomic.Pointer[statelog.Position]
	waited atomic.Int64
}

func (w *movedWaiter) Reached() statelog.Position { return *w.at.Load() }

func (w *movedWaiter) WaitReached(_ context.Context, p statelog.Position) error {
	w.waited.Add(1)
	if w.Reached().Packed() < p.Packed() {
		return context.DeadlineExceeded
	}
	return nil
}

func (w *movedWaiter) WaitApplied(ctx context.Context, _ statelog.ScopeSet, p statelog.Position) error {
	return w.WaitReached(ctx, p)
}

// oneFileRig is a node whose runner has reached 100 while a snapshot's rows, which end at 1, are
// put in place under the reads replace names.
func oneFileRig(t *testing.T, index *statelog.ReadIndex, replace func(read int64) bool) (
	*statelog.Reader, *replacedStore, *movedWaiter) {

	t.Helper()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	if err := h.run(1); err != nil {
		t.Fatal(err)
	}
	place, waiter := healthy().Position, &movedWaiter{}
	waiter.at.Store(&place)
	db := &replacedStore{inner: h.estate}
	db.replace = func(read int64) bool {
		if !replace(read) {
			return false
		}
		rows := statelog.Position{Stream: probeStream, Generation: 1, Seq: 1}
		waiter.at.Store(&rows)
		return true
	}
	return newReader(t, db, func() statelog.Health {
		health := healthy()
		health.Position = waiter.Reached()
		return health
	}, waiter, index), db, waiter
}

// A READ IS OF THE ROWS ITS PLACE WAS TAKEN ON. One released at 100 opens its transaction on a
// snapshot's rows, which end at 1: stamped 100 they are a cache's for good, and a caller that
// named its own write at 100 is told there is none. So it begins again on the new file, where
// the first is served from where that stands and the second is behind.
//
// Mutation: drop the question from [Reader]'s transaction and both are served, the first at 100.
func TestAReadReleasedBeforeTheFileWasReplacedBeginsAgain(t *testing.T) {
	t.Parallel()
	first := func(read int64) bool { return read == 1 }
	rows := statelog.Position{Stream: probeStream, Generation: 1, Seq: 1}

	r, db, _ := oneFileRig(t, nil, first)
	var stamped []statelog.Position
	answer, err := r.ReadThrough(t.Context(), pointQuery(statelog.ReadStale), func(_ *sql.Tx, cp statelog.Checkpoint) error {
		stamped = append(stamped, cp.At)
		return nil
	})
	if err != nil || answer.Position != rows || len(stamped) != 1 || stamped[0] != rows || db.reads.Load() != 2 {
		t.Errorf("a stale read over the swap = %s (%v), stamped %v in %d transactions, want %s once, in the second",
			answer.Position, err, stamped, db.reads.Load(), rows)
	}

	r, _, waiter := oneFileRig(t, nil, first)
	q := pointQuery(statelog.ReadSession)
	q.Floors = []statelog.Position{healthy().Position}
	served := false
	_, err = r.Read(t.Context(), q, func(*sql.Tx) error { served = true; return nil })
	var refused *statelog.Refused
	if !errors.As(err, &refused) || refused.Code != statelog.RefuseBehind || served || waiter.waited.Load() != 2 {
		t.Errorf("a read of the caller's own write over the swap = %v, served %v after %d waits, want %s after two",
			err, served, waiter.waited.Load(), statelog.RefuseBehind)
	}
}

// NOR IS A PLACE TAKEN RIGHT BEFORE THE SWAP TAKEN FOR ONE ON THE NEW FILE: the file is counted
// before the place, so whichever of the two the swap falls behind, they don't agree.
//
// Mutation: count the file after the health is asked, and the read is served at 100.
func TestAReadCountsTheFileBeforeItTakesItsPlace(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	if err := h.run(1); err != nil {
		t.Fatal(err)
	}
	db := &replacedStore{inner: h.estate, replace: func(int64) bool { return false }}
	asked, rows := 0, statelog.Position{Stream: probeStream, Generation: 1, Seq: 1}
	r := newReader(t, db, func() statelog.Health {
		health := healthy()
		if asked++; asked == 1 {
			db.opens.Add(1) // the swap, once this place was taken
			return health
		}
		health.Position = rows
		return health
	}, &stubWaiter{at: rows}, nil)
	answer, err := r.Read(t.Context(), pointQuery(statelog.ReadStale), func(*sql.Tx) error { return nil })
	if err != nil || answer.Position != rows || asked != 2 {
		t.Fatalf("= %s (%v) after %d healths, want %s after two", answer.Position, err, asked, rows)
	}
}

// ONCE: under a file that is replaced again it is refused, with an answer the caller can retry,
// and never served from rows nobody waited for.
func TestAReadWhoseFileIsReplacedTwiceIsBehind(t *testing.T) {
	t.Parallel()
	r, db, _ := oneFileRig(t, nil, func(int64) bool { return true })
	_, err := r.Read(t.Context(), pointQuery(statelog.ReadStale), func(*sql.Tx) error {
		t.Error("it was served")
		return nil
	})
	var refused *statelog.Refused
	if !errors.As(err, &refused) || refused.Code != statelog.RefuseBehind || db.reads.Load() != 2 {
		t.Fatalf("= %v after %d transactions, want %s after two", err, db.reads.Load(), statelog.RefuseBehind)
	}
}

// THE SECOND TRY WAITS FOR THE FIRST ONE'S BARRIER, which every write acknowledged before the
// read began is below: another would cost the log a second quorum round for the same answer.
//
// Mutation: forget what the first try paid, and two barriers are appended.
func TestAReadThatBeginsAgainAppendsNoSecondBarrier(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	log := &countingBarriers{Appender: h.log}
	index, err := statelog.NewReadIndex(probeDomain{}, specOf(probeDomain{}), log, members(1), testSigner(t, probeDomain{}),
		noCeiling(t), probeEncode, h.gen.Load, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, db, _ := oneFileRig(t, index, func(read int64) bool { return read == 1 })
	if _, err = r.Read(t.Context(), pointQuery(statelog.ReadLinearizable), func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("a linearizable read over the swap: %v", err)
	}
	if db.reads.Load() != 2 || log.appended.Load() != 1 {
		t.Fatalf("%d transactions and %d barriers, want 2 and 1", db.reads.Load(), log.appended.Load())
	}
}

// countingBarriers counts what a read index appends.
type countingBarriers struct {
	statelog.Appender
	appended atomic.Int64
}

func (c *countingBarriers) Append(ctx context.Context, subject, msgID string, expect *uint64, body []byte) (uint64, bool, error) {
	c.appended.Add(1)
	return c.Appender.Append(ctx, subject, msgID, expect, body)
}

// replacesFile has the harness's file replaced by one that ends before at and lacks its
// operations, the moment the case says so: once, or at every turn.
func (h *harness) replacesFile(at statelog.Position) {
	h.rows.opens.Add(1)
	h.applier.mu.Lock()
	defer h.applier.mu.Unlock()
	h.applier.ops = map[string]statelog.OpEntry{}
	h.applier.committed = statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: at.Seq - 1}
}

// AN OPERATION SENT AGAIN IS NOT AN ERROR BECAUSE A SNAPSHOT CAME IN BETWEEN. Its record is on
// the log and the wait for it had ended, but the ledger that is read then is the snapshot's,
// without its row: it is asked for again, and `pending` where these rows don't get there. Under
// a file that is replaced again nothing is concluded from it: `unknown`, to be sent once more.
//
// Mutation: read the ledger without asking for one file, and the answer is an error that calls
// the log's contract broken.
func TestAnOperationSentAgainOverAReplacedFileIsPending(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]statelog.Outcome{"once": statelog.OutcomePending, "each time": statelog.OutcomeUnknown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			always := want == statelog.OutcomeUnknown
			h := newHarness(t)
			first, err := h.write(probeSubject("a"), "op-1", "x")
			if err != nil || first.Outcome != statelog.OutcomeApplied {
				t.Fatalf("the first write = %+v (%v)", first, err)
			}
			// THESE ROWS LACK IT ALREADY, so it is decided again and the broker collapses it. The
			// reads of the ledger after that are the resolution's.
			h.applier.mu.Lock()
			h.applier.ops, h.applier.auto = map[string]statelog.OpEntry{}, false
			asked := 0
			h.applier.beforeOp = func() error {
				if asked++; asked == 2 {
					h.replacesFile(first.Position)
				}
				if always && asked >= 2 {
					h.rows.opens.Add(1)
					h.applier.advance(first.Position)
				}
				return nil
			}
			h.applier.mu.Unlock()

			got, err := h.write(probeSubject("a"), "op-1", "x")
			if err != nil || got.Outcome != want || !always && got.Position != first.Position {
				t.Fatalf("sent again = %+v (%v) after %d reads of the ledger, want %s", got, err, asked, want)
			}
		})
	}
}

// A WRITE IS DECIDED FROM ROWS ITS CALLER'S LAST ONE IS IN, and refused `behind` where a
// snapshot that lacks it was put in place between the wait and the decision.
//
// Mutation: wait for the session once, before the rounds, and it is decided from the older rows.
func TestAWriteDecidedOverAReplacedFileWaitsForItsSessionAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first, err := h.write(probeSubject("a"), "op-1", "x")
	if err != nil {
		t.Fatal(err)
	}
	before := h.appends.appends.Load()
	h.applier.mu.Lock()
	h.applier.stalled = true // a wait it has to make isn't answered
	h.applier.mu.Unlock()
	h.rows.mu.Lock()
	h.rows.afterSnapshot = func() {
		if h.rows.opens.Load() == 0 {
			h.replacesFile(first.Position)
		}
	}
	h.rows.mu.Unlock()
	res, err := h.pub.Publish(t.Context(), statelog.Request{
		Subject: probeSubject("b"), Scope: statelog.ScopeSet{Paths: []string{"object/b"}}, OpID: "op-2",
		Pattern: statelog.PatternArbitrated, Session: first.Position,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			return statelog.Decision{Payload: probeRecord(stamp, probeSubject("b"),
				statelog.ScopeSet{Paths: []string{"object/b"}}, "op-2", "y"), Version: 1}, nil
		},
	})
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonBehind || h.appends.appends.Load() != before {
		t.Fatalf("= %+v (%v) after %d appends, want refused %s with nothing appended", res, err,
			h.appends.appends.Load()-before, statelog.ReasonBehind)
	}
}

// AND FROM ROWS THAT HOLD THE WHOLE LOG where it asks for that, over a replaced file too, with
// one barrier for all its rounds.
//
// Mutations: wait for the log's end once, before the rounds; or ask for it in each.
func TestAWriteDecidedOnTheWholeLogOverAReplacedFileWaitsAgain(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]bool{"the new file gets there": false, "it doesn't": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			first, err := h.write(probeSubject("a"), "op-1", "x")
			if err != nil {
				t.Fatal(err)
			}
			h.rows.mu.Lock()
			h.rows.afterSnapshot = func() {
				if h.rows.opens.Load() == 0 {
					h.replacesFile(first.Position)
					h.applier.mu.Lock()
					h.applier.stalled = behind
					h.applier.mu.Unlock()
				}
			}
			h.rows.mu.Unlock()
			barriers := &countingBarriers{Appender: h.log}
			write := sessionWrite(probeSubject("b"), "op-2", statelog.Position{}, func() {})
			write.WholeLog = true
			before := h.appends.appends.Load()
			_, err = provedBy(t, h, barriers).Publish(t.Context(), write)
			var refused *statelog.Unavailable
			if behind != (errors.As(err, &refused) && refused.Reason == statelog.ReasonBehind) || !behind && err != nil ||
				behind && h.appends.appends.Load() != before || barriers.appended.Load() != 1 {
				t.Errorf("= %v after %d appends and %d barriers, want refused behind with nothing appended: %v, and one barrier",
					err, h.appends.appends.Load()-before, barriers.appended.Load(), behind)
			}
		})
	}
}

// OVER TWO SWAPS A WRITE SAYS WHAT IS KNOWN OF IT: `behind`, with nothing appended, where it was
// still being decided, and `pending` at its place where its own record is on the log.
//
// Mutation: answer either with the bare error, or the second as `unknown`.
func TestAWriteOverTwoSwapsSaysWhatIsKnown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rows.mu.Lock()
	h.rows.afterSnapshot = func() { h.rows.opens.Add(1) }
	h.rows.mu.Unlock()
	res, err := h.write(probeSubject("a"), "op-1", "x")
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonBehind || h.appends.appends.Load() != 0 {
		t.Errorf("being decided = %+v (%v) after %d appends, want refused %s", res, err, h.appends.appends.Load(), statelog.ReasonBehind)
	}

	h = newHarness(t)
	h.applier.mu.Lock()
	h.applier.beforeOp = func() error {
		if h.appends.appends.Load() > 0 {
			h.rows.opens.Add(1)
		}
		return nil
	}
	h.applier.mu.Unlock()
	if res, err = h.write(probeSubject("a"), "op-1", "x"); err != nil || res.Outcome != statelog.OutcomePending || res.Position.Seq == 0 {
		t.Errorf("once appended = %+v (%v), want %s at its place", res, err, statelog.OutcomePending)
	}
}

// ANOTHER NODE'S COPY IS VOUCHED FOR BY ONE FILE'S ROWS: its writer's eviction is in the rows
// the node now has, though not in those it had when it looked how far they reach.
//
// Mutation: resolve without asking for one file, and it is `pending` though no node applies it.
func TestACopyIsNotVouchedForByAFileThatIsGone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	at := peerCopy(t, h, "node-b", "op-1")
	h.applier.mu.Lock()
	h.applier.applyErr = context.DeadlineExceeded // the wait for the record ends without it
	h.applier.mu.Unlock()
	h.gates.mu.Lock()
	h.gates.afterAsked = func(asked int) {
		if asked == 1 {
			h.rows.opens.Add(1)
			h.gates.writer, h.gates.reason, h.gates.gated = "node-b", statelog.ReasonEvicted, true
		}
	}
	h.gates.mu.Unlock()
	res, err := h.write(probeSubject("a"), "op-1", "mine")
	if err != nil || res.Outcome != statelog.OutcomeUnknown {
		t.Fatalf("collapsed onto the copy at %s = %+v (%v), want unknown", at, res, err)
	}
}

// THE ROWS A WRITE IS DECIDED ON COUNT THE FILE ITSELF, so a decision is held to the one its
// caller's own last write was waited for in.
//
// Mutation: count nothing in [statelog.SnapshotRows].
func TestTheRowsOfADecisionCountTheFilesOpenings(t *testing.T) {
	t.Parallel()
	node, estate := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Error(err)
		}
	})
	rows, err := statelog.NewRows(estate.Reader(), probeDomain{}, specOf(probeDomain{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := rows.Opening()
	if err := node.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	if _, err := node.OpenReplicated(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if after := rows.Opening(); after != before+1 {
		t.Errorf("the rows count opening %d after a swap, and %d before it", after, before)
	}
}
