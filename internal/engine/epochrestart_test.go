package engine_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// restartRig is one single node's disk, booted as many times as a case needs,
// with the swe seat's executor carried across the boots.
type restartRig struct {
	dir  string
	seat string
	w    *spentWorld
}

func newRestartRig(t *testing.T) *restartRig {
	t.Helper()
	return &restartRig{
		dir:  filepath.Join(brokertest.TempDir(t), "stream"),
		seat: coord.SeatResource(fixtureSeat("swe")),
		w:    newSpentWorld(t),
	}
}

// boot opens the node's backends on local coordination, the default, and
// points the run's store at the fleet store this boot opened.
func (r *restartRig) boot(t *testing.T) *engine.Backends {
	t.Helper()
	b := bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, r.dir)
		b.Coordination.Type = config.CoordinationLocal
	})
	back, err := openBackends(t, b)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	r.w.store = sandbox.NewCoordStore(back.Fleet, unmeasuredFleet)
	r.w.ledger = ledgerstore.NewMemoryCompletions()
	return back
}

func (r *restartRig) claim(t *testing.T, back *engine.Backends, owner string) *coord.Lease {
	t.Helper()
	lease, refused, err := back.Coord.TryAcquire(t.Context(), r.seat,
		coord.AcquireOptions{Owner: owner, TTL: time.Minute})
	if err != nil || lease == nil {
		t.Fatalf("TryAcquire(%s) = %v, %q, %v", owner, lease, refused, err)
	}
	return lease
}

func (r *restartRig) release(t *testing.T, back *engine.Backends, lease *coord.Lease) {
	t.Helper()
	if ok, err := back.Coord.Release(t.Context(), r.seat, lease.Owner, lease.Epoch); err != nil || !ok {
		t.Fatalf("Release(%s at %d) = %v, %v", lease.Owner, lease.Epoch, ok, err)
	}
}

// parkUnder launches the run under fence and parks it on its question.
func (r *restartRig) parkUnder(t *testing.T, fence sandbox.Fence) (sandbox.PendingRun, *spentHolder) {
	t.Helper()
	holder := r.w.holder(t, fence, &takingResumer{})
	run := r.w.parked(t, holder)
	if run.OwnerEpoch != fence.Epoch {
		t.Fatalf("the run was parked at epoch %d, want the tenure's %d", run.OwnerEpoch, fence.Epoch)
	}
	return run, holder
}

// answeredAfter is the seat's claim on the next boot: strictly above every
// epoch the run carries, the run recovered under it, and the person's answer,
// given on the seat's control topic, recorded and resuming the run.
func (r *restartRig) answeredAfter(t *testing.T, run sandbox.PendingRun) *coord.Lease {
	t.Helper()
	back := r.boot(t)
	t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
	after := r.claim(t, back, "node-0/next")
	if after.Epoch <= run.OwnerEpoch {
		// Errorf: what the person sees is the answer below, so let it say so.
		t.Errorf("the seat was claimed after the restart at epoch %d, not above the %d "+
			"its run was stamped with: the new holder is older than its own past self",
			after.Epoch, run.OwnerEpoch)
	}
	resumer := &takingResumer{}
	next := r.w.holder(t, sandbox.Fence{Owner: after.Owner, Epoch: after.Epoch}, resumer)
	if err := next.coordinator.RecoverSeat(t.Context(), "swe", after.Owner, after.Epoch, noInbox, nil); err != nil {
		t.Fatalf("RecoverSeat: %v", err)
	}
	next.deliver(t, answerAgainst(run, "use main"))
	next.retries.fire()
	if resumer.count() != 1 {
		t.Fatalf("the run parked before the restart was resumed %d times, want once", resumer.count())
	}
	return after
}

