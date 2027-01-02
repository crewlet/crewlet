package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// ---- a log that diverged from the rows -------------------------------- //
//
// A broker restored from an older copy keeps its stream and creation instant;
// once it is written past a newer node's checkpoint its end looks ordinary, and
// only the RECORD at the checkpoint's sequence, which the checkpoint names,
// separates it: another record there is a second history these rows must never
// be applied on top of.

// otherHistory is the broker instant of a record written to a restored log after
// the restore — at a sequence a node had already consumed a different record at.
var otherHistory = time.Date(2031, 4, 2, 3, 0, 0, 418_226_000, time.UTC)

// appliedThrough runs a fresh harness through records 1..n.
func appliedThrough(t *testing.T, n uint64) *applyHarness {
	t.Helper()
	h := newApplyHarness(t, probeDomain{})
	for seq := uint64(1); seq <= n; seq++ {
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
	}
	if err := h.run(n); err != nil {
		t.Fatalf("run through %d: %v", n, err)
	}
	return h
}

// storedAtOf reads the record the committed checkpoint row names.
func storedAtOf(t *testing.T, db store.ReplicatedHandle) time.Time {
	t.Helper()
	cp, found, err := statelog.CheckpointOf(t.Context(), db, probeStream)
	if err != nil || !found {
		t.Fatalf("read the checkpoint: %v (found %v)", err, found)
	}
	return cp.StoredAt
}

// appliedAt reports whether the probe applier ever applied a record at seq.
func appliedAt(h *applyHarness, seq uint64) bool {
	for _, p := range h.applier.seen() {
		if p.Seq == seq {
			return true
		}
	}
	return false
}

// THE CHECKPOINT NAMES THE RECORD IT STANDS ON, in the same transaction as the
// rows — and a batch of nothing but redeliveries leaves it naming the same one.
//
// Without it nothing can tell a restored log written past this node's rows from
// the history they came from, because every sequence term reads healthy.
func TestACheckpointNamesTheRecordItStandsOn(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	if got := storedAtOf(t, h.estate); !got.Equal(probeStoredAt(3)) {
		t.Fatalf("the checkpoint at 3 names the record stored at %s, want the one "+
			"consumed there, %s", got, probeStoredAt(3))
	}
	// REDELIVERIES ONLY: the checkpoint and the record it names stay at the
	// one consumed at 3, never the run's own tail or none. Delivered to a loop
	// already reading: one begins past its checkpoint.
	fetched := h.fetch.fetchCount()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	errs := make(chan error, 1)
	go func() { errs <- h.runner.Run(ctx) }()
	until(t, "the loop reading the log", func() bool { return h.fetch.fetchCount() > fetched })
	h.fetch.offer(2, env(2, "edit", "2", "op-2", nil))
	h.fetch.offer(3, env(3, "edit", "3", "op-3", nil))
	for h.fetch.ackCount(3) < 2 && ctx.Err() == nil {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-errs
	if h.fetch.ackCount(3) < 2 {
		t.Fatal("the redelivery was never consumed")
	}
	if got := storedAtOf(t, h.estate); !got.Equal(probeStoredAt(3)) {
		t.Fatalf("after a run of redeliveries the checkpoint at 3 names %s, want %s",
			got, probeStoredAt(3))
	}
	// AND A RUN PAST IT names the record it moved to.
	h.fetch.offer(4, env(4, "edit", "4", "op-4", nil))
	if err := h.run(4); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := storedAtOf(t, h.estate); !got.Equal(probeStoredAt(4)) {
		t.Fatalf("the checkpoint at 4 names %s, want %s", got, probeStoredAt(4))
	}
}

// A RESTORED LOG WRITTEN PAST A RUNNING NODE'S CHECKPOINT IS NEVER APPLIED.
//
// The node refused its checkpoint past the restored log's end; then a peer
// whose rows were not ahead wrote the log past it. The end reaching the
// checkpoint again must not let that history through: the loop verifies the
// record at the checkpoint before applying past it, stops, and no later
// reading of the end clears the verdict.
func TestARestoredLogWrittenPastTheCheckpointIsNeverApplied(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Committed()
	stance := h.runner.Stance()

	// ONE LOOP, RUNNING ACROSS THE RESTORE: its start verified the checkpoint
	// against its own history, so only the reading below leaves it owing
	// another look.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	errs := make(chan error, 1)
	fetched := h.fetch.fetchCount()
	go func() { errs <- h.runner.Run(ctx) }()
	for h.fetch.fetchCount() <= fetched && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}

	// THE RESTORE: the log ends at 2, below the checkpoint.
	h.fetch.endAt(2)
	if established, _ := h.runner.ObserveEnd(stance, 2); !established {
		t.Fatal("a log ending below the checkpoint established nothing")
	}
	// AND THE WRITE PAST IT, by a node whose rows were at 2: another record
	// at 3, and one at 4.
	h.fetch.rewrite(3, otherHistory)
	h.fetch.endAt(4)
	if _, reached := h.runner.ObserveEnd(h.runner.Stance(), 4); !reached {
		t.Fatal("the end reaching the checkpoint did not clear the end's verdict")
	}
	h.fetch.offerStored(4, otherHistory.Add(time.Second), env(4, "edit", "4", "op-other-4", nil))

	var err error
	select {
	case err = <-errs:
	case <-ctx.Done():
		t.Fatal("the loop never stopped on the other history")
	}
	if !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("the loop over a log written past its checkpoint in another "+
			"history returned %v, want the divergence stop", err)
	}
	if appliedAt(h, 4) {
		t.Fatal("the record the other history wrote at 4 was applied on top of " +
			"these rows")
	}
	if got := h.runner.Committed(); got != at {
		t.Fatalf("the checkpoint moved to %s, want it held at %s", got, at)
	}
	if !errors.Is(h.runner.StreamIdentity(), statelog.ErrLogDiverged) || !h.runner.Diverged() {
		t.Fatalf("the identity is %v — reads and writes must refuse on the "+
			"divergence", h.runner.StreamIdentity())
	}
	for _, want := range []string{"at sequence 3", "reanchor", "restored"} {
		if msg := h.runner.StreamIdentity().Error(); !strings.Contains(msg, want) {
			t.Errorf("the refusal %q does not name %q", msg, want)
		}
	}

	// STICKY: no reading of the end clears it, and a re-run over the same
	// rows stops at once, even reading from a member that does not reach the
	// checkpoint and so could not find the divergence itself.
	h.runner.ObserveEnd(stance, 10)
	if !errors.Is(h.runner.StreamIdentity(), statelog.ErrLogDiverged) {
		t.Fatal("a later reading of the end cleared the divergence")
	}
	h.fetch.endAt(2)
	again, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if err := h.runner.Run(again); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("a re-run over the same rows returned %v, want the divergence stop", err)
	}
	if appliedAt(h, 4) {
		t.Fatal("a re-run applied the other history")
	}
}

