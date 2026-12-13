package executor

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// grants are the node's one list of stage buffers as several takers take it,
// each set granted logged by its taker's name, "/first" where it was taken in
// the first line, in the order granted.
type grants struct {
	sets  *redact.StageBuffers
	mu    sync.Mutex
	order []string
}

// granted is the log so far, cleared.
func (g *grants) granted() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	order := g.order
	g.order = nil
	return order
}

// taker is one taker of g's sets, named ([stageSets]).
type taker struct {
	g    *grants
	name string
}

func (k taker) Take(ctx context.Context) (*redact.StageSet, error) {
	return k.log(k.name)(k.g.sets.Take(ctx))
}

func (k taker) TakeFirst(ctx context.Context) (*redact.StageSet, error) {
	return k.log(k.name + "/first")(k.g.sets.TakeFirst(ctx))
}

func (k taker) log(name string) func(*redact.StageSet, error) (*redact.StageSet, error) {
	return func(set *redact.StageSet, err error) (*redact.StageSet, error) {
		if err == nil {
			k.g.mu.Lock()
			k.g.order = append(k.g.order, name)
			k.g.mu.Unlock()
		}
		return set, err
	}
}

// giveBack gives set back to its list, through a stream parked on it.
func giveBack(set *redact.StageSet) {
	s := redact.NewLiveStream(io.Discard)
	s.Resume(set)
	s.Park()
}

// laneEvents is OpenCode text events from the first numbered from, n bytes
// or more of them.
func laneEvents(from, n int) string {
	var s strings.Builder
	for i := from; s.Len() < n; i++ {
		fmt.Fprintf(&s, `{"type":"text","part":{"text":"step %06d of the run's work"}}`+"\n", i)
	}
	return s.String()
}

// countedReading is a reading of an OpenCode run's event stream in a fresh
// box, taking g's sets as name, read for a turn cap's count to the end of a
// stream of n bytes: a backlog, read in the ordinary line. Its next count's
// new bytes are what the stream grows by after.
func countedReading(t *testing.T, g *grants, name string, n int) (*follower, *sandbox.FakeSandbox, string) {
	t.Helper()
	runner := NewOpenCode()
	b := sandbox.NewFakeSandbox("box-" + name)
	if err := runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	f := runner.Follow(sandbox.RunHandle{}, g.sets).(*follower)
	f.events.sets = taker{g, name}
	at := PathsFor(b).Result()
	b.Put(at, laneEvents(0, n))
	for f.Count().Behind > 0 || !f.Count().Counted {
		if err := f.Advance(t.Context(), b, true); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
	for _, got := range g.granted() {
		if strings.HasSuffix(got, "/first") {
			t.Fatalf("the count's read of a backlog took the first line (%v); want the ordinary one", got)
		}
	}
	return f, b, at
}

// A COUNT'S NEW BYTES ARE SERVED BEFORE THE ORDINARY TAKES WAITING: with the
// node's one set held and a watch's worth of other reads waiting for it, a
// turn cap's count read of what its stream grew by is granted the set the
// moment it is given back, so its cap is judged one release later, not one
// for every read ahead of it; its read of a backlog took the ordinary line.
//
// Mutations, each red: take a count's batches in the ordinary line, and it is
// granted the set last; take a backlog in the first line.
func TestACountsNewBytesAreServedBeforeTheOrdinaryTakesWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := &grants{sets: redact.NewStageBuffers(1)}
		f, b, at := countedReading(t, g, "count", 4<<10)
		b.AppendInPlace(at, []byte(laneEvents(1<<20, 4<<10)))
		held, err := g.sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range sandbox.MaxConcurrentPolls - 1 {
			wg.Go(func() {
				set, err := taker{g, "ordinary"}.Take(t.Context())
				if err != nil {
					t.Errorf("an ordinary take answered %v", err)
					return
				}
				giveBack(set)
			})
			synctest.Wait()
		}
		wg.Go(func() {
			if err := f.Advance(t.Context(), b, true); err != nil {
				t.Errorf("the count's read: %v", err)
			}
		})
		synctest.Wait()
		giveBack(held)
		wg.Wait()
		if order := g.granted(); len(order) == 0 || order[0] != "count/first" {
			t.Fatalf("the set given back was granted in the order %v; want the count's read first", order)
		}
	})
}

// THE FIRST LINE IS BOUNDED, SO AN ORDINARY TAKE STILL MEETS A BOUND: with the
// node's one set held, an ordinary take waiting for it, and four counts each
// reading the six batches its stream grew by, the ordinary take is granted a
// set within two grants a count and one: each count takes the first line for
// its first [firstBatches] batches alone, the rest in the ordinary line behind
// the take that came before them.
//
// Mutation: take the first line for every batch of a count's new bytes, and
// the ordinary take waits behind every count's batches.
func TestTheFirstLineIsBoundedSoAnOrdinaryTakeStillMeetsABound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const counts = 4
		g := &grants{sets: redact.NewStageBuffers(1)}
		type counted struct {
			f  *follower
			b  *sandbox.FakeSandbox
			at string
		}
		var all []counted
		for i := range counts {
			f, b, at := countedReading(t, g, fmt.Sprintf("count-%d", i), 4<<10)
			b.AppendInPlace(at, []byte(laneEvents(1<<20, 6*liveBatchBytes)))
			all = append(all, counted{f, b, at})
		}
		held, err := g.sets.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			set, err := taker{g, "ordinary"}.Take(t.Context())
			if err != nil {
				t.Errorf("the ordinary take answered %v", err)
				return
			}
			giveBack(set)
		})
		synctest.Wait()
		for _, c := range all {
			wg.Go(func() {
				if err := c.f.Advance(t.Context(), c.b, true); err != nil {
					t.Errorf("a count's read: %v", err)
				}
			})
		}
		synctest.Wait()
		giveBack(held)
		wg.Wait()
		order := g.granted()
		at := slices.Index(order, "ordinary")
		if bound := firstBatches*counts + 1; at < 0 || at+1 > bound {
			t.Fatalf("the ordinary take was granted a set %d-th of %d grants (%v); want within %d", at+1,
				len(order), order, bound)
		}
	})
}
