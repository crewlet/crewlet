package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/crewlet/crewlet/internal/queue/topics"
)

// listener is the half of a backend a hearing is made of ([EventQueue.Listen]).
type listener interface {
	Listen(ctx context.Context, pattern string, h ListenFunc) (Unsubscribe, error)
}

// HeardOn is the subjects a mailbox's broker says on that it stored a letter:
// the topic's, and its lane's where it has one ([topics.HeardPrefix]).
func HeardOn(topic string) ([]string, error) {
	if !topics.IsMailbox(topic) {
		return nil, fmt.Errorf("queue: %s is a log, which a broadcast subscription reads: only a "+
			"mailbox's letters are heard of", topic)
	}
	if err := LiteralSubject(topic); err != nil {
		return nil, err
	}
	on := []string{topics.HeardPrefix + topic}
	if HasLane(topic) {
		on = append(on, topics.HeardPrefix+LaneOf(topic))
	}
	return on, nil
}

// HearOf is [EventQueue.Hear] over a backend's own listeners, so both answer
// alike: one listener on each of [HeardOn]'s subjects, and one call of h at a
// time over all of them.
func HearOf(ctx context.Context, on listener, topic string, h func()) (Unsubscribe, error) {
	subjects, err := HeardOn(topic)
	if err != nil {
		return nil, err
	}
	var (
		calling sync.Mutex
		stops   []Unsubscribe
	)
	stop := func(ctx context.Context) error {
		errs := make([]error, 0, len(stops))
		for _, s := range stops {
			errs = append(errs, s(ctx))
		}
		return errors.Join(errs...)
	}
	for _, subject := range subjects {
		one, err := on.Listen(ctx, subject, func(string, []byte) {
			calling.Lock()
			defer calling.Unlock()
			h()
		})
		if err != nil {
			return nil, errors.Join(err, stop(context.WithoutCancel(ctx)))
		}
		stops = append(stops, one)
	}
	return stop, nil
}
