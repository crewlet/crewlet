package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// Epochs is the fencing counter of every resource the deployment has ever
// leased: the crewlet_epochs bucket, with NO TTL, and the placement hints on
// its records (package doc, "Three buckets, and why the epoch needs its own").
// It is a type of its own because the counter outlives the process even on one
// node: a single node's leases are in-process (internal/coord/memory), but the
// rows its tokens are compared with (an executor's owner_epoch) persist. So
// [Store] opens it for its claims and the engine hands the same bucket to a
// single node's leases, keeping tokens monotone across a move to a fleet. It
// persists with the stream (stream.store_dir), as the rows do.
type Epochs struct {
	// js is the HOLD client every epoch write and read rides (package doc,
	// "Two clients").
	js jetstream.JetStream
	// kv is the bucket over js, settled (settle.go) like every other this
	// package writes.
	kv jetstream.KeyValue
	// read is the bucket's leader read over js: a counter read off a replica
	// that is behind would mint a token some tenure already holds.
	read *leaderReader
	// list is the bucket over the READ client, settled, for the placement
	// hints a listing scans ([Store.PreferredNodes]).
	list jetstream.KeyValue
	// clock is what a number is made of ([Epochs.advance]).
	clock fleettime.Clock
}

// EpochsConfig is what the counter's bucket needs, and the part of [Config]
// the lease buckets share with it.
type EpochsConfig struct {
	// Clustered is whether this node's broker has PEERS; see [Config].
	Clustered bool
	// Replicas is the bucket's JetStream replica count. Zero means 1.
	Replicas int
	// BucketPrefix names the bucket "<prefix>_epochs". Empty means
	// "crewlet". It must be the prefix the deployment's lease store uses,
	// or the two count the same resource twice.
	BucketPrefix string
	// Reach is how this node's connection reaches the bucket ([Reach]).
	// Required.
	Reach Reach
	// Clock is the fleet's time as this node has it, which a token is made of
	// ([Epochs.advance]). Zero is a process that measures none: its own clock,
	// held to the broker's.
	Clock fleettime.Clock
}

func (c *EpochsConfig) normalize() error {
	if c.Clock.IsZero() {
		c.Clock = fleettime.New(nil, nil)
	}
	if err := checkReach("EpochsConfig", c.Reach); err != nil {
		return err
	}
	if c.BucketPrefix == "" {
		c.BucketPrefix = defaultBucketPrefix
	}
	if c.Replicas == 0 {
		c.Replicas = 1
	}
	switch {
	case c.Replicas < 0 || c.Replicas > maxReplicas:
		return fmt.Errorf("coord/kv: Config.Replicas %d is outside 1..%d", c.Replicas, maxReplicas)
	case !validBucketName.MatchString(c.BucketPrefix + leasesSuffix):
		return fmt.Errorf("coord/kv: Config.BucketPrefix %q is not a valid bucket name "+
			"(letters, digits, '-' and '_' only)", c.BucketPrefix)
	}
	return nil
}

// OpenEpochs creates or adopts the epochs bucket alone, for a node whose
// leases are not on this broker (see [Epochs]): provisioned over read, its
// counter written over hold ([Open]). Idempotent, and safe to call
// concurrently with [Open] on the same prefix, which opens the same bucket.
func OpenEpochs(ctx context.Context, hold, read jetstream.JetStream, cfg EpochsConfig) (*Epochs, error) {
	if hold == nil || read == nil {
		return nil, errNoJetStream
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return openEpochs(ctx, hold, read, cfg)
}

// openEpochs opens the bucket on a configuration already normalized.
func openEpochs(ctx context.Context, hold, js jetstream.JetStream, cfg EpochsConfig) (*Epochs, error) {
	name := cfg.BucketPrefix + epochsSuffix
	bucket, facts, err := openBucket(ctx, js, cfg.Clustered, jetstream.KeyValueConfig{
		Bucket: name,
		Description: "Crewlet fencing epochs and placement hints; NO TTL, the next epoch has to be " +
			"above the last one here, long after the lease key expired",
		Replicas: cfg.Replicas,
	})
	if err != nil {
		return nil, fmt.Errorf("coord/kv: open %s: %w", name, err)
	}
	// THE SHARPEST RETENTION IN THIS STORE: an epoch bucket with any age forgets
	// the last token it gave out, which the next has to be above. A peer's aged
	// bucket is reported, not refused ([reportRetention]), with the remedy that
	// fixes it.
	reportRetention(ctx, bucket.Bucket(), 0, facts)
	held, read, err := bindHold(ctx, hold, bucket, cfg.Reach, cfg.Clustered, epochsHolding)
	if err != nil {
		return nil, err
	}
	return &Epochs{js: hold, kv: held, read: read, clock: cfg.Clock,
		list: settled(js, bucket, cfg.Reach, cfg.Clustered, epochsHolding)}, nil
}

// Next mints resource's next fencing token: strictly above every token the
// counter has handed out for it, on this node or any other, before or after
// any restart. An error is UNKNOWN and mints nothing a caller may use; a
// value the counter took on the way is a gap, and gaps are harmless.
//
// It leaves the placement hint as it stands, which is what a claimant that
// keeps its hints elsewhere (the in-process leases) needs. Such a claim writes no
// record that the broker stamps, so the bucket's leader is asked for the time.
func (e *Epochs) Next(ctx context.Context, resource string) (int64, error) {
	stamped, err := streamClock(ctx, e.js, bucketStream(e.kv))
	if err != nil {
		return 0, err
	}
	epoch, _, err := e.advance(ctx, resource, "", stamped)
	return epoch, err
}

// Floor raises resource's counter to at least floor, so the next token it
// mints is above it, and reports whether it moved. It never lowers one.
//
// FOR A TOKEN THE COUNTER MINTED AND LOST, as where a bucket is deleted while the
// fleet is down (the remedy every retention mismatch names), and a clock that reads
// earlier than it: the time alone gives none above it until that time has come
// ([Epochs.advance]), so the seat's next holder would be older than its own rows.
func (e *Epochs) Floor(ctx context.Context, resource string, floor int64) (bool, error) {
	key := encodeResource(resource)

	for range casAttempts {
		kve, err := e.read.live(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			data, err := encodeValue(resourceValue{Resource: resource, Epoch: floor})
			if err != nil {
				return false, err
			}
			if _, err := createKey(ctx, e.js, e.kv, key, data, nil); err != nil {
				if errors.Is(err, jetstream.ErrKeyExists) {
					continue
				}
				return false, unavailable("floor epoch "+resource, err)
			}
			return true, nil
		}
		if err != nil {
			return false, unavailable("read epoch "+resource, err)
		}
		var cur resourceValue
		if err = json.Unmarshal(kve.Value(), &cur); err != nil {
			return false, fmt.Errorf("%w: decode epoch record for %s: %w",
				coord.ErrUnavailable, resource, err)
		}
		if cur.Epoch >= floor {
			return false, nil
		}
		cur.Resource, cur.Epoch = resource, floor
		data, err := encodeValue(cur)
		if err != nil {
			return false, err
		}
		if _, err := e.kv.Update(ctx, key, data, kve.Revision()); err != nil {
			if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
				continue
			}
			return false, unavailable("floor epoch "+resource, err)
		}
		return true, nil
	}
	return false, contended("floor", resource)
}

