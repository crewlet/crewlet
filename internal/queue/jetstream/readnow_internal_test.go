package jetstream

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
)

// A READ OF WHAT A CONSUMER HOLDS NOW ENDS ON THE BROKER'S ANSWER, however late
// it comes, and one the broker never answers fails at its bound rather than
// reading as empty: presumed gone a [pullGrace] after it was sent, it read a
// stalled broker's lane as empty, and a drain ran a partition past the
// person's message waiting there (lane.go in internal/queue). A record the
// broker answers after the bound is the next read's. In a bubble, the broker
// scripted at the puller's sending end.
//
// Mutation: presume a read of now gone a pullGrace after it was sent, and
// answered_late's read returns empty before the answer; report the bound as an
// answer, and never_answered's reads as empty.
func TestAReadOfWhatAConsumerHoldsNowEndsOnTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	t.Run("answered_late", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			p, sent := scriptedPuller()
			done := readingNow(t.Context(), p, 2, time.Hour)
			time.Sleep(pullGrace + time.Second)
			synctest.Wait()
			select {
			case r := <-done:
				t.Fatalf("a read the broker had not answered returned %d record(s), answered %v, "+
					"%v, %v after it was sent", len(r.got), r.answered, r.err, pullGrace+time.Second)
			default:
			}
			reply := <-sent
			p.deliver(&nats.Msg{Subject: reply, Data: []byte("{}")})
			p.deliver(&nats.Msg{Subject: reply, Header: nats.Header{
				"Status": []string{"404"}, "Description": []string{"No Messages"}}})
			if r := <-done; len(r.got) != 1 || !r.answered || r.err != nil {
				t.Fatalf("the read the broker answered late returned %d record(s), answered %v, "+
					"%v; want the 1 it was answered with", len(r.got), r.answered, r.err)
			}
		})
	})
	t.Run("never_answered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			const bound = time.Minute
			p, sent := scriptedPuller()
			done := readingNow(t.Context(), p, 1, bound)
			time.Sleep(bound - time.Nanosecond)
			synctest.Wait()
			select {
			case r := <-done:
				t.Fatalf("a read returned %v before its bound: %v", bound-time.Nanosecond, r.err)
			default:
			}
			time.Sleep(time.Nanosecond)
			r := <-done
			if !errors.Is(r.err, errUnanswered) || r.answered || len(r.got) != 0 {
				t.Fatalf("a read the broker never answered returned %d record(s), answered %v, "+
					"%v; want it failed with errUnanswered", len(r.got), r.answered, r.err)
			}

			reply := <-sent
			p.deliver(&nats.Msg{Subject: reply, Data: []byte("{}")})
			got, end, err := p.ask(t.Context(), 1, 0, 0, bound)
			if len(got) != 1 || !end.answered() || err != nil {
				t.Fatalf("the next read returned %d record(s), answered %v, %v; want the 1 the "+
					"broker answered the failed read with", len(got), end.answered(), err)
			}
			if len(sent) != 0 {
				t.Errorf("the next read asked the broker again for the record it held")
			}
		})
	})
}

// scriptedPuller is a puller whose requests go nowhere: each one's reply
// subject is sent on sent, for the case to answer through deliver.
func scriptedPuller() (*puller, chan string) {
	sent := make(chan string, 8)
	return &puller{
		send: func(_, reply string, _ []byte) error {
			sent <- reply
			return nil
		},
		log:  slog.New(slog.DiscardHandler),
		wake: make(chan struct{}, 1),
		key:  pullKey{"S", "C"},
	}, sent
}

// readResult is what one [puller.ask] returned.
type readResult struct {
	got      []*record
	answered bool
	err      error
}

// readingNow starts one read of what p's consumer holds now, up to n records and
// bounded at unanswered, and returns where its result arrives.
func readingNow(ctx context.Context, p *puller, n int, unanswered time.Duration) <-chan readResult {
	done := make(chan readResult, 1)
	go func() {
		got, end, err := p.ask(ctx, n, 0, 0, unanswered)
		done <- readResult{got, end.answered(), err}
	}()
	return done
}
