package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// tailDays counts the usage days of the tail [stageRestoredUsage] had the log lose that
// e's rows hold.
func tailDays(t *testing.T, e *Engine) int {
	t.Helper()
	return countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND turns = ? AND node LIKE 'tail-_'`,
		restoredDay, turnsOfTail)
}

// owedDays is what a node keeps for the usage log.
func owedDays(t *testing.T, db *store.DB) []store.UsageOwed {
	t.Helper()
	kept, err := db.UsageOwed(t.Context(), store.UsageOwed{}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

// THE DAYS ONLY ONE NODE'S ROWS STILL HELD REACH THE WHOLE FLEET, though that node adopts a
// peer's snapshot without them: six days of nodes that are gone, which the restored log
// lost. Node A re-anchored on it, was away while every record it had still to read was
// replaced, and comes back to a snapshot of node B's.
//
// They are kept at either of two moments, each enough by itself: as A's rows go on under a
// new generation, and as the snapshot is about to replace them. Each case leaves A the
// second it is about alone.
//
// Mutations: no save before the applier runs; none before the install; put back only the
// node's own days; and the fleet holds none of the six.
func TestTheDaysOneNodeStillHeldOutliveItsAdoption(t *testing.T) {
	t.Parallel()
	const lost = 6
	for name, atTheInstall := range map[string]bool{"kept as its rows went on": false, "kept as the snapshot came": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredUsage(t, true, false, false)
			stop := func(e *Engine, back *Backends) {
				e.Stop(context.Background())
				back.Close(context.Background())
			}
			a, back := bootNode(t, &d.a, d.cfg)
			running := a.core.Load().log.Domain(usageName)
			waitUntil(t, 20*time.Second, "node A to find its usage days on another history", func() bool {
				a.core.Load().log.publishPositions(t.Context())
				return running.runner.StreamIdentity() != nil
			})
			// NOTHING IS PUT BACK YET: the node goes away first.
			a.stopUsage()
			reanchorWhatItIsAheadOn(t, a)
			d.holdsSince(t, a)
			if kept := len(owedDays(t, a.backends.Store)); kept < lost {
				t.Fatalf("node A keeps %d days for the log after its re-anchor, want the %d of the tail among them", kept, lost)
			}
			if atTheInstall {
				if err := a.backends.Store.SettleUsageOwed(t.Context(), owedDays(t, a.backends.Store)); err != nil {
					t.Fatal(err)
				}
			}
			stop(a, back)
			stands := stoppedCheckpoint(t, &d.a, streamNamed(t, usageName)).Seq

			b, back := bootNode(t, &d.b, d.cfg)
			waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, b))
			quietRetention(t, b)
			days := b.core.Load().log.Domain(usageName)
			for turns := turnsAgain; turns < turnsAgain+2; turns++ {
				for _, node := range []string{"untouched", "both-sides", "since-only", "node-a", "node-b"} {
					putDay(t, b, node, turns)
				}
			}
			waitApplied(t, days)
			stats, err := days.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if held := tailDays(t, b); stats.FirstSeq <= stands+1 || held != 0 {
				t.Fatalf("the premise: the log starts at %d past node A's %d, and node B holds %d of the days",
					stats.FirstSeq, stands, held)
			}
			offered := snapshotOf(t, b, "node-b")
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: usage.Domain{}.Name(), Generation: 1,
				At: time.Now().UTC(), RemovedFrom: stats.CreatedAt.UTC(), Removed: stats.LastSeq + 50,
				RemovedAt: time.Now().UTC().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			stop(b, back)

			a, back = adoptsAtBoot(t, &d.a, d.cfg, offered)
			waitUntil(t, 60*time.Second, "node A to put the days back", func() bool {
				if p := a.core.Load().log.usagePublisher.Load(); p != nil {
					p.Nudge()
				}
				return len(owedDays(t, a.backends.Store)) == 0
			})
			waitApplied(t, a.core.Load().log.Domain(usageName))
			if held := tailDays(t, a); held != lost {
				t.Errorf("node A holds %d of the %d days", held, lost)
			}
			stop(a, back)

			b, _ = bootNode(t, &d.b, d.cfg)
			waitUntil(t, 20*time.Second, "node B to admit seats again", hydrated(t, b))
			waitApplied(t, b.core.Load().log.Domain(usageName))
			if held := tailDays(t, b); held != lost {
				t.Errorf("node B holds %d of the %d days", held, lost)
			}
		})
	}
}

// AND THE SNAPSHOT THAT A NODE TAKES WHERE NOBODY CAN TELL WHAT A TRIM REMOVED: its rows alone hold the days that the restored
// log lost, it was never re-anchored, and without the trim's row it counts as lacking some and takes node B's by itself.
//
// Mutation: no save before the install.
func TestTheDaysOneNodeStillHeldOutliveASnapshotTakenOnAGuess(t *testing.T) {
	t.Parallel()
	const lost = 6
	d := stageRestoredUsage(t, true, true, false)
	b, back := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, b))
	quietRetention(t, b)
	days := b.core.Load().log.Domain(usageName)
	trimBelow(t, back, days, d.since+2)
	waitApplied(t, days)
	if held := tailDays(t, b); held != 0 {
		t.Fatalf("the premise: node B holds %d of the days", held)
	}
	offered := snapshotOf(t, b, d.b.Node.ID)
	removesRow(t, back, usageName)
	b.Stop(context.Background())
	back.Close(context.Background())

	a, _ := adoptsAtBoot(t, &d.a, d.cfg, offered)
	if countRows(t, a, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND node = 'since-only' AND turns = ?`, restoredDay, turnsSince) != 1 {
		t.Error("node A took the snapshot and lacks the day that only node B wrote")
	}
	waitUntil(t, 60*time.Second, "node A to put the days back", func() bool {
		if p := a.core.Load().log.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		return len(owedDays(t, a.backends.Store)) == 0
	})
	waitApplied(t, a.core.Load().log.Domain(usageName))
	if held := tailDays(t, a); held != lost {
		t.Errorf("node A holds %d of the %d days that it alone had", held, lost)
	}
}

