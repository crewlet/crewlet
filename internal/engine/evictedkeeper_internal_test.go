package engine

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// rowlessAsker is node-b, which holds no rows of the executor log, beside a data node that answers
// whom it has evicted by evicted.
func rowlessAsker(t *testing.T, evicted func(context.Context) ([]string, error)) *Engine {
	t.Helper()
	q := startedQueue(t, memory.NewBroker())
	router, err := estate.NewRouter(estate.RouterOptions{
		Self: "data-1", Queue: q, Placement: oneDataNode{}, Git: noGitletNodes{},
		Local:   &servedEstate{backend: estate.Backend{Executor: estate.ExecutorHalf{Evicted: evicted}}},
		Session: estate.NewSession(), Timing: estate.Production(), Envelopes: routerEnvelopes(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	e := archiveAsker(t, q, "")
	e.router = router
	return e
}

// AN EVICTION ENDS THE WAIT FOR A BOX WHEREVER THE SEAT IS HELD: a node that holds none of the log's rows
// asks one that does, by the rows its applier wrote, and one taken back is waited for again.
//
// Mutation: take a node without the rows for one that knows of no eviction.
func TestAnEvictionEndsTheWaitOnANodeWithoutTheRows(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"evicted": false, "evicted and taken back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data := &Engine{backends: &Backends{Store: evictedOnExecutorLog(t, "node-a", back)}}
			e := rowlessAsker(t, data.answersEvicted)
			e.backends.Fleet = recordsAway(t.Context(), t, isAway("node-a", coord.AwayFailed))
			host, err := e.boxHost(t.Context(), "node-a")
			if err != nil || (host.Awaited != "") != back {
				t.Errorf("the box's host is %+v (%v), want it waited for: %v", host, err, back)
			}
			moved := e.moveKept(t.Context(), askedFor)
			if back && moved.unread == nil || !back && moved != (movedBox{loss: executorkeep.BoxKeeperGone}) {
				t.Errorf("the ask ended %+v, want its message to wait: %v", moved, back)
			}
		})
	}
}

// ONE ASK ANSWERS FOR EVERY NODE A LOOK WAITS FOR, bounded and not made again at each look, so neither a
// slow data node nor none holds up what looks. NOT KNOWN ENDS NO WAIT.
//
// Mutation: ask for each node; ask at each look, or only where the last ask failed; ask without a
// bound; take an ask that failed for an eviction; keep what a look that was over heard.
func TestOneAskAnswersForEveryNodeALookWaitsFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var asked int
		answers := func(context.Context) ([]string, error) { return []string{"node-a", "node-c"}, nil }
		e := rowlessAsker(t, func(ctx context.Context) ([]string, error) {
			asked++
			return answers(ctx)
		})
		look := func(ctx context.Context, want ...string) {
			t.Helper()
			var evicted []string
			for _, node := range []string{"node-a", "node-c", "node-d"} {
				if e.evictedKeeper(ctx, node) {
					evicted = append(evicted, node)
				}
			}
			if !slices.Equal(evicted, want) {
				t.Errorf("evicted are %v, want %v", evicted, want)
			}
		}
		asks := func(want int) {
			t.Helper()
			if asked != want {
				t.Errorf("the looks so far made %d asks, want %d", asked, want)
			}
		}
		look(t.Context(), "node-a", "node-c")
		time.Sleep(evictionsStand - time.Second)
		look(t.Context(), "node-a", "node-c")
		asks(1)

		// A data node that doesn't answer in time.
		time.Sleep(time.Second)
		answers = func(ctx context.Context) ([]string, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		began := time.Now()
		look(t.Context())
		if took := time.Since(began); took != evictionsAsk {
			t.Errorf("a look at a data node that doesn't answer took %v, want %v", took, evictionsAsk)
		}
		asks(2)

		// And a look that was over before it was answered says nothing for the next.
		time.Sleep(evictionsStand)
		over, end := context.WithCancel(t.Context())
		end()
		if e.evictedKeeper(over, "node-a") {
			t.Error("a look that was over found an eviction")
		}
		answers = func(context.Context) ([]string, error) { return []string{"node-d"}, nil }
		look(t.Context(), "node-d")
	})
}

// A DATA NODE THAT HANGS LEAVES TIME FOR THE NEXT ONE within the one ask, so whom the log has evicted is
// known as long as any data node says it.
//
// Mutation: give the operation a whole read's attempt.
func TestADataNodeThatHangsLeavesTimeForTheNextOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker, envelopes := memory.NewBroker(), routerEnvelopes(t)
		hang := make(chan struct{})
		defer close(hang) // Before the nodes stop, which wait for what they serve.
		var asked atomic.Int32
		answers := func(context.Context) ([]string, error) {
			if asked.Add(1) == 1 {
				<-hang
			}
			return []string{"node-a"}, nil
		}
		for _, node := range []string{"data-self", "data-peer"} {
			stop, err := estate.Serve(t.Context(), startedQueue(t, broker), estate.ServerOptions{
				Held: signedasktest.Uncounted, Incarnation: testBoot(node), Envelopes: envelopes,
				Local: &servedEstate{backend: estate.Backend{Executor: estate.ExecutorHalf{Evicted: answers}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		}
		q := startedQueue(t, broker)
		e := archiveAsker(t, q, "")
		var err error
		if e.router, err = estate.NewRouter(estate.RouterOptions{
			Self: "node-b", Queue: q, Placement: twoDataNodes{}, Git: noGitletNodes{},
			Session: estate.NewSession(), Timing: estate.Production(), Envelopes: envelopes,
		}); err != nil {
			t.Fatal(err)
		}
		if !e.evictedKeeper(t.Context(), "node-a") || asked.Load() != 2 {
			t.Errorf("node-a counts as not evicted after %d data nodes were asked, want the second's word",
				asked.Load())
		}
	})
}

// A DATA NODE THAT CAN'T READ ITS ROWS REFUSES, for another to answer: never nobody.
//
// Mutation: answer an empty list.
func TestADataNodeThatCantReadItsRowsNamesNobodyEvicted(t *testing.T) {
	t.Parallel()
	nodes, err := (&Engine{backends: &Backends{}}).answersEvicted(t.Context())
	if refused, ok := errors.AsType[*statelog.Refused](err); !ok || !refused.Code.Elsewhere() || nodes != nil {
		t.Errorf("it answered %v (%v), want a refusal another node may do better than", nodes, err)
	}
}
