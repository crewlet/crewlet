package kv

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A CERTIFYING READ IS NEVER ANSWERED BY A REPLICA THAT IS BEHIND: a key the
// leader's index named and the pass never delivered is read from the leader or
// the listing fails, never "not found" from a replica's copy.
//
// A member cut off from its peers is the deterministic "behind": the majority
// commits the key and the cut member never receives it. The case first proves
// that premise (the cut member's direct get answers "not found"), then holds the
// certifying read and the one of what follows a pass to FAIL through the cut member,
// both while it believes in the old leader and once it knows it has none, and the key
// index it answers from its own copy while leaderless to be refused. Before the cut
// the certifying read through it IS answered, by the leader over its routes.
func TestACertifyingReadIsNeverAnsweredByAReplicaThatIsBehind(t *testing.T) {
	t.Parallel()
	c := jetstreamtest.StartPartitionableCluster(t, 3, js.Config{})
	ctx := t.Context()

	client := func(i int) jetstream.JetStream {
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
	const bucket = "walk_leader_reads"
	if _, _, err := openBucket(ctx, client(0), true, jetstream.KeyValueConfig{
		Bucket: bucket, Replicas: 3,
	}); err != nil {
		t.Fatalf("open a three-replica bucket: %v", err)
	}

	// Which member leads the bucket's stream, and one that does not.
	leader, behind := -1, -1
	info := streamOf(ctx, t, client(0), "KV_"+bucket)
	for i, cfg := range c.Configs {
		switch {
		case cfg.ServerName == info.Cluster.Leader:
			leader = i
		case behind < 0:
			behind = i
		}
	}
	if leader < 0 || behind < 0 {
		t.Fatalf("the stream's leader is %q, which is none of the members", info.Cluster.Leader)
	}

	onLeader := bindBucket(ctx, t, client(leader), bucket)
	cutClient := client(behind)
	onCut := bindBucket(ctx, t, cutClient, bucket)
	read, err := newLeaderReader(cutClient, onCut)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	certifyOne := func(key string, within time.Duration) (map[string]jetstream.KeyValueEntry, error) {
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		latest := map[string]jetstream.KeyValueEntry{}
		return latest, certify(ctx, read, "the bucket", latest, []string{key})
	}

	// Connected: a read sent through a member that is not the leader is
	// answered, by the leader, with the key.
	if _, err := onLeader.Put(ctx, "before", []byte("1")); err != nil {
		t.Fatalf("put before the cut: %v", err)
	}
	latest, err := certifyOne("before", 10*time.Second)
	if err != nil {
		t.Fatalf("a certifying read through a connected member: %v", err)
	}
	if kve := latest["before"]; kve == nil || string(kve.Value()) != "1" {
		t.Fatalf("a certifying read through a connected member recorded %v, want the key", latest)
	}

	c.Partition(t, behind)
	if _, err := onLeader.Put(ctx, "committed", []byte("2")); err != nil {
		t.Fatalf("the majority's put after the cut: %v", err)
	}

	// THE PREMISE: the cut member's direct get answers from a copy without
	// the key. A member joins the direct-get group only on a timer after it
	// first follows a leader (nats-server jetstream_cluster.go, the direct
	// access monitor); until then the read finds no responder, which is no
	// answer rather than a wrong one, and is waited out.
	premise := time.Now().Add(30 * time.Second)
	for {
		directCtx, cancelDirect := context.WithTimeout(ctx, 3*time.Second)
		_, err := onCut.Get(directCtx, "committed")
		cancelDirect()
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			break
		}
		if time.Now().After(premise) {
			t.Fatalf("the cut member's direct get of a key the quorum committed "+
				"answered %v, want ErrKeyNotFound — without a replica that answers "+
				"from a copy that is behind, this case exercises nothing", err)
		}
		time.Sleep(250 * time.Millisecond)
	}

	assertRefused := func(when string) {
		t.Helper()
		latest, err := certifyOne("committed", 3*time.Second)
		if err == nil {
			t.Fatalf("%s: a certifying read of a key the quorum committed, sent "+
				"through a member that never received it, came back as %v with no "+
				"error — the listing would answer without a key live throughout it",
				when, latest)
		}
		if !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("%s: err = %v, want it to carry coord.ErrUnavailable", when, err)
		}
		// NOR DOES ITS COPY SAY THAT NOTHING FOLLOWS A PASS.
		asked, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		latest = map[string]jetstream.KeyValueEntry{}
		if past, err := read.past(asked, []string{jetstream.AllKeys}, "the bucket", latest, 0); !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("%s: what follows a pass, asked through the cut member = %+v, %v and %v, want it unavailable",
				when, past, latest, err)
		}
	}
	assertRefused("while the cut member's own direct get answers \"not found\"")

	// The key index through the cut member, until it answers from its own
	// copy once it decides its group has no leader (NATS's timing, not this
	// engine's). Every answer before that is a timeout or a refusal.
	deadline := time.Now().Add(90 * time.Second)
	var last error
	for {
		ictx, cancel := context.WithTimeout(ctx, 3*time.Second)
		names, _, err := keysUnder(ictx, cutClient, onCut, jetstream.AllKeys)
		cancel()
		if errors.Is(err, jsapi.ErrLeaderless) {
			// AND A CALLER THAT WAITS ELECTIONS OUT KNOWS IT FOR ONE.
			if !jsprovision.Leaderless(err) {
				t.Errorf("the refusal %v doesn't say that the group has no leader", err)
			}
			break
		}
		if err == nil {
			slices.Sort(names)
			t.Fatalf("the cut member's own index was taken as the leader's: it "+
				"named %v, and the quorum holds [before committed]", names)
		}
		last = err
		if time.Now().After(deadline) {
			t.Fatalf("the cut member never answered its index from its own "+
				"copy within the window (last: %v), so the refusal this case "+
				"is about was never exercised", last)
		}
		time.Sleep(250 * time.Millisecond)
	}
	assertRefused("once the cut member knows its group has no leader")
}

