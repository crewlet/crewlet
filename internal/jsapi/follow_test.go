package jsapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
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

// A FOLLOWER IS HANDED ALL THAT THE STREAM HOLDS, however much: the leader sends some two megabytes and then no
// more until whoever reads has said that it has them.
//
// Mutation: leave what the leader asks for that unanswered.
func TestAFollowerIsHandedMoreThanIsSentUnasked(t *testing.T) {
	t.Parallel()
	_, js := leaderServerFor(t)
	const count = 16
	for range count {
		if _, err := js.Publish(t.Context(), "log.large", make([]byte, 512<<10)); err != nil {
			t.Fatal(err)
		}
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	on, err := leader.Follow(t.Context(), jsprovision.Clustered(false).Timing(), jsapi.Follow{Filters: []string{"log.large"}, From: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, enough := context.WithTimeout(t.Context(), time.Minute)
	defer enough()
	read := 0
	if err := on.Each(ctx, func(jsapi.Delivery) {
		if read++; read == count {
			enough()
		}
	}); read != count {
		t.Errorf("the follower was handed %d messages of %d, and then %v", read, count, err)
	}
	on.Stop()
}

// A CONSUMER THAT WAS MADE BESIDE THE ONE THAT IS READ IS GIVEN UP: one is asked for again where nobody answered in
// time, and then both may be answered at once.
//
// Mutation: in [jsapi.Leader.Follow] stop none that is dropped.
func TestAFollowerGivesUpTheConsumerItDoesNotRead(t *testing.T) {
	t.Parallel()
	srv, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate("LOG"))
	timing := jsprovision.Clustered(true).Timing()
	timing.OwnTerm, timing.ReAsk = 20*time.Millisecond, 5*time.Millisecond
	// OFTEN, since the scheduler says whether the other answer is taken up before the asking is over.
	for round := range 24 {
		filter := fmt.Sprintf("log.%d", round)
		before := js.Conn().NumSubscriptions()
		made := make(chan *jsapi.Following, 1)
		go func() {
			on, err := leader.Follow(t.Context(), timing, jsapi.Follow{Filters: []string{filter}, From: 1})
			if err != nil {
				t.Errorf("round %d: %v", round, err)
			}
			made <- on
		}()
		var asked []*jsapitest.Read
		for len(asked) < 2 {
			one, err := creates.Next(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(one.Request(), []byte(`"`+filter+`"`)) { // Not one more of the round before.
				asked = append(asked, one)
			}
		}
		for _, one := range asked {
			if err := reply(js.Conn(), one, server.JSApiConsumerCreateResponse{
				ConsumerInfo: &server.ConsumerInfo{Config: &server.ConsumerConfig{Direct: true}}}); err != nil {
				t.Fatal(err)
			}
		}
		on := <-made
		if on == nil {
			return
		}
		if now := js.Conn().NumSubscriptions(); now != before+1 {
			t.Fatalf("round %d: %d inboxes are open for the one consumer that is read", round, now-before)
		}
		on.Stop()
	}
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
// nobody listen for a while: its own five seconds, in which a client whose connection broke is back.
//
// Mutations: do not unsubscribe; have the leader keep it for as long as a pass alone.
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
	if there := left(); len(there) != 1 {
		t.Fatalf("premise: the broker counts the consumers %v", there)
	} else if kept := there[0].Config.InactiveThreshold; kept != server.JsDeleteWaitTimeDefault {
		t.Errorf("the leader keeps it for %v while nobody listens, want %v", kept, server.JsDeleteWaitTimeDefault)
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

// WHO LEADS IS ASKED BEFORE THE CONSUMER IS, since the lead may move between the two: the consumer reads the copy of
// a member that leads no more then, and is given up by an answer from before it and never by one from after it.
//
// Mutation: in [jsapi.Leader.Follow] ask once the consumer is made.
func TestWhoLeadsIsAskedBeforeAFollowersConsumer(t *testing.T) {
	t.Parallel()
	ns, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 2)
	for what, subject := range map[string]string{"who leads": jsapitest.StreamInfo("LOG"), "a consumer": jsapitest.ConsumerCreate("LOG")} {
		held := jsapitest.Hold(t, ns, subject)
		go func() {
			if question, err := held.Next(t.Context()); err == nil {
				asked <- what
				_ = question.Pass()
			}
		}()
	}
	on, err := leader.Follow(t.Context(), jsprovision.Clustered(false).Timing(), jsapi.Follow{})
	if err != nil {
		t.Fatal(err)
	}
	on.Stop()
	if first := <-asked; first != "who leads" {
		t.Errorf("it asked for %s first", first)
	}
}

// A LOOK ASKS ONCE WHO LEADS, however long the answer takes: behind a message of megabytes on a slow link none
// comes, and the answers to questions asked meanwhile would all cross after it. By the time this look is judged, an
// ordinary reader has asked five times for the info of a stream beside it.
//
// Mutation: in [jsapi.Leader.Follow] look by the timing it was given.
func TestALookAsksOnceWhoLeads(t *testing.T) {
	t.Parallel()
	ns, js := leaderServerFor(t)
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "BESIDE", Subjects: []string{"beside.>"}}); err != nil {
		t.Fatal(err)
	}
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	timing := jsprovision.Clustered(false).Timing()
	timing.ReadTerm, timing.ReAsk = 20*time.Millisecond, 10*time.Millisecond
	on, err := leader.Follow(t.Context(), timing, jsapi.Follow{})
	if err != nil {
		t.Fatal(err)
	}
	defer on.Stop()
	looks, beside := jsapitest.Hold(t, ns, jsapitest.StreamInfo("LOG")), jsapitest.Hold(t, ns, jsapitest.StreamInfo("BESIDE"))
	ctx, enough := context.WithCancel(t.Context())
	var asking sync.WaitGroup
	defer asking.Wait()
	defer enough()
	asking.Go(func() { _, _ = on.Leads(ctx) })
	if _, err := looks.Next(ctx); err != nil {
		t.Fatal(err)
	}
	asking.Go(func() { _, _ = jsapi.LookupStreamWith(ctx, timing, js, "BESIDE") })
	for range 5 {
		if _, err := beside.Next(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if asked := looks.Count(); asked != 1 {
		t.Errorf("one look asked %d times who leads", asked)
	}
}

// THE LEADER'S WORD COMES WITH FEW BEATS. All watches of a node ask for one while a large message crosses a slow
// link to it, and what their consumers say meanwhile crosses after that. Where the stream is empty the beat is the
// word, and is there before it is waited for in vain.
//
// Mutations: leave out its beat; make it as long as the first patience.
func TestTheLeadersWordComesWithFewBeats(t *testing.T) {
	t.Parallel()
	ns, js := leaderServerFor(t)
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), "LOG")
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate("LOG"))
	spoken := make(chan error, 1)
	go func() { spoken <- leader.Spoken(t.Context()) }()
	create, err := creates.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var asked server.CreateConsumerRequest
	if err := json.Unmarshal(create.Request(), &asked); err != nil {
		t.Fatal(err)
	}
	if beat := asked.Config.Heartbeat; beat < 2*time.Second {
		t.Errorf("its consumer beats every %v", beat)
	}
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	ctx, enough := context.WithCancel(t.Context())
	defer enough()
	another := make(chan struct{})
	go func() {
		if more, err := creates.Next(ctx); err == nil {
			close(another)
			_ = more.Pass()
		}
	}()
	if err := <-spoken; err != nil {
		t.Fatal(err)
	}
	select {
	case <-another:
		t.Error("the word of an empty stream was waited for in vain, and another asked for")
	default:
	}
}
