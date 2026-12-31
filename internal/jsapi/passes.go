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

// PassIdle is how long a pass or a watch may go without a word from its consumer in process
// before it is taken for lost; across a link the crossing of its largest message comes on top
// ([PassQuiet]).
//
// Five seconds is the client's own idleness interval for an ordered consumer (nats.go js.go,
// orderedHeartbeatsInterval), where the broker calls it idle. Shorter, a busy server's pause
// throws a pass away; longer, a lost one holds its caller longer. A cost bound, never a
// correctness one.
const PassIdle = 5 * time.Second

// PassQuiet is [Pass.Quiet] where a message of messageBytes may be what is crossing: RAW, since
// a delivery carries it as it is stored ([Sending]).
func PassQuiet(messageBytes int, pace time.Duration) time.Duration {
	return PassIdle + Sending(messageBytes, pace)
}

// Passes has one make a pass until one comes to its end.
//
// A PASS THAT DID NOT COME TO ITS END IS THROWN AWAY and another made, on an index of its own,
// which waits an election out. After [PassesMost], and at once where the server makes no such pass
// ([ErrOtherCopy]), otherwise reads what the passes did not, given their number and the last one's
// end.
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
		switch {
		case !lost && !other:
			return err
		case otherwise != nil && (other || made >= PassesMost):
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

// Messages is every message under p's filters from sequence from on, in stream order, most of
// them at the most (0 is all), as the leader holds them: none that was stored before the call is
// missing, whichever member it is asked through, but for the two seconds that [heardWithin] leaves
// a leader which was replaced. p's UpTo is filled in here.
//
// ONE THAT WAS REMOVED JUST BEFORE CAN BE AMONG THEM, while a member is away: a removal has no
// sequence, so the copy of a leader that was replaced doesn't show that it lacks one.
//
// Its consumer counts as a reader of the stream for [passLinger] past its end, and no longer.
func (l *Leader) Messages(ctx context.Context, p Pass, from uint64, most int) ([]Delivery, error) {
	p.from, p.most = max(from, 1), most
	var found []Delivery
	if err := l.Passes(ctx, func() error {
		found = nil
		index, held, err := l.holds(ctx, p.Filters)
		if err != nil || !held || index.Last < p.from {
			return err
		}
		p.UpTo = index.Last
		return l.over(ctx, server.DeliverByStartSequence, p, func(d Delivery) { found = append(found, d) })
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
// or with the last where it holds none under any: counted, never listed ([Leader.Names]).
func (l *Leader) holds(ctx context.Context, filters []string) (index Index, held bool, err error) {
	for _, filter := range filters {
		info, err := l.stated(ctx, filter)
		if err != nil {
			return Index{}, false, err
		}
		if index = indexOf(info); info.Total > 0 {
			return index, true, nil
		}
	}
	return index, false, nil
}
