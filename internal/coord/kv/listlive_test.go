package kv

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// A HELD LEASE IS LISTED, WHATEVER A COPY THAT IS BEHIND SAYS OF IT.
//
// A lease given up, half claimed or lapsed is a VALUE, so a member that was away
// for less than a lease's term still delivers one for a lease somebody took
// since. Taken as the answer, it listed a held seat, or a node that runs, as
// nobody's until that member had caught up. Each case has the lease taken by
// node-b and replays the pass recorded before that: the listing holds it, by ONE
// read, and that one the leader's.
func TestAHeldLeaseIsListedWhateverACopyThatIsBehindSaysOfIt(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	seat, duty := coord.ClassSeat.Resource("ceo"), coord.WorkerResource("scheduler")
	for _, tc := range []struct {
		name     string
		class    coord.Class
		resource string
		// taken leaves node-b holding the lease, and answers what a member's
		// pass delivered before it did.
		taken func(ctx context.Context, t *testing.T, s *Store, l *lane, resource string) []jetstream.KeyValueEntry
	}{
		{"given up, and taken since", coord.ClassSeat, seat,
			func(ctx context.Context, t *testing.T, s *Store, l *lane, resource string) []jetstream.KeyValueEntry {
				given := takenBy(ctx, t, s, resource, "node-a:1", coordtest.LongTTL)
				if ok, err := s.Release(ctx, resource, given.Owner, given.Epoch); err != nil || !ok {
					t.Fatalf("release %s = (%v, %v)", resource, ok, err)
				}
				behind := recordPass(ctx, t, l.kv)
				takenBy(ctx, t, s, resource, "node-b:1", coordtest.LongTTL)
				return behind
			}},
		{"half claimed, and won since", coord.ClassSeat, seat,
			func(ctx context.Context, t *testing.T, s *Store, l *lane, resource string) []jetstream.KeyValueEntry {
				var behind []jetstream.KeyValueEntry
				s.beforeMint = func(ctx context.Context, _ string) { behind = recordPass(ctx, t, l.kv) }
				takenBy(ctx, t, s, resource, "node-b:1", coordtest.LongTTL)
				return behind
			}},
		{"lapsed, and taken since", coord.ClassWorker, duty,
			func(ctx context.Context, t *testing.T, s *Store, l *lane, resource string) []jetstream.KeyValueEntry {
				takenBy(ctx, t, s, resource, "node-a:1", coordtest.ShortTTL)
				behind := recordPass(ctx, t, l.kv)
				takenBy(ctx, t, s, resource, "node-b:1", coordtest.LongTTL)
				return behind
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s := openStore(t, nc, coordtest.LongTTL)
			t.Cleanup(s.Close)
			l := s.laneFor(tc.resource)
			behind := tc.taken(ctx, t, s, l, tc.resource)
			if heldIn(ctx, t, s, l, behind, tc.resource) {
				t.Fatalf("the recorded pass holds a tenure of %s, so this case replays nothing "+
					"a member that is behind would leave out", tc.resource)
			}
			l.list = replayKV{KeyValue: l.list, pass: behind}

			wire := countWireReads(t, nc, l.kv)
			live, err := s.ListLive(ctx, tc.class)
			if err != nil {
				t.Fatalf("ListLive(%s): %v", tc.class, err)
			}
			if got, want := ownersOf(live), map[string]string{tc.resource: "node-b:1"}; !maps.Equal(got, want) {
				t.Fatalf("ListLive(%s) = %v, want %v: node-b held it before the listing began and "+
					"throughout it, and what a member that is behind delivers says nothing of that",
					tc.class, got, want)
			}
			if n := wire.leaderReads(t); n != 2 {
				t.Errorf("the listing sent the leader %d reads, want 2: the one lease written past its pass, "+
					"and that nothing follows it", n)
			}
			if n := wire.directReads(t); n != 0 {
				t.Errorf("the listing sent %d direct gets, want 0: any member answers one, the one "+
					"that is behind included", n)
			}
			// By its owner too, whom only the leader's record names.
			owned, err := s.ListOwned(ctx, "node-b:1")
			if err != nil {
				t.Fatalf("ListOwned(node-b:1): %v", err)
			}
			if got, want := ownersOf(owned), map[string]string{tc.resource: "node-b:1"}; !maps.Equal(got, want) {
				t.Errorf("ListOwned(node-b:1) = %v, want %v", got, want)
			}
		})
	}
}

