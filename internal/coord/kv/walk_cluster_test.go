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
// certifying read to FAIL through the cut member and a pass to be LOST, both while it
// believes in the old leader and once it knows it has none, and the key index it
// answers from its own copy while leaderless to be refused. Before the cut the same
// read and pass through it ARE answered, by the leader over its routes.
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
	onCut := settled(cutClient, bindBucket(ctx, t, cutClient, bucket), InProcess, true, wholeValues)
	read, err := newLeaderReader(cutClient, onCut)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	certifyOne := func(key string, within time.Duration) (map[string]jetstream.KeyValueEntry, error) {
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		latest := map[string]jetstream.KeyValueEntry{}
		_, err := certify(ctx, read, "the bucket", latest, []string{key}, 0)
		return latest, err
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
	if passed, err := onCut.(settledBucket).passUnder(ctx, []string{jetstream.AllKeys}, false, 0); err != nil || passed["before"] == nil {
		t.Fatalf("a pass through a connected member = %v, %v, want the key", passed, err)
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
		// NOR IS A PASS READ FROM ITS COPY.
		if passed, err := onCut.(settledBucket).passUnder(ctx, []string{jetstream.AllKeys}, false, 0); !errors.Is(err, jsapi.ErrPassLost) || len(passed) != 0 {
			t.Errorf("%s: a pass through the cut member = %v, %v, want it lost", when, passed, err)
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

// A LISTING IS NEVER ANSWERED FROM A COPY THAT STOPPED, through whichever member it is
// asked, for a key written again, new, deleted, gone without a marker or made again over
// one the copy holds, nor while keys are written. WHERE THE STOPPED COPY LED, its member
// refuses for good, so a listing waits, or fails, and may not answer with what is old.
//
// IT IS THIS CASE THAT HOLDS THE SERVER TO WHAT A PASS RESTS ON ([jsapi.Leader.Newest]): a
// release that says a consumer is the leader's own and reads another copy turns it red.
//
// Mutation: ask for a pass's consumer without the field, and take what comes.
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
			for _, scope := range []string{"rewritten", "deleted", "removed", "kept", "recreated"} {
				putBudget(t.Context(), t, writer.budgets, scope, 1)
			}
			if err := writer.budgets.Delete(t.Context(), encodeKey("recreated")); err != nil {
				t.Fatalf("delete: %v", err)
			}
			moving := make([]string, 30)
			for i := range moving {
				moving[i] = fmt.Sprintf("moving-%d", i)
				putBudget(t.Context(), t, writer.budgets, moving[i], 1)
			}
			storedEverywhere(t, c, stream, 6+uint64(len(moving)))
			standStill(t, c, stopped, stream, bucketSubjects(writer.budgets)+"filler")
			putBudget(t.Context(), t, writer.budgets, "rewritten", 2)
			putBudget(t.Context(), t, writer.budgets, "new", 1)
			putBudget(t.Context(), t, writer.budgets, "recreated", 2)
			if err := writer.budgets.Delete(t.Context(), encodeKey("deleted")); err != nil {
				t.Fatalf("delete: %v", err)
			}
			removed, cancel := context.WithTimeout(t.Context(), time.Minute)
			removeEveryMessage(removed, t, writer, "removed")
			cancel()
			want := map[string]int{"rewritten": 2, "new": 1, "kept": 1, "recreated": 2}
			// Not the filler, which is no counter.
			var filters []string
			for _, scope := range []string{"rewritten", "deleted", "removed", "kept", "new", "recreated"} {
				filters = append(filters, encodeKey(scope))
			}
			var written [30]atomic.Int64 // the newest acknowledged of each moving key
			writes, stop := context.WithCancel(t.Context())
			var writing sync.WaitGroup
			t.Cleanup(writing.Wait)
			t.Cleanup(stop)
			for i, scope := range moving {
				filters = append(filters, encodeKey(scope))
				putBudget(t.Context(), t, writer.budgets, scope, 2)
				written[i].Store(2)
			}
			writing.Go(func() {
				for n := 3; writes.Err() == nil; n++ {
					for i, scope := range moving {
						if err := writeBudget(writes, writer.budgets, scope, n); err != nil {
							if writes.Err() == nil {
								t.Errorf("put %s: %v", scope, err)
							}
							return
						}
						written[i].Store(int64(n))
					}
				}
			})

			// ENOUGH THAT AN ORDINARY CONSUMER WOULD LAND ON THE STOPPED COPY: none of them
			// does once in twenty-five million runs. Fewer where it led, each waiting out
			// refusals.
			each, within := 14, 5*time.Second
			if led {
				each, within = 4, 15*time.Second
			}
			var listings sync.WaitGroup
			var answered atomic.Int32
			for i, store := range stores {
				listings.Go(func() {
					for range each {
						ctx, cancel := context.WithTimeout(t.Context(), within)
						latest := map[string]jetstream.KeyValueEntry{}
						var before [30]int64
						for i := range before {
							before[i] = written[i].Load()
						}
						err := eachEntryUnderAny(ctx, store.js, store.budgets, filters, "the budgets",
							func(kve jetstream.KeyValueEntry) error { latest[kve.Key()] = kve; return nil })
						cancel()
						got := scopesOf(t, latest)
						for i, scope := range moving {
							if err == nil && int64(got[scope]) < before[i] {
								t.Errorf("listed through member %d: %s at %d, which held %d before the "+
									"listing began: member %d's copy stopped before", i, scope, got[scope], before[i], stopped)
								return
							}
							delete(got, scope)
						}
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

// NOR BY A LEADER THAT IS ONE NO MORE. Cut off from the others, the server that led goes on
// answering as the leader for up to twenty seconds, while they elect another and store on,
// and for a moment after it is back beside that one. What a listing through it answers is
// what the others hold, or nothing.
//
// Mutation: in jsapi's led take any leader's word, and the listings through the member that
// is cut off answer with what is old.
func TestAListingIsNeverAnsweredByALeaderThatWasReplaced(t *testing.T) {
	c := jetstreamtest.StartPartitionableCluster(t, 3, js.Config{SyncAlways: true})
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
		stores[i] = openFleetOf(t, client, "replaced", func(cfg *FleetConfig) { cfg.Replicas, cfg.Clustered = 3, true })
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	stream := bucketStream(stores[0].budgets)
	leads := func(i int) bool { return c.Servers[i].LeadsStream(stream) }
	old := slices.IndexFunc(c.Servers, func(s *js.Server) bool { return s.LeadsStream(stream) })
	if old < 0 {
		t.Fatal("premise: no member leads the stream")
	}
	others := []int{(old + 1) % 3, (old + 2) % 3}
	written := 1
	putBudget(ctx, t, stores[old].budgets, "rewritten", written)

	// listed is one listing through the member that led, and what was written before it.
	listed := func(within time.Duration) (held int, err error) {
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		got, err := listScopes(ctx, stores[old], stores[old].budgets)
		if err == nil && got["rewritten"] != written {
			t.Errorf("listed at %d through the member that led, with %d written before: it leads %t, the others %t and %t",
				got["rewritten"], written, leads(old), leads(others[0]), leads(others[1]))
		}
		return got["rewritten"], err
	}
	if _, err := listed(time.Minute); err != nil {
		t.Fatalf("premise: a listing before the cut: %v", err)
	}

	c.Partition(t, old)
	for !leads(others[0]) && !leads(others[1]) {
		if ctx.Err() != nil {
			t.Fatal("premise: the others elected no leader")
		}
		time.Sleep(10 * time.Millisecond) //fixedwait:liveness
	}
	if !leads(old) {
		t.Fatal("premise: the member that is cut off knows already, so nothing here answers as an old leader")
	}
	if err := writeBudget(ctx, stores[others[0]].budgets, "rewritten", written+1); err != nil {
		t.Fatalf("write under the new leader: %v", err)
	}
	written++
	for leads(old) && ctx.Err() == nil {
		if held, err := listed(time.Second); err == nil {
			t.Fatalf("a listing through the member that is cut off answered, at %d", held)
		}
	}
	c.Heal(t, old)
	for {
		if _, err := listed(5 * time.Second); err == nil {
			return
		} else if ctx.Err() != nil {
			t.Fatalf("no listing through the member that is back: %v", err)
		}
	}
}

// NO KEY IS READ BY ITSELF UNDER A LEADER SO NEW THAT THE ONE BEFORE MAY ANSWER TOO: its
// answer would not say whose copy it is. A listing whose passes are lost then makes more of
// them, or says that it could not read.
//
// Mutation: in [answerUnder] read by key whatever the leader's age, or ask no pass to reach
// the index's end; in [certify] take whatever the leader holds of a missed key.
func TestNoKeyIsReadByItselfUnderANewLeader(t *testing.T) {
	c := jetstreamtest.StartCluster(t, 3, js.Config{SyncAlways: true})
	nc, err := c.Servers[0].Conn()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	f := openFleetOf(t, client, "newleader", func(cfg *FleetConfig) { cfg.Replicas, cfg.Clustered = 3, true })
	putBudget(t.Context(), t, f.budgets, "a", 1)
	putBudget(t.Context(), t, f.budgets, "b", 1)
	read, err := newLeaderReader(f.js, f.budgets)
	if err != nil {
		t.Fatal(err)
	}
	listed := func(within time.Duration, kv passKV) (answer, error) {
		ctx, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		return answerUnder(ctx, f.js, read, kv, []string{jetstream.AllKeys}, "the budgets", false)
	}
	for name, lost := range map[string]error{"lost": jsapi.ErrPassLost, "another copy's": jsapi.ErrOtherCopy} {
		if found, err := listed(time.Second, failing(f.budgets, 1<<30, lost)); !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("every pass %s: the listing = %d keys, %v, want it unavailable", name, len(found.latest), err)
		}
		kv := failing(f.budgets, passesMost+2, lost)
		found, err := listed(time.Minute, kv)
		if reach := kv.reach.Load(); err != nil || reach == 0 || reach != found.upTo {
			t.Errorf("all but the last pass %s: %v, on a pass that had to reach %d of %d", name, err, reach, found.upTo)
		} else if got := scopesOf(t, found.latest); !maps.Equal(got, map[string]int{"a": 1, "b": 1}) {
			t.Errorf("all but the last pass %s: listed %v", name, got)
		}
	}
	inVain := true
	read.wholly.Do(func() { inVain = false })
	if inVain {
		t.Error("every key was read by itself, whose answers prove nothing under a leader this new")
	}

	// A BUCKET OF ONE COPY has nobody to hear from and no leader before this one, however
	// new it is: believed at once.
	one := openFleetOf(t, client, "onecopy", func(cfg *FleetConfig) { cfg.Replicas, cfg.Clustered = 1, true })
	putBudget(t.Context(), t, one.budgets, "a", 1)
	if names, index, err := keysUnder(t.Context(), one.js, one.budgets, jetstream.AllKeys); err != nil || len(names) != 1 || !index.Settled {
		t.Errorf("a new bucket of one copy = %q, settled %t, %v, want its key and nobody else to answer", names, index.Settled, err)
	}

	// WHAT A PASS MISSED was written over since, so an answer that is no newer than the
	// index's end is the older leader's, and one that holds nothing may be.
	_, index, err := keysUnder(t.Context(), f.js, f.budgets, jetstream.AllKeys)
	if err != nil {
		t.Fatal(err)
	}
	if index.Settled {
		t.Fatal("premise: the leader has led for so long that nobody else answers as one")
	}
	putBudget(t.Context(), t, f.budgets, "b", 2)
	for scope, want := range map[string]bool{"a": false, "b": true, "gone": false} {
		latest := map[string]jetstream.KeyValueEntry{}
		proven, err := certify(t.Context(), read, "the budgets", latest, []string{encodeKey(scope)}, index.Last)
		if err != nil || proven != want {
			t.Errorf("a missed %s = proven %t, %v, want %t", scope, proven, err, want)
		}
	}
}

// removeEveryMessage takes every message of scope's key away, its marker too: what the
// broker does to one past its age, and the sweep to an old marker. A purge is sent again
// until the leader names the key no more, since the member whose copy stopped can answer
// it first, and refuses.
func removeEveryMessage(ctx context.Context, t *testing.T, f *FleetStore, scope string) {
	t.Helper()
	for {
		_, purged := f.js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.PURGE."+bucketStream(f.budgets),
			[]byte(`{"filter":"`+bucketSubjects(f.budgets)+encodeKey(scope)+`"}`))
		names, _, err := keysUnder(ctx, f.js, f.budgets, encodeKey(scope))
		if err == nil && len(names) == 0 {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("remove %s: %v; the leader still names %v, %v", scope, purged, names, err)
		}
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
