package jetstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// newestWait is how long a walk of a log's subjects waits for its next record:
// longer than the iterator's own heartbeat check, which makes a consumer whose
// pull the broker dropped again, so only a broker that delivers nothing ends it.
const newestWait = 30 * time.Second

// Newest is the newest sequence the log holds on every subject, from one read of
// the whole log's headers. For a log that keeps one record a subject: 110,000 of
// them took 1.3 s, where asking subject by subject is a round trip each.
//
// HELD TO WHAT THE LEADER HOLDS WHEN IT ENDS, not to where the log ended when it began: a
// subject written again meanwhile has its old record gone and its new one past there. And
// the broker places the read on any member that stores the stream, where one that stays
// behind would leave records out: that walk fails, for the caller to ask again.
func (l *DomainLog) Newest(ctx context.Context) (map[string]uint64, error) {
	first, last, err := l.Bounds(ctx)
	if err != nil {
		return nil, err
	}
	newest := map[string]uint64{}
	if last < first || last == 0 {
		return newest, nil
	}
	cons, err := jsprovision.MakeOwn(ctx, l.q.provisioning(), func(ctx context.Context, id string) (jetstream.Consumer, error) {
		l.q.noteConsumerProposal()
		return l.js.OrderedConsumer(ctx, l.name, jetstream.OrderedConsumerConfig{
			DeliverPolicy: jetstream.DeliverAllPolicy,
			HeadersOnly:   true,
			NamePrefix:    l.q.ownConsumer("newest", id),
		})
	}, func(id string, _ jetstream.Consumer) {
		l.q.discard(l.name, jsapi.OrderedConsumer(l.q.ownConsumer("newest", id)))
	})
	if err != nil {
		return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
	}
	defer l.q.API().Discard(l.q.nc, l.name, cons)
	records, err := cons.Messages()
	if err != nil {
		return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
	}
	defer records.Stop()
	if err := walkNewest(ctx, records, newest, last, newestWait, l.after); err != nil {
		return nil, fmt.Errorf("jetstream: read the subjects of %q: %w", l.name, err)
	}
	return newest, nil
}

// walkNewest reads records into newest until after knows none past the last one read.
// ahead is the newest record known of, which an iterator that delivers nothing for wait
// has not reached.
func walkNewest(ctx context.Context, records jetstream.MessagesContext, newest map[string]uint64, ahead uint64,
	wait time.Duration, after func(ctx context.Context, seq uint64, at time.Time) (uint64, bool, error)) error {
	for at := uint64(0); ; {
		msg, err := nextWithin(ctx, records, wait)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("the broker delivered nothing past %d for %s, and the log goes on to %d: "+
				"the member it was read from is behind, or the rest was removed meanwhile", at, wait, ahead)
		case err != nil:
			return err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return fmt.Errorf("place a record: %w", err)
		}
		at = meta.Sequence.Stream
		newest[msg.Subject()] = at
		if meta.NumPending > 0 {
			continue
		}
		next, more, err := after(ctx, at, meta.Timestamp)
		if err != nil || !more {
			return err
		}
		ahead = next
	}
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
