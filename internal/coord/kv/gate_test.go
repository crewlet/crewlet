package kv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// olderProtocol and newerProtocol are a mixed fleet's two builds, SPELLED
// rather than derived from coord.ProtocolVersion: this build is version 1, so
// "one below this build" is a protocol no lease can hold. The gate's
// arithmetic is relative, as are the coordtest suite's protocol cases.
const (
	olderProtocol = 1
	newerProtocol = 2
)

// holdSeats claims n fresh seats ungated, the way a fleet's seats come to be
// held without a gate being judged for each.
func holdSeats(tb testing.TB, s *Store, n int) {
	tb.Helper()
	for i := range n {
		lease, _, err := s.TryAcquire(context.Background(),
			coord.ClassSeat.Resource(fmt.Sprintf("held-%d", i)),
			coord.AcquireOptions{Owner: "node-b/1", TTL: coordtest.LongTTL, Ungated: true})
		if err != nil || lease == nil {
			tb.Fatalf("hold seat %d: (%v, %v)", i, lease, err)
		}
	}
}

// delivered is how many messages the broker has sent to its clients — which is
// what a listing of the lease buckets costs: one per record, per bucket read.
func delivered(ns *server.Server) int64 {
	v, err := ns.Varz(nil)
	if err != nil {
		panic(err)
	}
	return v.OutMsgs
}

// A GATED CLAIM COSTS THE SAME WITH TWO THOUSAND LEASES HELD AS WITH TEN.
//
// A gate that LISTED the lease buckets made a claim's cost grow with the
// leases held, and a fleet claiming from cold grow with their square. A
// listing costs its records, delivered one by one, and the broker counts every
// message it delivers, so the case compares what a claim was delivered at the
// two sizes. One claim BEFORE the counted ones starts the view and pays its
// load of the seat lease bucket, a cost once per run, not per claim.
func TestAGatedClaimCostsTheSameWhateverIsHeld(t *testing.T) {
	t.Parallel()
	const claims = 20
	perClaim := func(held int) float64 {
		ns, nc := embeddedServer(t)
		s := openStore(t, nc, coordtest.LongTTL)
		holdSeats(t, s, held)
		claim := func(name string) {
			lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource(name),
				coord.AcquireOptions{Owner: "node-a/1", TTL: coordtest.LongTTL})
			if err != nil || lease == nil {
				t.Fatalf("gated claim of %s with %d held: (%v, %v)", name, held, lease, err)
			}
		}
		claim("warm")
		before := delivered(ns)
		for i := range claims {
			claim(fmt.Sprintf("claimed-%d", i))
		}
		if _, _, err := s.FleetProtocolFloor(t.Context()); err != nil {
			t.Fatalf("floor: %v", err)
		}
		return float64(delivered(ns)-before) / claims
	}
	few, many := perClaim(10), perClaim(2000)
	// A claim is a handful of reads and writes and a view that is
	// delivered the claim's own writes: a few dozen messages, the same at
	// either size. One listing of two thousand seats is two thousand.
	if many > few+20 {
		t.Fatalf("a gated claim was delivered %.0f messages with 2,000 leases held "+
			"and %.0f with 10 — its cost grows with the fleet's leases", many, few)
	}
}