// A TOMBSTONE A REPLICA SERVED IS READ FROM THE LEADER, ON A CLUSTER: the pass
// is an R1 consumer on a random member, so a key deleted and created again
// before the listing began comes back as a MARKER from a member that applied
// the delete and not yet the re-creation, and the listing must still hold the
// key, live throughout it.
//
// The broker cannot place a pass on a chosen member, so that member's answer
// is REPLAYED at the pass boundary: the pass recorded through a follower before
// the re-creation. Everything after is the cluster's own: the leader's index,
// and the certifying read sent through the follower and answered by the leader.
func TestATombstoneAReplicaServedIsReadFromTheLeaderOnACluster(t *testing.T) {
	t.Parallel()
	c := jetstreamtest.StartCluster(t, 3, js.Config{})
	ctx := t.Context()

	client := func(i int) jetstream.JetStream {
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
	const bucket = "walk_replayed_tombstone"
	if _, _, err := openBucket(ctx, client(0), true, jetstream.KeyValueConfig{
		Bucket: bucket, Replicas: 3,
	}); err != nil {
		t.Fatalf("open a three-replica bucket: %v", err)
	}
	info := streamOf(ctx, t, client(0), "KV_"+bucket)
	follower := -1
	for i, cfg := range c.Configs {
		if cfg.ServerName != info.Cluster.Leader {
			follower = i
			break
		}
	}
	if follower < 0 {
		t.Fatalf("every member is the leader %q", info.Cluster.Leader)
	}
	viaFollower := client(follower)
	kv := bindBucket(ctx, t, viaFollower, bucket)

	for _, key := range []string{"kept", "recreated"} {
		if _, err := kv.Put(ctx, key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete(ctx, "recreated"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// The pass's consumer lands on any member, and one that has not applied
	// the delete hands the key over live: every member's copy holds it first.
	storedEverywhere(t, c, "KV_"+bucket, streamOf(ctx, t, client(0), "KV_"+bucket).State.LastSeq)
	behind := recordPass(ctx, t, kv)
	if !markerIn(behind, "recreated") {
		t.Fatal("the recorded pass holds no marker for the re-created key, so " +
			"this case replays nothing a replica that is behind would deliver")
	}
	if _, err := kv.Put(ctx, "recreated", []byte("2")); err != nil {
		t.Fatalf("create again: %v", err)
	}

	read, err := newLeaderReader(viaFollower, kv)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	listed := map[string]string{}
	err = listUnder(ctx, viaFollower, read, replayKV{KeyValue: kv, pass: behind},
		[]string{jetstream.AllKeys}, "the bucket", false, func(kve jetstream.KeyValueEntry) error {
			listed[kve.Key()] = string(kve.Value())
			return nil
		})
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if want := map[string]string{"kept": "1", "recreated": "2"}; !maps.Equal(listed, want) {
		t.Fatalf("listed %v, want %v: the re-created key is live throughout "+
			"the listing, and a replica's tombstone for it is not its answer", listed, want)
	}
}

// A LISTING IS NEVER ANSWERED FROM A COPY THAT STOPPED, through whichever member it is
// asked, the stopped one among them: the broker goes on putting passes on that copy,
// which delivers what held when it stopped. A third of the listings gave a node that was
// gone, or a run that was deleted, for as long as the copy stood.
//
// WHERE THE STOPPED COPY LED, its member refuses for a stream without a leader for good,
// so a listing may fail there, and may not answer with what is old.
//
// Mutation: skip [leaderReader.past], and both cases are red.
func TestAListingIsNeverAnsweredFromACopyThatStopped(t *testing.T) {
	for _, led := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stopped copy led %t", led), func(t *testing.T) {
			c := jetstreamtest.StartCluster(t, 3, js.Config{SyncAlways: true})
			stores := make([]*FleetStore, len(c.Servers))
			for i := range c.Servers {
				nc, err := c.Servers[i].Conn()
				if err != nil {
					t.Fatalf("member %d: connect: %v", i, err)
				}
				t.Cleanup(nc.Close)
				client, err := jsapi.Embedded().Client(nc)
				if err != nil {
					t.Fatalf("member %d: client: %v", i, err)
				}
				stores[i] = openFleetOf(t, client, "stopped", func(cfg *FleetConfig) { cfg.Replicas, cfg.Clustered = 3, true })
			}
			stream := bucketStream(stores[0].budgets)
			stopped := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) == led })
			if stopped < 0 {
				t.Fatalf("premise: no member's copy of %s leads it %t", stream, led)
			}
			writer := stores[(stopped+1)%len(stores)]
			for _, scope := range []string{"rewritten", "deleted", "kept"} {
				putBudget(t.Context(), t, writer.budgets, scope, 1)
			}
			storedEverywhere(t, c, stream, 3)
			standStill(t, c, stopped, stream, bucketSubjects(writer.budgets)+"filler")
			putBudget(t.Context(), t, writer.budgets, "rewritten", 2)
			putBudget(t.Context(), t, writer.budgets, "new", 1)
			if err := writer.budgets.Delete(t.Context(), encodeKey("deleted")); err != nil {
				t.Fatalf("delete: %v", err)
			}
			want := map[string]int{"rewritten": 2, "new": 1, "kept": 1}
			// Not the filler, which is no counter.
			var filters []string
			for _, scope := range []string{"rewritten", "deleted", "kept", "new"} {
				filters = append(filters, encodeKey(scope))
			}

			// ENOUGH THAT ONE LANDS ON THE STOPPED COPY: none of them does once in
			// twenty-five million runs. Fewer where it led, each waiting out refusals.
			each := 14
			if led {
				each = 4
			}
			var listings sync.WaitGroup
			var answered atomic.Int32
			for i, store := range stores {
				listings.Go(func() {
					for range each {
						ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
						latest := map[string]jetstream.KeyValueEntry{}
						err := eachEntryUnderAny(ctx, store.js, store.budgets, filters, "the budgets",
							func(kve jetstream.KeyValueEntry) error { latest[kve.Key()] = kve; return nil })
						cancel()
						got := scopesOf(t, latest)
						switch {
						case err == nil && maps.Equal(got, want):
							answered.Add(1)
						case err == nil:
							t.Errorf("listed through member %d: %v, want %v: member %d's copy stopped before",
								i, got, want, stopped)
							return
						case !led || !errors.Is(err, coord.ErrUnavailable):
							t.Errorf("list through member %d: %v", i, err)
							return
						}
					}
				})
			}
			listings.Wait()
			if answered.Load() == 0 {
				t.Error("no listing was answered, so none was held against the leader")
			}
		})
	}
}

