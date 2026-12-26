package jsapi_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// ownStream makes stream on js, holding a consumer under each of names.
func ownStream(t *testing.T, js jetstream.JetStream, stream string, names ...string) {
	t.Helper()
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: stream, Subjects: []string{strings.ToLower(stream) + ".>"}}); err != nil {
		t.Fatalf("create the stream %s: %v", stream, err)
	}
	for _, name := range names {
		// LEFT ALONE FOR AN HOUR, or the broker would reap it inside the poll.
		if _, err := js.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{
			Name: name, InactiveThreshold: time.Hour}); err != nil {
			t.Fatalf("create the consumer %s: %v", name, err)
		}
	}
}

// awaitConsumers waits until the consumers of stream are those called want.
func awaitConsumers(t *testing.T, js jetstream.JetStream, stream string, want ...string) {
	t.Helper()
	meta, err := jsapi.NewMeta(js)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	deadline := time.Now().Add(30 * time.Second)
	for {
		var got []string
		if err := meta.ConsumerNames(t.Context(), stream, func(name string) error {
			got = append(got, name)
			return nil
		}); err != nil {
			t.Fatalf("list the consumers of %s: %v", stream, err)
		}
		if slices.Equal(got, want) {
			return
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("%s holds the consumers %q, want %q", stream, got, want)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// A NODE'S NEXT PROCESS HAS THE BROKER REMOVE WHAT ITS EARLIER ONES MADE FOR THEMSELVES, on
// every stream, AND NOTHING ELSE: not its own, not what the process holding the node's presence
// made, not another node's, not one of a client that speaks for no engine, and no mailbox's
// durable, whatever its topic is called.
//
// Mutation: take a name for left by its node alone, and the spared and its own are asked for;
// by its process alone, and another node's are; search it for the node, and a mailbox is; look
// at the first stream only, and the second keeps what was left there.
func TestANodesNextProcessClearsWhatItsEarlierOnesLeft(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-own-test")
	next := jsapi.Account().For("node.1", "next")
	js, err := next.Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	of := func(node, process, kind string) string {
		return jsapi.Account().For(node, process).OwnConsumer(kind, "id")
	}
	stay := []string{
		next.OwnConsumer("feed", "id"),
		of("node.1", "holder", "feed"),
		of("node.10", "earlier", "feed"),
		of("node_1", "earlier", "feed"),
		jsapi.Account().OwnConsumer("feed", "id"),
		"agent-a__crewlet_" + strings.TrimPrefix(of("node.1", "earlier", "feed"), "feed_") + "__0123456789ab",
	}
	left := []string{
		of("node.1", "earlier", "feed"),
		of("node.1", "before", "watch"),
		jsapi.OrderedConsumer(of("node.1", "earlier", "newest")),
	}
	for _, stream := range []string{"A", "B"} {
		ownStream(t, js, stream, slices.Concat(stay, left)...)
	}
	asked, err := jsapi.ClearLeft(t.Context(), js, "holder")
	if err != nil || asked != 2*len(left) {
		t.Errorf("ClearLeft asked for %d removals, %v; want the %d left on two streams", asked, err, len(left))
	}
	for _, stream := range []string{"A", "B"} {
		awaitConsumers(t, js, stream, stay...)
	}
}

// A CLIENT THAT SPEAKS FOR NO ENGINE PROCESS HAS NOTHING TO CLEAR, whatever a consumer is called:
// with no process to tell apart, a mailbox's durable reads as somebody's.
//
// Mutation: look all the same, and the durable goes.
func TestAClientOfNoEngineProcessClearsNothing(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-own-test")
	names := []string{jsapi.Account().For("n1", "earlier").OwnConsumer("feed", "id"),
		"agent-a__crewlet_b__0123456789ab"}
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	ownStream(t, js, "A", names...)
	for who, api := range map[string]jsapi.API{
		"nobody":              jsapi.Account(),
		"a node, no process":  jsapi.Account().For("n1", ""),
		"a process, no node":  jsapi.Account().For("", "next"),
		"an engine, then not": jsapi.Account().For("n1", "next").For("", ""),
	} {
		js, err := api.Client(nc)
		if err != nil {
			t.Fatal(err)
		}
		if asked, err := jsapi.ClearLeft(t.Context(), js, ""); asked != 0 || err != nil {
			t.Errorf("a client of %s asked for %d removals, %v; want none", who, asked, err)
		}
	}
	awaitConsumers(t, js, "A", names...)
}

// ONE STREAM'S LISTING THAT FAILS COSTS THAT STREAM ALONE, and the start is told; one of a stream
// deleted since the streams were listed is no failure.
//
// Mutation: stop at the first failure, and the other streams keep what was left; take a stream
// that is gone for one, and a start says it could not look.
func TestAListingThatFailsCostsItsStreamAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refusal *server.ApiError
		fails   bool
	}{
		"refused": {server.NewJSInsufficientResourcesError(), true},
		"gone":    {server.NewJSStreamNotFoundError(), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, nc := testBroker(t, "jsapi-own-test")
			js, err := jsapi.Account().For("n1", "next").Client(nc)
			if err != nil {
				t.Fatal(err)
			}
			left := jsapi.Account().For("n1", "earlier").OwnConsumer("feed", "id")
			for _, stream := range []string{"A", "B", "C"} {
				ownStream(t, js, stream, left)
			}
			held := jsapitest.Hold(t, srv, jsapitest.ConsumerNames("B"))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			type cleared struct {
				asked int
				err   error
			}
			done := make(chan cleared, 1)
			go func() {
				asked, err := jsapi.ClearLeft(ctx, js, "")
				done <- cleared{asked, err}
			}()
			read, err := held.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := read.Refuse(tc.refusal); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.asked != 2 || (got.err != nil) != tc.fails {
				t.Errorf("ClearLeft asked for %d removals, %v; want the other two streams', and an error: %v",
					got.asked, got.err, tc.fails)
			}
			for _, stream := range []string{"A", "C"} {
				awaitConsumers(t, js, stream)
			}
		})
	}
}

