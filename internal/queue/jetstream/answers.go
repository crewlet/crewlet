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

// changesNothing is what a stop answers [noSuchDelivery] with: progress, the
// one answer that touches no other delivery, where an acknowledgement would
// settle everything below it on a consumer whose acknowledgements are cumulative.
var changesNothing = server.AckProgress

// answeredConsumers is, for each consumer this client answered a delivery of,
// the subject [Queue.awaitAnswers] asks it on.
type answeredConsumers struct {
	mu    sync.Mutex
	askOn map[pullKey]string
}

// sent records an answer sent on reply, a delivery's own reply subject.
func (a *answeredConsumers) sent(key pullKey, reply string) {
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

// awaitAnswers waits until the broker has TAKEN every answer this client sent,
// for a stop about to close the connection and perhaps the broker with it: an
// answer is published, not confirmed, and waits on a queue of the consumer in
// the broker's memory, dropped if the broker stops first. A hand-back lost so
// is restored as outstanding, unseen for the rest of its ack window.
//
// ONE REQUEST A CONSUMER, NOT ONE AN ANSWER: a consumer takes its answers in
// order, so its reply to one that changes nothing, progress on a delivery it
// does not hold ([noSuchDelivery]), vouches for all before it. Sent once the
// loops have ended, or a later answer goes unvouched. No responders is a
// consumer that is gone, and nothing to wait for.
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
