package worklet_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A RETRIED CREATE ON A NODE THAT IS BEHIND NEVER TAKES ANOTHER TASK'S KEY.
//
// Node a files ENG-1 and ENG-2, then an operation whose counter step lands
// (taking ENG-3) and whose task step is refused. Node b, applied to ENG-1 only,
// gets the retry: its mint decides ENG-2 from its stale counter, the broker
// refuses it against the earlier copy, and the refusal's answer is lost. The
// probe finds the earlier copy and b's ledger records the operation; answered
// as the application of b's own decision, the retry would file its task as
// ENG-2, beside the task that is.
func TestARetriedCreateOnANodeBehindTakesAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	a := newRoundTrip(t)
	a.applyWhileWriting()
	dbNode, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node-b.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = dbNode.Close() })
	b := newRoundTripOn(t, a.broker, a.log, dbNode, db, "node-b")

	create := func(op, id string) {
		t.Helper()
		if _, err := a.writer.CreateTask(t.Context(), op, newTask(id), nil); err != nil {
			t.Fatalf("file %s on node a: %v", id, err)
		}
	}
	create("op-t0", "t0")
	b.drain()
	create("op-t1", "t1")

	// THE EARLIER COPY, on node a: its counter step lands and its task step
	// is refused, as a full stream refuses it.
	lossyA, logA := a.lossyWriter(t)
	op := statelog.NewOpID(time.Now(), "create")
	logA.refuse("retried")
	if _, err := lossyA.CreateTask(t.Context(), op, newTask("retried"), nil); err == nil {
		t.Fatal("the premise: the earlier copy's task step should have been refused")
	}
	logA.refuse("")

	// THE RETRY, on node b.
	b.applyWhileWriting()
	lossyB, logB := b.lossyWriter(t)
	logB.dropAck(".counter.ENG")
	got, err := lossyB.CreateTask(t.Context(), op, newTask("retried"), nil)
	if err != nil {
		t.Fatalf("the retry on node b: %v", err)
	}
	b.drain()

	keys := map[string]string{}
	for _, id := range []string{"t0", "t1", "retried"} {
		task := oneTask(t, b, id)
		if other, taken := keys[task.Key]; taken {
			t.Fatalf("%s and %s are both %s — the retry built on the number its "+
				"stale counter implied, which another task already holds",
				other, id, task.Key)
		}
		keys[task.Key] = id
	}
	if filed := oneTask(t, b, "retried"); got.Key != filed.Key {
		t.Errorf("the retry answered key %q and filed the task as %q", got.Key, filed.Key)
	}
}

// A MINT WHOSE ANSWER IS LOST IS BUILT ON ALL THE SAME: the record on the log says the number this create took, so the
// create files its task under it and leaves no gap.
//
// Mutation: call every record that a lost answer left an earlier try's.
func TestAMintWhoseAnswerIsLostIsBuiltOn(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.applyWhileWriting()
	filedTask(t, r, "t0")
	lossy, lost := r.lossyWriter(t)
	lost.dropAcksFor(".counter.ENG", 100)
	got, err := lossy.CreateTask(t.Context(), statelog.NewOpID(time.Now(), "create"), newTask("x"), nil)
	if err != nil {
		t.Fatalf("a create whose mint lost its answer: %v", err)
	}
	r.drain()
	if filed := oneTask(t, r, "x"); filed.Key != "ENG-2" || got.Key != filed.Key {
		t.Fatalf("the create answered %q and filed %q, want ENG-2 for both", got.Key, filed.Key)
	}
}

// AND A BROKER THAT ANSWERS NEITHER THE MINT NOR WHAT LANDED ENDS THE CREATE rather than spending
// numbers without limit: nobody can say whose number is on the log.
func TestFreshMintsStopAfterTheirBound(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	r.applyWhileWriting()
	lossy, lost := r.lossyWriter(t)
	end := r.logEnd(t)
	lost.dropAcksFor(".counter.ENG", 100)
	lost.unreadable.Store(true)
	if _, err := lossy.CreateTask(t.Context(), statelog.NewOpID(time.Now(), "create"),
		newTask("x"), nil); err == nil {
		t.Fatal("a create whose every mint lost its answer filed a task")
	}
	// ITS OWN COUNTER STEP AND THREE FRESH MINTS, and nothing more.
	if got := r.logEnd(t) - end; got != 4 {
		t.Errorf("one create against a broker dropping every answer put %d "+
			"counter record(s) on the log, want 4", got)
	}
}

// A CREATE THAT ANOTHER TRY OF IT OVERTOOK SAYS THAT, and never that the task was deleted: that try's task landed
// between this one's decision and its append, which a replicated broker calls a duplicate. The node hasn't applied it,
// so the task's row says nothing yet.
//
// Mutation: read the task's row whatever the answer.
func TestACreateOvertakenByAnotherTryIsNotCalledDeleted(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	broker := &statelogtest.BrokerAnswers{Appender: r.log}
	broker.Replicated.Store(true)
	log := &lossyLog{Appender: broker, records: r.log}
	writer := r.writerOver(t, log)
	op := statelog.NewOpID(time.Now(), "create")
	log.afterAppendTo(".counter.ENG", r.drain)
	overtaken := false
	log.beforeAppendTo(".task.x", func() {
		overtaken = true
		other, err := writer.CreateTask(t.Context(), op, newTask("x"), nil)
		if err != nil || other.Outcome != statelog.OutcomePending || other.Collapsed {
			t.Errorf("the other try = %+v, %v, want its own task pending", other, err)
		}
	})
	got, err := writer.CreateTask(t.Context(), op, newTask("x"), nil)
	if err != nil || !overtaken || got.Outcome != statelog.OutcomePending || !got.Collapsed {
		t.Fatalf("the create (overtaken %v) = %+v, %v, want it pending under the other try's record", overtaken, got, err)
	}
	if len(got.Caveats) != 1 || got.Caveats[0].Code() != caveat.CodeFiledEarlierUnread {
		t.Errorf("it says %+v, want only that the item is filed and can't be read here yet", got.Caveats)
	}
}
