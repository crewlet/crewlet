package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/seat"
)

// keptAfter is a node that this process has and process held leases for last. gone is whether that one has certainly
// ended: where it hasn't, the node is a copy of the folder that it may run in.
func keptAfter(t *testing.T, process string, gone bool) *nodestart.Kept {
	t.Helper()
	keeps := func(store string) *nodestart.Kept {
		kept, err := nodestart.Beside(store).Keep()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(kept.Release)
		return kept
	}
	store := filepath.Join(t.TempDir(), "crewlet.db")
	last := keeps(store)
	if err := last.Holds(process); err != nil {
		t.Fatal(err)
	}
	last.Release()
	if gone {
		return keeps(store)
	}
	record, err := os.ReadFile(store + ".holder")
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "crewlet.db")
	if err := os.WriteFile(copied+".holder", record, 0o600); err != nil {
		t.Fatal(err)
	}
	return keeps(copied)
}

// claimedBy claims each of leases, by resource, for its owner, for as long as a lease may be had.
func claimedBy(t *testing.T, store coord.Backend, leases map[string]string) {
	t.Helper()
	for resource, owner := range leases {
		ttl := coord.MaxDutyTTL
		if coord.HeldToSeatTTL(resource) {
			ttl = seat.SeatLeaseTTL
		}
		if lease, refused, err := store.TryAcquire(t.Context(), resource, coord.AcquireOptions{Owner: owner, TTL: ttl}); err != nil ||
			lease == nil {
			t.Fatalf("claim %s for %s: %v, %q, %v", resource, owner, lease, refused, err)
		}
	}
}

// free is which of leases nobody holds, sorted.
func free(t *testing.T, store coord.Backend, leases map[string]string) (out []string) {
	t.Helper()
	for resource := range leases {
		if held(t, store, resource) == nil {
			out = append(out, resource)
		}
	}
	slices.Sort(out)
	return out
}

// crashedLeases is what the process node-a:1 held as it crashed beside what others hold, and crashedOwn what of it is that
// one's, sorted. ANOTHER OF ITS NODE'S PROCESSES HAS A NAME THAT BEGINS LIKE ITS OWN.
func crashedLeases() (leases map[string]string, own []string) {
	return map[string]string{
		"node:node-a": "node-a:1", "seat:ceo": "node-a:1", "worker:prune": "node-a:1", "move:t-1": coord.HoldOf("node-a:1"),
		"node:node-b": "node-b:1", "seat:cto": "node-a:10", "worker:sweep": "node-b:1", "move:t-2": coord.HoldOf("node-b:1"),
	}, []string{"move:t-1", "node:node-a", "seat:ceo", "worker:prune"}
}

// WHAT A PROCESS THAT CRASHED STILL HOLDS IS FREE before the next one of its node claims anything: all it held, by its
// own name and by its single holds, and nothing of another's. WHERE THAT ONE HAS ENDED FOR CERTAIN, or held it through
// the node's own broker, which ended with it; else it lapses, since whoever holds it may be at work. The process that
// starts is the one that the next goes by.
//
// Mutations, each red: give back nothing, or its own name's alone, or all of its node's; wherever it is, or only where it
// has ended; the process's that starts, too; or leave the file with the one before.
func TestWhatACrashedProcessHeldIsGivenBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gone, alone bool
		// starts is the process that starts.
		starts string
		given  bool
	}{
		"in a fleet, where it has ended":           {gone: true, starts: "node-a:2", given: true},
		"in a fleet, where it may be at work":      {starts: "node-a:2"},
		"on a broker of the node's own":            {alone: true, starts: "node-a:2", given: true},
		"where it is the very process that starts": {gone: true, alone: true, starts: "node-a:1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, kept := coordmem.New(), keptAfter(t, "node-a:1", tc.gone)
			leases, own := crashedLeases()
			claimedBy(t, store, leases)
			releaseLastHolder(t.Context(), kept, store, tc.starts, tc.alone)
			if !tc.given {
				own = nil
			}
			if got := free(t, store, leases); !slices.Equal(got, own) {
				t.Errorf("free is %q, want %q", got, own)
			}
			if last, err := kept.LastHolder(); err != nil || last != (nodestart.Holder{Process: tc.starts, Gone: true}) {
				t.Errorf("the next start is told of %+v (%v), want of %s", last, err, tc.starts)
			}
		})
	}
}

