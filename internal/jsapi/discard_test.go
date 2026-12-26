package jsapi_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// ownConsumer is a consumer as its maker holds it, of which a discard reads only
// the name.
type ownConsumer struct {
	jetstream.Consumer
	name string
}

func (c ownConsumer) CachedInfo() *jetstream.ConsumerInfo {
	return &jetstream.ConsumerInfo{Name: c.name}
}

// A DISCARD IS SENT ON ITS MAKER'S OWN API, AND ASKS FOR NO ANSWER: nobody hears
// that one went where nothing serves it, as the account's API does not on a leaf,
// so every consumer would be left to the broker's reaper unnoticed. Read off a
// broker that serves no domain, which hands the request on as it was sent.
//
// Mutation: send it on the account's own API always, or with a reply subject, and
// what was sent says so.
func TestADiscardIsSentOnItsMakersOwnAPIAndAsksForNoAnswer(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-discard-test")
	for name, tc := range map[string]struct {
		api  jsapi.API
		want string
	}{
		"the embedded fleet": {jsapi.Embedded(), "$JS." + jsapi.Domain + ".API.CONSUMER.DELETE.DISCARD.own"},
		"an account":         {jsapi.Account(), "$JS.API.CONSUMER.DELETE.DISCARD.own"},
	} {
		sent, err := nc.SubscribeSync(tc.want)
		if err != nil {
			t.Fatal(err)
		}
		tc.api.Discard(nc, "DISCARD", ownConsumer{name: "own"})
		if m, err := sent.NextMsg(30 * time.Second); err != nil {
			t.Errorf("%s: nothing was sent on %s: %v", name, tc.want, err)
		} else if m.Reply != "" || len(m.Data) != 0 {
			t.Errorf("%s: the discard asks for an answer on %q and carries %q, want neither", name, m.Reply, m.Data)
		}
	}
}

// A DISCARDED CONSUMER IS REMOVED, from a broker that serves the fleet's domain
// and from an account's.
//
// Mutation: name another stream in the request, and this one still has the
// consumer.
func TestADiscardedConsumerIsRemoved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		api    jsapi.API
		domain string
	}{
		"the embedded fleet": {jsapi.Embedded(), jsapi.Domain},
		"an account":         {jsapi.Account(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, nc := testBrokerIn(t, "jsapi-discard-test", brokertest.TempDir(t), tc.domain)
			js, err := tc.api.Client(nc)
			if err != nil {
				t.Fatalf("a client of %v: %v", tc.api, err)
			}
			stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
				Name: "DISCARD", Subjects: []string{"discard.>"}})
			if err != nil {
				t.Fatalf("create the stream: %v", err)
			}
			// LEFT ALONE FOR AN HOUR, or the broker would reap it inside the poll.
			cons, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Name: "own",
				InactiveThreshold: time.Hour})
			if err != nil {
				t.Fatalf("create the consumer: %v", err)
			}
			tc.api.Discard(nc, "DISCARD", cons)
			deadline := time.Now().Add(30 * time.Second)
			for {
				info, err := stream.Info(t.Context())
				if err != nil {
					t.Fatalf("read the stream: %v", err)
				}
				if info.State.Consumers == 0 {
					return
				}
				if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
					t.Fatal("the stream still has a consumer that was discarded")
				}
				time.Sleep(5 * time.Millisecond) //fixedwait:liveness
			}
		})
	}
}

// A CONSUMER ASKED FOR ACROSS A LINK IS NOT TAKEN FOR LOST WHILE ITS REPLY MAY
// STILL BE CROSSING behind all the link's window holds out: a second asked for
// then waits behind the same window, so a busy link would carry one more for
// each. And a broker with no peers is still asked once.
//
// Mutation: hand the timing back as it is, and a second is asked for before the
// first's reply has crossed; give every broker [jsapi.RequestTerm], and the solo
// one is asked again.
func TestAConsumersReplyAcrossALinkIsGivenItsCrossing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		clustered jsprovision.Clustered
		reply     time.Duration
	}{
		"a fleet's broker":       {true, jsapi.WindowCrossing},
		"a broker with no peers": {false, jsprovision.AskTerm(false) - time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var asks atomic.Int32
				_, err := jsprovision.MakeOwn(t.Context(), jsapi.Across(tc.clustered.Timing()),
					func(ctx context.Context, _ string) (int32, error) {
						n := asks.Add(1)
						select {
						case <-time.After(tc.reply):
							return n, nil
						case <-ctx.Done():
							return 0, ctx.Err()
						}
					}, func(string, int32) {})
				if err != nil || asks.Load() != 1 {
					t.Errorf("a consumer whose reply took %v was asked for %d times (%v), want once",
						tc.reply, asks.Load(), err)
				}
			})
		})
	}
}