// advance moves resource's counter on by a CAS and returns the new token with the placement hint
// that now stands. Its caller already holds the resource in the claiming state; the CAS loop is for
// a claiming record that lapsed while a peer took over.
//
// A TOKEN IS THE TIME IN MILLISECONDS, or one above the last where that isn't later, so a lost
// record doesn't reset it. Where the record is lost and the clock reads earlier than the last
// number (the clocks had run ahead, or one is behind now), the next number can be below the last
// until that time has come, and [Epochs.Floor] is what raises it for a seat's runs. stamped is the
// broker's instant on this claim, which holds a clock nobody measured yet ([fleettime.Clock.NumberPast]).
//
// A claim that names no node leaves the hint alone: it records the last DELIBERATE placement, not
// the holder, and outlives the lease key it was set through because this record has no TTL.
func (e *Epochs) advance(ctx context.Context, resource, preferred string, stamped time.Time) (int64, string, error) {
	key := encodeResource(resource)

	for range casAttempts {
		kve, err := e.read.live(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			next := resourceValue{Resource: resource, Epoch: e.past(0, stamped), Preferred: preferred}
			//nolint:govet // shadow: scoped to this block; see .golangci.yml
			data, err := encodeValue(next)
			if err != nil {
				return 0, "", err
			}
			if _, err := createKey(ctx, e.js, e.kv, key, data, nil); err != nil {
				if errors.Is(err, jetstream.ErrKeyExists) {
					continue
				}
				return 0, "", unavailable("mint epoch "+resource, err)
			}
			return next.Epoch, next.Preferred, nil
		}
		if err != nil {
			return 0, "", unavailable("read epoch "+resource, err)
		}

		var cur resourceValue
		if err = json.Unmarshal(kve.Value(), &cur); err != nil {
			// What was handed out last is what a token has to be above, so an
			// unreadable record is UNKNOWN: no claim.
			return 0, "", fmt.Errorf("%w: decode epoch record for %s: %w",
				coord.ErrUnavailable, resource, err)
		}
		next := resourceValue{Resource: resource, Epoch: e.past(cur.Epoch, stamped), Preferred: cur.Preferred}
		if preferred != "" {
			next.Preferred = preferred
		}
		data, err := encodeValue(next)
		if err != nil {
			return 0, "", err
		}
		if _, err := e.kv.Update(ctx, key, data, kve.Revision()); err != nil {
			if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
				continue
			}
			return 0, "", unavailable("bump epoch "+resource, err)
		}
		return next.Epoch, next.Preferred, nil
	}
	return 0, "", contended("advance", resource)
}

// past is the token after last ([Epochs.advance]), whether the clock is measured or not. Beside a
// record it is above the last whatever the clock says, and without one there is nothing better to
// give: waiting for a measure would hold up every claim at a start.
func (e *Epochs) past(last int64, stamped time.Time) int64 {
	next, _ := e.clock.NumberPast(uint64(max(last, 0)), stamped)
	return int64(next)
}

// pin records a placement hint without moving the counter, the case where
// a live holder is re-placed mid-tenure.
func (e *Epochs) pin(ctx context.Context, resource, preferred string) error {
	key := encodeResource(resource)

	for range casAttempts {
		kve, err := e.read.live(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			// Only if the record vanished under a live lease, which nothing
			// here does; the lease record still carries the hint, so no failure.
			return nil
		}
		if err != nil {
			return unavailable("read epoch "+resource, err)
		}
		var cur resourceValue
		if err = json.Unmarshal(kve.Value(), &cur); err != nil {
			return fmt.Errorf("%w: decode epoch record for %s: %w",
				coord.ErrUnavailable, resource, err)
		}
		if cur.Preferred == preferred {
			return nil
		}
		cur.Preferred = preferred
		cur.Resource = resource
		data, err := encodeValue(cur)
		if err != nil {
			return err
		}
		if _, err := e.kv.Update(ctx, key, data, kve.Revision()); err != nil {
			if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
				continue
			}
			return unavailable("pin hint "+resource, err)
		}
		return nil
	}
	return contended("pin", resource)
}