// keepsOne is a lease store that can't give back one of its leases.
type keepsOne struct {
	coord.Backend
	resource string
}

func (s keepsOne) Release(ctx context.Context, resource, owner string, epoch int64) (bool, error) {
	if resource == s.resource {
		return false, coord.ErrUnavailable
	}
	return s.Backend.Release(ctx, resource, owner, epoch)
}

// ONE LEASE THAT CAN'T BE GIVEN BACK KEEPS NONE OF THE OTHERS, and is said.
//
// Mutation: stop at the first that fails, or answer no error.
func TestOneLeaseThatStaysKeepsNoOther(t *testing.T) {
	t.Parallel()
	store := keepsOne{Backend: coordmem.New(), resource: "seat:ceo"}
	leases, own := crashedLeases()
	claimedBy(t, store, leases)
	given, err := releaseHeldBy(t.Context(), store, "node-a:1")
	if given != len(own)-1 || !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("gave back %d (%v), want %d and why one wasn't", given, err, len(own)-1)
	}
	if got, want := free(t, store, leases), slices.DeleteFunc(own, func(r string) bool { return r == store.resource }); !slices.Equal(got, want) {
		t.Errorf("free is %q, want %q", got, want)
	}
}

// hangs is a lease store that answers nothing until its caller gives up.
type hangs struct{ coord.Backend }

func (hangs) ListOwned(ctx context.Context, _ string) ([]coord.Lease, error) {
	<-ctx.Done()
	return nil, context.Cause(ctx)
}

// A STORE THAT DOESN'T ANSWER HOLDS A START UP FOR [lastHolderWait] AT MOST, one that can't be reached not at all, and the
// process that starts is written down whichever it is. An engine whose node nothing keeps has nothing to give back.
//
// Mutation: wait as long as the start may take; or leave the file with the process before where the store failed.
func TestAStoreThatDoesntAnswerHoldsNoStartUp(t *testing.T) {
	t.Parallel()
	down := coordtest.NewFaulty(coordmem.New())
	down.Break(nil)
	for name, tc := range map[string]struct {
		store coord.Backend
		waits time.Duration
	}{
		"one that hangs":            {hangs{coordmem.New()}, lastHolderWait},
		"one that can't be reached": {down, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kept := keptAfter(t, "node-a:1", true)
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				releaseLastHolder(t.Context(), kept, tc.store, "node-a:2", false)
				if took := time.Since(began); took != tc.waits {
					t.Errorf("the start was held up for %v, want %v", took, tc.waits)
				}
			})
			if last, err := kept.LastHolder(); err != nil || last.Process != "node-a:2" {
				t.Errorf("the next start is told of %+v (%v), want of node-a:2", last, err)
			}
		})
	}
	releaseLastHolder(t.Context(), nil, nil, "node-a:2", true)
}

// A NODE STARTS WITH NOTHING OF ITS LAST PROCESS'S IN ITS WAY: what that one held as it crashed is free once the engine
// is built, so its first claim is answered, and the node is present as soon as it has started. ON A BROKER OF ITS OWN
// THAT NEEDS NO PROOF, as after the machine was started again.
//
// Mutations, each red: give it back once the engine claims; or only where the last process has certainly ended.
func TestANodeStartsWithNothingOfItsLastProcessInItsWay(t *testing.T) {
	t.Parallel()
	const crashed = "node-a:1"
	leases := map[string]string{coord.NodeResource("node-a"): crashed, coord.SeatResource(seatOf("ceo")): crashed,
		coord.WorkerResource("prune"): crashed, "move:t-1": coord.HoldOf(crashed)}
	e, err := aNodeBooted(t, nativeCleanupCompany, Options{Kept: keptAfter(t, crashed, false)}, func(b *config.Bootstrap) {
		b.Node.ID, b.Coordination.Type = "node-a", config.CoordinationEmbeddedKV
	}, func(back *Backends) { claimedBy(t, back.Coord, leases) })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := free(t, e.backends.Coord, leases); len(got) != len(leases) {
		t.Errorf("free is %q once the engine is built, want all of %v", got, leases)
	}
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if lease := held(t, e.backends.Coord, coord.NodeResource("node-a")); lease == nil || lease.Owner != e.incarnation {
		t.Errorf("node-a's presence is held as %+v once it has started, want by %s", lease, e.incarnation)
	}
}