// A STALE MEMBER'S END THAT CATCHES UP ON THE SAME RECORD RESUMES.
//
// The refusal of a checkpoint past the end must lift when the end was only one
// member's view: the loop verifies the record at the checkpoint, finds the one
// it consumed, and applies what follows.
func TestAStaleEndThatCatchesUpOnTheSameRecordResumes(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Stance()
	if established, _ := h.runner.ObserveEnd(at, 2); !established {
		t.Fatal("a stale end established nothing")
	}
	h.fetch.offer(4, env(4, "edit", "4", "op-4", nil))
	h.runner.ObserveEnd(h.runner.Stance(), 4)
	if err := h.run(4); err != nil {
		t.Fatalf("the loop over the same history: %v", err)
	}
	if !appliedAt(h, 4) {
		t.Fatal("the next record of the same history was not applied")
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("the identity is %v after the same history resumed", err)
	}
}

// A BOOT ON A LOG ALREADY WRITTEN PAST THE CHECKPOINT STOPS BEFORE APPLYING.
//
// The embedded broker runs in the engine's process, so restoring its store IS
// a restart, and a node booting after a peer wrote the restored log past its
// rows never sees its checkpoint past any end. The loop's start verifies the
// record at the checkpoint before it fetches.
func TestABootOnALogAlreadyWrittenPastTheCheckpointStopsBeforeApplying(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Committed()

	// THE NEXT BOOT: the same rows, and a log holding another record at 3
	// and one past it.
	h.rebuild(probeDomain{}, time.Time{})
	h.fetch.offerStored(3, otherHistory, env(3, "edit", "3", "op-other-3", nil))
	h.fetch.offerStored(4, otherHistory.Add(time.Second), env(4, "edit", "4", "op-other-4", nil))

	if err := h.run(4); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("a boot on a log written past its checkpoint returned %v, want "+
			"the divergence stop", err)
	}
	if appliedAt(h, 4) {
		t.Fatal("the boot applied the other history's record at 4")
	}
	if got := h.runner.Committed(); got != at {
		t.Fatalf("the checkpoint moved to %s, want %s", got, at)
	}
}

// A BOOT ON A LOG WRITTEN EXACTLY TO THE CHECKPOINT REFUSES AT ONCE.
//
// Nothing past the checkpoint is delivered, so a loop that verified only before
// its first record would serve every read and write from diverged rows until
// the heartbeat looked. Its start verifies instead.
func TestABootOnALogWrittenExactlyToTheCheckpointRefusesAtOnce(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	h.rebuild(probeDomain{}, time.Time{})
	h.fetch.offerStored(1, probeStoredAt(1), env(1, "edit", "1", "op-1", nil))
	h.fetch.offerStored(3, otherHistory, env(3, "edit", "3", "op-other-3", nil))

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := h.runner.Run(ctx); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("a boot on a log written exactly to its checkpoint returned %v, "+
			"want the divergence stop", err)
	}
	if !errors.Is(h.runner.StreamIdentity(), statelog.ErrLogDiverged) {
		t.Fatalf("the identity is %v, want the divergence", h.runner.StreamIdentity())
	}
}

// A LOG WRITTEN EXACTLY TO THE CHECKPOINT IS FOUND WITHOUT A RECORD PAST IT.
//
// With nothing past the checkpoint for the loop to verify before, the
// heartbeat's verification finds it, once: a line on every beat would bury the
// one that matters.
func TestALogWrittenExactlyToTheCheckpointIsFoundByTheHeartbeat(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	h.fetch.rewrite(3, otherHistory)

	established, err := h.runner.VerifyCheckpoint(t.Context())
	if err != nil || !errors.Is(established, statelog.ErrLogDiverged) {
		t.Fatalf("VerifyCheckpoint = (%v, %v), want the divergence established", established, err)
	}
	read := h.runner.Identity()
	if !read.Diverged || !errors.Is(read.Err, statelog.ErrLogDiverged) {
		t.Fatalf("the identity reads %+v, want the divergence", read)
	}
	if established.Error() != read.Err.Error() {
		t.Errorf("the verdict handed over reads %q and the identity %q: the line "+
			"logging it must name what refusals name", established, read.Err)
	}
	if established, _ := h.runner.VerifyCheckpoint(t.Context()); established != nil {
		t.Fatal("the divergence was established twice, so its line would repeat on every beat")
	}

	// AND THE SAME RECORD IS NOTHING: a node whose log is its own history
	// is never told otherwise.
	clean := appliedThrough(t, 3)
	if established, err := clean.runner.VerifyCheckpoint(t.Context()); established != nil || err != nil {
		t.Fatalf("VerifyCheckpoint on the node's own history = (%v, %v)", established, err)
	}
	if err := clean.runner.StreamIdentity(); err != nil {
		t.Fatalf("the identity of a node on its own history is %v", err)
	}
}

// A DIVERGENCE IS HANDED OVER WITH THE FINDING IT WAS JUDGED BY.
//
// A reanchor clears every identity verdict at once, and one can land while the
// verification records the verdict it just reached, before it returns. The
// line naming the finding reads it from the answer: a second reading of the
// runner finds nothing by then, and the heartbeat that read it ended the
// process on a nil error.
func TestADivergenceIsHandedOverWithTheFindingItWasJudgedBy(t *testing.T) {
	t.Parallel()
	// The verification asks the clock while it records its verdict, with
	// the runner's lock released: the reanchor runs there, once.
	var reanchor atomic.Pointer[func()]
	h := newApplyHarnessWith(t, probeDomain{}, func(d *statelog.RunnerDeps) {
		d.Now = func() time.Time {
			if f := reanchor.Swap(nil); f != nil {
				(*f)()
			}
			return time.Now()
		}
	})
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
	}
	if err := h.run(3); err != nil {
		t.Fatalf("run through 3: %v", err)
	}
	at := h.runner.Committed()
	h.fetch.rewrite(3, otherHistory)
	moved := statelog.Position{Stream: at.Stream, Generation: at.Generation + 1, Seq: at.Seq}
	inside := func() {
		if err := h.runner.Reanchored(statelog.Checkpoint{At: moved, KeyedTo: otherHistory, StoredAt: otherHistory}); err != nil {
			t.Errorf("reanchor inside the verification: %v", err)
		}
	}
	reanchor.Store(&inside)

	established, err := h.runner.VerifyCheckpoint(t.Context())
	if reanchor.Load() != nil {
		t.Fatal("the verification never asked the clock, so the reanchor never " +
			"landed inside it")
	}
	if err != nil {
		t.Fatalf("VerifyCheckpoint: %v", err)
	}
	if read := h.runner.Identity(); read.Err != nil || read.Diverged {
		t.Fatalf("after the reanchor the runner reads %+v, want every verdict "+
			"cleared — the window this case is about", read)
	}
	if !errors.Is(established, statelog.ErrLogDiverged) {
		t.Fatalf("VerifyCheckpoint handed over %v, want the divergence it found "+
			"before the reanchor cleared it", established)
	}
	for _, want := range []string{"at sequence 3", "reanchor", "restored"} {
		if !strings.Contains(established.Error(), want) {
			t.Errorf("the verdict %q does not name %q", established, want)
		}
	}
}

