package kv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
)

// memberClient is a client of member i's own server, as the engine beside it has.
func memberClient(t *testing.T, c *jetstreamtest.Cluster, i int) jetstream.JetStream {
	t.Helper()
	nc, err := c.Servers[i].Conn()
	if err != nil {
		t.Fatalf("member %d: connect: %v", i, err)
	}
	t.Cleanup(nc.Close)
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("member %d: client: %v", i, err)
	}
	return client
}

// leading is the member that leads kv's stream.
func leading(t *testing.T, c *jetstreamtest.Cluster, kv jetstream.KeyValue) int {
	t.Helper()
	led := -1
	pollUntil(t, "a leader of "+bucketStream(kv), func() bool {
		led = slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(bucketStream(kv)) })
		return led >= 0
	})
	return led
}

func threeCopies(cfg *FleetConfig) { cfg.Replicas, cfg.Clustered = 3, true }

// pausing writes a pause that n tells from every other.
func pausing(t *testing.T, f *FleetStore, n int) {
	t.Helper()
	takes(t, "pause a seat", func() error {
		_, _, err := f.CreateSeatPause(t.Context(), coord.SeatPause{Seat: uuid.NewSHA1(uuid.Nil, fmt.Appendf(nil, "seat-%d", n)),
			By: "omar-ali", ByKind: iam.ActorHuman, Reason: fmt.Sprint(n), At: time.Now().UTC()})
		return err
	})
}

func pausedAs(n int) func(coord.SeatPauseUpdate) bool {
	return func(u coord.SeatPauseUpdate) bool { return u.Pause != nil && u.Pause.Reason == fmt.Sprint(n) }
}

// WHO WATCHES GOES ON WHERE THE COPY IT READS IS WRITTEN NO MORE. The member that led made every consumer of the
// bucket; a write to its files failed, so it let go of the lead and the others go on without it, while it reads on
// and its consumers beat. What is written then is heard on every node, by the watch that was open, and every node
// can claim a seat.
//
// Mutation: in jsapi let a follower keep the consumer of a member that leads no more.
func TestWhoWatchesGoesOnPastACopyThatIsWrittenNoMore(t *testing.T) {
	c := jetstreamtest.StartCluster(t, 3, js.Config{SyncAlways: true})
	var fleets [3]*FleetStore
	var stores [3]*Store
	var pauses [3]*follower[coord.SeatPauseUpdate]
	claims := func(i int, seat string) error {
		lease, _, err := stores[i].TryAcquire(t.Context(), coord.ClassSeat.Resource(fmt.Sprintf("%s-%d", seat, i)),
			coord.AcquireOptions{Owner: fmt.Sprintf("node-%d/1", i), TTL: coordtest.LongTTL, Protocol: newerProtocol})
		if err == nil && lease == nil {
			err = coord.ErrUnavailable
		}
		return err
	}
	for i := range fleets {
		client := memberClient(t, c, i)
		fleets[i] = openFleetOf(t, client, "former", threeCopies)
		var err error
		if stores[i], err = Open(t.Context(), client, client, Config{TTL: coordtest.LongTTL, BucketPrefix: "former", Reach: InProcess,
			Replicas: 3, Clustered: true}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stores[i].Close)
		pauses[i] = follow(t, fleets[i].WatchSeatPauses)
		takes(t, "a first claim", func() error { return claims(i, "first") })
	}
	for _, bucket := range []jetstream.KeyValue{fleets[0].positions, stores[0].leases.kv} {
		standStill(t, c, leading(t, c, bucket), bucketStream(bucket), bucketSubjects(bucket)+"filler")
	}
	stopped := time.Now()
	pausing(t, fleets[(leading(t, c, fleets[0].positions)+1)%3], 1)
	for i := range fleets {
		takes(t, "a claim", func() error { return claims(i, "second") })
		t.Logf("node %d claimed %v after", i, time.Since(stopped)) //fixedwait:measure logged for the run's report
	}
	for i := range fleets {
		pauses[i].hears(t, "the pause", pausedAs(1))
		if n := pauses[i].opened.Load(); n != 1 {
			t.Errorf("node %d opened its watch %d times", i, n)
		}
		t.Logf("node %d heard %v after", i, time.Since(stopped)) //fixedwait:measure logged for the run's report
	}
}

// A NODE HEARS WHAT A MAJORITY STORES THAT WAS PUT BACK FROM AN OLDER COPY, though its own member ran on with all
// that it had: that one led and made the node's consumers, leads no more once it is back with the others, and keeps
// its longer copy, which takes none of theirs until they have written past it.
//
// Mutation: in jsapi let a follower keep the consumer of a member that leads no more.
func TestANodeHearsWhatAMajorityPutBackOlderStores(t *testing.T) {
	c := jetstreamtest.StartPartitionableCluster(t, 3, js.Config{SyncAlways: true})
	first := openFleetOf(t, memberClient(t, c, 0), "older", threeCopies)
	pausing(t, first, 0)
	storedEverywhere(t, c, bucketStream(first.positions), 1)
	copies := t.TempDir()
	copyOf := func(i int) string { return filepath.Join(copies, fmt.Sprint(i)) }
	for i := range c.Servers {
		c.StopMember(i)
		if err := copyTree(copyOf(i), c.Configs[i].StoreDir); err != nil {
			t.Fatal(err)
		}
		c.RestartMember(t, i)
	}

	led := leading(t, c, first.positions)
	mine := openFleetOf(t, memberClient(t, c, led), "older", threeCopies)
	var held pausesBook
	pauses := follow(t, held.of(mine.WatchSeatPauses))
	const lost = 8
	for n := range lost {
		pausing(t, mine, 1+n)
	}
	pauses.hears(t, "the last pause before", pausedAs(lost))

	c.Partition(t, led)
	others := []int{(led + 1) % 3, (led + 2) % 3}
	for _, i := range others {
		c.StopMember(i)
	}
	for _, i := range others {
		if err := errors.Join(os.RemoveAll(c.Configs[i].StoreDir), copyTree(c.Configs[i].StoreDir, copyOf(i))); err != nil {
			t.Fatal(err)
		}
		// Not [jetstreamtest.Cluster.RestartMember], which waits for all three to be there.
		srv, err := js.StartServer(t.Context(), c.Configs[i])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Shutdown)
		c.Servers[i] = srv
	}
	theirs := openFleetOf(t, memberClient(t, c, others[0]), "older", threeCopies)
	pausing(t, theirs, 1+lost)
	c.Heal(t, led)
	pauses.hears(t, "the pause that the others stored", pausedAs(1+lost))
	held.is(t, theirs)
}