// AND THEY OUTLIVE THE DATABASE THEY WERE KEPT FROM: node A re-anchored and kept the six days,
// and before one of them was back on the log its replicated database was replaced by a copy from
// before that, which stands on the lost tail again. It re-anchors once more, from the same
// number, and the days still reach the log.
//
// Mutation: forget what is kept for the log where the rows' generation went back.
func TestTheDaysANodeKeptOutliveItsReplacedDatabase(t *testing.T) {
	t.Parallel()
	const lost = 6
	d := stageRestoredUsage(t, true, false, false)
	older := keepsRows(t, &d.a)
	var a *Engine
	for i, stands := range []string{"node A's own rows", "the older copy"} {
		if i > 0 {
			getsRows(t, &d.a, older)
		}
		var back *Backends
		a, back = bootNode(t, &d.a, d.cfg)
		running := a.core.Load().log.Domain(usageName)
		waitUntil(t, 20*time.Second, stands+" to stand on another history", func() bool {
			a.core.Load().log.publishPositions(t.Context())
			return running.runner.StreamIdentity() != nil
		})
		// NOTHING IS PUT BACK YET.
		a.stopUsage()
		reanchorWhatItIsAheadOn(t, a)
		d.holdsSince(t, a)
		if kept := len(owedDays(t, a.backends.Store)); kept < lost {
			t.Fatalf("after the re-anchor of %s node A keeps %d days, want the %d of the tail among them", stands, kept, lost)
		}
		a.Stop(context.Background())
		back.Close(context.Background())
	}
	a, _ = bootNode(t, &d.a, d.cfg)
	waitUntil(t, 60*time.Second, "node A to put the days back", func() bool {
		if p := a.core.Load().log.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		return len(owedDays(t, a.backends.Store)) == 0
	})
	waitApplied(t, a.core.Load().log.Domain(usageName))
	if held := tailDays(t, a); held != lost {
		t.Errorf("node A holds %d of the %d days", held, lost)
	}
}

// A PEER THAT HELD MORE USAGE DAYS LOSES NONE where a whole broker came back from an older
// copy: node A re-anchors every log it is ahead on, and node B, whose usage rows go further,
// adopts A's snapshot for the sake of the others.
//
// Mutation: no save before the install, and node B's days are gone from the fleet.
func TestAPeersDaysOutliveTheAdoptionAnotherLogAskedFor(t *testing.T) {
	t.Parallel()
	const lost = 5
	held := func(e *Engine) int {
		return countRows(t, e, `SELECT COUNT(*) FROM usage_turns WHERE day = ? AND turns = ? AND node LIKE 'only-_'`,
			restoredDay, turnsOfTail)
	}
	stop := func(e *Engine, back *Backends) {
		e.Stop(context.Background())
		back.Close(context.Background())
	}
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d, readUnasked()...)

	// B'S TAIL, on a broker of its own that starts from the same copy.
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	b, back := bootNode(t, &alone, d.cfg)
	quietRetention(t, b) // which writes an alarm after some seconds, and B rightly keeps rows that alone hold one
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, b))
	readsEndOf(t, b, emaildomain.Domain{}.Name())
	for i := range lost {
		putDay(t, b, fmt.Sprintf("only-%d", i), turnsOfTail)
	}
	stop(b, back)

	a, back := bootNode(t, &d.a, d.cfg)
	reanchorWhatItIsAheadOn(t, a)
	a.core.Load().log.publishPositions(t.Context())
	if n := held(a); n != 0 {
		t.Fatalf("the premise: node A holds %d of the days", n)
	}
	offered := snapshotOf(t, a, d.a.Node.ID)
	stop(a, back)

	b, back = adoptsAtBoot(t, &d.b, d.cfg, offered)
	waitUntil(t, 60*time.Second, "node B to put the days back", func() bool {
		if p := b.core.Load().log.usagePublisher.Load(); p != nil {
			p.Nudge()
		}
		return len(owedDays(t, b.backends.Store)) == 0
	})
	waitApplied(t, b.core.Load().log.Domain(usageName))
	if n := held(b); n != lost {
		t.Errorf("node B holds %d of the %d days", n, lost)
	}
	stop(b, back)

	a, _ = bootNode(t, &d.a, d.cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats again", hydrated(t, a))
	waitApplied(t, a.core.Load().log.Domain(usageName))
	if n := held(a); n != lost {
		t.Errorf("node A holds %d of the %d days", n, lost)
	}
}
