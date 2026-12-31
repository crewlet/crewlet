package jsapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// followLog follows LOG as f says and hands on each delivery as "subject@sequence=data", until the end of it,
// which over is told of.
func followLog(ctx context.Context, t *testing.T, js jetstream.JetStream, f jsapi.Follow) (read chan string, over chan error) {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	on, err := leader.Follow(ctx, jsprovision.Clustered(false).Timing(), f)
	if err != nil {
		t.Fatal(err)
	}
	read, over = make(chan string, 64), make(chan error, 1)
	go func() {
		err := on.Each(ctx, func(d jsapi.Delivery) { read <- fmt.Sprintf("%s@%d=%s", d.Subject, d.Sequence, d.Data) })
		on.Stop()
		over <- err
	}()
	return read, over
}

// reads waits for the deliveries want, one after another.
func reads(t *testing.T, read chan string, want ...string) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-read:
			if got != w {
				t.Fatalf("the follower was handed %q, want %q", got, w)
			}
		case <-time.After(30 * time.Second): //fixedwait:liveness
			t.Fatalf("the follower was never handed %q", w)
		}
	}
}

// A FOLLOWER READS FROM WHERE IT IS TOLD AND THEN WHAT IS WRITTEN, under its filters alone, and the headers alone
// where it asks for no more.
//
// Mutations: leave out the first message; the filters; what says headers.
func TestAFollowerReadsFromWhereItIsToldAndThenWhatIsWritten(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	publish := func(subject, data string) {
		t.Helper()
		if _, err := js.Publish(t.Context(), subject, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := js.Publish(t.Context(), "log.b", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	at := first.Sequence
	publish("log.c", "two")
	publish("log.b", "three")
	from, _ := followLog(t.Context(), t, js, jsapi.Follow{From: at + 1})
	filtered, _ := followLog(t.Context(), t, js, jsapi.Follow{From: at, Filters: []string{"log.b"}, HeadersOnly: true})
	newest, _ := followLog(t.Context(), t, js, jsapi.Follow{Policy: server.DeliverLastPerSubject, Filters: []string{"log.b", "log.c"}})
	now, _ := followLog(t.Context(), t, js, jsapi.Follow{Policy: server.DeliverNew})
	publish("log.b", "four")
	reads(t, from, fmt.Sprintf("log.c@%d=two", at+1), fmt.Sprintf("log.b@%d=three", at+2), fmt.Sprintf("log.b@%d=four", at+3))
	reads(t, filtered, fmt.Sprintf("log.b@%d=", at), fmt.Sprintf("log.b@%d=", at+2), fmt.Sprintf("log.b@%d=", at+3))
	reads(t, newest, fmt.Sprintf("log.c@%d=two", at+1), fmt.Sprintf("log.b@%d=three", at+2), fmt.Sprintf("log.b@%d=four", at+3))
	reads(t, now, fmt.Sprintf("log.b@%d=four", at+3))
}

// A FOLLOWER IS TOLD WHEN ITS CONSUMER IS GONE, with the broker that restarted and with the stream it read, though
// it had been handed nothing: nobody makes that one again.
//
// Mutation: have the leader make an ordinary consumer and wait for a word of it for ever.
func TestAFollowerIsToldThatItsConsumerIsGone(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, srv *externaltest.Server, nc *nats.Conn, js jetstream.JetStream){
		"with the broker": func(_ *testing.T, srv *externaltest.Server, nc *nats.Conn, _ jetstream.JetStream) {
			srv.Restart(int32(queue.MaxPayloadBytes), nc)
		},
		"with the stream": func(t *testing.T, _ *externaltest.Server, _ *nats.Conn, js jetstream.JetStream) {
			if err := js.DeleteStream(t.Context(), "LOG"); err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"}}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := externaltest.Start(t, int32(queue.MaxPayloadBytes))
			nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token), nats.MaxReconnects(-1),
				nats.ReconnectWait(20*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(nc.Close)
			js, err := jsapi.Account().Client(nc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "LOG", Subjects: []string{"log.>"}}); err != nil {
				t.Fatal(err)
			}
			_, over := followLog(t.Context(), t, js, jsapi.Follow{From: 1000})
			end(t, srv, nc, js)
			select {
			case err := <-over:
				if !errors.Is(err, jsapi.ErrConsumerLost) {
					t.Errorf("the follower ended with %v, want its consumer lost", err)
				}
			case <-time.After(time.Minute): //fixedwait:liveness
				t.Error("the follower waits for a consumer that is gone")
			}
		})
	}
}

// A SERVER THAT MAKES AN ORDINARY CONSUMER IS FOLLOWED ALL THE SAME, by one that is taken away once it is over.
//
// Mutations: refuse it; leave it to the broker.
func TestAFollowerOfAServerThatReadsAnotherCopyTakesItsConsumerAway(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	removals := jsapitest.Hold(t, srv, jsapitest.ConsumerDelete("LOG"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	type made struct {
		on  *jsapi.Following
		err error
	}
	answered := make(chan made, 1)
	go func() {
		on, err := leader.Follow(ctx, jsprovision.Clustered(false).Timing(), jsapi.Follow{From: 1})
		answered <- made{on, err}
	}()
	asked, err := creates.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var create struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(asked.Request(), &create); err != nil || create.Config["direct"] != true {
		t.Fatalf("the follower asked for %s (%v), want a direct consumer", asked.Request(), err)
	}
	delete(create.Config, "direct")
	if err := reply(js.Conn(), asked, server.JSApiConsumerCreateResponse{
		ConsumerInfo: &server.ConsumerInfo{Config: configOf(t, create.Config), NumPending: 1}}); err != nil {
		t.Fatal(err)
	}
	got := <-answered
	if got.err != nil || got.on.Pending != 1 {
		t.Fatalf("the follower = %+v, %v", got.on, got.err)
	}
	got.on.Stop()
	if err := removals.GivenUp(ctx, asked); err != nil {
		t.Errorf("the consumer the server made was left to it: %v", err)
	}
}

// A FOLLOWER THAT IS STOPPED LEAVES NOTHING BEHIND, on its connection at once and on the leader once that has seen
// nobody listen for a while.
//
// Mutation: do not unsubscribe.
func TestAStoppedFollowerLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	left := func() []*server.ConsumerInfo {
		detail, err := srv.JszAccount(&server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Streams: true,
			Consumer: true, DirectConsumer: true, Config: true})
		if err != nil || len(detail.Streams) != 1 {
			t.Fatalf("the broker's own count: %+v, %v", detail, err)
		}
		return slices.Concat(detail.Streams[0].Consumer, detail.Streams[0].DirectConsumer)
	}
	ctx, stop := context.WithCancel(t.Context())
	_, over := followLog(ctx, t, js, jsapi.Follow{From: 1000})
	if len(left()) != 1 {
		t.Fatalf("premise: the broker counts the consumers %v", left())
	}
	stop()
	if err := <-over; !errors.Is(err, context.Canceled) || errors.Is(err, jsapi.ErrConsumerLost) {
		t.Errorf("the follower that was stopped = %v", err)
	}
	stalled := time.After(time.Minute) //fixedwait:liveness
	for len(left()) > 0 {
		select {
		case <-stalled:
			t.Fatalf("the consumers %v of a follower that is over are still on the leader", left())
		case <-time.After(50 * time.Millisecond): //fixedwait:liveness
		}
	}
}
