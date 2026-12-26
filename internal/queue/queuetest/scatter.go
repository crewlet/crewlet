package queuetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
)

// runScatter covers the ephemeral request/scatter verbs — the fan-out a query
// uses, and the one pair here that must leave nothing behind.
//
// Every other verb in this contract is durable on purpose. These two are the
// opposite on purpose, and the difference is not a performance note: a backend
// that implemented them over its durable path would pass most of the cases
// below and fail the ones that ask what happens to a request nobody served.
func (s *suite) runScatter(t *testing.T) {
	ctx := t.Context()

	t.Run("every_server_sees_every_request", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("a"))
		serve(ctx, t, q, subject, echo("b"))

		replies := ask(ctx, t, q, subject, []byte("q"), 2)
		if got := replyTexts(replies); !sameSet(got, []string{"a:q", "b:q"}) {
			t.Fatalf("two answerers on one subject replied %v — a scatter that "+
				"hands each request to ONE member divides the work twice and "+
				"covers a fraction of it", got)
		}
	})

	// READ OFF THE DEADLINE ITSELF, which is the claim: the second answerer
	// never answers, so an ask that waits for it ends only on its deadline,
	// and has passed it when it returns. A reading of the clock held to half
	// the deadline was a stand-in for that, and a loaded runner lost it on an
	// ask that had not waited at all.
	//
	// Mutation: collect until the deadline whatever want says, and the ask
	// returns with its deadline passed.
	t.Run("reaching_want_returns_without_waiting_out_the_deadline", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("fast"))
		// A SECOND ANSWERER THAT NEVER ANSWERS. Without it the ask
		// would end because everyone replied, which is a different
		// reason and would make this case pass on a backend that
		// always waits out its deadline.
		serve(ctx, t, q, subject, func(ctx context.Context, _ []byte) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})

		// ONE PAUSE, stallFor: the ask is answered well inside it, and only
		// one that waited on the answerer that never answers ends on it.
		deadline, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		replies, err := q.Ask(deadline, subject, []byte("q"), 1)
		if err != nil {
			t.Fatalf("ask: %v", err)
		}
		if len(replies) != 1 {
			t.Fatalf("asked for 1 reply and got %d", len(replies))
		}
		if deadline.Err() != nil {
			t.Fatalf("an ask satisfied by its first reply returned only once its %s "+
				"deadline had passed — a fan-out that waits for the slowest answerer it "+
				"did not need is a fan-out with no latency benefit", stallFor)
		}
	})

	// THE FIRST REPLY IS HANDED OVER BEFORE THE ASK ENDS, read off the ask's
	// own deadline as each is handed it — which is the difference this verb
	// exists for, since an ask that collects for the end hands it over only
	// once that deadline has passed. A reading of the clock held to half the
	// deadline stood in for it, and a loaded runner lost it.
	//
	// The second answerer answers only once the first reply has been handed
	// over, so a healthy ask ends on its second reply, long before its
	// deadline, and one that collects for the end never sees that reply.
	//
	// Mutation: buffer the replies until the deadline and hand them over
	// then, and each is handed the first one with the deadline passed.
	t.Run("ask_each_hands_a_reply_over_as_it_arrives", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("fast"))
		handedOver := make(chan struct{})
		serve(ctx, t, q, subject, func(ctx context.Context, _ []byte) ([]byte, error) {
			select {
			case <-handedOver:
				return []byte("slow:q"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		// ONE PAUSE, stallFor: the ask is answered well inside it, and only
		// one that waited on the answerer that never answers ends on it.
		deadline, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		var (
			got  []string
			late error
		)
		err := q.AskEach(deadline, subject, []byte("q"), func(reply []byte) bool {
			if got = append(got, string(reply)); len(got) == 1 {
				late = deadline.Err()
				close(handedOver)
			}
			return len(got) < 2
		})
		if err != nil {
			t.Fatalf("ask each: %v", err)
		}
		if late != nil {
			t.Fatalf("the first reply was handed over only once the ask's %s deadline "+
				"had passed: AskEach that collects for the end is Ask under another name", stallFor)
		}
		if !sameSet(got, []string{"fast:q", "slow:q"}) {
			t.Fatalf("ask each handed over %v, want the fast answer and the one it let through", got)
		}
	})

	// READ OFF THE DEADLINE ITSELF, as reaching_want's is: the second
	// answerer never answers, so an ask that ignored each's false ends only
	// on its deadline.
	//
	// Mutation: carry on collecting after each answers false, and the ask
	// returns with its deadline passed.
	t.Run("ask_each_ends_when_each_says_so", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("first"))
		serve(ctx, t, q, subject, func(ctx context.Context, _ []byte) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		// ONE PAUSE, stallFor: the ask is answered well inside it, and only
		// one that waited on the answerer that never answers ends on it.
		deadline, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		calls := 0
		if err := q.AskEach(deadline, subject, []byte("q"), func([]byte) bool {
			calls++
			return false
		}); err != nil {
			t.Fatalf("ask each: %v", err)
		}
		if calls != 1 {
			t.Fatalf("each was called %d times after answering false the first time", calls)
		}
		if deadline.Err() != nil {
			t.Fatalf("an ask its caller ended returned only once its %s deadline had passed", stallFor)
		}
	})

	t.Run("a_deadline_returns_what_arrived_and_is_not_an_error", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		here, written := reported(echo("here"))
		serve(ctx, t, q, subject, here)
		serve(ctx, t, q, subject, func(ctx context.Context, _ []byte) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})

		replies, err := askUntil(ctx, q, subject, 2, written)
		if err != nil {
			t.Fatalf("a scatter that lost an answerer to its deadline returned "+
				"an error (%v) — the caller is the one that knows what a "+
				"missing answer costs it, and an error forces every caller to "+
				"unwrap one to find out how many it got", err)
		}
		if got := replyTexts(replies); !sameSet(got, []string{"here:q"}) {
			t.Fatalf("a scatter past its deadline returned %v, want the one "+
				"answer that arrived", got)
		}
	})

	// EVERY REPLY HERE WHEN THE ASK ENDS IS HANDED OVER, however late its
	// asker looks: one held in each, or on a busy node, comes back to a
	// deadline passed and the fleet's answers waiting. A backend that looks
	// at the deadline first reports nodes that answered as silent.
	//
	// EIGHT ANSWER, so one that takes a reply or the deadline at random gets
	// through all of them once in 128 runs, not every other.
	//
	// Mutation: return on the passed deadline without reading what is here.
	t.Run("a_reply_here_when_the_deadline_passes_is_handed_over", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		var (
			want    []string
			written []<-chan struct{}
		)
		for i := range 8 {
			name := fmt.Sprintf("node-%d", i)
			answerer, wrote := reported(echo(name))
			serve(ctx, t, q, subject, answerer)
			want, written = append(want, name+":q"), append(written, wrote)
		}
		deadline, pass := passable(ctx)
		defer pass()
		var got []string
		err := q.AskEach(deadline, subject, []byte("q"), func(reply []byte) bool {
			if got = append(got, string(reply)); len(got) == 1 {
				delivered(deadline, q, subject, written...)
				pass()
			}
			return true
		})
		if err != nil {
			t.Fatalf("ask each: %v", err)
		}
		if !sameSet(got, want) {
			t.Fatalf("%d replies were here when the deadline passed and the ask handed over %v",
				len(want), got)
		}
	})

	t.Run("an_answerer_that_ignores_its_context_does_not_hold_the_asker", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		here, written := reported(echo("here"))
		serve(ctx, t, q, subject, here)
		// AN ANSWERER THAT NEVER RETURNS AT ALL, which is the case a
		// deadline exists for: one that merely watches its own context
		// leaves when the asker does, so a collection loop that never
		// looks at its deadline still ends and the case passes.
		released := make(chan struct{})
		serve(ctx, t, q, subject, func(context.Context, []byte) ([]byte, error) {
			<-released
			return []byte("late"), nil
		})
		// RELEASED BEFORE THE WITHDRAWAL, which waits for the answers in
		// flight: cleanups run last-registered first, so this one is
		// registered after the serve whose stop it has to precede.
		t.Cleanup(func() { close(released) })

		done := make(chan [][]byte, 1)
		go func() {
			replies, err := askUntil(ctx, q, subject, 2, written)
			if err != nil {
				t.Errorf("ask: %v", err)
			}
			done <- replies
		}()
		select {
		case replies := <-done:
			if got := replyTexts(replies); !sameSet(got, []string{"here:q"}) {
				t.Fatalf("the ask returned %v, want the one answer that "+
					"arrived before its deadline", got)
			}
		case <-time.After(hangFor): //fixedwait:liveness
			t.Fatal("an answerer that never returned held the asker past its " +
				"own deadline — the deadline is the asker's and only the " +
				"asker can enforce it, because only the asker knows it")
		}
	})

	t.Run("a_request_sent_as_its_deadline_passed_is_not_a_failed_ask", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("here"))

		// A DEADLINE ALREADY PAST WHEN THE REQUEST GOES OUT: the backend
		// takes the request — on the real one it is in the connection's
		// outbound buffer, and goes out with it — and then its wait for the
		// broker to confirm it ends at once. An error says the ask could
		// not be made at all, which a caller reads as "nobody received it":
		// a write routed through it told a person it was NOT made, and a
		// note to a running turn that nothing was sent, when either may
		// have reached its server. Whatever arrived, which is nothing, is
		// the answer, as every deadline's is.
		past, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancel()
		if _, err := q.Ask(past, subject, []byte("q"), 1); err != nil {
			t.Fatalf("an ask whose deadline passed as it was sent answered %v — "+
				"the request may have reached its server, so it is not one "+
				"that could not be made", err)
		}
	})

	t.Run("an_answerers_error_is_a_missing_answer_not_a_failed_ask", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		good, written := reported(echo("good"))
		serve(ctx, t, q, subject, good)
		broken, failed := reported(func(context.Context, []byte) ([]byte, error) {
			return nil, errors.New("this answerer is broken")
		})
		serve(ctx, t, q, subject, broken)

		replies, err := askUntil(ctx, q, subject, 2, written, failed)
		if err != nil {
			t.Fatalf("one broken answerer failed the whole ask: %v", err)
		}
		if got := replyTexts(replies); !sameSet(got, []string{"good:q"}) {
			t.Fatalf("a scatter with one failing answerer returned %v, want "+
				"only the working one's answer", got)
		}
	})

	// A SERVER THAT REFUSES A REQUEST IS NOT NOBODY. Its asker waits its deadline out,
	// since only an ask that no process serves ends at once, on which an asker says that
	// nothing was done. The ask must still be waiting when
	// its server's refusal is known to have reached whoever it would.
	//
	// Mutation: end an ask once every server has answered or failed, and this goes red.
	t.Run("an_ask_its_only_server_refuses_waits_its_deadline_out", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		broken, failed := reported(func(context.Context, []byte) ([]byte, error) {
			return nil, errors.New("this answerer refuses")
		})
		serve(ctx, t, q, subject, broken)
		deadline, pass := passable(ctx)
		defer pass()
		var passedFirst atomic.Bool
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			// MANY ROUND TRIPS, room for an ask that ends at the refusal to be seen to.
			for range 20 {
				delivered(deadline, q, subject, failed)
			}
			passedFirst.Store(true)
			pass()
		}()
		replies, err := q.Ask(deadline, subject, []byte("q"), 1)
		waited := passedFirst.Load()
		pass()
		<-watched
		if err != nil || len(replies) != 0 {
			t.Fatalf("an ask its only server refuses answered %q, %v, want nothing and no error", replies, err)
		}
		if !waited {
			t.Fatal("an ask its only server refuses ended before its deadline, as one nobody serves does")
		}
	})

	// AN ASK NOBODY SERVES SAYS SO AT ONCE, apart from one nobody answers: the
	// first was handed to nobody, so nothing was done about it, and an asker
	// told only of silence says that something may have been. Asked under
	// hangFor, which a healthy ask never spends, so
	// the deadline still unspent is the signal, never a clock's "soon".
	t.Run("an_ask_nobody_serves_says_so_at_once", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".unserved"
		deadline, cancel := context.WithTimeout(ctx, hangFor)
		defer cancel()
		for _, want := range []int{1, 0} {
			replies, err := q.Ask(deadline, subject, []byte("q"), want)
			switch {
			case !errors.Is(err, queue.ErrNobodyServes):
				t.Fatalf("an ask (want %d) nobody serves = %v, want %v", want, err, queue.ErrNobodyServes)
			case len(replies) != 0:
				t.Fatalf("an ask (want %d) nobody serves was answered %d times", want, len(replies))
			case deadline.Err() != nil:
				t.Fatalf("an ask (want %d) nobody serves waited out its deadline (%s): %v", want, hangFor,
					deadline.Err())
			}
		}
		handed := 0
		err := q.AskEach(deadline, subject, []byte("q"), func([]byte) bool { handed++; return true })
		switch {
		case !errors.Is(err, queue.ErrNobodyServes):
			t.Fatalf("an ask each nobody serves = %v, want %v", err, queue.ErrNobodyServes)
		case handed != 0:
			t.Fatalf("an ask each nobody serves was handed %d replies", handed)
		case deadline.Err() != nil:
			t.Fatalf("an ask each nobody serves waited out its deadline (%s): %v", hangFor, deadline.Err())
		}
	})

	t.Run("nothing_is_retained_for_a_later_server", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"

		// ASKED BEFORE ANYBODY SERVES. On a durable transport this
		// request would be waiting in a stream; here it must be gone.
		if _, err := q.Ask(ctx, subject, []byte("early"), 1); !errors.Is(err, queue.ErrNobodyServes) {
			t.Fatalf("an ask before anybody serves = %v, want %v", err, queue.ErrNobodyServes)
		}

		seen := make(chan []byte, 4)
		serve(ctx, t, q, subject, func(_ context.Context, req []byte) ([]byte, error) {
			seen <- req
			return req, nil
		})
		// ENDED BY ITS ANSWER, which the server gives once it has seen the
		// request: what it saw is settled before it is read.
		if got := replyTexts(ask(ctx, t, q, subject, []byte("late"), 1)); !sameSet(got, []string{"late"}) {
			t.Fatalf("the ask the server was there for was answered %q", got)
		}

		var got []string
		for len(seen) > 0 {
			got = append(got, string(<-seen))
		}
		if !sameSet(got, []string{"late"}) {
			t.Fatalf("a server that registered after an ask received %q — a "+
				"scatter that retains its requests would replay a query whose "+
				"asker left minutes ago, and there is nobody to give the "+
				"answer to", got)
		}
	})

	// REPEATED: each ask ends on the answer of the server that stays, so one
	// still wrongly registered is heard only where it answers as fast, which a
	// single ask could miss.
	t.Run("an_unsubscribed_server_stops_answering", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		for round := range scatterPeerRounds {
			subject := ns(t) + ".ask"
			stays, written := reported(echo("stays"))
			stop, err := q.Serve(ctx, subject, queue.ConcurrentAnswers, echo("goes"))
			if err != nil {
				t.Fatalf("round %d: serve: %v", round, err)
			}
			serve(ctx, t, q, subject, stays)
			// ASSIGNED rather than redeclared: a shadowing `:=` here is the
			// shape govet cannot tell from the bug it is on for, and the
			// Serve error above has already been read.
			if err = stop(ctx); err != nil {
				t.Fatalf("round %d: stop serving: %v", round, err)
			}
			replies, err := askUntil(ctx, q, subject, 2, written)
			if err != nil {
				t.Fatalf("round %d: ask: %v", round, err)
			}
			if got := replyTexts(replies); !sameSet(got, []string{"stays:q"}) {
				t.Fatalf("round %d: after one answerer withdrew the scatter returned %v", round, got)
			}
		}
	})

	t.Run("the_request_and_the_reply_are_byte_identical", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		// Bytes a text transport would mangle: a NUL, invalid UTF-8, and
		// a newline. The payload here is somebody's own encoding and the
		// queue is not entitled to an opinion about it.
		payload := []byte{0x00, 0xff, 0xfe, '\n', 'x'}
		serve(ctx, t, q, subject, func(_ context.Context, req []byte) ([]byte, error) {
			return append([]byte{0x00}, req...), nil
		})
		replies := ask(ctx, t, q, subject, payload, 1)
		want := append([]byte{0x00}, payload...)
		if len(replies) != 1 || string(replies[0]) != string(want) {
			t.Fatalf("a scatter round trip returned %q, want %q", replies, want)
		}
	})

	t.Run("an_oversized_request_is_refused_as_too_large", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		serve(ctx, t, q, subject, echo("a"))
		deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err := q.Ask(deadline, subject, make([]byte, queue.MaxPayloadBytes+1), 1)
		if !errors.Is(err, queue.ErrTooLarge) {
			t.Fatalf("an oversized request was refused with %v, want %v — a "+
				"producer must be able to tell the one failure it must not "+
				"retry from a transport that was merely down",
				err, queue.ErrTooLarge)
		}
	})

	t.Run("one_slow_answer_does_not_hold_the_next_request", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		// THE FIRST REQUEST IS HELD until the case ends; every later one
		// is answered at once. An answerer run one request at a time
		// cannot answer the second while it holds the first, which is a
		// registration that makes every asker in the fleet wait for the
		// sum of everybody else's latency.
		held := make(chan struct{})
		holding := make(chan struct{})
		var first sync.Once
		serve(ctx, t, q, subject, func(_ context.Context, req []byte) ([]byte, error) {
			hold := false
			first.Do(func() { hold = true })
			if hold {
				close(holding)
				<-held
			}
			return req, nil
		})
		t.Cleanup(func() { close(held) })

		// BOUNDED only so the held ask cannot outlive the case.
		slow, cancelSlow := context.WithTimeout(ctx, hangFor)
		defer cancelSlow()
		go func() { _, _ = q.Ask(slow, subject, []byte("slow"), 1) }()
		// UNTIL THE HELD REQUEST IS IN, so the second is not simply
		// answered first.
		select {
		case <-holding:
		case <-time.After(stallFor): //fixedwait:liveness
			t.Fatalf("the first request never reached the answerer, in %s (stallFor)", stallFor)
		}

		// ONE HAND-OVER, so one pause: the ask returns on its reply, and
		// the deadline only ends a registration that never answers it.
		deadline, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		started := time.Now()
		replies, err := q.Ask(deadline, subject, []byte("next"), 1)
		if err != nil {
			t.Fatalf("ask: %v", err)
		}
		if got := replyTexts(replies); !sameSet(got, []string{"next"}) {
			t.Fatalf("a request behind a held answer got %v after %s — one "+
				"registration answering one request at a time", got,
				time.Since(started)) //fixedwait:measure the failure message's own reading, which decides nothing
		}
	})

	// THE BOUND IS THE REGISTRATION'S OWN, and so are its slots: a request past
	// it waits for one of ITS slots, and another registration beside it is
	// answered at once. That lets a registration whose answers wait on a queue
	// of their own (a push proposal behind earlier pushes) sit beside one whose
	// answers do not; on one gate, sixty-four such waits hold every request.
	//
	// THAT THE ONE PAST THE BOUND WAITS is read off the registration's own
	// count, never off the answerer staying quiet: an admitted request reaches
	// the answerer whenever its answer runs, after any pause on a loaded runner.
	//
	// Mutation: serve with a bound wider than the one the registration
	// states, and the request past it is counted running.
	t.Run("a_registration_answers_up_to_its_own_bound_and_holds_no_other", func(t *testing.T) {
		t.Parallel()
		answering := s.needAnswering(t)
		q := s.start(ctx, t)
		full := ns(t) + ".full"
		const bound = 2
		entered := make(chan string, bound+1)
		release := make(chan struct{})
		stop, err := q.Serve(ctx, full, bound, func(ctx context.Context, req []byte) ([]byte, error) {
			entered <- string(req)
			select {
			case <-release:
				return req, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
		var once sync.Once
		releaseAll := func() { once.Do(func() { close(release) }) }
		t.Cleanup(func() {
			// RELEASED BEFORE THE WITHDRAWAL, which waits for the
			// answers in flight.
			releaseAll()
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), stallFor)
			defer cancel()
			if err := stop(bounded); err != nil {
				t.Errorf("stop serving: %v", err)
			}
		})

		// BOUNDED only so the asks cannot outlive the case: each is
		// answered once its slot is released.
		asked, cancelAsked := context.WithTimeout(ctx, hangFor)
		defer cancelAsked()
		answered := make(chan string, bound+1)
		for i := range bound + 1 {
			go func() {
				replies, err := q.Ask(asked, full, fmt.Appendf(nil, "r%d", i), 1)
				if err == nil && len(replies) == 1 {
					answered <- string(replies[0])
				}
			}()
		}
		for range bound {
			select {
			case <-entered:
			case <-time.After(stallFor): //fixedwait:liveness
				t.Fatalf("fewer than %d requests reached a registration bounded at %d, the "+
					"next not in %s (stallFor)", bound, bound, stallFor)
			}
		}
		// THE ONE PAST THE BOUND WAITS for a slot of this registration:
		// counted waiting once the registration holds it, or running, or
		// at the answerer, once it has let it past.
		awaitState(t, "the request past the bound to reach the registration", func() bool {
			running, waiting := answering(q, full)
			return waiting > 0 || running > bound || len(entered) > 0
		})
		if running, waiting := answering(q, full); running != bound || waiting != 1 {
			t.Fatalf("with %d requests sent to a registration bounded at %d it was running %d "+
				"answers and holding %d for a slot — the bound is the registration's to "+
				"state, and one that ignores it gives an answerer that waits on a queue of "+
				"its own as many waiting answers as it is sent", bound+1, bound, running, waiting)
		}
		select {
		case req := <-entered:
			t.Fatalf("%s reached the answerer while its registration, bounded at %d, was "+
				"holding it for a slot", req, bound)
		default:
		}

		// ANOTHER REGISTRATION, beside the full one, is answered at once.
		other := ns(t) + ".other"
		serve(ctx, t, q, other, echo("other"))
		if got := replyTexts(ask(ctx, t, q, other, []byte("q"), 1)); !sameSet(got, []string{"other:q"}) {
			t.Fatalf("a request to another registration got %v while this one's slots were "+
				"full — a registration's slots are its own, and one that shares them holds "+
				"every other answerer's requests behind its own", got)
		}

		releaseAll()
		var got []string
		for range bound + 1 {
			select {
			case reply := <-answered:
				got = append(got, reply)
			case <-time.After(stallFor): //fixedwait:liveness
				t.Fatalf("after its slots were released the registration answered %v of %d "+
					"requests — the one past the bound waits for a slot, it is never dropped",
					got, bound+1)
			}
		}
		if !sameSet(got, []string{"r0", "r1", "r2"}) {
			t.Fatalf("the registration answered %v, want every request it was sent", got)
		}
	})

	// EVERY REQUEST PAST THE BOUND WAITS AT THE REGISTRATION, and none of them
	// is answered after its withdrawal. Delivery never parks for a slot: a
	// delivery that did left every later request in the transport's buffer,
	// where nothing counted its wait (queue.Arrived), so with one slot held all
	// three requests behind it are counted waiting at once. And a withdrawal
	// drops what it held waiting: the slot the held answer frees is handed on
	// to nobody.
	//
	// Mutations: park the delivery for a slot, and only one request is counted
	// waiting; hand the freed slot on in a withdrawn gate, and a second
	// request is answered, red.
	t.Run("every_request_past_the_bound_waits_at_the_registration_and_none_after_its_withdrawal",
		func(t *testing.T) {
			t.Parallel()
			answering := s.needAnswering(t)
			q := s.start(ctx, t)
			held := ns(t) + ".held"
			var entered atomic.Int32
			release := make(chan struct{})
			var once sync.Once
			releaseAll := func() { once.Do(func() { close(release) }) }
			t.Cleanup(releaseAll)
			stop, err := q.Serve(ctx, held, 1, func(context.Context, []byte) ([]byte, error) {
				entered.Add(1)
				<-release
				return []byte("done"), nil
			})
			if err != nil {
				t.Fatalf("serve: %v", err)
			}
			asked, cancelAsked := context.WithTimeout(ctx, hangFor)
			defer cancelAsked()
			const behind = 3
			for i := range behind + 1 {
				go func() { _, _ = q.Ask(asked, held, fmt.Appendf(nil, "r%d", i), 1) }()
			}
			awaitState(t, "every request past the bound to be counted waiting at the registration", func() bool {
				running, waiting := answering(q, held)
				return running == 1 && waiting == behind
			})

			stopped := make(chan error, 1)
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), stallFor)
			defer cancel()
			go func() { stopped <- stop(bounded) }()
			awaitState(t, "the withdrawal to drop the requests it held waiting", func() bool {
				_, waiting := answering(q, held)
				return waiting == 0
			})
			releaseAll()
			if err := <-stopped; err != nil {
				t.Fatalf("stop serving: %v", err)
			}
			if n := entered.Load(); n != 1 {
				t.Fatalf("%d requests reached the answerer, want only the one it was running when it "+
					"was withdrawn: a request held waiting was answered after the withdrawal", n)
			}
		})

	t.Run("a_bound_below_one_is_refused", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		for _, bound := range []int{0, -1} {
			stop, err := q.Serve(ctx, ns(t)+".none", bound, echo("never"))
			if stop != nil {
				_ = stop(ctx)
			}
			if !errors.Is(err, queue.ErrAnswerBound) {
				t.Fatalf("a registration bounded at %d was answered %v, want %v — one that may "+
					"answer nothing holds every request it is sent until its askers give up",
					bound, err, queue.ErrAnswerBound)
			}
		}
	})

	// A WITHDRAWAL WAITS FOR THE ANSWERS IN FLIGHT, read off its answer to
	// its own bound, as a listener's is in runBroadcast: with an answer held,
	// a withdrawal under a bound that has already ended answers that bound's
	// error if it waited, and success or another error if it did not. And a
	// bound that outlasts the answer is answered with success once the answer
	// has returned.
	//
	// Mutation: return from the withdrawal without waiting on the gate, or
	// wait on a context other than its bound, or wait out a grace of its own
	// before answering, and the first half fails.
	t.Run("a_withdrawal_waits_for_the_answers_in_flight", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		held := holdAnswer(ctx, t, q, ns(t)+".ask")
		// ENDED BY CANCELLING IT, so its error is Canceled: a grace of the
		// withdrawal's own that it waited out instead answers
		// DeadlineExceeded, however short, and the answer tells the two
		// apart where no clock could.
		ended, cancel := context.WithCancel(ctx)
		cancel()
		err := withdraw(ended, t, held, "a withdrawal under a bound that had ended", nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a withdrawal under a bound that had ended, with an answer still "+
				"running, answered %v, want the bound's own %v — a withdrawal that returns "+
				"without waiting says the answer is done, and a caller that closes what the "+
				"answerer reads straight after it closes it under that answer",
				err, context.Canceled)
		}
		if held.finished.Load() {
			t.Fatal("the held answer had finished before the case released it: the " +
				"withdrawal above was answered with no answer running")
		}
		held.release()

		waited := holdAnswer(ctx, t, q, ns(t)+".ask")
		if err := withdraw(ctx, t, waited, "a withdrawal whose bound outlasted the answer",
			waited.release); err != nil {
			t.Fatalf("a withdrawal whose bound outlasted the answer answered %v once the "+
				"answer had returned, want success", err)
		}
		if !waited.finished.Load() {
			t.Fatal("the withdrawal returned with an answer still running — a " +
				"caller that closes what the answerer reads straight after " +
				"withdrawing would close it under that answer")
		}
	})

	// A WITHDRAWAL ENDS ITS ANSWERS' CONTEXT BEFORE IT WAITS FOR THEM
	// ([queue.AnswerFunc]): an answer waiting on work of its own hears it
	// and returns now, so the withdrawal is held only as long as the answers
	// take to stop, never to the end of their askers' waits (an ask to seal a
	// kept box waits minutes on the seal, internal/engine).
	t.Run("a_withdrawal_ends_its_answers_context_before_it_waits", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		entered, ended := make(chan struct{}), make(chan error, 1)
		var enter sync.Once
		stop, err := q.Serve(ctx, subject, queue.ConcurrentAnswers,
			func(answering context.Context, _ []byte) ([]byte, error) {
				enter.Do(func() { close(entered) })
				<-answering.Done()
				ended <- answering.Err()
				return []byte("stopped"), nil
			})
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
		asked, cancelAsk := context.WithTimeout(ctx, hangFor)
		defer cancelAsk()
		go func() { _, _ = q.Ask(asked, subject, []byte("q"), 1) }()
		select {
		case <-entered:
		case <-time.After(stallFor): //fixedwait:liveness
			t.Fatalf("the answerer was never called, in %s (stallFor)", stallFor)
		}
		bound, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		if err := stop(bound); err != nil {
			t.Fatalf("a withdrawal with an answer waiting on its context answered %v: it waited "+
				"for an answer it never told to stop", err)
		}
		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Fatalf("the answer's context ended with %v, want %v from the withdrawal", err, context.Canceled)
		}
	})

	// A REPLY OVER THE CEILING IS A MISSING ANSWER, on every backend. The
	// real broker's client refuses to publish it, so the asker hears
	// nothing; a twin that delivered it would certify an answerer whose
	// large replies are lost in production — which is exactly the reply a
	// fleet's history read sends when a node holds a long turn.
	t.Run("an_oversized_reply_is_a_missing_answer", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		big, refused := reported(func(context.Context, []byte) ([]byte, error) {
			return make([]byte, queue.MaxPayloadBytes+1), nil
		})
		serve(ctx, t, q, subject, big)
		small, written := reported(echo("small"))
		serve(ctx, t, q, subject, small)
		replies, err := askUntil(ctx, q, subject, 2, refused, written)
		if err != nil {
			t.Fatalf("ask: %v", err)
		}
		if got := replyTexts(replies); !sameSet(got, []string{"small:q"}) {
			t.Fatalf("the scatter returned %d replies (%v), want only the one "+
				"inside the ceiling", len(replies), got)
		}
	})

	// AN ANSWER'S HOLD OF THE NODE'S ANSWER BUDGET LASTS UNTIL ITS REPLY IS
	// WRITTEN, on every backend: each runs an answer under queue.Replying's
	// context, so the handler letting go gives nothing back while its reply
	// is still to be written, and the write gives it all back.
	//
	// Mutations, each red: hand the answerer its registration's context
	// alone; never call the reply's done.
	t.Run("an_answers_budget_hold_lasts_until_its_reply_is_written", func(t *testing.T) {
		t.Parallel()
		q := s.start(ctx, t)
		subject := ns(t) + ".ask"
		const weight = 20 << 20
		meter := &freedMeter{freed: make(chan struct{})}
		budget := queue.NewAnswerBudget(meter)
		serve(ctx, t, q, subject, func(ctx context.Context, _ []byte) ([]byte, error) {
			release, err := budget.Acquire(ctx, queue.AnswerHistory, weight)
			if err != nil {
				return nil, err
			}
			release()
			return fmt.Append(nil, meter.bytes()), nil
		})
		replies := ask(ctx, t, q, subject, []byte("q"), 1)
		if got := replyTexts(replies); !sameSet(got, []string{fmt.Sprint(weight)}) {
			t.Fatalf("the handler let go and the budget held %v bytes, want %d until its reply was written",
				got, weight)
		}
		// BOUNDED BY stallFor, one pause: a healthy backend gives the hold
		// back as the reply is written, and a broken one never does.
		stalled, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		select {
		case <-meter.freed:
		case <-stalled.Done():
			t.Fatal("the reply was written and the budget never gave the answer's hold back")
		}
	})

	if s.caps.Peer != nil {
		t.Run("a_scatter_reaches_a_peer_process", func(t *testing.T) {
			t.Parallel()
			q := s.start(ctx, t)
			peer := s.startQueue(ctx, t, s.caps.Peer(t, q))

			// ASKED THE INSTANT Serve RETURNS, and repeatedly on fresh
			// subjects. A backend whose Serve returns before the broker
			// knows about the subscription loses this race sometimes
			// rather than always — which is the worst shape a missing
			// registration has, because it certifies clean on a warm
			// broker and fails in CI. Repeating narrows the window this
			// can hide in; it does not close it, and that is stated
			// rather than hoped.
			for round := range scatterPeerRounds {
				subject := ns(t) + ".ask"
				serve(ctx, t, peer, subject, echo("peer"))

				// ONE HAND-OVER, so one pause: the ask returns on its
				// reply.
				deadline, cancel := context.WithTimeout(ctx, stallFor)
				replies, err := q.Ask(deadline, subject, []byte("q"), 1)
				cancel()
				if err != nil {
					t.Fatalf("round %d: ask: %v", round, err)
				}
				if got := replyTexts(replies); !sameSet(got, []string{"peer:q"}) {
					t.Fatalf("round %d: an ask on one node reached %v — either "+
						"a fan-out never leaves the node it started on, or "+
						"Serve returned before the broker had registered the "+
						"answerer and the asker raced past it", round, got)
				}
			}
		})
	}
}

