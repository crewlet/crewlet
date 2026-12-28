package kv

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// behindKV is a REAL bucket whose first passes are one RECORDED EARLIER: what the
// broker hands out from the copy of a member that no longer writes it. Each still has a
// consumer of its own on the broker, which its watcher's Stop ends, and opening runs
// before a pass is opened, so after the key index was read.
type behindKV struct {
	settledBucket
	recorded []jetstream.KeyValueEntry
	behind   int32 // how many passes are the recorded one
	opening  func()
	passes   *atomic.Int32
}

func (k behindKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	return k.WatchFiltered(ctx, []string{keys}, opts...)
}

func (k behindKV) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	nth := k.passes.Add(1)
	if k.opening != nil {
		k.opening()
	}
	w, err := k.settledBucket.WatchFiltered(ctx, keys, opts...)
	if err != nil || nth > k.behind {
		return w, err
	}
	replayed, err := replayKV{pass: k.recorded}.Watch(ctx, keys[0])
	if err != nil {
		return nil, err
	}
	return replayedWatcher{KeyWatcher: w, replayed: replayed}, nil
}

// replayedWatcher hands over a recorded pass in place of its own watcher's.
type replayedWatcher struct {
	jetstream.KeyWatcher
	replayed jetstream.KeyWatcher
}

func (w replayedWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.replayed.Updates() }

// pastFixture is a bucket of scopes, each counted 1, the pass a copy that stopped
// there goes on delivering, and what changes it since.
type pastFixture struct {
	fleet  *FleetStore
	behind behindKV
	wire   *wireReads
}

func newPastFixture(t *testing.T, scopes ...string) *pastFixture {
	t.Helper()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range scopes {
		putBudget(t.Context(), t, f.budgets, scope, 1)
	}
	return &pastFixture{fleet: f, behind: behindKV{settledBucket: f.budgets.(settledBucket),
		recorded: recordPass(t.Context(), t, f.budgets), behind: math.MaxInt32, passes: new(atomic.Int32)},
		wire: countWireReads(t, nc, f.budgets)}
}

// remove takes every message of scope's key away, its marker too: what the broker does
// to one past its age, and the sweep to an old marker.
func (p *pastFixture) remove(ctx context.Context, t *testing.T, scope string) {
	t.Helper()
	stream, err := p.fleet.js.Stream(ctx, bucketStream(p.fleet.budgets))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSubject(bucketSubjects(p.fleet.budgets)+encodeKey(scope))); err != nil {
		t.Fatalf("remove %s: %v", scope, err)
	}
}

