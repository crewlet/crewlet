package jsprovision

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// consumer is what a maker in these cases makes: the number of the ask that
// made it.
type consumer int32

// maker makes the consumers of one case, and keeps what became of each ask.
type maker struct {
	mu sync.Mutex
	// ids is every ask's id, the first ask's first.
	ids []string
	// dropped is what each ask given up had made, zero for nothing, by the
	// number of the ask.
	dropped map[consumer]consumer
}

// ask is one ask's number, under the id it was given.
func (m *maker) ask(id string) consumer {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids = append(m.ids, id)
	return consumer(len(m.ids))
}

// drop gives up one ask, which nobody else may have been given the id of.
func (m *maker) drop(id string, made consumer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dropped == nil {
		m.dropped = map[consumer]consumer{}
	}
	m.dropped[consumer(slices.Index(m.ids, id)+1)] = made
}

// A CONSUMER LOST WITH A MEMBER COSTS A READ'S TERM, NOT A WRITE'S: one nobody
// answers for a second is taken for lost, and the next is asked for a second
// later beside it. Asked once and waited on for a create's fifteen seconds, a
// server that left held every reader that asked it for one that long. And the
// lost one is given up: its member makes it once it is back.
//
// Mutation: ask through [Timing.Ask], or leave t.ReadTerm where a write's term
// was, and the reader waits fifteen seconds or more; drop only what was made,
// and the lost one is left to its member.
func TestAConsumerNobodyAnswersForIsAskedForAgainAtAReadsPace(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var m maker
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context, id string) (consumer, error) {
			n := m.ask(id)
			if n == 1 {
				<-ctx.Done()
				return 0, ctx.Err()
			}
			return n, nil
		}, m.drop)
		if err != nil || got != 2 {
			t.Errorf("made consumer %d, %v, want the second ask's", got, err)
		}
		if took, want := time.Since(start), ReadTerm+ReAsk; took != want {
			t.Errorf("a consumer whose first request was lost took %v, want %v", took, want)
		}
		if want := map[consumer]consumer{1: 0}; !maps.Equal(m.dropped, want) {
			t.Errorf("the asks given up and what each had made are %v, want %v: the lost one alone", m.dropped, want)
		}
	})
}

// ONE A LOADED MEMBER IS STILL MAKING IS TAKEN WHEN IT COMES, and every one
// asked for beside it is given up, under an id no other has: the first request
// stays out while the next are asked, so a member slower than the term is waited
// for as long as a write is (#2468), and a reader is left with one consumer.
//
// Mutation: abandon an ask at its term, and nothing is made at all; drop
// nothing, or drop the one read too, and the list of those given up says so;
// give two asks one id, and one of them is dropped in the other's place.
func TestEveryConsumerAskedForBesideTheOneReadIsGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slow = 9 * time.Second
		start := time.Now()
		var m maker
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context, id string) (consumer, error) {
			n := m.ask(id)
			select {
			case <-time.After(slow):
			case <-ctx.Done():
				if n%2 == 1 {
					return 0, ctx.Err()
				}
				// THE BROKER HAD MADE IT as the asking ended.
			}
			return n, nil
		}, m.drop)
		if err != nil || got != 1 {
			t.Errorf("made consumer %d, %v, want the first ask's", got, err)
		}
		if took := time.Since(start); took != slow {
			t.Errorf("a consumer its member took %v over was handed on after %v", slow, took)
		}
		if want := map[consumer]consumer{2: 2, 3: 0, 4: 4, 5: 0}; !maps.Equal(m.dropped, want) {
			t.Errorf("the asks given up and what each had made are %v, want %v: every one beside the one read",
				m.dropped, want)
		}
	})
}

// A REFUSAL IS THE ANSWER, and leaves nothing behind: what another ask had made
// by then is given up, since its maker is handed none, and the refused one made
// nothing to give up.
//
// Mutation: drop only where one was handed on, and the first ask's stays; drop
// the refused ask's too, and the broker is asked to remove what it never made.
func TestAMakerThatIsRefusedLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		refused := &jetstream.APIError{Code: 404, ErrorCode: 10059, Description: "stream not found"}
		var m maker
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context, id string) (consumer, error) {
			if n := m.ask(id); n == 1 {
				<-ctx.Done()
				return n, nil
			}
			return 7, refused
		}, m.drop)
		if !errors.Is(err, refused) || got != 0 {
			t.Errorf("a maker that was refused was told %v and handed consumer %d, want the refusal and none", err, got)
		}
		if want := map[consumer]consumer{1: 1}; !maps.Equal(m.dropped, want) {
			t.Errorf("the asks given up and what each had made are %v, want %v", m.dropped, want)
		}
	})
}

// "NO LEADER" DOESN'T SAY THAT NONE WAS MADE: a member that can't write its list of streams answers so
// for a leader that makes the consumer all the same. So an ask refused with it is given up too.
//
// Mutation: take it for a refusal like any other, and what the leader made stays.
func TestAnAskNoLeaderWasFoundForIsGivenUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var m maker
		got, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(_ context.Context, id string) (consumer, error) {
			if n := m.ask(id); n > 2 {
				return n, nil
			}
			return 0, &jetstream.APIError{Code: 503, ErrorCode: errCodeNoLeader}
		}, m.drop)
		if err != nil || got != 3 {
			t.Errorf("made consumer %d, %v, want the third ask's", got, err)
		}
		if want := map[consumer]consumer{1: 0, 2: 0}; !maps.Equal(m.dropped, want) {
			t.Errorf("the asks given up and what each had made are %v, want %v: both that were refused", m.dropped, want)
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
		var m maker
		got, err := MakeOwn(t.Context(), Clustered(false).Timing(), func(ctx context.Context, id string) (consumer, error) {
			n := m.ask(id)
			select {
			case <-time.After(AskTerm(false) - time.Second):
				return n, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}, m.drop)
		if err != nil || got != 1 || len(m.ids) != 1 || len(m.dropped) != 0 {
			t.Errorf("made consumer %d, %v after %d asks of which %v were given up, want the first and only ask's",
				got, err, len(m.ids), m.dropped)
		}
	})
}

// A MAKER WITH NO DEADLINE GIVES UP ONCE A WRITE'S TERM HAS PASSED, told that
// nobody answered, so its caller can say the broker is away, and every ask with
// it: each may still be made, by a member that hears of it later.
//
// Mutation: bound it at the read's ceiling instead, and it waits thirty seconds;
// drop nothing where nothing was answered, and every ask is left.
func TestAMakerNobodyAnswersGivesUpAtAWritesTerm(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var m maker
		_, err := MakeOwn(t.Context(), Clustered(true).Timing(), func(ctx context.Context, id string) (consumer, error) {
			m.ask(id)
			<-ctx.Done()
			return 0, nats.ErrTimeout
		}, m.drop)
		if !Unanswered(t.Context(), err) {
			t.Errorf("a maker nobody answered was told %v, want silence", err)
		}
		if took := time.Since(start); took != AskTerm(true) {
			t.Errorf("a maker with no deadline gave up after %v, want %v", took, AskTerm(true))
		}
		if len(m.dropped) != len(m.ids) || len(m.ids) < 2 {
			t.Errorf("%d of %d asks were given up, want every one", len(m.dropped), len(m.ids))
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
