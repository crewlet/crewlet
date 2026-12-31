package engine

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ONE DATABASE HOLDS THE ROWS OF EVERY LOG, so an answer about one doesn't say that putting another database back loses nothing. The
// broker was restored twice to one copy. The replaced database alone holds what the tracker's log lost, and the present one what the
// identity log did. The tracker's question says to keep the present one: the node misses that record on the other, and says so of the
// identity log, and has everything it had once the kept one is put back.
//
// Mutation: say in the tracker's answer that it loses nothing.
func TestADatabasePutBackMayLackAnotherLogsRecords(t *testing.T) {
	t.Parallel()
	const alone, present = "in the replaced database alone", "in-the-present-one"
	n := beforeACopy(t)
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	goesOnWithoutTheFirst(t, e)
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	n.copied = filepath.Join(brokertest.TempDir(t), "with the eviction")
	copyStoppedBroker(t, n.copied, n.node.Stream.StoreDir)
	base := keepsRows(t, &n.node)

	runs := func(does func(e *Engine, tracker, identity *runningLog)) {
		t.Helper()
		e, back := bootNode(t, &n.node, n.cfg)
		s := e.core.Load().log
		does(e, s.Domain(worklet.Domain{}.Name()), s.Domain(iamdomain.Domain{}.Name()))
		s.publishPositions(t.Context())
		stopNode(e, back)
	}
	asks := func(e *Engine, of *runningLog) {
		t.Helper()
		waitUntil(t, 20*time.Second, "the node to ask what it had read of "+of.spec.Name, func() bool {
			e.core.Load().log.publishPositions(t.Context())
			return of.runner.LostRead() != nil
		})
	}

	runs(func(e *Engine, _, _ *runningLog) {
		waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
		retitle(t, e, "op-alone", "t-1", alone)
	})
	replaced := keepsRows(t, &n.node)

	n.brokerBack(t)
	getsRows(t, &n.node, base)
	runs(func(e *Engine, tracker, _ *runningLog) {
		asks(e, tracker)
		writesIdentity(t, e, present)
	})
	moved := keepsRows(t, &n.node)

	n.brokerBack(t)
	getsRows(t, &n.node, moved) // without a snapshot beside it
	runs(func(e *Engine, tracker, _ *runningLog) {
		asks(e, tracker)
		view, err := e.ReanchorStatus(t.Context(), tracker.spec.Name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: tracker.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
			By: reanchorOperator})
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "KEEP WHAT YOU MOVED, which holds the rows of every log") ||
			strings.Contains(err.Error(), "loses nothing") {
			t.Fatalf("the tracker's question = %v, want it to say that the present database is kept, and nothing of losing nothing", err)
		}
	})

	getsRows(t, &n.node, replaced)
	runs(func(e *Engine, _, identity *runningLog) {
		if got := taskState(t, e, "t-1").title; got != alone {
			t.Fatalf("on the replaced database the task reads %q, want %q", got, alone)
		}
		if wrote := identityWrites(t, e)[present]; wrote != 0 {
			t.Fatalf("the premise: the replaced database holds what only the present one read (%d times)", wrote)
		}
		asks(e, identity)
	})

	getsRows(t, &n.node, moved)
	runs(func(e *Engine, tracker, _ *runningLog) {
		if wrote := identityWrites(t, e)[present]; wrote != 1 {
			t.Fatalf("the kept database is put back, and holds that write %d times, want once", wrote)
		}
		asks(e, tracker)
	})
}
