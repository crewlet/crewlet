package jetstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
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
// Mutation: fetch without waiting (awaitReturned), and the requests show it every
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
			back, naks := "", 0
			for _, m := range sent() {
				switch {
				case strings.HasPrefix(m.Subject, "$JS.API.CONSUMER.MSG.NEXT."):
					if back != "" {
						t.Error("a fetch followed a hand-back the leader had not confirmed")
					}
				case bytes.Equal(m.Data, server.AckNak):
					back = m.Reply
					naks++
				case m.Subject == back:
					back = ""
				}
			}
			if naks == 0 {
				t.Error("nothing was handed back: the premise fails")
			}
		})
	}
}

// watchRequests keeps what clients send the pair's consumer, in the order each sent
// it: the answers to its deliveries, the broker's replies to those, and the fetches.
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
	for _, subject := range []string{"$JS.ACK." + on + ".>", "$JS.API.CONSUMER.MSG.NEXT." + on, nats.InboxPrefix + ">"} {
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

// changesNothing is a progress report, and noSuchDelivery a stream sequence no
// delivery has: the leader replies to one on the other and does nothing.
var changesNothing = server.AckProgress

const noSuchDelivery = math.MaxInt64

const (
	// answersAhead is enough to keep a leader busy for longer than a pull takes to
	// reach it, replying to each.
	answersAhead = 5_000
	answersReply = "handback.answered"
)

// A FETCH WAITS FOR EACH HAND-BACK ONCE, AND NO LONGER THAN A STOP WAITS: one nobody
// takes holds an inbox for that long, then it is asked for mail as before. An
// acknowledgement, and another inbox's hand-back, hold no fetch.
//
// Mutations: wait without a bound, and the call never returns; leave the hand-back
// unmarked, and every fetch waits again; wait for every answer.
func TestAFetchWaitsOnceForAHandBackNobodyConfirms(t *testing.T) {
	t.Parallel()
	q := answering(t)
	ends := time.Now().Add(time.Hour)
	fetch := func(ctx context.Context, what string) {
		t.Helper()
		over := make(chan struct{})
		go func() { defer close(over); q.awaitReturned(ctx, nobody) }()
		select {
		case <-over:
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("%s: the fetch still waits", what)
		}
	}
	if err := errors.Join(q.answers.settle(nobody, ends, nobodysDelivery, server.AckAck),
		q.answers.handBack(pullKey{"nobody", "else"}, ends, nobodysDelivery, server.AckNak)); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if n := len(q.answers.returned(nobody)); n != 0 {
		t.Errorf("a fetch waits for %d answers that hand back nothing of its inbox", n)
	}
	if err := q.answers.handBack(nobody, ends, nobodysDelivery, server.AckNak); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	fetch(t.Context(), "a hand-back")
	if open, _, _ := q.answers.waiting(); open != 3 {
		t.Fatalf("%d answers are open, want all 3: the premise fails", open)
	}
	if n := len(q.answers.returned(nobody)); n != 0 {
		t.Errorf("the next fetch waits for %d hand-backs waited for already", n)
	}

	// A stop ends the wait.
	if err := q.answers.handBack(nobody, ends, nobodysDelivery, server.AckNak); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	fetch(stopped, "a stop")
}