// scatterPeerRounds is how many times the peer arm asks.
//
// TWENTY. Each round is one publish and one reply on a warm in-process broker
// — microseconds — so the arm stays cheap, and twenty independent chances is
// what turns a registration race that loses occasionally into one this suite
// is likely to see.
const scatterPeerRounds = 20

// serve registers an answerer and unregisters it at the end of the test.
func serve(ctx context.Context, t *testing.T, q queue.EventQueue, subject string, h queue.AnswerFunc) {
	t.Helper()
	stop, err := q.Serve(ctx, subject, queue.ConcurrentAnswers, h)
	if err != nil {
		t.Fatalf("serve %s: %v", subject, err)
	}
	t.Cleanup(func() {
		// BOUNDED, because a withdrawal waits for the answers in flight
		// and a case that forgot to release one must fail rather than
		// hang the suite: one pause, at stallFor.
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), stallFor)
		defer cancel()
		if err := stop(bounded); err != nil {
			t.Errorf("stop serving %s: %v", subject, err)
		}
	})
}

// holdAnswer makes q an answerer on subject whose answer is held inside the
// first request until the returned handler's release, which every exit of the
// case calls too, asks it once, and returns once that answer is running.
//
// THE ANSWER IGNORES ITS CONTEXT, which is what makes a withdrawal's wait
// visible: one that watched it would return the moment the withdrawal
// cancelled it, and a case could not tell a wait from none.
func holdAnswer(ctx context.Context, t *testing.T, q queue.EventQueue, subject string) heldHandler {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var finished atomic.Bool
	var enter, free sync.Once
	stop, err := q.Serve(ctx, subject, queue.ConcurrentAnswers, func(context.Context, []byte) ([]byte, error) {
		enter.Do(func() { close(entered) })
		<-release
		finished.Store(true)
		return []byte("done"), nil
	})
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	h := heldHandler{stop: stop, finished: &finished,
		release: func() { free.Do(func() { close(release) }) }}
	// RELEASED ON EVERY EXIT, the failing ones included, and registered
	// after the queue's Stop so it runs first.
	t.Cleanup(h.release)
	// BOUNDED only so the ask cannot outlive the case; nothing is read off
	// when it ends.
	asked, cancelAsk := context.WithTimeout(ctx, hangFor)
	t.Cleanup(cancelAsk)
	go func() { _, _ = q.Ask(asked, subject, []byte("q"), 1) }()
	select {
	case <-entered:
	case <-time.After(stallFor): //fixedwait:liveness
		t.Fatalf("the answerer was never called, in %s (stallFor)", stallFor)
	}
	return h
}

