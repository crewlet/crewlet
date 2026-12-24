package jetstream

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// answersTerm bounds how long a stop waits, once for all its consumers, for
// the broker to have taken what this client answered ([Queue.awaitAnswers]).
// A broker that is there takes about a millisecond, a starved one tens of them;
// what runs into the bound is one that has gone, which must not hold a drain.
const answersTerm = 2 * time.Second

// noSuchDelivery is a stream sequence no stream reaches, so no consumer holds
// a delivery of it.
const noSuchDelivery = 1<<63 - 1

// changesNothing is what a stop answers [noSuchDelivery] with: progress, which
// touches the delivery it names and no other, and is replied to. The server
// does not reply to an acknowledgement of a sequence past the stream's end.
var changesNothing = server.AckProgress

// answeredConsumers is, for each consumer this client answered a delivery of,
// the subject [Queue.awaitAnswers] asks it on: an attachment's ([inboxMail]) and
// a state log's group's ([DomainGroup]). Not a state log's reader's
// ([DomainConsumer]), which is moved back to its checkpoint at every start.
type answeredConsumers struct {
	mu    sync.Mutex
	askOn map[pullKey]string
}

// sent records an answer sent on reply, a delivery's own reply subject, unless
// sending it failed, and returns err, how the sending went.
func (a *answeredConsumers) sent(key pullKey, reply string, err error) error {
	if err == nil {
		a.record(key, reply)
	}
	return err
}

func (a *answeredConsumers) record(key pullKey, reply string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, known := a.askOn[key]; known {
		return
	}
	if subject, ok := noSuchDeliveryOf(reply); ok {
		if a.askOn == nil {
			a.askOn = map[pullKey]string{}
		}
		a.askOn[key] = subject
	}
}

// dropped forgets a consumer that was deleted.
func (a *answeredConsumers) dropped(key pullKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.askOn, key)
}

func (a *answeredConsumers) subjects() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Collect(maps.Values(a.askOn))
}

// noSuchDeliveryOf is reply, a delivery's reply subject, naming
// [noSuchDelivery] of the same consumer. The stream sequence is the fourth
// token from the subject's fixed part: $JS.ACK.<stream>.<consumer>.<deliveries>.
// <stream sequence>…, nine tokens, or with a domain and an account ahead of the
// stream, eleven or more.
func noSuchDeliveryOf(reply string) (string, bool) {
	tokens := strings.Split(reply, ".")
	at := 5
	switch {
	case len(tokens) >= 11:
		at = 7
	case len(tokens) != 9:
		return "", false
	}
	tokens[at] = strconv.FormatInt(noSuchDelivery, 10)
	return strings.Join(tokens, "."), true
}

// awaitAnswers waits until each consumer's leader has TAKEN every answer this
// client sent, for a stop about to close the connection and perhaps the broker
// with it: an answer is published, not confirmed, and waits in the broker's
// memory, dropped if it stops first, its message then outstanding for the rest
// of its ack window. A consumer takes answers in order, so ONE REQUEST EACH, sent
// once the loops have ended, vouches for all before it.
//
// TAKEN BY THE LEADER, NOT AGREED: a replicated consumer has only proposed them
// to its group when it replies, and a leader stopping right then can still lose
// them. An acknowledgement's reply waits for the group, but settles a delivery.
// No responders is a consumer that is gone, or has no leader to wait for.
func (q *Queue) awaitAnswers(ctx context.Context) {
	subjects := q.answered.subjects()
	if len(subjects) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, answersTerm)
	defer cancel()
	asked := make([]error, len(subjects))
	var wg sync.WaitGroup
	for i, subject := range subjects {
		// A request on a connection that is down would wait for its return.
		if !q.nc.IsConnected() {
			asked[i] = nats.ErrDisconnected
			continue
		}
		wg.Go(func() { _, asked[i] = q.nc.RequestWithContext(ctx, subject, changesNothing) })
	}
	if q.answersAwaited != nil {
		q.answersAwaited()
	}
	wg.Wait()
	failed := slices.DeleteFunc(asked, func(err error) bool {
		return err == nil || errors.Is(err, nats.ErrNoResponders)
	})
	if len(failed) > 0 {
		q.log.WarnContext(ctx, "answers_unconfirmed", "consumers", len(failed), "of", len(subjects),
			"error", failed[0].Error(),
			"detail", "the broker did not say in time that it took this node's last answers, so mail "+
				"handed back or finished just now may be delivered again once its ack window passes")
	}
}
