package kv

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// LeasesBucket is the bucket holding seat and presence leases under prefix,
// the default prefix where it is empty.
func LeasesBucket(prefix string) string {
	if prefix == "" {
		prefix = defaultBucketPrefix
	}
	return prefix + leasesSuffix
}

// LivePresences is every node holding a live presence lease in the leases
// bucket under prefix, read through js and judged as [Store.ListLive] judges
// them. READ-ONLY: it creates, raises or rewrites no bucket, for a caller that
// only inspects a broker (a restore's dry run). No bucket is no node.
func LivePresences(ctx context.Context, js jetstream.JetStream, prefix string) ([]string, error) {
	bucket, err := js.KeyValue(ctx, LeasesBucket(prefix))
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("coord/kv: look up %s: %w", LeasesBucket(prefix), err)
	}
	facts, err := readBucket(ctx, js, bucket)
	if err != nil {
		return nil, err
	}
	look, err := newLeaderReader(js, bucket)
	if err != nil {
		return nil, fmt.Errorf("coord/kv: address %s's leader: %w", bucket.Bucket(), err)
	}
	s := &Store{js: js, view: js, ttl: facts.age, leases: &lane{
		kv: bucket, list: bucket, read: look, look: look,
		stream: facts.stream, maxTTL: facts.age, reapsAtMax: true,
	}}
	live, err := s.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(live))
	for _, l := range live {
		if id, ok := coord.NodeID(l.Resource); ok {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
