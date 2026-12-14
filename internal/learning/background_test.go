package learning_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// retention is a store holding n settled, tool-using episodes for each named
// seat, and a pass that keeps one per seat, so a tick that reached a seat is
// read off its count.
func retention(t *testing.T, n int, handles ...string) (*learning.Lifecycle, *learning.Episodes) {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "b.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	eps := learning.NewEpisodes(db)
	for _, handle := range handles {
		for i := range n {
			e := ep(fmt.Sprintf("%s-%d", handle, i), handle, base.Add(time.Duration(i)*time.Minute))
			e.ToolSequence = []string{"fetch"}
			mustAppend(t, eps, e)
		}
	}
	return learning.NewLifecycle(db, learning.Options{MaxEpisodes: 1}), eps
}

func countOf(t *testing.T, eps *learning.Episodes, handle string) int {
	t.Helper()
	n, err := eps.Count(context.Background(), handle)
	if err != nil {
		t.Fatalf("Count(%s): %v", handle, err)
	}
	return n
}

// roster is a seat list a case moves between ticks.
type roster struct {
	mu      sync.Mutex
	handles []string
}

func (r *roster) set(handles ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handles = handles
}

func (r *roster) seats() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.handles...)
}

// THE LOOP PRUNES THE SEATS THIS NODE HOLDS, ON ITS CLOCK AND NOT BEFORE: no
// first tick at Start (a rolling restart would have every node run a pass at
// once), the held seat pruned at the first interval, and a seat this node
// does not hold left alone — its holder prunes its own copy.
//
// Mutation: tick at Start, walk every seat rather than the roster, or tick at
// any other interval: this goes red.
func TestTheRetentionLoopPrunesTheHeldSeatsOnItsClock(t *testing.T) {
	t.Parallel()
	life, eps := retention(t, 3, "dev", "ops")
	synctest.Test(t, func(t *testing.T) {
		b := learning.NewBackground(learning.BackgroundOptions{
			Lifecycle: life,
			Seats:     func() []string { return []string{"dev"} },
			Now:       func() time.Time { return base.Add(time.Hour) },
		})
		b.Start(t.Context())
		defer b.Stop()

		time.Sleep(learning.LifecycleInterval - time.Nanosecond)
		synctest.Wait()
		if got := countOf(t, eps, "dev"); got != 3 {
			t.Fatalf("before the first interval the held seat has %d episodes, want all 3", got)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if got := countOf(t, eps, "dev"); got != 1 {
			t.Errorf("at the first interval the held seat has %d episodes, want 1", got)
		}
		if got := countOf(t, eps, "ops"); got != 3 {
			t.Errorf("a seat this node does not hold has %d episodes, want all 3", got)
		}
	})
}

// THE ROSTER IS READ ON EVERY TICK: a seat that arrived after Start is pruned
// at the next tick, and one that left is no longer touched.
//
// Mutation: capture the roster at Start: this goes red.
func TestTheRetentionLoopReadsTheRosterEveryTick(t *testing.T) {
	t.Parallel()
	life, eps := retention(t, 3, "dev", "ops")
	var held roster
	held.set("dev")
	synctest.Test(t, func(t *testing.T) {
		b := learning.NewBackground(learning.BackgroundOptions{
			Lifecycle: life, Seats: held.seats,
			Now: func() time.Time { return base.Add(time.Hour) },
		})
		b.Start(t.Context())
		defer b.Stop()

		held.set("ops")
		time.Sleep(learning.LifecycleInterval)
		synctest.Wait()
		if dev, ops := countOf(t, eps, "dev"), countOf(t, eps, "ops"); dev != 3 || ops != 1 {
			t.Errorf("after the seats moved, dev has %d and ops %d episodes; want dev "+
				"untouched (3) and ops pruned (1)", dev, ops)
		}
	})
}

// AN APPLY TURNS THE PASS ON AND OFF WITHOUT A RESTART: off, a tick prunes
// nothing; handed a pass, the next tick runs it.
//
// Mutation: read the pass once at Start, or ignore a nil: this goes red.
func TestAReconfigureTurnsTheRetentionPassOnAndOff(t *testing.T) {
	t.Parallel()
	life, eps := retention(t, 3, "dev")
	synctest.Test(t, func(t *testing.T) {
		b := learning.NewBackground(learning.BackgroundOptions{
			Seats: func() []string { return []string{"dev"} },
			Now:   func() time.Time { return base.Add(time.Hour) },
		})
		b.Start(t.Context())
		defer b.Stop()

		time.Sleep(learning.LifecycleInterval)
		synctest.Wait()
		if got := countOf(t, eps, "dev"); got != 3 {
			t.Fatalf("with no pass configured a tick left %d episodes, want all 3", got)
		}
		b.Reconfigure(life)
		time.Sleep(learning.LifecycleInterval)
		synctest.Wait()
		if got := countOf(t, eps, "dev"); got != 1 {
			t.Errorf("after an apply turned the pass on a tick left %d episodes, want 1", got)
		}
	})
}

// STOP IS THE ONLY EXIT, because the engine starts the loop on a detached
// context: once Stop returns no tick runs, since the caller's next move is to
// close the store. Stop is idempotent and safe on a loop never started.
//
// Mutation: make Stop return without cancelling: this goes red.
func TestStopEndsTheRetentionLoop(t *testing.T) {
	t.Parallel()
	life, eps := retention(t, 3, "dev")
	synctest.Test(t, func(t *testing.T) {
		b := learning.NewBackground(learning.BackgroundOptions{
			Lifecycle: life,
			Seats:     func() []string { return []string{"dev"} },
			Now:       func() time.Time { return base.Add(time.Hour) },
		})
		b.Start(context.WithoutCancel(t.Context()))
		b.Stop()
		time.Sleep(2 * learning.LifecycleInterval)
		synctest.Wait()
		if got := countOf(t, eps, "dev"); got != 3 {
			t.Errorf("a loop stopped before its first tick pruned the seat to %d", got)
		}
		b.Stop()
	})
	learning.NewBackground(learning.BackgroundOptions{}).Stop()
}
