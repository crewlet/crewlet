package changefeed_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/changefeed"
)

// A DELIVERY CARRIES ITS RECORD'S BROKER INSTANT, which every wake of the
// change takes (notify.Routed.WakeAt), so wakes order as their log does: a
// change stored first is announced first however its writer's clock read. A
// record with no broker instant carries none, for the publish to mint.
//
// Mutation: drop the stamp, and each delivery carries no instant at all, to
// be minted at its publish by whichever node relayed it.
func TestADeliveryCarriesItsRecordsBrokerInstant(t *testing.T) {
	t.Parallel()
	docs, pub, cl, tr := newEstate(), &capture{}, newClaims(), newProbe()
	feed, err := changefeed.New(changefeed.Options{Opener: docs, Publisher: pub, Claims: cl, Translator: tr})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		feed.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	stored := time.Date(2026, 12, 13, 9, 0, 0, 0, time.FixedZone("ahead", 3600))
	docs.deliver(changefeed.Record{ID: "u1", Key: "item/u1", StoredAt: stored, Payload: []byte(`{}`)})
	settle(t, func() bool { return pub.count() == 1 }, "the stored change never became a wake")
	docs.deliver(changefeed.Record{ID: "u2", Key: "item/u2", Payload: []byte(`{}`)})
	settle(t, func() bool { return pub.count() == 2 }, "the unstamped change never became a wake")

	pub.mu.Lock()
	defer pub.mu.Unlock()
	if got := pub.sent[0].Timestamp; !got.Equal(stored) || got.Location() != time.UTC {
		t.Errorf("the delivery is stamped %v, want its record's broker instant %v in UTC", got, stored.UTC())
	}
	if got := pub.sent[1].Timestamp; !got.IsZero() {
		t.Errorf("a record with no broker instant was stamped %v, want none for its publish to mint", got)
	}
}
