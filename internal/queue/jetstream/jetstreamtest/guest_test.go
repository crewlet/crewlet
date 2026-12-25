package jetstreamtest

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// THE GUESTS OF THREE MEMBERS LEAVE THE OTHER TWO OF FIVE A MINORITY. nats-server lowers the
// metadata group of a member that starts cold to the servers it knows to run JetStream, once it
// knows of as many as the group has. Two that counted three such guests made themselves a group
// of two and elected a leader, and what the other three had written meanwhile was gone.
//
// THE TWO SAY WHEN IT IS OVER: a member answers that nobody leads once it has run for ten
// seconds without a leader, and it looks for this in each.
//
// Mutation: give a guest no domain, and two of five answer for the fleet.
func TestGuestsLowerNoQuorum(t *testing.T) {
	c := StartCluster(t, 5, js.Config{SyncAlways: true})
	for _, srv := range c.Servers {
		// A member stopped as its fleet forms may have been told of four.
		awaitGroup(t, srv, func(g js.MetaGroup) bool { return len(g.Peers) == 5 && g.Leader != "" })
	}
	c.StopMember(0)
	c.StopMember(1)
	_, api := memberAPI(t, c, 2)
	eventually(t, time.Minute, "the other three to make a stream", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		_, err := api.CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: "LATE", Subjects: []string{"late"}, Replicas: 3})
		if err == nil {
			_, err = api.Publish(ctx, "late", []byte("written by three of five"))
		}
		return err == nil
	})
	for i := 2; i < 5; i++ {
		c.StopMember(i)
	}
	c.restartServer(t, 0)
	c.restartServer(t, 1)

	within, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var guests sync.WaitGroup
	said := make([]error, 5)
	for i := 2; i < 5; i++ {
		guests.Go(func() {
			for within.Err() == nil && !jsprovision.Leaderless(said[i]) {
				ctx, cancel := context.WithTimeout(within, 5*time.Second)
				guest, err := js.OpenGuest(ctx, c.Configs[i])
				cancel()
				if said[i] = err; err == nil {
					guest.Close()
					return
				}
			}
		})
	}
	guests.Wait()
	for i, err := range said[2:] {
		if !jsprovision.Leaderless(err) {
			t.Errorf("the guest of member %d heard %v from two of five, want that nobody leads", i+2, err)
		}
	}
	for i := range 2 {
		if g, err := c.Servers[i].MetaGroup(); err != nil || len(g.Peers) != 5 || g.Leader != "" {
			t.Fatalf("member %d counts %+v (%v), want a group of five without a leader", i, g, err)
		}
	}

	for i := 2; i < 5; i++ {
		c.restartServer(t, i)
	}
	if err := c.awaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := range c.Servers {
		_, api := memberAPI(t, c, i)
		s, err := api.Stream(t.Context(), "LATE")
		if err != nil {
			t.Fatalf("what three of five wrote, asked for on member %d: %v", i, err)
		}
		if got := s.CachedInfo().State.Msgs; got == 0 {
			t.Errorf("the stream that three of five made holds %d messages by member %d", got, i)
		}
	}
}

// A NODE WHOSE ENGINE CAN'T RUN STILL REACHES WHAT THE FLEET SHARES, as a guest over whichever
// way it has: it reads and writes the fleet's records, no member counts it, and it takes
// nothing the node's next start needs. So that start finds its store and its place free while
// the guest is still there.
//
// Mutation: open the node's own member in place of a guest, or count the guest as a peer.
func TestANodeWhoseEngineIsDownReachesTheFleetAsAGuest(t *testing.T) {
	c := startCluster(t, 3, js.Config{SyncAlways: true}, true)
	_, api := memberAPI(t, c, 0)
	records, err := api.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "records", Replicas: 3})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = records.PutString(t.Context(), "who", "nobody"); err != nil {
		t.Fatal(err)
	}
	const down = 2
	c.StopMember(down)
	names := []string{c.Configs[0].ServerName, c.Configs[1].ServerName}

	var guests []*js.Coordination
	for way, cfg := range waysIn(c, down) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		guest, err := js.OpenGuest(ctx, cfg)
		if err != nil {
			t.Fatalf("%s guest: %v", way, err)
		}
		t.Cleanup(guest.Close)
		guests = append(guests, guest)
		// As the product looks one up: only a stream's leader answers, and for a moment there is
		// none where the member that was stopped was it.
		seen, err := jsprovision.LookupBucket(ctx, guest.JetStream(), "records")
		if err != nil {
			t.Fatalf("%s guest finds no records: %v", way, err)
		}
		if _, err = seen.PutString(ctx, "who", way); err != nil {
			t.Fatalf("%s guest writes no record: %v", way, err)
		}
		if got, err := records.Get(ctx, "who"); err != nil || string(got.Value()) != way {
			t.Errorf("member 0 reads %v (%v), want what %s guest wrote", got, err, way)
		}
	}
	for i := range down {
		if peers := c.Servers[i].RoutePeers(); !slices.Equal(peers, names[1-i:2-i]) {
			t.Errorf("member %d counts %v as its peers beside the guests, want %v", i, peers, names[1-i:2-i])
		}
	}
	c.restartServer(t, down)
	if err := c.awaitReady(t.Context()); err != nil {
		t.Fatalf("the member starts beside its own guest: %v", err)
	}
	for _, guest := range guests {
		guest.Close()
	}
	_, api = memberAPI(t, c, down)
	back, err := jsprovision.LookupBucket(t.Context(), api, "records")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = back.PutString(t.Context(), "who", "all three"); err != nil {
		t.Errorf("the member that is back writes no record: %v", err)
	}
}