// A FETCH THAT FAILED IS FOLLOWED BY A VERIFICATION.
//
// A broker restored under a RUNNING node takes its consumer with it, so the
// loop sees a failed fetch, and whatever follows past the checkpoint may be the
// other history whether or not any reading found the end below it.
func TestAFetchThatFailedIsFollowedByAVerification(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Committed()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	errs := make(chan error, 1)
	fetched := h.fetch.fetchCount()
	go func() { errs <- h.runner.Run(ctx) }()
	// THE LOOP IS FETCHING, so its start has verified the checkpoint, and
	// only the failure below can leave it owing another look.
	for h.fetch.fetchCount() <= fetched && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	// THE FAILURE FIRST, so the loop meets it before it meets the record:
	// the probe broker answers its next fetch with an error.
	h.fetch.mu.Lock()
	h.fetch.failures = 1
	h.fetch.mu.Unlock()
	h.fetch.rewrite(3, otherHistory)
	h.fetch.offerStored(4, otherHistory.Add(time.Second), env(4, "edit", "4", "op-other-4", nil))

	select {
	case err := <-errs:
		if !errors.Is(err, statelog.ErrLogDiverged) {
			t.Fatalf("the loop returned %v, want the divergence stop", err)
		}
	case <-ctx.Done():
		t.Fatal("the loop never stopped on the other history")
	}
	if appliedAt(h, 4) || h.runner.Committed() != at {
		t.Fatalf("the loop applied past its checkpoint after a failed fetch (at %s)",
			h.runner.Committed())
	}
}

// A REANCHOR ENDS THE DIVERGENCE, AND A JOIN THAT REPLACED NOTHING DOES NOT.
//
// The reanchor's checkpoint names the log's own record, so rows and log are one
// history again. A join that installed a donor's rows moves the checkpoint and
// the loop judges it afresh; one that installed nothing leaves the diverged
// rows, and clearing the verdict there would let a write through first.
func TestAReanchorEndsTheDivergenceAndAJoinThatReplacedNothingDoesNot(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	diverge := func(t *testing.T) *applyHarness {
		t.Helper()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, live)
		for seq := uint64(1); seq <= 3; seq++ {
			h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
		}
		if err := h.run(3); err != nil {
			t.Fatalf("run: %v", err)
		}
		h.fetch.rewrite(3, otherHistory)
		if established, err := h.runner.VerifyCheckpoint(t.Context()); err != nil ||
			!errors.Is(established, statelog.ErrLogDiverged) {
			t.Fatalf("VerifyCheckpoint = (%v, %v)", established, err)
		}
		return h
	}

	t.Run("a join that replaced nothing", func(t *testing.T) {
		t.Parallel()
		h := diverge(t)
		if err := h.runner.Rejoined(h.runner.Committed(), live, live); err != nil {
			t.Fatalf("Rejoined: %v", err)
		}
		if !errors.Is(h.runner.StreamIdentity(), statelog.ErrLogDiverged) {
			t.Fatalf("a join that left the same checkpoint cleared the divergence: %v",
				h.runner.StreamIdentity())
		}
	})
	t.Run("a join that installed a donor's checkpoint", func(t *testing.T) {
		t.Parallel()
		h := diverge(t)
		donor := h.runner.Committed()
		donor.Seq = 2
		if err := h.runner.Rejoined(donor, live, live); err != nil {
			t.Fatalf("Rejoined: %v", err)
		}
		if err := h.runner.StreamIdentity(); err != nil {
			t.Fatalf("a join onto another checkpoint kept a verdict about the old "+
				"one: %v", err)
		}
	})
	t.Run("a reanchor", func(t *testing.T) {
		t.Parallel()
		h := diverge(t)
		at := statelog.Position{Stream: probeStream, Generation: 2, Seq: 3}
		if err := h.runner.Reanchored(statelog.Checkpoint{At: at, KeyedTo: live, StoredAt: otherHistory}); err != nil {
			t.Fatalf("Reanchored: %v", err)
		}
		if err := h.runner.StreamIdentity(); err != nil || h.runner.Diverged() {
			t.Fatalf("after the reanchor the identity is %v", err)
		}
		// THE NEW CHECKPOINT NAMES THE LOG'S RECORD, so verifying it is
		// the log's own history.
		if established, err := h.runner.VerifyCheckpoint(t.Context()); established != nil || err != nil {
			t.Fatalf("VerifyCheckpoint after the reanchor = (%v, %v)", established, err)
		}
	})
}

// THE VERDICT IS KEPT IN THE NODE'S OWN FILE, AND NOTHING ELSE IS ACCEPTED IN
// ITS PLACE.
//
// [TestADivergenceSurvivesARestartAfterTheLogLosesItsRecord] is what the
// node's file buys; this stops the replicated estate, which lacks the verdict's
// table and which an adoption replaces, being handed as it. Its handle fails
// the build; its database satisfies the interface, so the runner refuses it on
// what Estate answers.
func TestOnlyTheNodesOwnFileIsTheRunnersNodeEstate(t *testing.T) {
	t.Parallel()
	node := reflect.TypeFor[statelog.NodeEstate]()
	if reflect.TypeFor[store.ReplicatedHandle]().Implements(node) {
		t.Error("the replicated estate's handle satisfies statelog.NodeEstate, " +
			"so the runtime can hand it as the node's own file and the build " +
			"says nothing")
	}
	if !reflect.TypeFor[*store.DB]().Implements(node) {
		t.Fatal("the node's own store does not satisfy statelog.NodeEstate")
	}

	h := newApplyHarness(t, probeDomain{})
	replicated, err := h.estate.DB()
	if err != nil {
		t.Fatalf("the harness's replicated estate: %v", err)
	}
	for _, c := range []struct {
		name   string
		node   statelog.NodeEstate
		refuse bool
	}{
		{"the node's own file", h.db, false},
		{"the replicated estate's database", replicated, true},
	} {
		_, err := statelog.NewRunner(statelog.RunnerDeps{
			Domain: probeDomain{}, Spec: specOf(probeDomain{}),
			Verifier: testVerifier(t, probeDomain{}), Applier: h.applier,
			Fetch: h.fetch, Log: h.fetch, Node: c.node, DB: h.estate,
			Metrics: h.metrics,
		})
		if got := err != nil; got != c.refuse {
			t.Errorf("NewRunner with %s as the node's estate: err = %v, want "+
				"refused = %v", c.name, err, c.refuse)
		}
	}
}

