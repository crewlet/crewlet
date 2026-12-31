package jsapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// PassesMost is how many passes a reading makes before it takes it that passes do not get
// through here. Three: one is lost to a leader that moves or a connection that drops, once
// each time.
const PassesMost = 3

// PassIdle is how long a pass or a watch may go without a word from its consumer before it is taken
// for lost, where no message on its way takes longer to cross ([PassQuiet]).
//
// Five seconds is the client's own idleness interval for an ordered consumer (nats.go js.go,
// orderedHeartbeatsInterval), where the broker calls it idle. Shorter, a busy server's pause
// throws a pass away; longer, a lost one holds its caller longer. A cost bound, never a
// correctness one.
const PassIdle = 5 * time.Second

// RoutePace is how long a mebibyte is given to cross from one member to another: 2 Mbit/s. Nothing
// says how fast a route is, and a member's own connection carries what the leader sends as fast as
// that did. At this pace the largest message, 8 MiB, is waited for about as long as a reader of an
// ordinary consumer waits for one ([jsprovision.LookupBudget]). It only bounds the wait for a leader
// that says nothing: one that answers ends it sooner ([word]).
const RoutePace = 4 * time.Second

// PassQuiet is [Pass.Quiet] where a message of messageBytes may be what is crossing, at pace across a
// link and at [RoutePace] at the least: RAW, since a delivery carries it as it is stored ([Sending]).
func PassQuiet(messageBytes int, pace time.Duration) time.Duration {
	return PassIdle + Sending(messageBytes, max(pace, RoutePace))
}

// Passes has one make a pass until one comes to its end.
//
// A PASS THAT DID NOT COME TO ITS END IS THROWN AWAY and another made, on an index of its own,
// which waits an election out. After [PassesMost], otherwise reads what the passes did not, given
// their number and the last one's end. AT ONCE where another pass is likely no better: the server
// makes no such pass ([ErrOtherCopy]), or no word of the leader got here ([errNoWord]), as over a
// connection between two members that is dead while the one that carries the API's answers is not.
//
// WITH NO OTHER WAY TO READ (nil) more passes are made, for as long as a read of the leader is
// asked ([Leader.asked]), which cuts none that is under way: a server that led before and answers
// too ([ErrLedBefore]) loses each in which it is heard beside the leader.
func (l *Leader) Passes(ctx context.Context, one func() error, otherwise func(made int, last error) error) error {
	making, cancel := context.WithTimeout(ctx, l.asked(ctx))
	defer cancel()
	for made := 1; ; made++ {
		err := one()
		lost, other := errors.Is(err, ErrPassLost), errors.Is(err, ErrOtherCopy)
		vain := other || errors.Is(err, errNoWord)
		switch {
		case !lost && !other:
			return err
		case otherwise != nil && (vain || made >= PassesMost):
			return otherwise(made, err)
		case other:
			return err
		case made >= PassesMost:
			if ended := pause(making); ended != nil {
				return fmt.Errorf("%w after %d passes, the last: %w", ended, made, err)
			}
		}
	}
}

// asked is how long a read of the leader is asked again: [jsprovision.LookupBudget], and no
// longer than the client's own bound for a caller without a deadline, who counts on that.
func (l *Leader) asked(ctx context.Context) time.Duration {
	if _, set := ctx.Deadline(); set || l.timeout <= 0 {
		return jsprovision.LookupBudget
	}
	return min(l.timeout, jsprovision.LookupBudget)
}

// Messages is every message under p's filters, in stream order, as the leader holds them: none
// that was stored before the call is missing, whichever member it is asked through, but for the two
// seconds that [heardWithin] leaves a leader which was replaced. p's UpTo is filled in here.
//
// ONE THAT WAS REMOVED JUST BEFORE CAN BE AMONG THEM, while a member is away: a removal has no
// sequence, so the copy of a leader that was replaced doesn't show that it lacks one.
//
// ONLY OVER A STREAM KEPT BY AGE OR LIMITS, any other is refused ([ErrOtherCopy]): one kept by interest
// and a work queue remove what their readers are done with, a pass counts as a reader on the leader
// alone, and what is acknowledged meanwhile can then go from the leader's copy alone.
func (l *Leader) Messages(ctx context.Context, p Pass) ([]Delivery, error) {
	return l.messages(ctx, server.DeliverAll, p)
}

// messages is [Leader.Messages], or no more than the first of them from [Pass.first] on.
func (l *Leader) messages(ctx context.Context, policy server.DeliverPolicy, p Pass) ([]Delivery, error) {
	var found []Delivery
	if err := l.Passes(ctx, func() error {
		found = nil
		index, held, err := l.holds(ctx, p.Filters)
		if err != nil || !held || index.Last < p.first {
			return err
		}
		p.UpTo = index.Last
		return l.over(ctx, policy, p, func(d Delivery) { found = append(found, d) })
	}, nil); err != nil {
		return nil, fmt.Errorf("jsapi: read %s's messages from its leader: %w", l.stream, err)
	}
	return found, nil
}

// NewestOn is the newest message on subject, never a filter, as the leader holds it, or [ErrNoMessage]:
// for a stream that lets no member answer a direct read ([Leader.Proven] asks one), and a caller to
// whom its place is enough. READ AS A LISTING IS, by p's own Term and Quiet, and headers alone with
// p.HeadersOnly: two round trips, one where the leader names nothing there, and no word is kept.
func (l *Leader) NewestOn(ctx context.Context, subject string, p Pass) (Delivery, error) {
	p.Filters = []string{subject}
	var newest Delivery
	if err := l.Passes(ctx, func() error {
		named := false
		index, err := l.IndexAndNewest(ctx, subject, func(held map[string]uint64) error {
			named = named || len(held) > 0
			return nil
		})
		switch {
		case err != nil:
			return err
		case !named:
			return ErrNoMessage
		}
		p.UpTo, p.Mark, newest = index.Last, index.Newest, Delivery{}
		err = l.Newest(ctx, p, func(d Delivery) { newest = d })
		if err == nil && newest.Sequence == 0 {
			err = fmt.Errorf("%w: written again or removed before its turn", ErrPassLost)
		}
		if errors.Is(err, ErrPassLost) && newest.Sequence == 0 {
			// A message that its server can't read ends every pass so, and only asked for does it say it.
			if _, why := l.Last(ctx, subject); errors.Is(why, ErrUnread) {
				return why
			}
		}
		return err
	}, nil); err != nil {
		return Delivery{}, fmt.Errorf("jsapi: read %s's newest message on %q from its leader: %w", l.stream, subject, err)
	}
	return newest, nil
}

// holds is what the leader says of itself with the first of filters that it holds a message under,
// or with the last where it holds none under any: counted, never listed ([Leader.Names]). For a pass,
// so it refuses a stream that none may be made over.
func (l *Leader) holds(ctx context.Context, filters []string) (index Index, held bool, err error) {
	for _, filter := range filters {
		info, err := l.stated(ctx, filter)
		if err != nil {
			return Index{}, false, err
		}
		if kept := info.Config.Retention; kept != server.LimitsPolicy {
			return Index{}, false, fmt.Errorf("%w: %s is kept by %v, and a pass would count as a reader of it", ErrOtherCopy, l.stream, kept)
		}
		if index = indexOf(info); info.Total > 0 {
			return index, true, nil
		}
	}
	return index, false, nil
}