// scopesOf is latest's live scopes with their counters.
func scopesOf(t *testing.T, latest map[string]jetstream.KeyValueEntry) map[string]int {
	t.Helper()
	out := map[string]int{}
	if err := visitLive(latest, func(kve jetstream.KeyValueEntry) error {
		r, err := decodeTally(kve.Value())
		if err != nil {
			return err
		}
		scope, _ := decodeKey(kve.Key())
		out[scope] = r.Slots[0].Used
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A LISTING IS WHAT THE LEADER HOLDS, WHATEVER THE COPY THAT SERVED ITS PASS HELD: a
// member that no longer writes its copy goes on delivering what held when it stopped,
// as live, and a healthy node read a seat there as held by a node gone for minutes.
//
// Mutation: skip [leaderReader.past], or in [certify] the live keys the index did not
// name, and it is red.
func TestAListingIsNotWhatACopyThatStoppedHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(context.Context, *testing.T, *pastFixture)
		want   map[string]int
		reads  int // of the leader, over one filter
	}{
		{"nothing", func(context.Context, *testing.T, *pastFixture) {}, map[string]int{"a": 1, "b": 1, "c": 1}, 1},
		{"a value rewritten", func(ctx context.Context, t *testing.T, p *pastFixture) {
			putBudget(ctx, t, p.fleet.budgets, "a", 2)
		}, map[string]int{"a": 2, "b": 1, "c": 1}, 2},
		{"a key gone without a marker", func(ctx context.Context, t *testing.T, p *pastFixture) {
			p.remove(ctx, t, "a")
		}, map[string]int{"b": 1, "c": 1}, 2},
		{"a key deleted", func(ctx context.Context, t *testing.T, p *pastFixture) {
			if err := p.fleet.budgets.Delete(ctx, encodeKey("a")); err != nil {
				t.Fatalf("delete: %v", err)
			}
		}, map[string]int{"b": 1, "c": 1}, 2},
		{"a new key", func(ctx context.Context, t *testing.T, p *pastFixture) {
			putBudget(ctx, t, p.fleet.budgets, "d", 7)
		}, map[string]int{"a": 1, "b": 1, "c": 1, "d": 7}, 2},
	} {
		for _, filters := range [][]string{{jetstream.AllKeys},
			{encodeKey("a"), encodeKey("b"), encodeKey("c"), encodeKey("d")}} {
			t.Run(fmt.Sprintf("%s, %d filters", tc.name, len(filters)), func(t *testing.T) {
				t.Parallel()
				p := newPastFixture(t, "a", "b", "c")
				tc.change(t.Context(), t, p)
				latest := map[string]jetstream.KeyValueEntry{}
				if err := eachEntryUnderAny(t.Context(), p.fleet.js, p.behind, filters, "the budgets",
					func(kve jetstream.KeyValueEntry) error { latest[kve.Key()] = kve; return nil }); err != nil {
					t.Fatalf("listing: %v", err)
				}
				if got := scopesOf(t, latest); !maps.Equal(got, tc.want) {
					t.Errorf("listed %v, want %v: what the leader holds", got, tc.want)
				}
				if n := p.behind.passes.Load(); n != 1 {
					t.Errorf("the listing made %d passes, want 1", n)
				}
				if n := p.wire.leaderReads(t); len(filters) == 1 && n != tc.reads {
					t.Errorf("the listing sent the leader %d reads, want %d", n, tc.reads)
				}
				if n := p.wire.directReads(t); n != 0 {
					t.Errorf("the listing sent %d direct gets, want 0: any copy answers one", n)
				}
			})
		}
	}
}

// AND A MARKER THAT GOES WHILE THE LISTING RUNS leaves no key the copy still holds: the
// index named the key by its marker, and nothing past the pass speaks of it any more.
//
// Mutation: keep the index read before the pass in [answerUnder], and it is red.
func TestAMarkerGoneWhileAListingRunsLeavesNoOldValue(t *testing.T) {
	t.Parallel()
	p := newPastFixture(t, "a", "b")
	if err := p.fleet.budgets.Delete(t.Context(), encodeKey("a")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	putBudget(t.Context(), t, p.fleet.budgets, "b", 2)
	p.behind.opening = func() { p.remove(t.Context(), t, "a") }
	got, err := listScopes(t.Context(), p.fleet, p.behind)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if want := map[string]int{"b": 2}; !maps.Equal(got, want) {
		t.Errorf("listed %v, want %v: a was deleted before the listing began", got, want)
	}
}

// A KEY WRITTEN AS THE PASS BEGAN, which the index can't have named, stays in the
// listing: the leader holds it.
func TestAKeyWrittenAfterTheIndexIsListed(t *testing.T) {
	t.Parallel()
	p := newPastFixture(t, "a")
	p.behind.behind = 0
	p.behind.opening = func() { putBudget(t.Context(), t, p.fleet.budgets, "b", 2) }
	got, err := listScopes(t.Context(), p.fleet, p.behind)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if want := map[string]int{"a": 1, "b": 2}; !maps.Equal(got, want) {
		t.Errorf("listed %v, want %v", got, want)
	}
}

// A PASS FROM A COPY FAR BEHIND IS MADE AGAIN, a few messages in, never read on message
// by message; and where every pass was, each key is read from the leader, said once in
// the log. A watch's first answer as a listing's, with one consumer left and it the
// watch's own.
//
// Mutation: take the farther pass as it is, or end after one pass, and it is red.
func TestAPassFromACopyFarBehindIsMadeAgain(t *testing.T) {
	t.Parallel()
	const keys = 2 * pastMost
	scopes := make([]string, keys)
	want := map[string]int{}
	for i := range scopes {
		scopes[i] = fmt.Sprintf("s%02d", i)
		want[scopes[i]] = 2
	}
	for _, tc := range []struct {
		behind int32
		passes int32
		reads  int
		said   bool
	}{
		{behind: 1, passes: 2, reads: pastMost + 1},
		{behind: math.MaxInt32, passes: passesMost, reads: passesMost*pastMost + keys, said: true},
	} {
		for _, watch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d passes, watch %t", tc.passes, watch), func(t *testing.T) {
				t.Parallel()
				p := newPastFixture(t, scopes...)
				p.behind.behind = tc.behind
				for _, scope := range scopes {
					putBudget(t.Context(), t, p.fleet.budgets, scope, 2)
				}
				read, err := newLeaderReader(p.fleet.js, p.behind.settledBucket)
				if err != nil {
					t.Fatal(err)
				}
				latest, w, err := answerUnder(t.Context(), p.fleet.js, read, p.behind,
					[]string{jetstream.AllKeys}, "the budgets", false, watch)
				if err != nil {
					t.Fatalf("answer: %v", err)
				}
				if got := scopesOf(t, latest); !maps.Equal(got, want) {
					t.Errorf("answered %v, want %v: what the leader holds", got, want)
				}
				if n := p.behind.passes.Load(); n != tc.passes {
					t.Errorf("the answer took %d passes, want %d", n, tc.passes)
				}
				if n := p.wire.leaderReads(t); n != tc.reads {
					t.Errorf("the answer sent the leader %d reads, want %d", n, tc.reads)
				}
				said := true
				read.wholly.Do(func() { said = false })
				if said != tc.said {
					t.Errorf("the log says that every key was read by itself: %t, want %t", said, tc.said)
				}
				left := 0
				if watch {
					left = 1
					t.Cleanup(func() { _ = w.Stop() })
				}
				pollUntil(t, fmt.Sprintf("the answer to leave %d consumers", left), func() bool {
					stream, err := p.fleet.js.Stream(t.Context(), bucketStream(p.fleet.budgets))
					if err != nil {
						t.Fatal(err)
					}
					return stream.CachedInfo().State.Consumers == left
				})
			})
		}
	}
}

