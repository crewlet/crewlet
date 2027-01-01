package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue"
)

// unpairedConsumer creates a durable consumer with a subscription's name and
// filter and no pair in its metadata, as something other than this backend
// would.
func unpairedConsumer(ctx context.Context, t *testing.T, q *Queue, topic, group string) {
	t.Helper()
	stream, err := q.streamFor(ctx, topic)
	if err != nil {
		t.Fatalf("streamFor(%s): %v", topic, err)
	}
	if _, err := q.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       consumerName(topic, group),
		FilterSubject: topic,
		AckPolicy:     jetstream.AckExplicitPolicy,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	}); err != nil {
		t.Fatalf("create the unpaired consumer for %s/%s: %v", topic, group, err)
	}
}

// A consumer whose metadata names no pair is left out, and does not cost the
// rest of the listing: one unreadable consumer must not hide every mailbox
// beside it.
func TestAnUnpairedConsumerIsLeftOutAndTheRestAreListed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	unpairedConsumer(ctx, t, q, "odd.topic", "grp")
	if _, err := q.EnsureSubscription(ctx, "odd.other", "grp"); err != nil {
		t.Fatalf("EnsureSubscription: %v", err)
	}
	got, err := q.ListSubscriptions(ctx, "odd.>")
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if want := []queue.Subscription{{Topic: "odd.other", Group: "grp"}}; !slices.Equal(got, want) {
		t.Fatalf("ListSubscriptions = %v, want only the paired %v", got, want)
	}
}

// A PAIR IS LISTED ONLY WHEN IT ADDRESSES THE CONSUMER IT WAS READ FROM.
//
// A sweep deletes consumerName(topic, group), never the consumer it found, so
// metadata naming another pair would delete a subscription it never looked at
// while the found one kept its mail. An ephemeral consumer is not a
// subscription, a different answer from unprovable: only unprovable is logged,
// and every dashboard socket holds an ephemeral one.
func TestPairOfListsOnlyAPairThatAddressesTheConsumer(t *testing.T) {
	t.Parallel()
	consumer := func(durable, filter string, meta map[string]string) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{
			Durable: durable, Name: durable, FilterSubject: filter, Metadata: meta,
		}}
	}
	ephemeral := &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{
		Name: "Xy12ab", FilterSubject: seatInbox("alice"),
	}}
	for _, tc := range []struct {
		name    string
		info    *jetstream.ConsumerInfo
		want    queue.Subscription
		verdict pairVerdict
	}{
		{"no consumer", nil, queue.Subscription{}, pairNotSubscription},
		{"an ephemeral consumer", ephemeral, queue.Subscription{}, pairNotSubscription},
		{"metadata that derives the name",
			consumer(consumerName("t.x", "h.i"), "t.x", subscriptionMetadata("t.x", "h.i")),
			queue.Subscription{Topic: "t.x", Group: "h.i"}, pairListed},
		{"metadata naming another pair",
			consumer(consumerName("t.x", "h.i"), "t.x", subscriptionMetadata("t.victim", "grp")),
			queue.Subscription{}, pairUnprovable},
		{"metadata naming half a pair",
			consumer(consumerName("t.x", "g"), "t.x", map[string]string{metaTopic: "t.x"}),
			queue.Subscription{}, pairUnprovable},
		{"no metadata",
			consumer(consumerName("t.x", "g"), "t.x", nil),
			queue.Subscription{}, pairUnprovable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, verdict := pairOf(tc.info)
			if verdict != tc.verdict || got != tc.want {
				t.Fatalf("pairOf = (%+v, %d), want (%+v, %d)", got, verdict, tc.want, tc.verdict)
			}
		})
	}
}

// The same rule through the broker: a consumer whose metadata was rewritten to
// name another subscription is never listed under that subscription.
func TestAConsumerIsNeverListedUnderAPairThatDoesNotAddressIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	stream, err := q.streamFor(ctx, "moved.topic")
	if err != nil {
		t.Fatalf("streamFor: %v", err)
	}
	if _, err := q.js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{
		Durable:       consumerName("moved.topic", "h.i"),
		FilterSubject: "moved.topic",
		Metadata:      subscriptionMetadata("moved.victim", "grp"),
		AckPolicy:     jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	got, err := q.ListSubscriptions(ctx, "moved.>")
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ListSubscriptions = %v, want nothing: the metadata names a pair that does not "+
			"address this consumer", got)
	}
}

