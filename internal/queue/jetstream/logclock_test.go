package jetstream

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// THE LOG'S CLOCK IS THE ONE ITS RECORDS ARE STAMPED ON (ADR-0210): the
// stream leader's own instant in the info it answers, never the reading
// node's, the stream's creation or its last record's. The leader's answer is
// stated here, three instants far apart and far from now, so the reading is
// exact; a leader that states none is an error, never a zero instant.
//
// Mutation: answer plain time.Now, time.Now shifted, Created or State.LastTime,
// or drop the zero check, and this is red.
func TestTheLogsClockIsTheOneItsRecordsAreStampedOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	spec := probeDomain()
	log, err := domainQueue(t, spec).DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	live, err := log.stateInfo(ctx)
	if err != nil || live == nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	stamp := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	stated := *live
	stated.TimeStamp = stamp
	stated.Created = stamp.Add(-5 * time.Hour)
	stated.State.LastTime = stamp.Add(-3 * time.Hour)

	answer := func(info jetstream.StreamInfo) {
		t.Helper()
		if log.leader, err = jsapi.NewLeader(&stating{info: info}, spec.Name); err != nil {
			t.Fatal(err)
		}
	}
	answer(stated)
	read, err := log.Clock(ctx)
	if err != nil {
		t.Fatalf("read the log's clock: %v", err)
	}
	if !read.Equal(stamp) {
		t.Fatalf("the log's clock read %v; its leader stated %v (created %v, last record %v)",
			read, stamp, stated.Created, stated.State.LastTime)
	}

	// AND ITS FIRST RECORD IS AS OLD AS THAT CLOCK SAYS, zero where it holds none.
	stated.State.FirstTime = stamp.Add(-4 * time.Hour)
	for _, held := range []uint64{0, 3} {
		stated.State.Msgs = held
		answer(stated)
		stats, err := log.Stats(ctx)
		if want := time.Duration(min(held, 1)) * 4 * time.Hour; err != nil || stats.OldestAge != want {
			t.Fatalf("a log of %d records says its first is %s old (%v), want %s", held, stats.OldestAge, err, want)
		}
	}

	unstamped := stated
	unstamped.TimeStamp = time.Time{}
	answer(unstamped)
	if read, err := log.Clock(ctx); err == nil || !strings.Contains(err.Error(), "reported no timestamp") {
		t.Fatalf("a leader stating no instant read as %v, %v; want the no-timestamp error", read, err)
	}
}

// A RUNNING LEADER STATES ITS CLOCK: the real server answers a reading, so the
// derivation above is what a sweep reads in production.
func TestARunningLogsLeaderStatesItsClock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	spec := probeDomain()
	log, err := domainQueue(t, spec).DomainLog(ctx, spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	read, err := log.Clock(ctx)
	if err != nil || read.IsZero() {
		t.Fatalf("read a running log's clock: %v, %v", read, err)
	}
}
