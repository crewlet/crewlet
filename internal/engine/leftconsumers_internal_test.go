package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// leftOn is a broker that outlives the processes of the node "left-node", a client on it, and a
// stream there holding what several of them made for themselves alone.
func leftOn(t *testing.T) (config.Bootstrap, natsjs.JetStream, map[string]string) {
	t.Helper()
	b := testBootstrap(t)
	b.Node.ID = "left-node"
	b.Stream.Type = config.StreamNATS
	b.Stream.URL = externaltest.Start(t, queue.MaxPayloadBytes).URL()
	b.Stream.Token = externaltest.Token
	nc, err := nats.Connect(b.Stream.URL, nats.Token(b.Stream.Token))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(t.Context(), natsjs.StreamConfig{
		Name: leftStream, Subjects: []string{"left.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	of := map[string]string{
		"earlier": jsapi.Account().For("left-node", "earlier").OwnConsumer("feed", "id"),
		"holder":  jsapi.Account().For("left-node", "holder").OwnConsumer("feed", "id"),
		"peer":    jsapi.Account().For("peer-node", "earlier").OwnConsumer("feed", "id"),
	}
	for _, name := range of {
		// LEFT ALONE FOR AN HOUR, so that whatever goes was removed and not reaped.
		if _, err := js.CreateConsumer(t.Context(), leftStream, natsjs.ConsumerConfig{
			Name: name, InactiveThreshold: time.Hour}); err != nil {
			t.Fatalf("create the consumer %s: %v", name, err)
		}
	}
	return b, js, of
}

const leftStream = "LEFT"

// awaitLeft waits until the consumers of [leftStream] are those called want.
func awaitLeft(t *testing.T, js natsjs.JetStream, want ...string) {
	t.Helper()
	meta, err := jsapi.NewMeta(js)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		var got []string
		err := meta.ConsumerNames(ctx, leftStream, func(name string) error {
			got = append(got, name)
			return nil
		})
		if slices.Equal(got, want) {
			return
		}
		if err != nil {
			t.Fatalf("the stream still holds the consumers %q, want %q: %v", got, want, err)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// A NODE'S START HAS THE BROKER REMOVE WHAT AN EARLIER PROCESS OF IT LEFT THERE, and never what the
// process holding its presence reads through: a second server given the node's id would deafen the
// one at work each time it starts. Nor another node's.
//
// Mutation: open the backends without the look, and the earlier one's stays; spare nobody, and the
// holder's goes; read another resource's holder, and it goes too.
func TestAStartClearsWhatTheNodesEarlierProcessesLeft(t *testing.T) {
	t.Parallel()
	b, js, of := leftOn(t)
	_, leases := leaseNodeOf(t, b)
	if lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource("left-node"), coord.AcquireOptions{
		Owner: "holder", TTL: leases.TTL(), Protocol: coord.ProtocolVersion}); err != nil || lease == nil {
		t.Fatalf("claim the node's presence: %v, %v", lease, err)
	}
	awaitLeft(t, js, of["earlier"], of["holder"], of["peer"])

	leaseNodeOf(t, b, queue.WithProcess("next"))
	awaitLeft(t, js, of["holder"], of["peer"])
}

// A BUCKET'S WATCH SAYS WHOSE IT IS THROUGH THE CLIENT THE ENGINE HANDS ITS STORES, whose writes prove
// the node's links: a wrapper that kept the process to itself would have each watch of a killed node
// stay, with nothing to say so. So the node's next process finds it.
//
// Mutation: a proving client that doesn't say which API it speaks.
func TestABucketsWatchIsClearedByTheNodesNextProcess(t *testing.T) {
	t.Parallel()
	b, js, _ := leftOn(t)
	_, leases := leaseNodeOf(t, b, queue.WithProcess("killed"))
	if _, err := leases.WatchLive(t.Context(), coord.ClassSeat); err != nil {
		t.Fatalf("watch the leases: %v", err)
	}
	meta, err := jsapi.NewMeta(js)
	if err != nil {
		t.Fatal(err)
	}
	held := func() (names []string) {
		t.Helper()
		if err := meta.ConsumerNames(t.Context(), "KV_crewlet_leases", func(name string) error {
			names = append(names, name)
			return nil
		}); err != nil {
			t.Fatalf("list the bucket's consumers: %v", err)
		}
		return names
	}
	left := held()
	if len(left) == 0 {
		t.Fatal("premise: the watch made no consumer")
	}
	for _, name := range left {
		if of := jsapi.Account().For("left-node", "killed").OwnConsumer("bucket", ""); !strings.HasPrefix(name, of) {
			t.Errorf("the watch's consumer is called %q, want %q and its ask's id", name, of)
		}
	}

	next, err := jsapi.Account().For("left-node", "next").Client(js.Conn())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jsapi.ClearLeft(t.Context(), next, "holder"); err != nil {
		t.Fatalf("clear what the killed process left: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for slices.ContainsFunc(held(), func(name string) bool { return slices.Contains(left, name) }) {
		if ctx.Err() != nil {
			t.Fatalf("the node's next process left some of %q", left)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// unread is a lease store that never says who holds a resource.
type unread struct {
	coord.Backend
	get func(context.Context) error
}

func (u unread) Get(ctx context.Context, _ string) (*coord.Lease, error) { return nil, u.get(ctx) }

// NOTHING IS REMOVED BY A START THAT CANNOT READ WHO THE NODE IS: "nobody" and "not read" are two
// answers, and the process at work may be the one that made it.
//
// Mutation: take an unread presence for a free one, and the holder's goes.
func TestAStartThatCannotReadItsNodesPresenceClearsNothing(t *testing.T) {
	t.Parallel()
	b, js, of := leftOn(t)
	next, err := jsapi.Account().For("left-node", "next").Client(js.Conn())
	if err != nil {
		t.Fatal(err)
	}
	clearLeftConsumers(t.Context(), unread{get: func(context.Context) error { return errors.New("no answer") }},
		next, b.Node.ID)
	// THE NEXT LOOK FINDS IT ALL, on the same connection, whose requests the broker takes in order: a
	// removal the first one asked for would be done.
	if removed, err := jsapi.ClearLeft(t.Context(), next, "holder"); err != nil || removed != 1 {
		t.Fatalf("the look itself removed %d, %v; want the earlier process's", removed, err)
	}
	awaitLeft(t, js, of["holder"], of["peer"])
}

// A BROKER THAT SAYS NOTHING HOLDS A START UP FOR THE LOOK'S BOUND, no longer: what is left there is
// no reason not to start, and the steps after it wait within bounds of their own.
//
// Mutation: look under the start's own context, and it never comes back.
func TestALookNobodyAnswersEndsAtItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		clearLeftConsumers(t.Context(), unread{get: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}, nil, "left-node")
		if took := time.Since(began); took != leftConsumersBound {
			t.Errorf("a start waited %s for a look nobody answered, want %s", took, leftConsumersBound)
		}
	})
}
