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

// nexter is the next word on a reader's inbox ([jsapi.Pulls.Next]).
type nexter interface {
	Next(ctx context.Context) (jsapi.Event, error)
}

// walkPulls is what [walk] needs of a reader's pulls ([jsapi.Pulls]).
type walkPulls interface {
	nexter
	Ask(n, maxBytes int, expires, heartbeat time.Duration) error
	Quiet(ctx context.Context, arrival time.Duration) (jsapi.QuietSays, *jetstream.ConsumerInfo, error)
	Owed(info *jetstream.ConsumerInfo) uint64
}

// errWalkUnanswered is a walk the consumer left silent for
// [jsprovision.LookupBudget] while it still owed deliveries.
var errWalkUnanswered = errors.New("the consumer delivered nothing while it owed deliveries")

// walk hands take what a throwaway consumer that held pending at its creation
// delivers, in order, at most most: pulls of page on one inbox held for the
// whole walk ([jsapi.Pulls]), each waited on [letterQuiet], so a delivery to an
// expired pull still arrives in its place.
//
// THE CONSUMER'S COUNT ENDS IT, never the reader's clock: each delivery says
// what is left, and a pull that brought nothing asks the consumer
// ([jsapi.Pulls.Quiet]), ending where it owes nothing, else pulling again. Past
// [jsprovision.LookupBudget] of silence it fails ([errWalkUnanswered]), never
// answers short: past it any broker state answers. Not a third of the ack
// window ([Queue.unansweredRead]): a walk holds no mail aside.
func walk(ctx context.Context, p walkPulls, pending uint64, page, most int, take func(jsapi.Event) error) error {
	var (
		took int
		// heard is when a delivery last arrived.
		heard = time.Now()
	)
	for pending > 0 && took < most {
		asked := int(min(pending, uint64(page), uint64(most-took)))
		if err := p.Ask(asked, 0, letterQuiet, 0); err != nil {
			return err
		}
		got := 0
		for got < asked && pending > 0 {
			d, err := within(ctx, p, letterQuiet)
			if errors.Is(err, errQuiet) || errors.Is(err, errExpired) {
				break
			}
			if err != nil {
				return err
			}
			if err := take(d); err != nil {
				return err
			}
			pending = d.Meta.NumPending
			got++
		}
		if took += got; got > 0 {
			heard = time.Now()
			continue
		}
		// Asked at the read term alone: a delivery crosses the link in a
		// fraction of it even at the floor.
		says, info, err := p.Quiet(ctx, 0)
		switch {
		case err != nil:
			return err
		case says == jsapi.Drained:
			return nil
		}
		if pending = p.Owed(info); time.Since(heard) >= jsprovision.LookupBudget {
			return fmt.Errorf("%w: silent for %v while it owed %d", errWalkUnanswered,
				jsprovision.LookupBudget, pending)
		}
	}
	return nil
}