// A CHECKPOINT A REANCHOR PLACED WHERE THE LOG HELD NO RECORD IS COMPARED WITH
// NOTHING — AND IS UNREACHED PAST THE LOG'S END, EXACTLY AS A NAMED ONE IS.
//
// A reanchor names no record where the log holds none (below a rebuilt
// stream's first record, or a skipped sequence), so the checkpoint is settled
// and the first batch committed names its own record. An end below it is
// still refused, or a member that has not caught up would have its records
// applied past a checkpoint it does not reach.
func TestACheckpointThatNamesNoRecordIsComparedWithNothing(t *testing.T) {
	t.Parallel()
	live := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	// THE REANCHOR, at a sequence the log holds no record at.
	at := statelog.Position{Stream: probeStream, Generation: 2, Seq: 5}
	next := func(h *applyHarness) {
		e := env(6, "edit", "6", "op-6", nil)
		e.Gen = at.Generation
		h.fetch.offer(6, e)
	}
	// THE ROW THE REANCHOR COMMITS, naming no record, and a runner built
	// over it as a restarted node builds one.
	reanchored := func(t *testing.T) *applyHarness {
		t.Helper()
		h := appliedThrough(t, 3)
		if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `
				UPDATE statelog_cursor SET generation = ?, seq = ?, stored_at = 0,
					stream_created_at = ?
				WHERE stream = ?`,
				int64(at.Generation), int64(at.Seq), store.EncodeTime(live), probeStream)
			return err
		}); err != nil {
			t.Fatalf("place the reanchor's checkpoint: %v", err)
		}
		placeReanchor(t, h.estate, at.Generation, 1, 0, statelog.Opener{})
		h.rebuild(probeDomain{}, live)
		if got := h.runner.Committed(); got != at {
			t.Fatalf("the runner stands at %s, want the reanchor's %s", got, at)
		}
		return h
	}

	t.Run("at a sequence the log holds no record at, it is settled and the next batch names its own", func(t *testing.T) {
		t.Parallel()
		h := reanchored(t)
		next(h)
		if established, err := h.runner.VerifyCheckpoint(t.Context()); established != nil || err != nil {
			t.Fatalf("VerifyCheckpoint at a sequence the log holds nothing at = (%v, %v), "+
				"want nothing established", established, err)
		}
		if err := h.run(6); err != nil {
			t.Fatalf("the loop past a checkpoint that names nothing: %v", err)
		}
		if got := storedAtOf(t, h.estate); !got.Equal(probeStoredAt(6)) {
			t.Fatalf("the checkpoint names %s after a batch, want %s", got, probeStoredAt(6))
		}
	})

	t.Run("past the log's end, it is unreached and nothing past it is applied", func(t *testing.T) {
		t.Parallel()
		h := reanchored(t)
		next(h)
		// ONE MEMBER'S VIEW: the log ends below the checkpoint although
		// a record past it is delivered.
		h.fetch.endAt(4)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		err := h.runner.Run(ctx)
		cancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			t.Fatalf("the loop over a log ending below the checkpoint returned %v", err)
		}
		if appliedAt(h, 6) || h.runner.Committed() != at {
			t.Fatalf("the loop applied past a checkpoint the log does not reach "+
				"(at %s) — a checkpoint naming nothing is unreached there exactly "+
				"as a named one is", h.runner.Committed())
		}
		// AND ONCE THE END REACHES IT, the loop goes on over the record
		// redelivered, since the first run never acknowledged it.
		h.fetch.endAt(6)
		next(h)
		if err := h.run(6); err != nil {
			t.Fatalf("the loop once the log reached the checkpoint: %v", err)
		}
	})

	// A REDELIVERY AT THE CHECKPOINT NAMES NOTHING: a restored broker
	// redelivers whichever history it holds there, and naming the checkpoint
	// by it would adopt that record as the one this node consumed, so every
	// later comparison would read settled.
	t.Run("a redelivery at its sequence names nothing", func(t *testing.T) {
		t.Parallel()
		h := reanchored(t)
		e := env(5, "edit", "5", "op-5", nil)
		e.Gen = at.Generation
		h.fetch.offerStored(5, otherHistory, e)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		errs := make(chan error, 1)
		go func() { errs <- h.runner.Run(ctx) }()
		for h.fetch.ackCount(5) < 1 && ctx.Err() == nil {
			time.Sleep(2 * time.Millisecond)
		}
		cancel()
		<-errs
		if h.fetch.ackCount(5) < 1 {
			t.Fatal("the redelivery was never consumed")
		}
		if got := storedAtOf(t, h.estate); !got.IsZero() {
			t.Fatalf("a redelivery named the checkpoint by the log's record, %s — what a "+
				"restored consumer redelivers is whichever history the log holds", got)
		}
	})
}

