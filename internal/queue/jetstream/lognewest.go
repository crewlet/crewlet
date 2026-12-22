package jetstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

// newestWait is how long a walk of a log's subjects waits for its next record:
// longer than the iterator's own heartbeat check, which makes a consumer whose
// pull the broker dropped again, so only a broker that delivers nothing ends it.
const newestWait = 30 * time.Second

// Newest is the newest sequence the log holds on every subject, from one read of
// the whole log's headers. For a log that keeps one record a subject: 110,000 of
// them took 1.3 s, where asking subject by subject is a round trip each.
//
// HELD TO WHAT THE LEADER HOLDS: the broker places the read on any member that stores
// the stream, and one that is behind would leave out records the log holds. A walk that
// ends before the leader's newest record fails, for the caller to ask again.
func (l *DomainLog) Newest(ctx context.Context) (map[string]uint64, error) {
	first, last, err := l.Bounds(ctx)
	if err != nil {
		return nil, err
	}
	newest := map[string]uint64{}
	if last < first || last == 0 {
		return newest, nil
	}
	config := jetstream.OrderedConsumerConfig{
		DeliverPolicy: jetstream.DeliverAllPolicy,
		HeadersOnly:   true,
		// NAMED, so a create asked again makes the same consumer.
		NamePrefix: "newest_" + nuid.Next(),
	}
	var cons jetstream.Consumer
	l.q.noteConsumerProposal()
	err = l.q.provisioning().Write(ctx, func(ctx context.Context) error {
		var createErr error
		cons, createErr = l.js.OrderedConsumer(ctx, l.name, config)
		return createErr
	}, func(int) { l.q.noteConsumerProposal() })
	if err != nil {
		return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
	}
	records, err := cons.Messages()
	if err != nil {
		return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
	}
	defer records.Stop()
	for at := uint64(0); at < last; {
		msg, err := nextWithin(ctx, records, newestWait)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return nil, fmt.Errorf("jetstream: the broker delivered nothing of %q past %d for %s, "+
				"and the log ends at %d", l.name, at, newestWait, last)
		case err != nil:
			return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, fmt.Errorf("jetstream: place a record of %q: %w", l.name, err)
		}
		at = meta.Sequence.Stream
		newest[msg.Subject()] = at
		if meta.NumPending > 0 || at >= last {
			continue
		}
		next, more, err := l.after(ctx, at, meta.Timestamp)
		switch {
		case err != nil:
			return nil, err
		case more:
			return nil, fmt.Errorf("jetstream: the read of %q ended at %d, and its leader holds %d "+
				"too: the member it was read from is behind", l.name, at, next)
		}
		return newest, nil
	}
	return newest, nil
}

// after is the oldest record the leader holds past the one at seq, stored at the instant
// at; false where that one is the newest. NOT BY THE LOG'S LAST SEQUENCE, which outlives
// a record somebody purged: a walk held to it would fail until the next one is written.
func (l *DomainLog) after(ctx context.Context, seq uint64, at time.Time) (uint64, bool, error) {
	next, _, held, err := l.Since(ctx, at.Add(time.Nanosecond))
	return next, held && next > seq, err
}

// nextWithin is the iterator's next record, waited for no longer than wait.
func nextWithin(ctx context.Context, records jetstream.MessagesContext, wait time.Duration) (jetstream.Msg, error) {
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return records.Next(jetstream.NextContext(waiting))
}
