package jsapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// followed is the nth delivery of a follower's consumer, of the stream's message at ten times that.
func followed(nth int) *nats.Msg {
	return &nats.Msg{Subject: fmt.Sprintf("log.%d", nth), Sub: &nats.Subscription{}, Data: []byte("held"),
		Reply: fmt.Sprintf("$JS.ACK.LOG.follow.1.%d.%d.1700000000000000000.0", nth*10, nth)}
}

// beatAfter is a beat of a follower's consumer that has delivered last messages.
func beatAfter(last int) *nats.Msg {
	return &nats.Msg{Header: nats.Header{statusHeader: {StatusHeartbeat}, server.JSLastConsumerSeq: {fmt.Sprint(last)},
		server.JSLastStreamSeq: {fmt.Sprint(last * 10)}}}
}

// A FOLLOWER'S CONSUMER IS LOST ONCE THE LEADER SHOWS THAT NOTHING OF IT IS ON ITS WAY, and by no silence
// alone, however long: a message of megabytes that crosses a slow link holds up the leader's word as it does
// every beat, and a broker that is away says nothing at all. One that beats is asked about by nobody.
//
// Mutations: in [Following.Each] take a silence for the loss; ask the leader before a beat is late; wait on
// though its word is here.
func TestAFollowersSilenceIsALossOnlyOnceNothingIsOnItsWay(t *testing.T) {
	t.Parallel()
	const late = followBeat + jsprovision.ReadTerm
	for name, tc := range map[string]struct {
		words []time.Duration // when each word of the consumer arrives
		says  time.Duration   // how long the leader's word takes once it is asked for, 0 for ever
		asked int             // how often it is asked for
		lost  time.Duration   // when the consumer is given up, 0 where it is not
	}{
		"it beats":                       {[]time.Duration{followBeat, 2 * followBeat, 3 * followBeat}, time.Millisecond, 1, 3*followBeat + late + time.Millisecond + jsprovision.ReadTerm},
		"a beat a little late":           {[]time.Duration{late - time.Millisecond}, time.Millisecond, 1, 2*late + jsprovision.ReadTerm},
		"a large message is crossing":    {[]time.Duration{4 * time.Minute}, 4 * time.Minute, 1, 0},
		"its beat just behind the word":  {[]time.Duration{late + time.Second}, time.Millisecond, 2, 2*late + time.Second + time.Millisecond + jsprovision.ReadTerm},
		"the broker is away for an hour": {[]time.Duration{time.Hour}, 0, 1, 0},
		"it is gone":                     {nil, time.Second, 1, late + time.Second + jsprovision.ReadTerm},
	} {
		synctest.Test(t, func(t *testing.T) {
			began, arrives, asked := time.Now(), make(chan *nats.Msg, len(tc.words)), 0
			for _, at := range tc.words {
				time.AfterFunc(at, func() { arrives <- beatAfter(0) })
			}
			ctx, enough := context.WithTimeout(t.Context(), 2*time.Hour)
			defer enough()
			f := &Following{resume: func(string) error { return nil }, leads: func(context.Context) (Reign, error) { return Reign{}, nil },
				next: func(ctx context.Context) (*nats.Msg, error) {
					select {
					case msg := <-arrives:
						if tc.lost == 0 {
							enough() // It was waited for, which is what the case is of.
						}
						return msg, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				},
				says: func(ctx context.Context) error {
					asked++
					var word <-chan time.Time
					if tc.says > 0 {
						word = time.After(tc.says)
					}
					select {
					case <-word:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}}
			err := f.Each(ctx, func(Delivery) { t.Errorf("%s: a beat was handed on", name) })
			if lost := errors.Is(err, ErrConsumerLost); lost != (tc.lost > 0) || lost && time.Since(began) != tc.lost {
				t.Errorf("%s: it ended after %v with %v, want its consumer lost after %v", name, time.Since(began), err, tc.lost)
			}
			if asked != tc.asked {
				t.Errorf("%s: the leader was asked for a word %d times, want %d", name, asked, tc.asked)
			}
		})
	}
}

// WHAT A FOLLOWER HANDS ON HAS NO GAP. Its consumer numbers what it delivers and says with each beat how many that
// is: one that is short of a delivery, or has begun again, is lost, and so is one that the broker says has ended. A
// caller that leaves and a connection that closes are no loss of it.
//
// Mutations: leave the number of a delivery unread; the count of a beat; take what ends the connection for a loss.
func TestAFollowerHandsOnWhatIsDeliveredWithoutAGap(t *testing.T) {
	t.Parallel()
	ended := &nats.Msg{Header: nats.Header{statusHeader: {"409"}, descriptionHeader: {"Consumer Deleted"}}}
	for name, tc := range map[string]struct {
		words []*nats.Msg
		ends  error // what ends it after them
		reads int
		lost  bool
	}{
		"one after another":        {[]*nats.Msg{followed(1), beatAfter(1), followed(2), followed(3), beatAfter(3)}, context.Canceled, 3, false},
		"a delivery is missing":    {[]*nats.Msg{followed(1), followed(3)}, nil, 1, true},
		"the last one is missing":  {[]*nats.Msg{followed(1), beatAfter(2)}, nil, 1, true},
		"it began again":           {[]*nats.Msg{followed(1), followed(2), followed(1)}, nil, 2, true},
		"it began again and beats": {[]*nats.Msg{followed(1), beatAfter(0)}, nil, 1, true},
		"it was ended":             {[]*nats.Msg{followed(1), ended}, nil, 1, true},
		"the connection closed":    {[]*nats.Msg{followed(1)}, nats.ErrConnectionClosed, 1, false},
	} {
		words := slices.Clone(tc.words)
		f := &Following{resume: func(string) error { return nil },
			next: func(context.Context) (*nats.Msg, error) {
				if len(words) == 0 {
					return nil, tc.ends
				}
				msg := words[0]
				words = words[1:]
				return msg, nil
			}}
		var read []uint64
		err := f.Each(t.Context(), func(d Delivery) { read = append(read, d.Sequence) })
		if errors.Is(err, ErrConsumerLost) != tc.lost || tc.ends != nil && !errors.Is(err, tc.ends) {
			t.Errorf("%s: it ended with %v, want its consumer lost = %v", name, err, tc.lost)
		}
		if want := []uint64{10, 20, 30}[:tc.reads]; !slices.Equal(read, want) {
			t.Errorf("%s: it handed on %v, want %v", name, read, want)
		}
	}
}

// A FOLLOWER GIVES UP A CONSUMER WHOSE MAKER LEADS NO MORE, though it beats: that member's copy may stand still. One
// that leads again has another lead, before which the stream may have been another's. Where nobody says who leads,
// it goes on.
//
// Mutations: ask nobody; hold the names alone against each other; take the want of an answer for another's lead.
func TestAFollowerGivesUpACopyWhoseMemberLeadsNoMore(t *testing.T) {
	t.Parallel()
	first, nobody := Reign{"node-a", 1}, Reign{}
	for name, tc := range map[string]struct {
		leads []Reign // at each asking
		lost  bool    // at the last of them
	}{
		"the same leads on":        {[]Reign{first, first, first, first}, false},
		"another leads":            {[]Reign{first, {"node-b", 2}}, true},
		"it leads again":           {[]Reign{{"node-a", 3}}, true},
		"nobody says, then others": {[]Reign{nobody, nobody, {"node-c", 2}}, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			began, asked := time.Now(), 0
			due := time.Duration(len(tc.leads)) * followLook
			ctx, enough := context.WithTimeout(t.Context(), due+followBeat)
			defer enough()
			f := &Following{Under: first, resume: func(string) error { return nil },
				next: func(ctx context.Context) (*nats.Msg, error) {
					select {
					case <-time.After(followBeat):
						return beatAfter(0), nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				},
				leads: func(context.Context) (now Reign, err error) {
					if now = tc.leads[asked]; now == nobody {
						err = errors.New("nobody answers")
					}
					asked++
					return now, err
				}}
			err := f.Each(ctx, func(Delivery) { t.Errorf("%s: a beat was handed on", name) })
			if lost := errors.Is(err, ErrConsumerLost); lost != tc.lost || lost && time.Since(began) != due {
				t.Errorf("%s: it ended after %v with %v, want its consumer lost = %v, after %v", name, time.Since(began), err, tc.lost, due)
			}
			if asked != len(tc.leads) {
				t.Errorf("%s: it asked %d times who leads, want %d", name, asked, len(tc.leads))
			}
		})
	}
}

// A LEADER THAT IS AWAY MAKES NO WAIT LONGER: a word is waited for as long as what is ahead of it may take, and a
// follower that had asked for hours would wait for hours once the leader is back. One that makes no such consumer
// has answered with that.
//
// Mutations: let the wait grow whatever failed; ask a server on that makes none.
func TestALeaderThatIsAwayMakesNoWaitLonger(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		if err := patiently(t.Context(), func(ctx context.Context) (*nats.Msg, error) {
			until, _ := ctx.Deadline()
			if given := time.Until(until); given != PassIdle {
				t.Fatalf("ask %d waits %v for a word, want %v", asked+1, given, PassIdle)
			}
			if asked++; asked < 100 {
				return nil, nats.ErrNoResponders
			}
			return nil, fmt.Errorf("the pass: %w", ErrOtherCopy)
		}); err != nil || asked != 100 {
			t.Errorf("after %d asks: %v", asked, err)
		}
	})
}
