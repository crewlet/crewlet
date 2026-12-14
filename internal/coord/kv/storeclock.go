package kv

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// StoreClock reads bucket's clock now, its stream leader's ([streamClock]):
// the clock that bucket's entries are stamped on ([coord.Stored]).
func (f *FleetStore) StoreClock(ctx context.Context, bucket coord.BucketClock) (time.Time, error) {
	kv, err := f.clockedBucket(bucket)
	if err != nil {
		return time.Time{}, err
	}
	now, err := streamClock(ctx, f.js, bucketStream(kv))
	if err != nil || f.jumped == nil {
		return now, err
	}
	return now.Add(time.Duration(f.jumped.Load())), nil
}

// clockedBucket is the bucket whose leader stamps what bucket names.
func (f *FleetStore) clockedBucket(bucket coord.BucketClock) (jetstream.KeyValue, error) {
	switch bucket {
	case coord.PositionsClock:
		return f.positions, nil
	case coord.MailboxesClock:
		return f.mailboxes, nil
	case coord.DeliveriesClock:
		return f.deliveries, nil
	case coord.ClaimsClock:
		return f.claims, nil
	case coord.SpendsClock:
		return f.spends, nil
	case coord.ChatReadsClock:
		return f.chatReads, nil
	case coord.NodeStatusClock:
		return f.nodeStatus, nil
	case coord.ApplyStatusClock:
		return f.status, nil
	case coord.RunsClock:
		return f.runs, nil
	}
	return nil, fmt.Errorf("coord/kv: no bucket keeps the %q clock", bucket)
}

// stampOf is the instant the leader stamped entry at, in bucket B.
//
//coord:storeclock
func stampOf[B coord.StoreBucket](entry jetstream.KeyValueEntry) coord.Stored[B] {
	return coord.StoredOn[B](entry.Created())
}