// A LEASE WRITTEN THE INSTANT BEFORE A GATE IS JUDGED IS IN THE GATE.
//
// A watch lags the store by what it has not yet been delivered; the barrier
// makes a gate exact rather than recent. A claim starts the view first, so
// what follows is not its initial load: an older build's lease lands, and the
// very next gated claim must be refused for it, and the floor must name it.
//
// A HUNDRED TIMES, because the defect is a race: a gate judged without the
// barrier lost to the watch about once in fifteen attempts.
func TestALeaseWrittenJustBeforeAGateIsInIt(t *testing.T) {
	t.Parallel()
	for attempt := range 100 {
		s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
		if lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource("first"),
			coord.AcquireOptions{Owner: "node-a/1", TTL: coordtest.LongTTL,
				Protocol: newerProtocol}); err != nil || lease == nil {
			t.Fatalf("start the view with a claim: (%v, %v)", lease, err)
		}
		if lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource("older"),
			coord.AcquireOptions{Owner: "old-node/1", TTL: coordtest.LongTTL,
				Protocol: olderProtocol, Ungated: true}); err != nil || lease == nil {
			t.Fatalf("an older build's lease: (%v, %v)", lease, err)
		}
		lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource("next"),
			coord.AcquireOptions{Owner: "node-a/1", TTL: coordtest.LongTTL, Protocol: newerProtocol})
		if err != nil {
			t.Fatalf("attempt %d: the gated claim: %v", attempt, err)
		}
		if lease != nil {
			t.Fatalf("attempt %d: a gated claim straight after an older build's lease "+
				"landed was granted — the gate judged a view that had not taken it in",
				attempt)
		}
		floor, found, err := s.FleetProtocolFloor(t.Context())
		if err != nil || !found || floor != olderProtocol {
			t.Fatalf("attempt %d: the floor is (%d, %v, %v), want the older build's %d",
				attempt, floor, found, err, olderProtocol)
		}
	}
}

// A LEASE REPLACED WHILE THE VIEW WALKS TOWARD IT IS IN THE GATE.
//
// The watch walks the bucket by sequence and the broker passes over a record
// already replaced, so an older build's lease renewed after the barrier read
// its target, but before the walk reached the lease, reaches the view only
// past the target. The case starts the walk at exactly that moment and holds
// it there: the floor must still name the older build.
//
// Mutation: let the barrier pass once the view reaches its target, whatever
// the walk skipped, and the floor is the newer build's.
func TestALeaseReplacedWhileTheViewWalksTowardItIsInTheGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
	claim := func(name, owner string, protocol int) *coord.Lease {
		t.Helper()
		lease, _, err := s.TryAcquire(ctx, coord.NodeResource(name), coord.AcquireOptions{
			Owner: owner, TTL: coordtest.LongTTL, Protocol: protocol, Ungated: true})
		if err != nil || lease == nil {
			t.Fatalf("claim %s: (%v, %v)", name, lease, err)
		}
		return lease
	}
	older := claim("old", "old:1", olderProtocol)
	claim("new", "new:1", newerProtocol)
	s.gate.mu.Lock()
	started := s.gate.run != nil
	s.gate.mu.Unlock()
	if started {
		t.Fatal("an ungated claim started the view, so this case cannot start its walk")
	}
	walk := &heldWalk{KeyValue: s.leases.list, begin: make(chan struct{}),
		release: make(chan struct{})}
	reads := make(chan struct{}, 8)
	s.leases.list, s.view = walk, readSignals{JetStream: s.view, read: reads}

	type floorAnswer struct {
		floor int
		found bool
		err   error
	}
	answered := make(chan floorAnswer, 1)
	go func() {
		floor, found, err := s.FleetProtocolFloor(ctx)
		answered <- floorAnswer{floor, found, err}
	}()
	<-reads
	end, err := s.streamEnd(ctx, s.leases)
	if err != nil {
		t.Fatalf("read the bucket's last write: %v", err)
	}
	if ok, err := s.Renew(ctx, older.Resource, older.Owner, older.Epoch, coordtest.LongTTL); err != nil || !ok {
		t.Fatalf("renew the older build's lease: (%v, %v)", ok, err)
	}
	walk.upTo = end.last
	close(walk.begin)

	var got floorAnswer
	select {
	case got = <-answered:
	case <-reads:
		close(walk.release)
		got = <-answered
	}
	if got.err != nil || !got.found || got.floor != olderProtocol {
		t.Fatalf("the floor is (%d, %v, %v) with the older build's lease renewed while the "+
			"view walked toward it, want %d", got.floor, got.found, got.err, olderProtocol)
	}
}

