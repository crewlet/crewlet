package kv

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// LeasesBucket is the bucket holding seat and presence leases under prefix,
// the default prefix where it is empty.
func LeasesBucket(prefix string) string {
	if prefix == "" {
		prefix = defaultBucketPrefix
	}
	return prefix + leasesSuffix
}

// LivePresences is every node with a live presence lease in the leases bucket
// under prefix, by its id, and the process that holds it. Read through js
// across a link to a broker clustered or not, and judged as [Store.ListLive]
// judges them. READ-ONLY: it creates, raises or rewrites no bucket, for a
// caller that only inspects a broker (a restore's dry run). No bucket is no
// node.
func LivePresences(ctx context.Context, js jetstream.JetStream, prefix string, clustered bool) (map[string]string, error) {
	found, err := jsprovision.LookupBucket(ctx, js, LeasesBucket(prefix))
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("coord/kv: look up %s: %w", LeasesBucket(prefix), err)
	}
	bucket := settled(js, found, AcrossLink, clustered, leaseHolding)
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
	holders := make(map[string]string, len(live))
	for _, l := range live {
		if id, ok := coord.NodeID(l.Resource); ok {
			holders[id] = l.Owner
		}
	}
	return holders, nil
}