// A PEER'S TRUNCATION IS THE RUNNER'S WRITE FENCE, NOT ITS IDENTITY.
//
// A reading of the register that finds a peer holding records the log lost is
// established once and cleared once, so each of its two lines is written once;
// it refuses writes (Truncated) and leaves reads alone (StreamIdentity), since
// this node's rows are the log's own history; and a reanchor, which puts this
// node's rows at the head of a generation of their own, ends it.
func TestAPeersTruncationIsTheRunnersWriteFenceNotItsIdentity(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	peer := &statelog.Truncation{Peer: "node-newer", Seq: 9, Last: 3}

	if established, cleared := h.runner.ObserveTruncation(h.runner.Stance(), peer); !established || cleared {
		t.Fatalf("the first reading = (established %v, cleared %v)", established, cleared)
	}
	if established, _ := h.runner.ObserveTruncation(h.runner.Stance(), peer); established {
		t.Fatal("the same reading established the truncation twice")
	}
	err := h.runner.Truncated()
	if !errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("Truncated = %v, want the truncation", err)
	}
	for _, want := range []string{"node-newer", "sequence 9", "ends at 3", "reanchor", "evict"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
	if err := h.runner.StreamIdentity(); err != nil {
		t.Fatalf("a peer's truncation refused this node's reads: %v", err)
	}

	diverged := &statelog.Truncation{Peer: "node-newer", Seq: 3, Last: 5, Diverged: true}
	h.runner.ObserveTruncation(h.runner.Stance(), diverged)
	if err := h.runner.Truncated(); err == nil ||
		!strings.Contains(err.Error(), "applied another record at 3") || !strings.Contains(err.Error(), "or held until it was trimmed") {
		t.Fatalf("a diverged peer's truncation reads %v, and a trim can have taken that record", err)
	}

	if _, cleared := h.runner.ObserveTruncation(h.runner.Stance(), nil); !cleared {
		t.Fatal("a reading that found no such peer did not clear the truncation")
	}
	if _, cleared := h.runner.ObserveTruncation(h.runner.Stance(), nil); cleared {
		t.Fatal("the truncation was cleared twice")
	}
	if err := h.runner.Truncated(); err != nil {
		t.Fatalf("Truncated after clearing = %v", err)
	}

	h.runner.ObserveTruncation(h.runner.Stance(), peer)
	at := statelog.Position{Stream: probeStream, Generation: 2, Seq: 3}
	if err := h.runner.Reanchored(statelog.Checkpoint{At: at, KeyedTo: time.Now(), StoredAt: probeStoredAt(3)}); err != nil {
		t.Fatalf("Reanchored: %v", err)
	}
	if err := h.runner.Truncated(); err != nil {
		t.Fatalf("after a reanchor the truncation still refuses: %v", err)
	}
}

// A RUNNER STANDS AT ITS CHECKPOINT FROM THE MOMENT IT IS BUILT.
//
// The heartbeat publishes its position and verifies the checkpoint's record
// before the loop loads the row; at sequence 0 a node past a restored log's
// end, or diverged from it, would look like one at the beginning, and the
// verification would compare nothing, since a zero sequence names no record.
func TestARunnerStandsAtItsCheckpointBeforeItsLoopRuns(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Committed()

	h.rebuild(probeDomain{}, time.Time{})
	if got := h.runner.Committed(); got != at {
		t.Fatalf("a runner built over rows at %s stands at %s before its loop has "+
			"run — the heartbeat would publish that to the fleet", at, got)
	}
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
	}
	h.fetch.rewrite(3, otherHistory)
	established, err := h.runner.VerifyCheckpoint(t.Context())
	if err != nil || !errors.Is(established, statelog.ErrLogDiverged) {
		t.Fatalf("VerifyCheckpoint before the loop ran = (%v, %v), want the "+
			"divergence at 3 found — the runner must name the record its "+
			"checkpoint stands on from construction", established, err)
	}

	// AND A CHECKPOINT ON ANOTHER STREAM IS REFUSED rather than stood at.
	_, err = statelog.NewRunner(statelog.RunnerDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}),
		Verifier: testVerifier(t, probeDomain{}),
		Applier:  h.applier, Fetch: h.fetch, Log: h.fetch,
		Node: h.db, DB: h.estate,
		Checkpoint: statelog.Position{Stream: "CREWLET_SOMEONE_ELSES_LOG", Generation: 1},
	})
	if !errors.Is(err, statelog.ErrWrongStream) {
		t.Fatalf("a runner handed another stream's checkpoint = %v, want %v",
			err, statelog.ErrWrongStream)
	}
}

// A DIVERGENCE SURVIVES A RESTART AFTER THE LOG HAS LOST THE RECORD IT WAS FOUND BY.
//
// Comparing again needs a record at the checkpoint's sequence, which an
// eviction the trim stopped counting, a hand purge or an older restore can
// remove. The verdict is recorded in the node estate, and a runner at the same
// checkpoint recalls it: the loop stops before applying anything, and the
// boot's verification, with no loop yet, refuses on it too.
func TestADivergenceSurvivesARestartAfterTheLogLosesItsRecord(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	at := h.runner.Committed()
	h.fetch.rewrite(3, otherHistory)
	if established, err := h.runner.VerifyCheckpoint(t.Context()); err != nil ||
		!errors.Is(established, statelog.ErrLogDiverged) {
		t.Fatalf("VerifyCheckpoint over another record at 3 = (%v, %v), want the "+
			"divergence", established, err)
	}

	// THE RESTART, over a log that holds only the other history's records
	// past the checkpoint: nothing at 3 is left to compare.
	restart := func() {
		h.rebuild(probeDomain{}, time.Time{})
		h.fetch.offerStored(4, otherHistory.Add(time.Second), env(4, "edit", "4", "op-other-4", nil))
		h.fetch.offerStored(5, otherHistory.Add(2*time.Second), env(5, "edit", "5", "op-other-5", nil))
	}
	restart()
	if err := h.run(5); !errors.Is(err, statelog.ErrLogDiverged) {
		t.Fatalf("the restarted loop returned %v, want the divergence stop — the "+
			"record at the checkpoint is gone, and the rows are still the ones the "+
			"log does not continue", err)
	}
	if appliedAt(h, 4) || appliedAt(h, 5) {
		t.Fatal("the restarted node applied the other history on top of its rows")
	}
	if got := h.runner.Committed(); got != at {
		t.Fatalf("the checkpoint moved to %s, want it held at %s", got, at)
	}

	// AND THE BOOT'S OWN VERIFICATION refuses on it: it stands between a
	// write and these rows until the loop runs.
	restart()
	if established, err := h.runner.VerifyCheckpoint(t.Context()); err != nil ||
		!errors.Is(established, statelog.ErrLogDiverged) {
		t.Fatalf("a fresh runner's VerifyCheckpoint = (%v, %v), want the recalled "+
			"divergence", established, err)
	}
	if !errors.Is(h.runner.StreamIdentity(), statelog.ErrLogDiverged) || !h.runner.Diverged() {
		t.Fatalf("the fresh runner's identity is %v, want the divergence — its "+
			"reads and writes, and the position it publishes, turn on it",
			h.runner.StreamIdentity())
	}
}

