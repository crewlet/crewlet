package jetstream

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A METADATA REQUEST THE QUEUE ASKS OUTLASTS THE CLIENT'S REQUEST TERM (#2482).
// A consumer's create, delete or info, and a domain log watch's create, are
// file-store work a loaded member took past five seconds on CI; held to the
// client's term, each failed as an outage while the member was still at it.
// The link holds each request's answer back until a CANARY, asked behind it on
// the same connection and held to that term, has gone unanswered: a request
// held to it would have failed first. Decided by the canary's end, never a clock.
//
// Mutation: ask any of them as one request under the caller's context, and it
// fails with the canary.
func TestAMetadataRequestOutlastsTheRequestTerm(t *testing.T) {
	t.Parallel()
	const topic, group = "metadata.term", "grp"
	for _, tc := range []struct {
		name string
		// ready makes what the request needs while the link is whole, and
		// answers the request, asked under a context with no deadline.
		ready func(t *testing.T, q *Queue) func(ctx context.Context) error
	}{
		{"a consumer's delete", func(t *testing.T, q *Queue) func(context.Context) error {
			stream := subscribed(t, q, topic, group)
			return func(ctx context.Context) error {
				return q.deleteConsumer(ctx, stream, consumerName(topic, group))
			}
		}},
		{"a consumer's info", func(t *testing.T, q *Queue) func(context.Context) error {
			stream := subscribed(t, q, topic, group)
			return func(ctx context.Context) error {
				_, err := q.consumerInfo(ctx, stream, consumerName(topic, group))
				return err
			}
		}},
		{"a reader's throwaway consumer", func(t *testing.T, q *Queue) func(context.Context) error {
			topic := topics.Event("metadata_term") // Of a log: a mailbox's stream refuses such a consumer.
			stream := subscribed(t, q, topic, group)
			return func(ctx context.Context) error {
				_, drop, err := q.throwaway(ctx, stream, jetstream.ConsumerConfig{FilterSubject: topic})
				if err == nil {
					drop()
				}
				return err
			}
		}},
		{"a domain log watch's consumer", func(t *testing.T, q *Queue) func(context.Context) error {
			spec := probeDomain()
			if err := q.EnsureDomainStream(t.Context(), spec); err != nil {
				t.Fatalf("EnsureDomainStream: %v", err)
			}
			log, err := q.DomainLog(t.Context(), spec.Name)
			if err != nil {
				t.Fatalf("DomainLog: %v", err)
			}
			return func(ctx context.Context) error {
				w, err := log.Watch(ctx, watchFilter, WatchHandler{
					Subject: func(string, uint64) {}, Gap: func(uint64) {}})
				if err == nil {
					w.Stop()
				}
				return err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			link := linktest.Slow(t, "", 1<<30)
			q := openLeafAcross(t, Config{}, link)
			ask := tc.ready(t, q)
			if term := q.js.Options().DefaultTimeout; term != jsapi.RequestTerm {
				t.Fatalf("the leaf's client waits %v unbounded, want the request term %v "+
					"the canary is held to", term, jsapi.RequestTerm)
			}
			nc := q.js.Conn()
			link.Blackhole(server.DEFAULT_GLOBAL_ACCOUNT)
			mend := sync.OnceFunc(func() { link.Mend(server.DEFAULT_GLOBAL_ACCOUNT) })
			t.Cleanup(mend)

			done := make(chan error, 1)
			sent := nc.Stats().OutMsgs
			go func() { done <- ask(context.WithoutCancel(t.Context())) }()
			// THE REQUEST IS ON ITS WAY, the first message it publishes: the
			// canary is asked behind it, so its term ends after the request's
			// would.
			waitUntil(t, "the request to be sent", func() bool { return nc.Stats().OutMsgs > sent })
			_, err := q.js.AccountInfo(context.WithoutCancel(t.Context()))
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
				t.Fatalf("the canary across the held link = %v, want its request term to pass "+
					"unanswered", err)
			}
			mend()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the request, answered once a request term had passed = %v: it "+
						"waited the request term, not a metadata request's", err)
				}
			case <-time.After(lateHandoutWithin): //fixedwait:liveness
				t.Fatalf("the request was not answered within %v of the link mending", lateHandoutWithin)
			}
		})
	}
}

// subscribed makes topic's durable consumer for group on q, and answers the
// stream it reads.
func subscribed(t *testing.T, q *Queue, topic, group string) string {
	t.Helper()
	if _, err := q.EnsureSubscription(t.Context(), topic, group); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	return q.mustStream(t, topic)
}
