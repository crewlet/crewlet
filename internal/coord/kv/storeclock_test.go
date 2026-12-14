package kv

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// EVERY CLOCK IS READ OFF THE BUCKET WHOSE LEADER STAMPS IT (ADR-0210): a
// stamp judged against another bucket's leader is off by the two leaders'
// disagreement, which one embedded server cannot show, so the mapping itself
// is pinned, and an unknown clock is refused rather than read off any bucket.
//
// Mutation: answer the positions register for the mailboxes clock, and this is red.
func TestEveryClockIsReadOffTheBucketThatStampsIt(t *testing.T) {
	t.Parallel()
	f := openFleet(t, embeddedNATS(t))
	for clock, stamps := range map[coord.BucketClock]jetstream.KeyValue{
		coord.PositionsClock:   f.positions,
		coord.MailboxesClock:   f.mailboxes,
		coord.DeliveriesClock:  f.deliveries,
		coord.ClaimsClock:      f.claims,
		coord.SpendsClock:      f.spends,
		coord.ChatReadsClock:   f.chatReads,
		coord.NodeStatusClock:  f.nodeStatus,
		coord.ApplyStatusClock: f.status,
	} {
		kv, err := f.clockedBucket(clock)
		if err != nil {
			t.Errorf("the %s clock: %v", clock, err)
			continue
		}
		if got, want := kv.Bucket(), stamps.Bucket(); got != want {
			t.Errorf("the %s clock is read off %s, want %s", clock, got, want)
		}
	}
	if _, err := f.clockedBucket("leases"); err == nil {
		t.Error("a clock no bucket keeps was read off one")
	}
}
