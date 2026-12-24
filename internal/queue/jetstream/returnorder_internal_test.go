package jetstream

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// MAIL HANDED BACK COMES BACK AHEAD OF THE MAIL BEHIND IT, however soon the inbox
// is read again: a deferral a renew resumes at once, and a message an open pull
// took as a hold landed, the hold lifted right after. The consumer's leader has
// other answers to take first, so a pull sent straight behind the hand-back is
// served ahead of it (#1259).
//
// Mutation: fetch without asking (awaitReturned), and the requests show it every
// time, the order whenever the leader takes the pull first.
func TestMailHandedBackComesBackFirst(t *testing.T) {
	t.Parallel()
	const topic, group = "handback.order", "grp"
	for _, tc := range []struct {
		name string
		held bool
		want []string
	}{
		{name: "deferred", want: []string{"e1 delivery 1", "e1 delivery 2", "e2 delivery 1"}},
		{name: "met by a hold", held: true, want: []string{"e1 delivery 2", "e2 delivery 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var (
				q  *Queue
				at queue.Attachment
			)
			// The gate reopens before the loop reads it, as a renew or a lifted
			// hold landing just then has it. A pull stands for a minute, so the
			// hold meets one that is open.
			srv := startTestServer(t, testTimings(Config{AckWait: time.Minute, FetchWait: time.Minute,
				beforeGate: func() {
					if tc.held {
						_ = q.ResumeTopic(ctx, topic, group, at, "parked")
						return
					}
					_, _ = q.Unquiesce(ctx, topic, group)
				}}))
			q = clientUnderTest(t, srv, srv.Server)
			if _, err := q.EnsureSubscription(ctx, topic, group); err != nil {
				t.Fatalf("EnsureSubscription: %v", err)
			}
			at, _ = q.Attachment(ctx, topic, group)
			sent := watchRequests(t, q, topic, group)

			ran := make(chan string, 8)
			publish := func() {
				t.Helper()
				for _, label := range []string{"e1", "e2"} {
					e := ev(1)
					e.Source = label
					if err := q.Publish(ctx, topic, e); err != nil {
						t.Errorf("Publish: %v", err)
					}
				}
			}
			if !tc.held {
				publish()
			}
			if err := q.Subscribe(ctx, topic, group, func(ctx context.Context, e *events.Event) queue.Result {
				left, _ := queue.DeliveriesLeft(ctx)
				n := budgetFor(q.cfg) - left
				ran <- fmt.Sprintf("%s delivery %d", e.Source, n)
				if e.Source == "e1" && n == 1 {
					keepAnswering(ctx, t, q, topic, group)
					return queue.Defer(queue.DeferSeatMoved, "not now")
				}
				return queue.Ack()
			}); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			if tc.held {
				a := attachmentOf(t, q, topic)
				for deadline := time.Now().Add(30 * time.Second); a.cons.asked() == 0; {
					if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
						t.Fatal("the loop never asked for mail")
					}
					time.Sleep(time.Millisecond) //fixedwait:liveness
				}
				if err := q.PauseTopic(ctx, topic, group, at, "parked"); err != nil {
					t.Fatalf("PauseTopic: %v", err)
				}
				keepAnswering(ctx, t, q, topic, group)
				publish()
			}
			var got []string
			for len(got) < len(tc.want) {
				select {
				case label := <-ran:
					got = append(got, label)
				case <-time.After(30 * time.Second): //fixedwait:liveness
					t.Fatalf("ran %v, then nothing; want %v", got, tc.want)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("ran %v, want %v", got, tc.want)
			}
			// AND BY THE REQUESTS, whichever the leader happened to take first.
			back, asked, naks := false, false, 0
			for _, m := range sent() {
				switch {
				case strings.HasPrefix(m.Subject, "$JS.API.CONSUMER.MSG.NEXT."):
					if back && !asked {
						t.Error("a fetch followed a hand-back the leader had not been asked about")
					}
					back = false
				case bytes.Equal(m.Data, server.AckNak):
					back, asked = true, false
					naks++
				case bytes.Equal(m.Data, changesNothing) && m.Reply != "" && m.Reply != answersReply:
					asked = true
				}
			}
			if naks == 0 {
				t.Error("nothing was handed back: the premise fails")
			}
		})
	}
}