// A COPY THAT LACKED ANYTHING IS TAKEN AS CURRENT ONLY ONCE THE LEADER HOLDS NOTHING
// FURTHER. In a bucket written meanwhile a healthy copy a write behind keeps its pass;
// where more was written than is read, what else a stopped copy lacked can lie further
// on, written again, and the next pass is a current copy's.
//
// Mutation: end reading on at [writtenSince] whatever the copy lacked, and the first is
// red; take the farther pass as it is, and the second is.
func TestAPassOfABusyBucketIsKeptOrMadeAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		written int
		passes  int32
	}{{written: writtenSince, passes: 1}, {written: pastMost, passes: 2}} {
		t.Run(fmt.Sprintf("%d written meanwhile", tc.written), func(t *testing.T) {
			t.Parallel()
			p := newPastFixture(t, "a", "b")
			p.behind.behind = 1
			putBudget(t.Context(), t, p.fleet.budgets, "a", 2)
			putBudget(t.Context(), t, p.fleet.budgets, "b", 2)
			want := map[string]int{"a": 2, "b": 3}
			for i := range tc.written {
				want[fmt.Sprintf("s%d", i)] = 1
			}
			p.behind.opening = sync.OnceFunc(func() {
				for i := range tc.written {
					putBudget(t.Context(), t, p.fleet.budgets, fmt.Sprintf("s%d", i), 1)
				}
				putBudget(t.Context(), t, p.fleet.budgets, "b", 3)
			})
			got, err := listScopes(t.Context(), p.fleet, p.behind)
			if err != nil {
				t.Fatalf("listing: %v", err)
			}
			if !maps.Equal(got, want) {
				t.Errorf("listed %v, want %v: b was written before the listing began, and as it ran", got, want)
			}
			if n := p.behind.passes.Load(); n != tc.passes {
				t.Errorf("the listing made %d passes, want %d", n, tc.passes)
			}
		})
	}
}

// READING ON FROM THE LEADER ENDS while the bucket is written faster than it is asked,
// and gives up on a copy far behind: neither waits for "nothing further".
//
// Mutation: drop either bound from [leaderReader.pastUnder].
func TestReadingOnPastAPassIsBounded(t *testing.T) {
	t.Parallel()
	p := newPastFixture(t)
	for i := range 3 * pastMost {
		putBudget(t.Context(), t, p.fleet.budgets, fmt.Sprintf("s%02d", i), 1)
	}
	read, err := newLeaderReader(p.fleet.js, p.fleet.budgets)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		from, last uint64
		want       int
		ended      bool
	}{
		{last: 0, want: writtenSince},
		{last: 2, want: pastMost},
		{last: math.MaxUint64, want: pastMost},
		{from: 3*pastMost - 2, want: 2, ended: true},
	} {
		found, ended, err := read.pastUnder(t.Context(), jetstream.AllKeys, tc.from, tc.last)
		if err != nil || len(found) != tc.want || ended != tc.ended {
			t.Errorf("read %d messages past %d (%v), and nothing further %t, with those to %d there before "+
				"the listing; want %d, %t", len(found), tc.from, err, ended, tc.last, tc.want, tc.ended)
		}
	}
}

// THE LEADER THAT CAN'T BE ASKED WHAT FOLLOWS A PASS LEAVES THE LISTING UNKNOWN: the
// pass alone may be a stopped copy's.
func TestAPassTheLeaderCannotBeAskedPastIsNoListing(t *testing.T) {
	t.Parallel()
	p := newPastFixture(t, "a")
	blind, err := jsapi.Embedded().Client(p.fleet.js.Conn())
	if err != nil {
		t.Fatal(err)
	}
	read, err := newLeaderReader(blind, p.fleet.budgets)
	if err != nil {
		t.Fatal(err)
	}
	err = listUnder(t.Context(), p.fleet.js, read, p.fleet.budgets, []string{jetstream.AllKeys}, "the budgets", false,
		func(kve jetstream.KeyValueEntry) error {
			t.Errorf("handed over %s", kve.Key())
			return nil
		})
	if !errors.Is(err, coord.ErrUnavailable) || !strings.Contains(err.Error(), "past the pass") {
		t.Errorf("a listing whose leader nobody reached = %v, want it unavailable, and saying what it asked", err)
	}
}
