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

// A PULL NOBODY RECEIVED IS ASKED AGAIN, never the walk's failure: a cluster makes a
// throwaway on any of its members, and the reader's own refuses the pull while it has
// yet to hear who serves it, about one listing in ten in a fleet of three. One nobody
// ever serves fails once the walk has been silent for its budget, and one whose caller
// goes ends with it.
//
// Mutation: hand the refusal to the walk's caller, and the first case fails with
// [jsapi.ErrPullUnserved].
func TestAPullNobodyReceivedIsAskedAgain(t *testing.T) {
	t.Parallel()
	unserved := jsapi.Unserved("stream", "consumer", "server")
	t.Run("then_served", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			from := time.Now()
			p := newScriptedPulls(jsapi.Unpulled, 2)
			done := walking(t.Context(), p, 2)
			for i, word := range []jsapi.Event{unserved, delivered(1), unserved, delivered(0)} {
				select {
				case p.words <- word:
				case r := <-done:
					t.Fatalf("the walk ended with %v before word %d of its pulls", r.err, i+1)
				}
			}
			if r := <-done; r.took != 2 || r.err != nil {
				t.Fatalf("a walk two of whose pulls nobody received took %d, %v; want both deliveries", r.took, r.err)
			}
			if took := time.Since(from); took >= letterQuiet {
				t.Errorf("it took %v, want it asked again sooner than a quiet pull is", took)
			}
		})
	})
	t.Run("never_served", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			from := time.Now()
			p := newScriptedPulls(jsapi.Unpulled, 2)
			done := walking(t.Context(), p, 2)
			for {
				select {
				case p.words <- unserved:
					continue
				case r := <-done:
					if took := time.Since(from); !errors.Is(r.err, errWalkUnanswered) || took < jsprovision.LookupBudget {
						t.Fatalf("a walk nobody served ended %v in with %v; want errWalkUnanswered after %v",
							took, r.err, jsprovision.LookupBudget)
					}
				}
				return
			}
		})
	})
	t.Run("its_caller_gone", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			p := newScriptedPulls(jsapi.Unpulled, 2)
			done := walking(ctx, p, 2)
			p.words <- unserved
			synctest.Wait()
			cancel()
			if r := <-done; !errors.Is(r.err, context.Canceled) {
				t.Fatalf("a walk whose caller went while it waited to ask again ended with %v", r.err)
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
