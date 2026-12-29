package jsapi

import (
	"context"
	"errors"
	"fmt"
	"time"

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

// Passes has one make a pass until one comes to its end. one says whether the leader had heard
// from every other member before the pass it made ([Index.Settled]), and why it was lost.
//
// A PASS THAT DID NOT COME TO ITS END IS THROWN AWAY and another made, on an index of its own,
// which waits an election out. After [PassesMost] otherwise reads what the passes did not, given
// their number and the last one's end; without it that end is the answer. BUT NOT WHILE A LEADER
// BEFORE THIS ONE MAY STILL ANSWER ([Index]): only a pass held to the index's end tells its copy
// from the leader's. More of them are made then, for as long as a read of the leader is asked
// ([Leader.asked]), which cuts none that is under way.
//
// A SERVER THAT MAKES NO SUCH PASS ([ErrOtherCopy]) is not asked for more than [PassesMost]: held
// to one, a reading would find nothing for as long as a member is away.
func (l *Leader) Passes(ctx context.Context, one func() (settled bool, err error),
	otherwise func(made int, last error) error) error {

	making, cancel := context.WithTimeout(ctx, l.asked(ctx))
	defer cancel()
	for made := 1; ; made++ {
		settled, err := one()
		lost, other := errors.Is(err, ErrPassLost), errors.Is(err, ErrOtherCopy)
		again := made < PassesMost || !settled
		if other {
			again = made < PassesMost && !settled
		}
		switch {
		case !lost && !other:
			return err
		case !again && otherwise == nil:
			return fmt.Errorf("after %d passes: %w", made, err)
		case !again:
			return otherwise(made, err)
		case made >= PassesMost:
			if ended := BetweenPasses(making); ended != nil {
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
// missing, whichever member it is asked through. p's UpTo and Prove are filled in here.
//
// ONE THAT WAS REMOVED JUST BEFORE CAN BE AMONG THEM, while a member is away: a removal has no
// sequence, so the copy of a leader that was replaced doesn't show that it lacks one.
//
// Its consumer counts as a reader of the stream for [passLinger] past its end, and no longer.
func (l *Leader) Messages(ctx context.Context, p Pass, from uint64, most int) ([]Delivery, error) {
	p.from, p.most = max(from, 1), most
	var found []Delivery
	if err := l.Passes(ctx, func() (bool, error) {
		found = nil
		index, held, err := l.holds(ctx, p.Filters)
		if err != nil || !held || index.Last < p.from {
			return true, err
		}
		p.UpTo, p.Prove = index.Last, !index.Settled
		return index.Settled, l.over(ctx, p, func(d Delivery) { found = append(found, d) })
	}, nil); err != nil {
		return nil, fmt.Errorf("jsapi: read %s's messages from its leader: %w", l.stream, err)
	}
	return found, nil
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
