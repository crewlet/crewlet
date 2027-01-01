package kv

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// A LOST RECORD DOESN'T RESET A LEASE'S NUMBER: by a clock that reads no earlier than the last, the next is
// above it. It is about now by the broker's clock, also on a node whose own runs a year ahead and is measured
// by nobody yet, so none is years out of the next one's reach. And it is above what stands in the record,
// whether an older build counted that or a clock was ahead.
//
// Mutations: count on from the record alone; go by the node's own clock while nobody has measured it; by
// neither while nobody has; by the time alone.
func TestALostRecordDoesntResetALeasesNumber(t *testing.T) {
	t.Parallel()
	const seat, year = "seat:a", 365 * 24 * time.Hour
	js := jsOf(embeddedNATS(t))
	s, err := Open(t.Context(), js, js, Config{TTL: time.Minute, BucketPrefix: fmt.Sprintf("t%d", bucketSeq.Add(1)), Reach: InProcess,
		Clock: fleettime.New(func() time.Time { return time.Now().Add(year) },
			func() (time.Duration, time.Duration, bool) { return 0, 0, false })})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	counter := s.Epochs()
	claim := func(when string, above int64) int64 {
		t.Helper()
		lease, refused, err := s.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: "one", TTL: time.Minute})
		if err != nil || lease == nil {
			t.Fatalf("%s: TryAcquire = %v, %q, %v", when, lease, refused, err)
		}
		if ok, err := s.Release(t.Context(), seat, "one", lease.Epoch); err != nil || !ok {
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

// A FLOOR ONLY EVER RAISES: it creates a missing record, lifts one below it
// and leaves one at or above it alone, so every node can floor at boot and agree.
func TestAFloorRaisesTheCounterAndNeverLowersIt(t *testing.T) {
	t.Parallel()
	s := openStore(t, embeddedNATS(t), time.Minute)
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
		raised, err := s.Epochs().Floor(t.Context(), seat, step.floor)
		if err != nil || raised != step.raised {
			t.Fatalf("Floor(%d) = %v, %v; want %v", step.floor, raised, err, step.raised)
		}
	}
	lease, refused, err := s.TryAcquire(t.Context(), seat, coord.AcquireOptions{Owner: "one", TTL: time.Minute})
	if err != nil || lease == nil || lease.Epoch != ahead+8 {
		t.Fatalf("the claim after a floor of %d = %+v, %q, %v; want its number one above it", ahead+7, lease, refused, err)
	}
}