// ANY NODE'S OWN CONSUMER HAS A NAME THE BROKER TAKES, whatever the node is called and however
// long: a node's id holds dots, which a consumer's name may not.
//
// Mutation: put the id itself into the name, and the broker refuses it.
func TestAnyNodesOwnConsumerHasANameTheBrokerTakes(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-own-test")
	for _, node := range []string{"n1", "crewlet-0.crewlet.example.com", "a node/ü>*\\", strings.Repeat("n", 253)} {
		api := jsapi.Account().For(node, "process/1.2")
		js, err := api.Client(nc)
		if err != nil {
			t.Fatal(err)
		}
		name := api.OwnConsumer("watch", "id")
		if _, err := js.Stream(t.Context(), "A"); err != nil {
			ownStream(t, js, "A")
		}
		if _, err := js.CreateConsumer(t.Context(), "A", jetstream.ConsumerConfig{Name: name}); err != nil {
			t.Errorf("node %q: the broker takes no consumer called %q: %v", node, name, err)
		}
	}
}

// A CLIENT SAYS WHOM IT SPEAKS FOR, so whoever makes a consumer through one it was handed names it
// for its process, with nothing passed on beside it.
//
// Mutation: answer the API a client was built on without its process, and what a watch makes is
// nobody's.
func TestAClientSaysWhomItSpeaksFor(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-own-test")
	for _, api := range []jsapi.API{
		jsapi.Embedded(), jsapi.Embedded().For("n1", "p1"), jsapi.Account(), jsapi.Account().For("n1", "p2"),
	} {
		js, err := api.Client(nc)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := jsapi.Of(js); err != nil || got != api {
			t.Errorf("a client of %v says it is of %v, %v", api, got, err)
		}
	}
}

// AN ORDERED CONSUMER'S NAME IS KNOWN TO A MAKER NOBODY ANSWERED, which has to give it up by it:
// the client's own rule, held to the client.
//
// Mutation: leave the number off, and the name is another consumer's.
func TestAnOrderedConsumersNameIsKnownBeforeItIsMade(t *testing.T) {
	t.Parallel()
	_, nc := testBroker(t, "jsapi-own-test")
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	ownStream(t, js, "A")
	cons, err := js.OrderedConsumer(t.Context(), "A", jetstream.OrderedConsumerConfig{NamePrefix: "newest_id"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cons.CachedInfo().Name, jsapi.OrderedConsumer("newest_id"); got != want {
		t.Errorf("the client calls it %q, want %q", got, want)
	}
}
