package kv

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// ForgetPlacements takes every node that out names out of the placement hints
// under prefix, the default prefix where it is empty: no seat was on one of them
// then ([Store.PreferredNodes]). Through js across a link to a broker clustered or
// not. The counter on each record stands, as every token has to be above the last.
// No bucket is no hint.
//
// NOT IN [coord.Backend], whose claims only ever name another node: a restore alone
// leaves one out ([FleetStore.ForgetNodes]).
func ForgetPlacements(ctx context.Context, js jetstream.JetStream, prefix string, clustered bool,
	out func(node string) bool) error {

	if prefix == "" {
		prefix = defaultBucketPrefix
	}
	name := prefix + epochsSuffix
	found, err := jsprovision.LookupBucket(ctx, js, name)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("coord/kv: look up %s: %w", name, err)
	}
	bucket := settled(js, found, AcrossLink, clustered, epochsHolding)
	read, err := newLeaderReader(js, bucket)
	if err != nil {
		return fmt.Errorf("coord/kv: address %s's leader: %w", name, err)
	}
	s := &Store{js: js, view: js, counter: &Epochs{js: js, kv: bucket, read: read, list: bucket}}
	last, err := s.PreferredNodes(ctx, coord.ClassSeat)
	if err != nil {
		return err
	}
	for resource, node := range last {
		if !out(node) {
			continue
		}
		if err = s.counter.pin(ctx, resource, ""); err != nil {
			return err
		}
	}
	return nil
}