// watchRequests keeps what clients send the pair's consumer, in the order each sent
// it: the answers to its deliveries, and the fetches.
func watchRequests(t *testing.T, q *Queue, topic, group string) (sent func() []*nats.Msg) {
	t.Helper()
	stream, err := q.streamFor(t.Context(), topic)
	if err != nil {
		t.Fatalf("streamFor: %v", err)
	}
	conn, err := q.DialOwned()
	if err != nil {
		t.Fatalf("DialOwned: %v", err)
	}
	t.Cleanup(conn.Close)
	seen := make(chan *nats.Msg, 2*answersAhead)
	on := stream + "." + consumerName(topic, group)
	for _, subject := range []string{"$JS.ACK." + on + ".>", "$JS.API.CONSUMER.MSG.NEXT." + on} {
		if _, err := conn.ChanSubscribe(subject, seen); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	}
	flush := func() {
		t.Helper()
		if err := conn.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
	}
	flush()
	return func() (msgs []*nats.Msg) {
		t.Helper()
		flush()
		for len(seen) > 0 {
			msgs = append(msgs, <-seen)
		}
		return msgs
	}
}

// keepAnswering sends the pair's consumer answers that change nothing, which its
// leader takes one by one, ahead of any sent after them.
func keepAnswering(ctx context.Context, t *testing.T, q *Queue, topic, group string) {
	t.Helper()
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		t.Errorf("streamFor: %v", err)
		return
	}
	subject := fmt.Sprintf("$JS.ACK.%s.%s.1.%d.1.1.0", stream, consumerName(topic, group), noSuchDelivery)
	for range answersAhead {
		if err := q.nc.PublishRequest(subject, answersReply, changesNothing); err != nil {
			t.Errorf("PublishRequest: %v", err)
			return
		}
	}
}

const (
	// answersAhead is enough to keep a leader busy for longer than a pull takes to
	// reach it, replying to each.
	answersAhead = 5_000
	answersReply = "handback.answered"
)

// A FETCH WAITS FOR ITS HAND-BACK ONCE, AND NO LONGER THAN A STOP WAITS: a broker
// that does not say it took one holds an inbox for that long, then is asked for
// mail as before, and not about that hand-back again. One handed nothing back is
// asked nothing.
//
// Mutations: wait without a bound, and the call never returns; leave the consumer
// marked (takeReturned), and every fetch waits again.
func TestAFetchWaitsOnceForAHandBackNobodyConfirms(t *testing.T) {
	t.Parallel()
	q := openForTest(t, Config{})
	var logged bytes.Buffer
	q.log = slog.New(slog.NewTextHandler(&logged, nil))
	asked := make(chan struct{}, 8)
	if _, err := q.nc.Subscribe("$JS.ACK.silent.>", func(*nats.Msg) { asked <- struct{}{} }); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	key := pullKey{"silent", "grp"}
	q.answered.record(key, "$JS.ACK.silent.grp.1.7.4.1798.0")

	asks := func(ctx context.Context, want int, what string) {
		t.Helper()
		over := make(chan struct{})
		go func() { defer close(over); q.awaitReturned(ctx, key) }()
		select {
		case <-over:
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("%s: the fetch still waits", what)
		}
		if err := q.nc.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if got := len(asked); got != want {
			t.Errorf("%s: the broker was asked %d times in all, want %d", what, got, want)
		}
	}
	asks(t.Context(), 0, "nothing handed back")
	q.answered.returned(key)
	asks(t.Context(), 1, "a hand-back")
	asks(t.Context(), 1, "the fetch after it")
	if n := strings.Count(logged.String(), "return_unconfirmed"); n != 1 {
		t.Errorf("%d lines about the unconfirmed hand-back, want 1:\n%s", n, logged.String())
	}

	// A stop ends the wait, with nothing to say.
	q.answered.returned(key)
	stopped, stop := context.WithCancel(t.Context())
	stop()
	q.awaitReturned(stopped, key)
	if n := strings.Count(logged.String(), "return_unconfirmed"); n != 1 {
		t.Errorf("a wait a stop ended was logged as one the broker left unanswered:\n%s", logged.String())
	}
}
