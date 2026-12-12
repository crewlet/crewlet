package jetstream

import (
	"context"
	"errors"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A WALK OF A THROWAWAY CONSUMER (a peek, a dead-letter listing) ENDS ON THE
// BROKER'S ANSWER, never on the reader's clock: a pull the broker holds past
// the reader's wait is waited on, and the walk is whole when the answer comes;
// one never answered fails rather than read short; a consumer that says it
// holds nothing more ends it with what it delivered. Ended on a fixed wait, a
// peek under a stalled broker answered Backlog and DeadLetters short. In a
// bubble, the broker scripted behind the pulls.
//
// Mutation: end a walk at a pull that brought nothing, and answered_late
// returns one of three; return the silence bound as an end, and never_answered
// returns no error.
func TestAWalkOfAThrowawayConsumerEndsOnTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	t.Run("answered_late", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p := newScriptedPulls(jsapi.StillCrossing, 2)
			done := walking(t.Context(), p, 3)
			p.words <- delivered(2)
			time.Sleep(10 * letterQuiet)
			synctest.Wait()
			select {
			case r := <-done:
				t.Fatalf("a walk the broker had not answered ended with %d of 3, %v", r.took, r.err)
			default:
			}
			p.words <- delivered(1)
			p.words <- delivered(0)
			if r := <-done; r.took != 3 || r.err != nil {
				t.Fatalf("the walk the broker answered late took %d, %v; want all 3", r.took, r.err)
			}
		})
	})
	t.Run("never_answered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p := newScriptedPulls(jsapi.StillCrossing, 2)
			done := walking(t.Context(), p, 2)
			time.Sleep(jsprovision.LookupBudget - time.Nanosecond)
			synctest.Wait()
			select {
			case r := <-done:
				t.Fatalf("a walk ended %v into its silence: took %d, %v",
					jsprovision.LookupBudget-time.Nanosecond, r.took, r.err)
			default:
			}
			time.Sleep(letterQuiet)
			synctest.Wait()
			select {
			case r := <-done:
				if !errors.Is(r.err, errWalkUnanswered) || r.took != 0 {
					t.Fatalf("a walk the broker never answered took %d, %v; want errWalkUnanswered",
						r.took, r.err)
				}
			default:
				t.Fatalf("a walk the broker never answered was still waiting %v in",
					jsprovision.LookupBudget+letterQuiet)
			}
		})
	})
	t.Run("drained", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p := newScriptedPulls(jsapi.Drained, 0)
			done := walking(t.Context(), p, 3)
			p.words <- delivered(1)
			if r := <-done; r.took != 1 || r.err != nil {
				t.Fatalf("a walk whose consumer said it holds nothing more took %d, %v; want the 1 "+
					"it delivered", r.took, r.err)
			}
		})
	})
}

// scriptedPulls is a consumer's pulls whose broker is the case: each word on
// words arrives on the reader's inbox, and every [jsapi.Pulls.Quiet] says says
// and owes owed.
type scriptedPulls struct {
	words chan jsapi.Event
	says  jsapi.QuietSays
	owed  uint64
}

func newScriptedPulls(says jsapi.QuietSays, owed uint64) *scriptedPulls {
	return &scriptedPulls{words: make(chan jsapi.Event), says: says, owed: owed}
}

func (s *scriptedPulls) Ask(int, int, time.Duration, time.Duration) error { return nil }

func (s *scriptedPulls) Next(ctx context.Context) (jsapi.Event, error) {
	select {
	case ev := <-s.words:
		return ev, nil
	case <-ctx.Done():
		return jsapi.Event{}, ctx.Err()
	}
}

func (s *scriptedPulls) Quiet(context.Context, time.Duration) (jsapi.QuietSays, *jetstream.ConsumerInfo, error) {
	return s.says, &jetstream.ConsumerInfo{NumPending: s.owed}, nil
}

func (s *scriptedPulls) Owed(info *jetstream.ConsumerInfo) uint64 { return info.NumPending }

// delivered is a delivery after which its consumer holds left.
func delivered(left uint64) jsapi.Event {
	return jsapi.Event{Kind: jsapi.Delivered, Msg: &nats.Msg{}, Meta: &nats.MsgMetadata{NumPending: left}}
}

// walkResult is what one [walk] took and returned.
type walkResult struct {
	took int
	err  error
}

// walking starts a walk of p's consumer, holding pending at its creation, and
// returns where its result arrives.
func walking(ctx context.Context, p walkPulls, pending uint64) <-chan walkResult {
	done := make(chan walkResult, 1)
	go func() {
		took := 0
		err := walk(ctx, p, pending, peekPage, math.MaxInt, func(jsapi.Event) error {
			took++
			return nil
		})
		done <- walkResult{took, err}
	}()
	return done
}