// A stream this backend did not provision is not searched, even when a
// consumer on it looks exactly like a subscription: an external cluster's
// account can hold another application's streams, and a sweep that found one
// of their consumers would be sent to delete it.
func TestAStreamThisBackendDidNotProvisionIsNotListed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	if _, err := q.js.CreateStream(ctx, jetstream.StreamConfig{
		Name: "OTHER_APP", Subjects: []string{"otherapp.>"},
	}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	if _, err := q.js.CreateOrUpdateConsumer(ctx, "OTHER_APP", jetstream.ConsumerConfig{
		Durable:       consumerName("otherapp.inbox", "grp"),
		FilterSubject: "otherapp.inbox",
		Metadata:      subscriptionMetadata("otherapp.inbox", "grp"),
	}); err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	got, err := q.ListSubscriptions(ctx, ">")
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ListSubscriptions(>) = %v, want nothing from a stream this backend does not own", got)
	}
}

// A NAME SHORTENED TO FIT IS STILL TEXT: every derived consumer name cuts its
// readable half to a length before a digest of the exact pair, and a cut through
// a multi-byte character would leave a name that is not valid UTF-8.
func TestAShortenedConsumerNameIsCutOnACharacter(t *testing.T) {
	t.Parallel()
	wide := strings.Repeat("é", consumerNameMax)
	for name, got := range map[string]string{
		"subscription":  consumerName("t.x", "a"+wide),
		"domain reader": domainConsumerName("CREWLET_TRACKER_LOG", "n"+wide),
		"domain group":  domainGroupName("CREWLET_TRACKER_LOG", "g"+wide),
	} {
		if !utf8.ValidString(got) {
			t.Errorf("%s: %q is not valid UTF-8", name, got)
		}
		if len(got) > consumerNameMax {
			t.Errorf("%s: %d bytes, past the %d-byte bound", name, len(got), consumerNameMax)
		}
	}
}

// NO ANSWER NAMES NOBODY AS MISSING. A metadata leader that says nothing has said of no
// mailbox that it isn't there: the error is the broker's silence, and the caller gets no
// pair it could take for a missing one. And the stream is asked ONCE for all its pairs,
// by its consumers' names alone.
//
// Mutation: take the failed listing for an empty one, ask per pair, or ask for the infos.
func TestWhatIsMissingIsAskedOnceAndSilenceNamesNone(t *testing.T) {
	t.Parallel()
	held := openForTest(t, Config{})
	pairs := []queue.Subscription{{Topic: seatInbox("alice"), Group: "g"}, {Topic: seatInbox("bob"), Group: "g"}}
	inBubble(t, func(t *testing.T) {
		for _, answers := range []bool{true, false} {
			var mu sync.Mutex // a page is asked again beside the one still open
			var asked []string
			q := listerOn(held, func(ctx context.Context, subject string) (*nats.Msg, error) {
				mu.Lock()
				asked = append(asked, subject)
				mu.Unlock()
				if !answers {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				page, err := json.Marshal(server.JSApiConsumerNamesResponse{
					ApiResponse: server.ApiResponse{Type: server.JSApiConsumerNamesResponseType},
					ApiPaged:    server.ApiPaged{Total: 2, Limit: 1024},
					Consumers: []string{consumerName(pairs[0].Topic, "g"),
						consumerName(queue.LaneOf(pairs[0].Topic), "g")},
				})
				return &nats.Msg{Subject: subject, Data: page}, err
			})
			missing, err := q.MissingSubscriptions(t.Context(), pairs)
			synctest.Wait()
			names := ".CONSUMER.NAMES." + streamAgent
			if len(asked) == 0 || answers && len(asked) != 1 ||
				slices.ContainsFunc(asked, func(subject string) bool { return !strings.HasSuffix(subject, names) }) {
				t.Errorf("answered %t: asked %v, want %s alone, once where it is answered", answers, asked, names)
			}
			if answers && (err != nil || !slices.Equal(missing, pairs[1:])) {
				t.Errorf("missing are %v (%v), want %v", missing, err, pairs[1:])
			}
			if !answers && (!errors.Is(err, queue.ErrUnavailable) || missing != nil) {
				t.Errorf("of a silent broker, missing are %v (%v), want none and the broker unavailable", missing, err)
			}
		}
	})
}