// heldWalk starts the gate view's watch only once begin is closed, so the
// broker's walk begins after what the case wrote by then, and hands over
// nothing past revision upTo, set before begin closes, until release is closed.
type heldWalk struct {
	jetstream.KeyValue
	begin, release chan struct{}
	upTo           uint64
}

func (w *heldWalk) WatchAll(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	out := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(out)
		select {
		case <-w.begin:
		case <-ctx.Done():
			return
		}
		watch, err := w.KeyValue.WatchAll(ctx, opts...)
		if err != nil {
			return
		}
		defer func() { _ = watch.Stop() }()
		for kve := range watch.Updates() {
			if kve != nil && kve.Revision() > w.upTo {
				select {
				case <-w.release:
				case <-ctx.Done():
					return
				}
			}
			select {
			case out <- kve:
			case <-ctx.Done():
				return
			}
		}
	}()
	return stubWatcher{ch: out}, nil
}

// readSignals is a client that says each time a stream's state was read
// through it, once the answer is in.
type readSignals struct {
	jetstream.JetStream
	read chan<- struct{}
}

func (r readSignals) RequestWithContext(ctx context.Context, subject string, req []byte) (*nats.Msg, error) {
	reply, err := r.Conn().RequestWithContext(ctx, subject, req)
	if strings.Contains(subject, ".STREAM.INFO.") {
		r.read <- struct{}{}
	}
	return reply, err
}

// THE VIEW STOPS WHEN NOTHING JUDGES A GATE, AND STARTS AGAIN WHEN SOMETHING
// DOES.
//
// Its standing cost is every lease write in the fleet delivered to it, so a
// node that has stopped claiming must stop paying it; and a view that stopped
// learned of no write while stopped, so it must not answer from what it held.
func TestTheViewStopsWhenIdleAndStartsAgainWhenAsked(t *testing.T) {
	t.Parallel()
	s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
	claim := func(name string, protocol int, ungated bool) {
		t.Helper()
		lease, _, err := s.TryAcquire(t.Context(), coord.ClassSeat.Resource(name),
			coord.AcquireOptions{Owner: "node-a/" + name, TTL: coordtest.LongTTL,
				Protocol: protocol, Ungated: ungated})
		if err != nil || lease == nil {
			t.Fatalf("claim %s: (%v, %v)", name, lease, err)
		}
	}
	claim("first", newerProtocol, false)
	s.gate.mu.Lock()
	started := s.gate.run
	s.gate.lastUse = time.Now().Add(-2 * gateViewIdle)
	s.gate.mu.Unlock()
	if started == nil {
		t.Fatal("a gated claim judged no view")
	}

	over := func(run *gateRun) bool {
		s.gate.mu.Lock()
		defer s.gate.mu.Unlock()
		return run.failed != nil
	}
	s.gate.stopIfIdle()
	pollUntil(t, "an idle view's watch to stop", func() bool { return over(started) })
	s.gate.mu.Lock()
	stopped := s.gate.run == nil
	s.gate.mu.Unlock()
	if !stopped {
		t.Fatal("an idle view is still running")
	}

	// WHILE IT IS STOPPED an older build's lease lands; the next gate
	// starts a new view, which must see it.
	claim("older", olderProtocol, true)
	floor, found, err := s.FleetProtocolFloor(t.Context())
	if err != nil || !found || floor != olderProtocol {
		t.Fatalf("after a restart the floor is (%d, %v, %v), want %d", floor, found, err,
			olderProtocol)
	}
	s.gate.mu.Lock()
	restarted := s.gate.run
	s.gate.mu.Unlock()
	if restarted == nil || restarted == started {
		t.Fatal("a gate judged after the view stopped did not start a new one")
	}

	// AND CLOSE WAITS FOR IT, after which none begins any more.
	s.Close()
	if !over(restarted) {
		t.Fatal("Close returned with the view's watch still running")
	}
	if _, _, err := s.FleetProtocolFloor(t.Context()); !errors.Is(err, coord.ErrUnavailable) || s.gate.run != nil {
		t.Errorf("a gate of a closed store = %v, with a view begun = %v; want that it can't be told, and none", err, s.gate.run != nil)
	}
}