// ask scatters with a bounded deadline and fails the test on an error.
//
// BOUNDED BY stallFor, one pause: the ask returns once want replies have
// come, so the deadline costs a healthy case nothing and ends only an ask a
// broken backend never answers.
func ask(ctx context.Context, t *testing.T, q queue.EventQueue, subject string, req []byte, want int) [][]byte {
	t.Helper()
	deadline, cancel := context.WithTimeout(ctx, stallFor)
	defer cancel()
	replies, err := q.Ask(deadline, subject, req, want)
	if err != nil {
		t.Fatalf("ask %s: %v", subject, err)
	}
	return replies
}

// passable is a context whose deadline passes when the case calls pass, so an
// ask's time is up on what has happened and never on how fast it did; on a
// backend that never gets there it passes by itself after stallFor.
func passable(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, pass := context.WithTimeout(ctx, stallFor)
	return passed{bounded}, pass
}

// passed reads its context's end as a deadline's, whichever ended it.
type passed struct{ context.Context }

func (p passed) Err() error {
	if p.Context.Err() == nil {
		return nil
	}
	return context.DeadlineExceeded
}

// reported is h, and a channel closed once its first answer is written to the
// transport or dropped: read off a hold of an answer budget of its own, which
// the backend gives back exactly then ([queue.Replying]).
func reported(h queue.AnswerFunc) (queue.AnswerFunc, <-chan struct{}) {
	meter := &freedMeter{freed: make(chan struct{})}
	budget := queue.NewAnswerBudget(meter)
	return func(ctx context.Context, req []byte) ([]byte, error) {
		release, err := budget.Acquire(ctx, queue.AnswerHistory, 1)
		if err != nil {
			return nil, err
		}
		defer release()
		return h(ctx, req)
	}, meter.freed
}