// A LISTING ASKS THE LEADER ONLY OF THE LEASES ITS PASS CALLS NOBODY'S: every
// node lists the seats every few seconds, and a read for each held one would grow
// with the company. One that is really nobody's costs its read and stays out.
func TestAListingAsksTheLeaderOnlyOfTheLeasesItsPassCallsNobodys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	nc := embeddedNATS(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	want := map[string]string{}
	for _, seat := range []string{"ceo", "cto", "pm"} {
		resource := coord.ClassSeat.Resource(seat)
		takenBy(ctx, t, s, resource, "node-a:1", coordtest.LongTTL)
		want[resource] = "node-a:1"
	}
	given := takenBy(ctx, t, s, coord.ClassSeat.Resource("qa"), "node-a:1", coordtest.LongTTL)

	wire := countWireReads(t, nc, s.leases.kv)
	list := func() map[string]string {
		t.Helper()
		live, err := s.ListLive(ctx, coord.ClassSeat)
		if err != nil {
			t.Fatalf("ListLive(seat): %v", err)
		}
		return ownersOf(live)
	}
	if got := list(); len(got) != len(want)+1 {
		t.Fatalf("ListLive(seat) = %v, want the four held seats", got)
	}
	if n := wire.leaderReads(t); n != 1 {
		t.Errorf("a listing of four held seats sent the leader %d reads, want the one of what follows its pass", n)
	}

	if ok, err := s.Release(ctx, given.Resource, given.Owner, given.Epoch); err != nil || !ok {
		t.Fatalf("release %s = (%v, %v)", given.Resource, ok, err)
	}
	wire = countWireReads(t, nc, s.leases.kv)
	if got := list(); !maps.Equal(got, want) {
		t.Fatalf("ListLive(seat) = %v, want %v: nobody holds %s", got, want, given.Resource)
	}
	if n := wire.leaderReads(t); n != 2 {
		t.Errorf("a listing of three held seats and one given up sent the leader %d reads, want 2: what "+
			"follows its pass, and the one given up", n)
	}
}

// A LEASE THE LEADER COULDN'T BE ASKED ABOUT LEAVES THE LISTING UNKNOWN, never
// shorter by that lease: whoever reads the list acts on what is missing from it.
func TestAListingThatCannotAskTheLeaderOfALeaseIsUnavailable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	nc := embeddedNATS(t)
	s := openStore(t, nc, coordtest.LongTTL)
	t.Cleanup(s.Close)
	takenBy(ctx, t, s, coord.ClassSeat.Resource("ceo"), "node-a:1", coordtest.LongTTL)
	given := takenBy(ctx, t, s, coord.ClassSeat.Resource("qa"), "node-a:1", coordtest.LongTTL)
	if ok, err := s.Release(ctx, given.Resource, given.Owner, given.Epoch); err != nil || !ok {
		t.Fatalf("release %s = (%v, %v)", given.Resource, ok, err)
	}
	// A client whose API nothing serves: the pass and its index go through the
	// store's own, and only the read of the one lease has nobody to answer it.
	blind, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if s.leases.look, err = newLeaderReader(blind, s.leases.kv); err != nil {
		t.Fatalf("reader: %v", err)
	}

	live, err := s.ListLive(ctx, coord.ClassSeat)
	if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, nats.ErrNoResponders) || live != nil {
		t.Fatalf("ListLive(seat) = (%v, %v), want ErrUnavailable wrapping the read's own failure: "+
			"somebody may hold %s", ownersOf(live), err, given.Resource)
	}
}

// takenBy has owner take resource for ttl, asking again while the store still
// calls it another's.
func takenBy(ctx context.Context, t *testing.T, s *Store, resource, owner string, ttl time.Duration) *coord.Lease {
	t.Helper()
	for {
		lease, _, err := s.TryAcquire(ctx, resource, coord.AcquireOptions{Owner: owner, TTL: ttl, Ungated: true})
		if err != nil {
			t.Fatalf("%s takes %s: %v", owner, resource, err)
		}
		if lease != nil {
			return lease
		}
	}
}

// heldIn reports whether pass, judged alone, has somebody holding resource.
func heldIn(ctx context.Context, t *testing.T, s *Store, l *lane, pass []jetstream.KeyValueEntry, resource string) bool {
	t.Helper()
	for _, kve := range pass {
		if e, ok := decodeEntry(kve, l); ok && e.resource == resource {
			held, err := s.tenure(ctx, e, s.viewClock())
			if err != nil {
				t.Fatalf("judge the recorded %s: %v", resource, err)
			}
			return held
		}
	}
	t.Fatalf("the recorded pass holds no record of %s", resource)
	return false
}

// ownersOf is who holds each of leases, by resource.
func ownersOf(leases []coord.Lease) map[string]string {
	out := make(map[string]string, len(leases))
	for _, l := range leases {
		out[l.Resource] = l.Owner
	}
	return out
}
