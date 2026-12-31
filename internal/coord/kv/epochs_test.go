package kv

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A SINGLE NODE'S FENCING EPOCH OUTLIVES ITS PROCESS. Its leases die with the
// process; a counter that did too would mint 1 again, under rows the previous
// process stamped with a later token in the fleet store. Two processes here
// are two lease tables over one broker, each with its own counter handle.
func TestAnInProcessLeaseTableMintsFromTheCounterThatOutlivesIt(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	cfg := EpochsConfig{BucketPrefix: fmt.Sprintf("t%d", bucketSeq.Add(1)), Reach: InProcess}
	process := func() *memory.Backend {
		t.Helper()
		counter, err := OpenEpochs(t.Context(), jsOf(nc), jsOf(nc), cfg)
		if err != nil {
			t.Fatalf("OpenEpochs: %v", err)
		}
		return &memory.Backend{Epochs: counter}
	}
	const seat = "seat:backend-engineer"
	claim := func(b coord.Backend, owner string) *coord.Lease {
		t.Helper()
		lease, refused, err := b.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: owner, TTL: time.Minute})
		if err != nil || lease == nil {
			t.Fatalf("TryAcquire(%s) = %v, %q, %v", owner, lease, refused, err)
		}
		return lease
	}

	first := process()
	held := claim(first, "first")
	if ok, err := first.Release(t.Context(), seat, held.Owner, held.Epoch); err != nil || !ok {
		t.Fatalf("Release = %v, %v", ok, err)
	}
	before := claim(first, "first")
	if before.Epoch <= held.Epoch {
		t.Fatalf("a re-claim in the same process minted %d after %d, want one above it", before.Epoch, held.Epoch)
	}
	if ok, err := first.Release(t.Context(), seat, before.Owner, before.Epoch); err != nil || !ok {
		t.Fatalf("Release = %v, %v", ok, err)
	}

	after := claim(process(), "second")
	if after.Epoch <= before.Epoch {
		t.Fatalf("the next process claimed at epoch %d, not above the %d the last one "+
			"released: every row that tenure stamped now outranks the seat's holder",
			after.Epoch, before.Epoch)
	}

	// AND A FLEET CARRIES ON FROM IT: the KV lease store mints from the same
	// bucket, so the single node's tokens stay below the fleet's.
	store, err := Open(t.Context(), jsOf(nc), jsOf(nc), Config{TTL: time.Minute, BucketPrefix: cfg.BucketPrefix, Reach: InProcess})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	fleet := claim(store, "fleet-node")
	if fleet.Epoch <= after.Epoch {
		t.Fatalf("the fleet's first claim minted %d, not above the single node's %d", fleet.Epoch, after.Epoch)
	}
}

// A LOST RECORD DOESN'T RESET A LEASE'S NUMBER, in the store and for the leases a single node keeps in
// its process: by a clock that reads no earlier than the last, the next is above it. It is about now by
// the broker's clock, also on a node whose own runs a year ahead and is measured by nobody yet, so none is
// years out of the next one's reach. And it is above what stands in the record, whether an older build
// counted that or a clock was ahead.
//
// Mutations: count on from the record alone; go by the node's own clock while nobody has measured it; by
// neither while nobody has; by the time alone.
func TestALostRecordDoesntResetALeasesNumber(t *testing.T) {
	t.Parallel()
	const seat, year = "seat:a", 365 * 24 * time.Hour
	nc := embeddedNATS(t)
	js := jsOf(nc)
	unmeasured := func() (time.Duration, time.Duration, bool) { return 0, 0, false }
	aheadBy := func(d time.Duration) fleettime.Clock {
		return fleettime.New(func() time.Time { return time.Now().Add(d) }, unmeasured)
	}
	for name, open := range map[string]func(prefix string, clock fleettime.Clock) (coord.Backend, *Epochs){
		"the store": func(prefix string, clock fleettime.Clock) (coord.Backend, *Epochs) {
			s, err := Open(t.Context(), js, js, Config{TTL: time.Minute, BucketPrefix: prefix, Reach: InProcess, Clock: clock})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			return s, s.Epochs()
		},
		"a single node's own": func(prefix string, clock fleettime.Clock) (coord.Backend, *Epochs) {
			counter, err := OpenEpochs(t.Context(), js, js, EpochsConfig{BucketPrefix: prefix, Reach: InProcess, Clock: clock})
			if err != nil {
				t.Fatalf("OpenEpochs: %v", err)
			}
			return &memory.Backend{Epochs: counter}, counter
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prefix := fmt.Sprintf("t%d", bucketSeq.Add(1))
			b, counter := open(prefix, aheadBy(year))
			claim := func(when string, above int64) int64 {
				t.Helper()
				lease, refused, err := b.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: "one", TTL: time.Minute})
				if err != nil || lease == nil {
					t.Fatalf("%s: TryAcquire = %v, %q, %v", when, lease, refused, err)
				}
				if ok, err := b.Release(t.Context(), seat, "one", lease.Epoch); err != nil || !ok {
					t.Fatalf("%s: Release = %v, %v", when, ok, err)
				}
				if lease.Epoch <= above {
					t.Errorf("%s: the lease's number is %d, want one above %d", when, lease.Epoch, above)
				}
				return lease.Epoch
			}
			record := func(epoch int64) {
				t.Helper()
				data, err := encodeValue(resourceValue{Resource: seat, Epoch: epoch})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := counter.kv.Put(t.Context(), encodeResource(seat), data); err != nil {
					t.Fatalf("write the record at %d: %v", epoch, err)
				}
			}
			// A CLAIM OVER A LOST RECORD COMES ONCE THE BROKER'S CLOCK IS PAST THE LAST NUMBER: the next is made of that clock
			// alone then, and within one millisecond it would be the last one again, which the leases refuse.
			passes := func(number int64) {
				t.Helper()
				for at := int64(0); at <= number; {
					now, err := streamClock(t.Context(), js, bucketStream(counter.kv))
					if err != nil {
						t.Fatalf("ask the broker for the time: %v", err)
					}
					at = now.UnixMilli()
				}
			}
			first := claim("the first", 0)
			if at := time.UnixMilli(first); at.After(time.Now().Add(year / 2)) { //fixedwait:stated the number's own instant, by the broker's clock and not the node's
				t.Errorf("a node that runs a year ahead makes the number of %s", at)
			}
			if err := purgeStream(t.Context(), js, bucketStream(counter.kv)); err != nil {
				t.Fatalf("lose the record: %v", err)
			}
			passes(first)
			second := claim("once its record was lost", first)
			record(12)
			passes(second)
			claim("over an older build's count", second)
			far := time.Now().Add(year).UnixMilli()
			record(far)
			if next := claim("over a clock that was ahead", far); next != far+1 {
				t.Errorf("over a number a year ahead the next is %d, want %d", next, far+1)
			}
		})
	}
}