// delivered waits until every answer written reports is in its asker's hands:
// written, and then a round trip to the broker on q's own connection, whose
// answer comes back behind every reply that connection sent before it. For
// answerers q itself serves. It ends with ctx.
func delivered(ctx context.Context, q queue.EventQueue, subject string, written ...<-chan struct{}) {
	for _, wrote := range written {
		select {
		case <-wrote:
		case <-ctx.Done():
			return
		}
	}
	// An ask nobody serves: over as soon as the broker has said so.
	_, _ = q.Ask(ctx, subject+".unserved", []byte("round trip"), 1)
}

// askUntil asks subject for want replies under a deadline that passes once
// every answer written reports has been delivered ([delivered]): for a case
// whose ask must end by its deadline, one of its answerers never answering.
func askUntil(ctx context.Context, q queue.EventQueue, subject string, want int,
	written ...<-chan struct{}) ([][]byte, error) {
	deadline, pass := passable(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		defer pass()
		delivered(deadline, q, subject, written...)
	}()
	defer func() { pass(); <-watched }()
	return q.Ask(deadline, subject, []byte("q"), want)
}

// echo answers "<name>:<request>", so a reply names which answerer produced it.
func echo(name string) queue.AnswerFunc {
	return func(_ context.Context, req []byte) ([]byte, error) {
		return fmt.Appendf(nil, "%s:%s", name, req), nil
	}
}