// standStill leaves member with a copy of stream that it no longer writes, as a volume
// that failed once does, by writes to subject until its broker says so. The member goes
// on reading, and answering for, what that copy held.
func standStill(t *testing.T, c *jetstreamtest.Cluster, member int, stream, subject string) {
	t.Helper()
	broker := c.Client(t, member)
	mend := brokertest.Unopenable(t, c.Configs[member].StoreDir, stream)
	defer mend()
	nc, err := c.Servers[(member+1)%len(c.Servers)].Conn()
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	pollUntil(t, fmt.Sprintf("member %d no longer to write its copy of %s", member, stream), func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _ = client.Publish(ctx, subject, make([]byte, 256<<10)) // A new file is due every few MiB.
		return slices.ContainsFunc(broker.StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Stream == stream })
	})
}

// storedEverywhere waits until every member's own copy of stream holds seq,
// so a consumer placed on any of them delivers what the write left.
func storedEverywhere(t *testing.T, c *jetstreamtest.Cluster, stream string, seq uint64) {
	t.Helper()
	for i, member := range c.Servers {
		for {
			stored, err := member.StoredThrough(stream)
			if err != nil {
				t.Fatalf("member %d's copy of %s: %v", i, stream, err)
			}
			if stored >= seq {
				break
			}
			time.Sleep(10 * time.Millisecond) //fixedwait:liveness
		}
	}
}