// A SEAT'S FENCING EPOCH OUTLIVES A GRACEFUL RESTART ON LOCAL COORDINATION, and
// so does every run the seat parked before it.
//
// The leases of a single node are an in-process table, and its fencing counter
// used to be one too, so every boot minted epoch 1 while the fleet store kept
// the runs the previous process had stamped with a later token. A seat that
// had been re-claimed once in a process (a lapse, a re-placement) parked its
// runs at epoch 2; after a graceful restart its new holder claimed at epoch 1
// and was refused as OLDER than its own previous self on all of them: the
// person's answer, given on the seat's control topic, was handed back on every
// delivery until it was dead-lettered, and the run waited on its question for
// ever.
func TestAnAnswerToARunParkedBeforeAGracefulRestartIsRecordedAfterIt(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t)

	// THE FIRST PROCESS claims the seat, gives it up and claims it again,
	// which is the second tenure a lapse gives a seat mid-process, and parks
	// a run under that second tenure's token.
	first := r.boot(t)
	r.release(t, first, r.claim(t, first, "node-0/first"))
	before := r.claim(t, first, "node-0/first")
	run, old := r.parkUnder(t, sandbox.Fence{Owner: before.Owner, Epoch: before.Epoch})
	// A GRACEFUL drain: the seat is handed back, and the process stops.
	old.coordinator.Stop()
	r.release(t, first, before)
	first.Close(context.WithoutCancel(t.Context()))

	if after := r.answeredAfter(t, run); after.Epoch <= before.Epoch {
		t.Errorf("the claim after a graceful restart minted %d, want one above the %d "+
			"of the tenure before it", after.Epoch, before.Epoch)
	}
}

// clockAhead is how far the clock ran ahead that numbered a case's run, so the
// time alone gives no number above the run's.
const clockAhead = 2 * time.Hour

// loseTheCounter removes every record of the epochs bucket back runs on.
func loseTheCounter(t *testing.T, back *engine.Backends) {
	t.Helper()
	js, err := back.API().Client(back.Conn())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "KV_crewlet_epochs")
	if err != nil {
		t.Fatalf("find the epochs bucket: %v", err)
	}
	if err := stream.Purge(t.Context()); err != nil {
		t.Fatalf("lose the epochs bucket's records: %v", err)
	}
}

// A SEAT OWNS THE RUNS THAT A CLOCK AHEAD NUMBERED, WITH THE COUNTER'S RECORD
// LOST. A token is the time, which is below such a run's until that time has
// come: only the runs still say how far the counter was. The boot floors each
// seat's counter at the highest epoch its runs carry, so the seat's first claim
// outranks them, with no repair by hand.
//
// Mutation: start without [floorSeatEpochs].
func TestASeatOwnsTheRunsAClockAheadNumberedOnceTheCounterIsLost(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t)

	first := r.boot(t)
	before := r.claim(t, first, "node-0/first")
	run, old := r.parkUnder(t, sandbox.Fence{Owner: before.Owner,
		Epoch: before.Epoch + clockAhead.Milliseconds()})
	old.coordinator.Stop()
	r.release(t, first, before)
	loseTheCounter(t, first)
	first.Close(context.WithoutCancel(t.Context()))

	r.answeredAfter(t, run)
}

// ONE RUN RECORD NOTHING CAN READ STOPS NEITHER THE BOOT NOR THE SEAT. The
// boot's epoch floor, the seat's recovery and the answer's record each list
// the seat's runs, and each failed on the first record that did not decode:
// no node started, and once one did, every seat it claimed was handed back.
// Now each skips it, logged, and works every run it can read.
func TestAnUnreadableRunRecordStopsNeitherTheBootNorTheSeat(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t)
	first := r.boot(t)
	// Ahead of the time, so that only the floor brings the seat above it.
	run, old := r.parkUnder(t, sandbox.Fence{Owner: "node-0/first",
		Epoch: time.Now().Add(clockAhead).UnixMilli()})
	old.coordinator.Stop()
	if _, err := first.Fleet.CreateSandboxRun(t.Context(), "t-garbled", []byte("{not json"), nil); err != nil {
		t.Fatalf("CreateSandboxRun: %v", err)
	}
	first.Close(context.WithoutCancel(t.Context()))

	r.answeredAfter(t, run)
}