// labelsOf renders replies as strings for comparison.
func replyTexts(replies [][]byte) []string {
	out := make([]string, 0, len(replies))
	for _, r := range replies {
		out = append(out, string(r))
	}
	return out
}

// sameSet compares two collections ignoring order, because a scatter's
// replies arrive in whatever order the answerers finished.
func sameSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	left := map[string]int{}
	for _, g := range got {
		left[g]++
	}
	for _, w := range want {
		left[w]--
		if left[w] < 0 {
			return false
		}
	}
	return true
}

// ns is a subject namespace unique to one subtest, so parallel cases on a
// shared broker never answer each other's asks.
var nsSeq struct {
	sync.Mutex
	n int
}

func ns(t *testing.T) string {
	t.Helper()
	nsSeq.Lock()
	nsSeq.n++
	n := nsSeq.n
	nsSeq.Unlock()
	return fmt.Sprintf("crewlet.scatter%d", n)
}

// freedMeter records the bytes an answer budget holds, and is closed freed
// once a hold it saw is given back whole.
type freedMeter struct {
	mu    sync.Mutex
	held  int64
	freed chan struct{}
	once  sync.Once
}

func (m *freedMeter) AnswerWaited(queue.AnswerKind, queue.AnswerOutcome, time.Duration) {}

func (m *freedMeter) AnswerHeld(bytes int64) {
	m.mu.Lock()
	was := m.held
	m.held = bytes
	m.mu.Unlock()
	if was > 0 && bytes == 0 {
		m.once.Do(func() { close(m.freed) })
	}
}

func (m *freedMeter) bytes() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held
}
