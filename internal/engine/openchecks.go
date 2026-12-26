package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
)

// A CONNECTION HELD OPEN IS DECIDED ON A CLOCK WHILE THIS NODE'S IDENTITY COPY
// IS OUT OF SERVICE. Its credential was checked against a peer's rows
// ([callerRows]), and this node's applier, which says whose credentials moved,
// may never apply the record that ends it. So [vouching] opens a ROUND every
// [openCheckEvery]: every held connection is decided again through the same
// routed check, and one that check cannot answer for is let go.

// THE BOUND IS [statelog.StallGrace], 60 s, what a node behind its own log
// already takes to stop serving a revoked credential
// (TestARoundsFiguresStayWithinTheGrace adds it up). A round that begins once
// every row used in it holds the record lets the connection go, so at worst:
//
//	30 s  [openCheckLag], how far behind an answer used may be
//	11 s  [openCheckEvery] and [vouchInterval], until the next round begins
//	 8 s  [openCheckBudget], a decision already running, which runs first
//	 8 s  [openCheckBudget], the decision that finds it
const (
	// openCheckEvery is how often a round begins. TEN SECONDS: one keyed read
	// per credential held open, less than the page around it asks for.
	openCheckEvery = 10 * time.Second

	// openCheckLag is how far behind the rows that answer, a peer's or this
	// node's own, may be and still keep a connection open, where a request
	// takes the whole grace: a request asks again by itself. THIRTY SECONDS,
	// what the bound leaves with three to spare; a sound copy is seconds
	// behind at most.
	openCheckLag = 30 * time.Second

	// openCheckBudget bounds one decision, every ask in it included: a whole
	// check through the peers and, where each stayed silent to its end, the
	// read of this node's own rows that a request then gets.
	openCheckBudget = peerCheckBudget + requestReadBudget
)

// errTooFarBehind is an answer too old to keep a connection open on.
var errTooFarBehind = errors.New("the rows that answered are too far behind to keep a " +
	"connection open on")

// openRound is what one round's decisions read, each credential's facts asked
// for ONCE however many connections were opened with it.
type openRound struct {
	mu   sync.Mutex
	asks map[any]*roundAsk
}

// roundAsk is one credential's facts, answered once done is closed.
type roundAsk struct {
	done   chan struct{}
	answer any
	err    error
}

// openRounds holds the round open now.
type openRounds struct {
	mu  sync.Mutex
	now *openRound
}

// next opens a round, so no decision from here on uses an answer read before it.
func (o *openRounds) next() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.now = &openRound{asks: map[any]*roundAsk{}}
}

// current is the round open now, opening the first.
func (o *openRounds) current() *openRound {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.now == nil {
		o.now = &openRound{asks: map[any]*roundAsk{}}
	}
	return o.now
}

// askOnce is read's answer for key in round r, from the call that asked first.
//
// THE READ IS NO CALLER'S: it outlives the connection that started it, whose
// tab may close while another's waits on the same answer, and ends within
// [openCheckBudget]. A FAILURE IS NOT KEPT, so a reconnect inside the round
// asks again rather than being refused on it.
func askOnce[T any](ctx context.Context, r *openRound, key any,
	read func(context.Context) (T, error)) (T, error) {

	r.mu.Lock()
	ask, asked := r.asks[key]
	if !asked {
		ask = &roundAsk{done: make(chan struct{})}
		r.asks[key] = ask
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), openCheckBudget)
		go func() {
			defer cancel()
			ask.answer, ask.err = read(bounded)
			if ask.err != nil {
				r.mu.Lock()
				delete(r.asks, key)
				r.mu.Unlock()
			}
			close(ask.done)
		}()
	}
	r.mu.Unlock()

	var none T
	began, _ := iam.OpenConnection(ctx)
	waiting, cancel := context.WithDeadline(ctx, began.Add(openCheckBudget))
	defer cancel()
	select {
	case <-ask.done:
	case <-waiting.Done():
		return none, fmt.Errorf("engine: decide an open connection again: %w", waiting.Err())
	}
	if ask.err != nil {
		return none, ask.err
	}
	answer, _ := ask.answer.(T)
	return answer, nil
}