// ROWS THAT CAN'T SAY ANY MORE WHERE THEY ARE KEEP THE DIVERGENCE FOUND OF THEM, though the log has lost the record it was found by
// and the node was started since. Known by the last record they read, they may have stood on a barrier past it, and a verdict about
// rows that others replaced isn't about them. Nothing removes what is recorded until they say where they are.
//
// Mutations: recall, or remove, by the beginning that such rows name; ask for the very record that they last read.
func TestRowsWithoutAPlaceKeepTheirDivergence(t *testing.T) {
	t.Parallel()
	for name, barrier := range map[string]bool{"on a record": false, "on a barrier past it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := appliedThrough(t, 3)
			if barrier {
				h.fetch.offer(4, barrierEnv())
				if err := h.run(4); err != nil {
					t.Fatal(err)
				}
			}
			at := h.runner.Committed()
			newest, found, err := statelog.NewestConsumed(t.Context(), h.estate, probeDomain{})
			if err != nil || !found || newest.Seq != 3 || (at.Seq == newest.Seq) == barrier {
				t.Fatalf("the rows are at %s and last read %+v (%v, %v): the premise fails", at, newest, found, err)
			}
			h.fetch.rewrite(at.Seq, otherHistory)
			if established, err := h.runner.VerifyCheckpoint(t.Context()); err != nil || !errors.Is(established, statelog.ErrLogDiverged) {
				t.Fatalf("VerifyCheckpoint = (%v, %v), want the divergence", established, err)
			}

			h.rebuild(probeDomain{}, time.Time{})
			for seq := at.Seq + 1; seq <= at.Seq+2; seq++ {
				h.fetch.offerStored(seq, otherHistory.Add(time.Duration(seq)*time.Second), env(seq, "edit", "9", fmt.Sprintf("op-other-%d", seq), nil))
			}
			h.runner.Unplaced(t.Context(), errors.New("damaged"))
			recorded := func() (rows int) {
				if err := h.db.Read(t.Context(), func(tx *sql.Tx) error {
					return tx.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM statelog_diverged`).Scan(&rows)
				}); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			ends := statelog.LogEnds{First: at.Seq + 1, Last: at.Seq + 2}
			for who, verify := range map[string]func() (error, error){
				"the heartbeat": func() (error, error) { return h.runner.VerifyCheckpoint(t.Context()) },
				"a write":       func() (error, error) { return h.runner.VerifyCheckpointWithin(t.Context(), ends) },
			} {
				if established, err := verify(); established != nil || err != nil || h.runner.Diverged() || recorded() != 1 {
					t.Errorf("%s over such rows = (%v, %v), diverged %v, %d recorded; want it left as it is",
						who, established, err, h.runner.Diverged(), recorded())
				}
			}

			stood := coord.StoodIn{StreamCreatedAt: otherHistory.AddDate(0, -1, 0), Generation: newest.Generation, Seq: newest.Seq, StoredAt: newest.StoredAt}
			for what, c := range map[string]struct {
				to   func(*coord.StoodIn)
				want bool
			}{
				"the rows it was found of":           {func(*coord.StoodIn) {}, true},
				"rows that a reanchor put elsewhere": {func(s *coord.StoodIn) { s.Generation, s.StoredAt = s.Generation+1, otherHistory }, false},
				"a peer's, which read further":       {func(s *coord.StoodIn) { s.Seq, s.StoredAt = at.Seq+2, otherHistory }, false},
				"a peer's, of the other history":     {func(s *coord.StoodIn) { s.StoredAt = otherHistory }, false},
				"rows that nobody knows the last of": {func(s *coord.StoodIn) { *s = coord.StoodIn{} }, false},
			} {
				read := stood
				c.to(&read)
				if got, err := h.runner.DivergedSince(t.Context(), read); err != nil || got != c.want {
					t.Errorf("of %s it says diverged %v (%v), want %v", what, got, err, c.want)
				}
			}
			// A JOIN ASKS THE SAME before it replaces them.
			lost, err := statelog.RowsTheLogLost(t.Context(), h.fetch, h.db, stood.StreamCreatedAt, ends,
				statelog.LastReadAt(probeStream, stood), statelog.TrimWord{})
			if err != nil || lost == nil {
				t.Errorf("a join finds that the log lost %+v of them (%v), want what they read", lost, err)
			}

			if err := h.run(at.Seq + 2); !errors.Is(err, statelog.ErrLogDiverged) || !h.runner.Diverged() {
				t.Errorf("once they say where they are the loop ends with %v, want the divergence", err)
			}
			if err := h.db.Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `DROP TABLE statelog_diverged`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			h.rebuild(probeDomain{}, time.Time{})
			if _, err := h.runner.DivergedSince(t.Context(), stood); err == nil {
				t.Error("a database that can't be read says that the log didn't diverge")
			}
		})
	}
}

// A FAILURE BY WHICH NOBODY COMPARED THE ROWS SAYS SO, and one after they were compared doesn't: a caller that serves rows
// beside an answer it can't use would otherwise serve them on nobody's word. A verdict that is held stays one that was
// reached, however often the database refuses to record it: taken for none, its node would name a broker it can't reach in
// place of the log, and refuse the reanchor that ends it.
//
// Mutations: say it of neither failure; say it of a verdict that is held.
func TestAVerificationSaysWhetherTheRowsWereCompared(t *testing.T) {
	t.Parallel()
	var fails atomic.Bool // the node's database, from the moment the verdict is recorded
	var h *applyHarness
	drop := func() {
		if err := h.db.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `DROP TABLE statelog_diverged`)
			return err
		}); err != nil {
			t.Errorf("drop the table: %v", err)
		}
	}
	h = newApplyHarnessWith(t, probeDomain{}, func(d *statelog.RunnerDeps) {
		d.Now = func() time.Time { // asked as the verdict is recorded
			if fails.CompareAndSwap(true, false) {
				drop()
			}
			return time.Now()
		}
	})
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
	}
	if err := h.run(3); err != nil {
		t.Fatalf("run through 3: %v", err)
	}
	h.fetch.rewrite(3, otherHistory)

	fails.Store(true)
	established, err := h.runner.VerifyCheckpoint(t.Context())
	if !errors.Is(established, statelog.ErrLogDiverged) || err == nil || errors.Is(err, statelog.ErrUncompared) {
		t.Errorf("a verdict that couldn't be recorded is answered (%v, %v), want it, and the failure as one after the comparison", established, err)
	}
	if _, err := h.runner.VerifyCheckpoint(t.Context()); err == nil || errors.Is(err, statelog.ErrUncompared) {
		t.Errorf("the next verification, which can't record it either, ends with %v, want that failure and the verdict to stand", err)
	}
	h.rebuild(probeDomain{}, time.Time{}) // as after a restart: what was found is asked of the database
	if established, err := h.runner.VerifyCheckpoint(t.Context()); established != nil || !errors.Is(err, statelog.ErrUncompared) {
		t.Errorf("with a database that can't say what was found it is answered (%v, %v), want that the rows weren't compared", established, err)
	}
}

// A TRIM'S ROW THAT CAN'T BE READ LEAVES THE ROWS UNCOMPARED: they end right where the trim did, and that row alone says which
// record it removed there.
//
// Mutation: hand its failure on as the log's.
func TestRowsAtTheTrimsEdgeAreUncomparedWithoutItsRow(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	log := &timedLog{first: 6, last: 6, stored: map[uint64]time.Time{6: created.Add(6 * time.Minute)}}
	silent := errors.New("the floor's bucket didn't answer")
	_, diverged, err := statelog.CheckpointDiverged(t.Context(), log, statelog.Checkpoint{
		At: statelog.Position{Stream: "S", Generation: 1, Seq: 5}, KeyedTo: created, StoredAt: created.Add(5 * time.Minute),
	}, statelog.TrimWord{Exact: true, Of: func(context.Context, time.Time, uint64) (statelog.Removed, error) {
		return statelog.Removed{}, silent
	}})
	if diverged || !errors.Is(err, silent) || !errors.Is(err, statelog.ErrUncompared) {
		t.Errorf("rows at the trim's edge are compared with (%v, %v), want %v over %v", diverged, err, statelog.ErrUncompared, silent)
	}
}

// A CHECKPOINT MOVED BY A REANCHOR OR AN ADOPTION ENDS A RECORDED DIVERGENCE.
//
// Those two replace the rows it was found against (a reanchor moves the
// checkpoint into a new generation, an adoption installs one naming the log's
// own record), so the runner applies what follows and the row is gone; a join
// that replaced nothing, at the SAME checkpoint, keeps it.
func TestAMovedCheckpointEndsARecordedDivergence(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		move string // an UPDATE of the checkpoint row, as the event leaves it
		ends bool
	}{
		{"a join that replaced nothing", "", false},
		{"an adoption, whose checkpoint names the log's own record",
			`UPDATE statelog_cursor SET stored_at = ?`, true},
		{"a reanchor, into the next generation",
			`UPDATE statelog_cursor SET generation = 2, stored_at = ?`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := appliedThrough(t, 3)
			h.fetch.rewrite(3, otherHistory)
			if established, err := h.runner.VerifyCheckpoint(t.Context()); err != nil ||
				!errors.Is(established, statelog.ErrLogDiverged) {
				t.Fatalf("VerifyCheckpoint = (%v, %v), want the divergence", established, err)
			}
			if c.move != "" {
				if err := h.estate.Tx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.ExecContext(t.Context(), c.move, store.EncodeTime(otherHistory))
					return err
				}); err != nil {
					t.Fatalf("move the checkpoint: %v", err)
				}
			}
			h.rebuild(probeDomain{}, time.Time{})
			for seq := uint64(1); seq <= 3; seq++ {
				h.fetch.offer(seq, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
			}
			h.fetch.rewrite(3, otherHistory)
			recalled, err := h.runner.VerifyCheckpoint(t.Context())
			if err != nil {
				t.Fatalf("VerifyCheckpoint: %v", err)
			}
			if (recalled != nil) == c.ends || h.runner.Diverged() == c.ends {
				t.Fatalf("after %s the runner's divergence is %v (recalled %v), want %v",
					c.name, h.runner.Diverged(), recalled, !c.ends)
			}
			var rows int
			if err := h.db.Read(t.Context(), func(tx *sql.Tx) error {
				return tx.QueryRowContext(t.Context(),
					`SELECT COUNT(*) FROM statelog_diverged`).Scan(&rows)
			}); err != nil {
				t.Fatalf("count the recorded divergences: %v", err)
			}
			if want := map[bool]int{true: 0, false: 1}[c.ends]; rows != want {
				t.Fatalf("the node estate holds %d recorded divergence(s) after %s, "+
					"want %d", rows, c.name, want)
			}
		})
	}
}

// A TRUNCATION READING IS JUDGED AGAINST THE ROWS IT WAS ABOUT.
//
// The heartbeat's verdict reaches the runner broker round trips after its
// reading, so a reading from before a reanchor or a join must not set or clear
// the fence after it. A join into another generation ends a truncation about
// the old one; one into the same generation keeps it, since the peers and the
// log it compared are the ones those rows are on.
func TestATruncationReadingIsJudgedAgainstTheRowsItWasAbout(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 3)
	peer := &statelog.Truncation{Peer: "node-newer", Seq: 9, Last: 3}

	// A READING FROM BEFORE A REANCHOR changes nothing after it.
	before := h.runner.Stance()
	at := statelog.Position{Stream: probeStream, Generation: 2, Seq: 3}
	if err := h.runner.Reanchored(statelog.Checkpoint{At: at, KeyedTo: time.Now(), StoredAt: probeStoredAt(3)}); err != nil {
		t.Fatalf("Reanchored: %v", err)
	}
	if established, _ := h.runner.ObserveTruncation(before, peer); established ||
		h.runner.Truncated() != nil {
		t.Fatalf("a reading taken before the reanchor set the fence after it: %v",
			h.runner.Truncated())
	}

	// A CURRENT ONE ESTABLISHES IT.
	if established, _ := h.runner.ObserveTruncation(h.runner.Stance(), peer); !established {
		t.Fatal("a current reading established nothing")
	}

	// A JOIN INTO THE SAME GENERATION KEEPS IT, and a reading from before the
	// join clears nothing after it.
	stale := h.runner.Stance()
	keyed := h.runner.KeyedTo()
	if err := h.runner.Rejoined(at, keyed, keyed); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if h.runner.Truncated() == nil {
		t.Fatal("a join into the same generation cleared the truncation — the peers " +
			"and the log it compared are the ones the rows are on")
	}
	if _, cleared := h.runner.ObserveTruncation(stale, nil); cleared ||
		h.runner.Truncated() == nil {
		t.Fatal("a reading taken before the join cleared the fence after it")
	}

	// A JOIN INTO ANOTHER GENERATION ENDS IT.
	next := statelog.Position{Stream: probeStream, Generation: 3, Seq: 3}
	if err := h.runner.Rejoined(next, keyed, keyed); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if err := h.runner.Truncated(); err != nil {
		t.Fatalf("after a join into another generation the truncation still refuses: %v", err)
	}
}

// SO IS A READING OF THE LOG'S END, an append's answer among them. One about rows that a join replaced in the same generation would
// name their checkpoint, and refuse every write until the log reached it. It still ends a verdict, which is about the log, unless
// it was asked for before that was found: a write reads the end beside the heartbeat, and its answer can be the older one.
//
// Mutations: judge it by the generation alone; take none once the same rows are loaded again; let whichever comes in last end it.
func TestAReadingOfTheEndIsJudgedAgainstTheRowsItWasAbout(t *testing.T) {
	t.Parallel()
	h, keyed := appliedThrough(t, 9), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	before := h.runner.Stance()
	if err := h.runner.Rejoined(before.At, keyed, keyed); err != nil {
		t.Fatalf("Rejoined where nothing was replaced: %v", err)
	}
	if established, _ := h.runner.ObserveEnd(before, 5); !established {
		t.Fatal("a reading about the checkpoint it still has, loaded again since, established nothing")
	}
	before = h.runner.Stance()
	if err := h.runner.Rejoined(statelog.Position{Stream: probeStream, Generation: before.At.Generation, Seq: 4}, keyed, keyed); err != nil {
		t.Fatalf("Rejoined: %v", err)
	}
	if established, _ := h.runner.ObserveEnd(before, 5); established || h.runner.StreamIdentity() != nil {
		t.Fatalf("rows at 4 on a log that ends at 5 are refused for the ones before them: %v", h.runner.StreamIdentity())
	}
	if established, _ := h.runner.ObserveEnd(h.runner.Stance(), 3); !established {
		t.Fatal("a reading about the rows it has established nothing")
	}
	if _, reached := h.runner.ObserveEnd(before, 5); reached || h.runner.StreamIdentity() == nil {
		t.Fatal("an end that was asked for before the log was found short ended that verdict")
	}
	since := h.runner.Stance()
	if err := h.runner.Rejoined(since.At, keyed, keyed); err != nil {
		t.Fatalf("Rejoined at the same record: %v", err)
	}
	if _, reached := h.runner.ObserveEnd(since, 5); !reached || h.runner.StreamIdentity() != nil {
		t.Fatalf("a log that reaches the checkpoint again leaves the verdict: %v", h.runner.StreamIdentity())
	}
}

// A CHECKPOINT WHOSE RECORD IS GONE IS JUDGED BY THE NEWEST INSTANT CONSUMED. A log that
// keeps one record a subject replaces it in the ordinary course, which says nothing; a
// record below it newer than any these rows consumed was written after a restore.
//
// Mutations: a record that is gone settles it, and a restored log goes on being applied
// from above what was written since; the checkpoint's own instant in place of the newest,
// and a change of leader stops a healthy node; any answer of the search counts as newer.
func TestACheckpointWhoseRecordIsGoneIsJudgedByTheNewestInstantConsumed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// third is the instant of the record before the checkpoint's.
		third    time.Time
		since    func(f *probeFetch)
		diverged bool
	}{
		"the log goes on": {third: probeStoredAt(3), since: func(*probeFetch) {}},
		"another leader stamped the record before it later": {
			third: probeStoredAt(4).Add(500 * time.Millisecond), since: func(*probeFetch) {}},
		"the search answers a record these rows consumed": {
			third: probeStoredAt(3), since: func(f *probeFetch) { f.answer = 3 }},
		"the log was restored and written since": {
			third: probeStoredAt(3), since: func(f *probeFetch) { f.rewrite(3, otherHistory) }, diverged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newApplyHarness(t, probeDomain{})
			for seq := uint64(1); seq <= 4; seq++ {
				at := probeStoredAt(seq)
				if seq == 3 {
					at = tc.third
				}
				h.fetch.offerStored(seq, at, env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
			}
			if err := h.run(4); err != nil {
				t.Fatalf("run through 4: %v", err)
			}
			newest := probeStoredAt(4)
			if tc.third.After(newest) { //fixedwait:stated the instants the test stored its records at
				newest = tc.third
			}
			cp, _, err := statelog.CheckpointOf(t.Context(), h.estate, probeStream)
			if err != nil || !cp.StoredAt.Equal(probeStoredAt(4)) || !cp.NewestAt.Equal(newest) {
				t.Fatalf("the checkpoint is %+v, %v, want the record stored at %s and the newest at %s",
					cp, err, probeStoredAt(4), newest)
			}
			h.fetch.replacedAtFive(4)
			tc.since(h.fetch)
			established, err := h.runner.VerifyCheckpoint(t.Context())
			if err != nil || errors.Is(established, statelog.ErrLogDiverged) != tc.diverged {
				t.Errorf("VerifyCheckpoint = %v, %v, want diverged: %v", established, err, tc.diverged)
			}
		})
	}
}

// replacedAtFive drops the record at seq for a later one of its subject, at 5.
func (f *probeFetch) replacedAtFive(seq uint64) {
	f.rewrite(5, probeStoredAt(5))
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.log, seq)
}

// A WRITE HANDS THE COMPARISON THE ENDS IT HAS JUST READ, which aren't read again, and has it only on a log whose domain claims
// an identity. On any other a newer record can have replaced the checkpoint's of a node that is behind, and telling that from a
// restore takes the trim's row, which a write there asks for nowhere else: with that row unread, its writes would stop.
//
// Mutations: read the ends once more; compare whatever the domain claims.
func TestAWriteComparesOverTheEndsItRead(t *testing.T) {
	t.Parallel()
	ran := func(t *testing.T, domain statelog.Domain) *applyHarness {
		h := newApplyHarness(t, domain)
		h.removed = func(context.Context, time.Time, uint64) (statelog.Removed, error) {
			return statelog.Removed{}, coord.ErrUnavailable
		}
		h.rebuild(domain, time.Time{})
		for seq := uint64(1); seq <= 4; seq++ {
			h.fetch.offerStored(seq, probeStoredAt(seq), env(seq, "edit", fmt.Sprint(seq), fmt.Sprintf("op-%d", seq), nil))
		}
		if err := h.run(4); err != nil {
			t.Fatalf("run through 4: %v", err)
		}
		return h
	}
	t.Run("the ends aren't read again", func(t *testing.T) {
		t.Parallel()
		h := ran(t, probeDomain{})
		h.fetch.rewrite(4, otherHistory)
		h.fetch.endAt(1) // where a second reading finds nothing to compare
		established, err := h.runner.VerifyCheckpointWithin(t.Context(), statelog.LogEnds{First: 1, Last: 4})
		if err != nil || !errors.Is(established, statelog.ErrLogDiverged) {
			t.Errorf("over ends that reach the checkpoint: %v (%v), want the log diverged", established, err)
		}
	})
	t.Run("a log that claims no identity", func(t *testing.T) {
		t.Parallel()
		h := ran(t, compactedDomain{})
		h.fetch.replacedAtFive(4)
		if _, err := h.runner.VerifyCheckpoint(t.Context()); !errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("a heartbeat over a trim's row that can't be read = %v, want that said: the case needs it asked for", err)
		}
		if established, err := h.runner.VerifyCheckpointWithin(t.Context(), statelog.LogEnds{First: 1, Last: 5}); established != nil || err != nil {
			t.Errorf("a write there: %v (%v), want nothing compared", established, err)
		}
	})
}
