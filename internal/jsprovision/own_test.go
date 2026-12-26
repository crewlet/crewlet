package jsprovision

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// consumer is what a maker in these cases makes: the number of the ask that
// made it.
type consumer int32

// A CONSUMER LOST WITH A MEMBER COSTS A READ'S TERM, NOT A WRITE'S: one nobody
// answers for a second is taken for lost, and the next is asked for a second
// later beside it. Asked once and waited on for a create's fifteen seconds, a
// server that left held every reader that asked it for one that long.
//
// Mutation: ask through [Timing.Ask], or leave t.ReadTerm where a write's term
// was, and the reader waits fifteen seconds or more.
func TestAConsumerNobodyAnswersForIsAskedForAgainAtAReadsPace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var asks atomic.Int32
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context) (consumer, error) {
			n := consumer(asks.Add(1))
			if n == 1 {
				<-ctx.Done()
				return 0, ctx.Err()
			}
			return n, nil
		}, func(c consumer) { t.Errorf("consumer %d was given up, and none was made beside the one read", c) })
		if err != nil || got != 2 {
			t.Errorf("made consumer %d, %v, want the second ask's", got, err)
		}
		if took, want := time.Since(start), ReadTerm+ReAsk; took != want {
			t.Errorf("a consumer whose first request was lost took %v, want %v", took, want)
		}
	})
}

// ONE A LOADED MEMBER IS STILL MAKING IS TAKEN WHEN IT COMES, and every one
// made beside it is given up: the first request stays out while the next are
// asked, so a member slower than the term is waited for as long as a write is
// (#2468), and a reader is left with one consumer.
//
// Mutation: abandon an ask at its term, and nothing is made at all; drop
// nothing, or drop the one read too, and the list of those given up says so.
func TestEveryConsumerMadeBesideTheOneReadIsGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slow = 9 * time.Second
		start := time.Now()
		var asks atomic.Int32
		var dropped []consumer
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context) (consumer, error) {
			n := consumer(asks.Add(1))
			select {
			case <-time.After(slow):
			case <-ctx.Done():
				if n%2 == 1 {
					return 0, ctx.Err()
				}
				// THE BROKER HAD MADE IT as the asking ended.
			}
			return n, nil
		}, func(c consumer) { dropped = append(dropped, c) })
		if err != nil || got != 1 {
			t.Errorf("made consumer %d, %v, want the first ask's", got, err)
		}
		if took := time.Since(start); took != slow {
			t.Errorf("a consumer its member took %v over was handed on after %v", slow, took)
		}
		slices.Sort(dropped)
		if want := []consumer{2, 4}; !slices.Equal(dropped, want) {
			t.Errorf("consumers %v were given up, want %v: every one made beside the one read", dropped, want)
		}
	})
}

// A REFUSAL IS THE ANSWER, and leaves nothing behind: what another ask had made
// by then is given up, since its maker is handed none.
//
// Mutation: drop only where one was handed on, and the first ask's stays.
func TestAMakerThatIsRefusedLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		refused := &jetstream.APIError{Code: 404, ErrorCode: 10059, Description: "stream not found"}
		var asks atomic.Int32
		var dropped []consumer
		_, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context) (consumer, error) {
			if n := consumer(asks.Add(1)); n == 1 {
				<-ctx.Done()
				return n, nil
			}
			return 0, refused
		}, func(c consumer) { dropped = append(dropped, c) })
		if !errors.Is(err, refused) {
			t.Errorf("a maker that was refused was told %v, want the refusal", err)
		}
		if want := []consumer{1}; !slices.Equal(dropped, want) {
			t.Errorf("consumers %v were given up, want %v", dropped, want)
		}
	})
}

// A BROKER WITH NO PEERS IS ASKED ONCE: it has no member to lose a request
// with, so an unanswered one is its file store at work, which a second consumer
// loads more. Its answer is taken for as long as a write's is.
//
// Mutation: give a solo broker a read's term, and it is asked every two seconds.
func TestABrokerWithNoPeersIsAskedForAConsumerOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var asks atomic.Int32
		got, err := MakeOwn(t.Context(), Clustered(false).Timing(), func(ctx context.Context) (consumer, error) {
			n := consumer(asks.Add(1))
			select {
			case <-time.After(AskTerm(false) - time.Second):
				return n, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}, func(c consumer) { t.Errorf("consumer %d was given up", c) })
		if err != nil || got != 1 || asks.Load() != 1 {
			t.Errorf("made consumer %d, %v after %d asks, want the first and only ask's", got, err, asks.Load())
		}
	})
}

// A MAKER WITH NO DEADLINE GIVES UP ONCE A WRITE'S TERM HAS PASSED, told that
// nobody answered, so its caller can say the broker is away.
//
// Mutation: bound it at the read's ceiling instead, and it waits thirty seconds.
func TestAMakerNobodyAnswersGivesUpAtAWritesTerm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context) (consumer, error) {
			<-ctx.Done()
			return 0, nats.ErrTimeout
		}, func(consumer) {})
		if !Unanswered(t.Context(), err) {
			t.Errorf("a maker nobody answered was told %v, want silence", err)
		}
		if took := time.Since(start); took != AskTerm(true) {
			t.Errorf("a maker with no deadline gave up after %v, want %v", took, AskTerm(true))
		}
	})
}

// THE OLDER CLIENT'S WORD FOR AN ELECTION IS ONE TOO: a push consumer is asked
// for through nats.go's first JetStream API, whose errors are a type of its own.
//
// Mutation: read the newer client's alone, and a listing begun in an election
// fails on its first answer.
func TestAnElectionToldByEitherClientIsOne(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"the client":             noLeader(),
		"the client's older API": &nats.APIError{Code: 503, ErrorCode: nats.ErrorCode(errCodeNoLeader)},
	} {
		if !Leaderless(err) {
			t.Errorf("%s: %v is not read as an election", name, err)
		}
	}
	if err := error(&nats.APIError{Code: 404, ErrorCode: nats.JSErrCodeStreamNotFound}); Leaderless(err) {
		t.Errorf("%v is read as an election", err)
	}
}