// waysIn is how the guest of a member that is down reaches the others, and a leaf's.
func waysIn(c *Cluster, down int) map[string]js.Config {
	return map[string]js.Config{
		"a member's": c.Configs[down],
		"a leaf's": {ServerName: "leaf", LeafURLs: slices.Delete(c.LeafURLs(), down, down+1), Replicas: 3,
			FleetAuth: fleetAuth()},
	}
}

// WHAT A GUEST ANSWERS AS IT GOES ARRIVES. Told to have its node's engine started, what stands in
// for that one says that it does, and ends with the server its answer goes through.
//
// Mutation: withdraw once that server has what was answered.
func TestWhatAGuestAnswersAsItGoesArrives(t *testing.T) {
	c := startCluster(t, 3, js.Config{SyncAlways: true}, true)
	asker := c.Client(t, 0) // Which makes the fleet's streams, and that takes all three.
	const down = 2
	c.StopMember(down)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for way, cfg := range waysIn(c, down) {
		guest, err := js.OpenGuest(ctx, cfg)
		if err != nil {
			t.Fatalf("%s guest: %v", way, err)
		}
		defer guest.Close()
		const subject, there, last = "crewlet.test.asked", "there?", "last"
		asked, goes := make(chan struct{}), make(chan struct{})
		withdraw, err := guest.Serve(ctx, subject, queue.ConcurrentAnswers, func(_ context.Context, raw []byte) ([]byte, error) {
			if string(raw) == last {
				asked <- struct{}{}
				<-goes
			}
			return bytes.Repeat(raw, 16<<10), nil // Which takes the way to the fleet a moment to carry.
		})
		if err != nil {
			t.Fatalf("%s guest serves nothing: %v", way, err)
		}
		// THE OTHERS HEAR OF IT a moment after it serves (Queue.Serve).
		eventually(t, time.Minute, way+" guest to be heard of", func() bool {
			replies, err := asker.Ask(ctx, subject, []byte(there), 1)
			return err == nil && len(replies) == 1
		})
		var asking sync.WaitGroup
		var lost atomic.Int64
		for range queue.ConcurrentAnswers {
			asking.Go(func() {
				within, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if replies, err := asker.Ask(within, subject, []byte(last), 1); err != nil || len(replies) != 1 {
					lost.Add(1)
				}
			})
		}
		for range queue.ConcurrentAnswers {
			select {
			case <-asked:
			case <-ctx.Done():
				t.Fatalf("%s guest was never asked by them all", way)
			}
		}
		close(goes)
		if err := withdraw(ctx); err != nil {
			t.Errorf("%s guest withdraws: %v", way, err)
		}
		guest.Close()
		if asking.Wait(); lost.Load() > 0 {
			t.Errorf("%d of the %d answers %s guest gave as it went never arrived", lost.Load(),
				queue.ConcurrentAnswers, way)
		}
	}
}

// NOBODY TO VISIT is told apart from nobody that answers: the first is how the node is set up,
// and the second says what to look at. Neither outlasts the caller.
//
// Mutation: say of a node that knows of no other that nobody answered it.
func TestAGuestSaysWhyItReachesNobody(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := js.OpenGuest(ctx, js.Config{ServerName: "alone"}); !errors.Is(err, js.ErrNoFleet) {
		t.Errorf("a node on its own = %v, want that it knows of no other", err)
	}
	closed := routeURL(freePorts(ctx, t, 1)[0])
	_, err := js.OpenGuest(ctx, js.Config{ServerName: "node-b", ClusterName: "gone", ClusterPort: 7,
		ClusterURLs: []string{closed}, FleetAuth: fleetAuth()})
	if err == nil || !strings.Contains(err.Error(), "stream.cluster.peers") {
		t.Errorf("a node whose peers are down = %v, want what to look at", err)
	}
}