// purgeStream removes all that stream holds.
func purgeStream(ctx context.Context, js jetstream.JetStream, stream string) error {
	s, err := js.Stream(ctx, stream)
	if err != nil {
		return err
	}
	return s.Purge(ctx)
}

// A CLAIM THAT THE GATE REFUSES MAKES NO NUMBER: a newer build's half of a fleet is refused at every sweep
// during a rolling upgrade.
//
// Mutation: advance the counter before the gate is asked.
func TestARefusedClaimMovesNoCounter(t *testing.T) {
	t.Parallel()
	s := openStore(t, embeddedNATS(t), time.Minute)
	claim := func(seat, owner string, protocol int) (*coord.Lease, coord.Refusal) {
		t.Helper()
		lease, refused, err := s.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: owner, TTL: time.Minute, Protocol: protocol})
		if err != nil {
			t.Fatalf("TryAcquire(%s) by %s: %v", seat, owner, err)
		}
		return lease, refused
	}
	first, _ := claim("seat:a", "new", 2)
	if ok, err := s.Release(t.Context(), "seat:a", "new", first.Epoch); err != nil || !ok {
		t.Fatalf("Release = %v, %v", ok, err)
	}
	claim("seat:b", "old", 1)
	counted := func() uint64 {
		t.Helper()
		record, err := s.counter.read.live(t.Context(), encodeResource("seat:a"))
		if err != nil {
			t.Fatalf("read the counter: %v", err)
		}
		return record.Revision()
	}
	before := counted()
	if lease, refused := claim("seat:a", "new", 2); lease != nil || refused != coord.RefusedProtocol {
		t.Fatalf("premise: a claim beside an older protocol = %v, %q, want it refused %q", lease, refused, coord.RefusedProtocol)
	}
	if after := counted(); after != before {
		t.Errorf("a refused claim wrote the counter: revision %d, was %d", after, before)
	}
}

// The in-process lease table runs the contract suite on the counter it really
// mints from: its claim mints outside the lock, a protocol of its own, and
// this is where the suite's stampedes and lapses reach it.
func TestContractInProcessLeasesOnThePersistentCounter(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	coordtest.Run(t, func(t *testing.T) coord.Backend {
		counter, err := OpenEpochs(t.Context(), jsOf(nc), jsOf(nc), EpochsConfig{BucketPrefix: fmt.Sprintf("t%d", bucketSeq.Add(1)), Reach: InProcess})
		if err != nil {
			t.Fatalf("OpenEpochs: %v", err)
		}
		return &memory.Backend{Epochs: counter}
	})
}

// A FLOOR ONLY EVER RAISES: it creates a missing record, lifts one below it
// and leaves one at or above it alone, so every node can floor at boot and agree.
func TestAFloorRaisesTheCounterAndNeverLowersIt(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	counter, err := OpenEpochs(t.Context(), jsOf(nc), jsOf(nc), EpochsConfig{BucketPrefix: fmt.Sprintf("t%d", bucketSeq.Add(1)), Reach: InProcess})
	if err != nil {
		t.Fatalf("OpenEpochs: %v", err)
	}
	const seat = "seat:a"
	// Ahead of the time, which would be above every floor by itself otherwise.
	ahead := time.Now().Add(time.Hour).UnixMilli()
	for _, step := range []struct {
		floor  int64
		raised bool
	}{
		{floor: ahead + 5, raised: true},  // a resource the counter never minted for
		{floor: ahead + 3, raised: false}, // below: never lowered
		{floor: ahead + 5, raised: false}, // at: nothing to do
		{floor: ahead + 7, raised: true},  // above: lifted
	} {
		raised, err := counter.Floor(t.Context(), seat, step.floor)
		if err != nil || raised != step.raised {
			t.Fatalf("Floor(%d) = %v, %v; want %v", step.floor, raised, err, step.raised)
		}
	}
	if next, err := counter.Next(t.Context(), seat); err != nil || next != ahead+8 {
		t.Fatalf("Next after a floor of %d = %d, %v; want one above it", ahead+7, next, err)
	}
}