// BenchmarkAGatedClaim is what a gated seat claim costs with ten leases held
// and with ten thousand.
func BenchmarkAGatedClaim(b *testing.B) {
	for _, held := range []int{10, 10_000} {
		b.Run(fmt.Sprintf("held=%d", held), func(b *testing.B) {
			_, nc := embeddedServer(b)
			s, err := Open(context.Background(), jsOf(nc), jsOf(nc), Config{
				TTL: coordtest.LongTTL, BucketPrefix: fmt.Sprintf("b%d", bucketSeq.Add(1)),
				Reach: InProcess,
			})
			if err != nil {
				b.Fatalf("Open: %v", err)
			}
			b.Cleanup(s.Close)
			holdSeats(b, s, held)
			// One claim first: the view's load of the seat lease bucket is
			// paid once per run of it, not per claim.
			if lease, _, err := s.TryAcquire(context.Background(), coord.ClassSeat.Resource("warm"),
				coord.AcquireOptions{Owner: "node-a/1", TTL: coordtest.LongTTL}); err != nil || lease == nil {
				b.Fatalf("warm the view: (%v, %v)", lease, err)
			}
			b.ResetTimer()
			for i := range b.N {
				lease, _, err := s.TryAcquire(context.Background(),
					coord.ClassSeat.Resource(fmt.Sprintf("bench-%d", i)),
					coord.AcquireOptions{Owner: "node-a/1", TTL: coordtest.LongTTL})
				if err != nil || lease == nil {
					b.Fatalf("gated claim: (%v, %v)", lease, err)
				}
			}
		})
	}
}

// THE POST-WRITE RE-CHECK GIVES BACK ONLY A NEW CLAIM. A lower-protocol lease
// can land between the check and the write; refused on the re-check, a FRESH
// claim is released at once, so the newer node holds no seat beside a peer
// whose build means something else by holding it, while a RE-claim is kept, so
// a lower node appearing never pulls a seat from under a turn mid-flight.
// TryAcquire's pre-check refuses before any write when the gate is already
// blocked, so the give-back is reached only here, driven directly.
func TestTheProtocolReCheckGivesBackOnlyANewClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fresh    bool
		stillOwn bool
	}{
		{"a new claim is released", true, false},
		{"a re-claim is kept", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := openStore(t, embeddedNATS(t), coordtest.LongTTL)
			seat := "seat:engineer"
			opts := coord.AcquireOptions{Owner: "new:1", TTL: coordtest.LongTTL, Protocol: newerProtocol}
			lease, refused, err := s.TryAcquire(ctx, seat, opts)
			if err != nil || lease == nil {
				t.Fatalf("claim = (%v, %q, %v)", lease, refused, err)
			}
			// A lower-protocol node becomes live after the claim was judged.
			if older, _, err := s.TryAcquire(ctx, coord.NodeResource("old"), coord.AcquireOptions{
				Owner: "old:1", TTL: coordtest.LongTTL,
				Protocol: olderProtocol, Ungated: true,
			}); err != nil || older == nil {
				t.Fatalf("plant the lower-protocol presence = (%v, %v)", older, err)
			}

			want := leaseValue{Resource: seat, Owner: "new:1", Epoch: lease.Epoch}
			got, err := s.settle(ctx, s.leases, seat, want, opts, newerProtocol, tc.fresh)
			if err != nil || got.lease != nil || got.refused != coord.RefusedProtocol {
				t.Fatalf("settle beside a lower-protocol node = (%v, %q, %v), want a refusal %q",
					got.lease, got.refused, err, coord.RefusedProtocol)
			}
			current, err := s.Get(ctx, seat)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if own := current != nil && current.Owner == "new:1"; own != tc.stillOwn {
				t.Fatalf("after the re-check the seat reads %v, want still held = %v", current, tc.stillOwn)
			}
		})
	}
}
