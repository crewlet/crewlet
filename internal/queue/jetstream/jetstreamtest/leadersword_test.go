package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A LEADER IS HEARD PAST A MEMBER WHOSE COPY STOPPED WHILE IT LED, through each member and through a
// leaf of that one, on either of its links. Until it restarts, that member refuses every question of
// the stream's leader, though another leads by then, and mostly before the leader answers: 17 of 20 reads
// through it failed, and a removal was told as a failure though its message had gone (#4008).
//
// What is read is the leader's own: a log's end as the stopped copy has it would be an old one.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead isn't.
//
// Mutation: take the first answer to a question of the leader; or have the members serve them on the
// API's own subject alone.
func TestALeaderIsHeardPastAMemberWhoseCopyStoppedAsItLed(t *testing.T) {
	const log, letters, stopped = "CREWLET_HEARD_LOG", "HEARD", 0
	c := startCluster(t, 3, js.Config{SyncAlways: true}, true)
	broker, well := c.Client(t, stopped), c.Client(t, 1)
	if err := well.EnsureDomainStream(t.Context(), js.DomainStream{Name: log, Subjects: []string{"crewlet.heard.log.>"},
		MaxBytes: 256 << 20, Duplicates: 2 * time.Minute}); err != nil {
		t.Fatalf("make the log: %v", err)
	}
	conn, api := memberAPI(t, c, 1)
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: letters, Subjects: []string{"heard.>"},
		Replicas: 3, MaxBytes: 256 << 20}); err != nil {
		t.Fatalf("make the stream: %v", err)
	}
	for stream, subject := range map[string]string{log: "crewlet.heard.log.filler", letters: "heard.filler"} {
		stopAsItLeads(t, c, broker, stopped, conn, api, stream, subject)
	}

	leaf, err := js.StartServer(t.Context(), js.Config{ServerName: "leaf", LeafURLs: c.LeafURLs()[stopped : stopped+1],
		Replicas: 3, FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatalf("start a leaf of the member whose copy stopped: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	if err := leaf.AwaitLeaseLink(t.Context()); err != nil {
		t.Fatalf("the leaf's second link: %v", err)
	}
	askers := map[string]func() (*nats.Conn, error){"a leaf": leaf.Conn, "a leaf's lease link": leaf.LeaseConn}
	for i, member := range c.Servers {
		askers[fmt.Sprintf("member %d", i)] = member.Conn
	}
	var asking sync.WaitGroup
	for name, connect := range askers {
		nc, err := connect()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Cleanup(nc.Close)
		asking.Go(func() { asksPastARefusal(t, name, nc, letters, "heard."+nuid.Next()) })
	}
	asking.Wait()

	// AND THE LOG'S OWN READS, through the queue of the member that refuses them.
	own, err := broker.DomainLog(t.Context(), log)
	if err != nil {
		t.Fatalf("open the log at the member whose copy stopped: %v", err)
	}
	for i := range 10 {
		on := fmt.Sprintf("crewlet.heard.log.own.%d", i)
		none := uint64(0)
		if _, held, err := own.LastSeq(t.Context(), on); err != nil || held {
			t.Fatalf("a subject that was never written holds a record %t, %v", held, err)
		}
		seq, err := stored(t.Context(), func(ctx context.Context) (uint64, error) {
			seq, _, err := own.Append(ctx, on, on, &none, []byte("own"))
			return seq, err
		})
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		if last, held, err := own.LastSeq(t.Context(), on); err != nil || !held || last != seq {
			t.Errorf("the newest record there = %d, %t, %v; want %d", last, held, err, seq)
		}
		if _, body, _, held, err := own.At(t.Context(), seq); err != nil || !held || string(body) != "own" {
			t.Errorf("the record at %d = %q, %t, %v", seq, body, held, err)
		}
		if end, err := own.End(t.Context()); err != nil || end < seq {
			t.Errorf("the log ends at %d, %v; want %d at least, which was just written", end, err, seq)
		}
	}
}

// stopAsItLeads has member lead stream and then stop writing its copy of it, on a disk that is well
// again: writes to subject, through api at another member, whose connection conn is. broker is a
// client of member, which says so. Another member leads by the time it returns.
func stopAsItLeads(t *testing.T, c *Cluster, broker *js.Queue, member int, conn *nats.Conn,
	api jetstream.JetStream, stream, subject string) {

	t.Helper()
	name := c.Configs[member].ServerName
	var asked time.Time
	eventually(t, time.Minute, name+" leading "+stream, func() bool {
		if !c.Servers[member].LeadsStream(stream) && time.Since(asked) > time.Second { //fixedwait:measure how often it is asked again
			asked = time.Now()
			askToLead(t, conn, stream, name)
		}
		return c.Servers[member].LeadsStream(stream)
	})
	mend := brokertest.Unopenable(t, c.Configs[member].StoreDir, stream)
	defer mend()
	eventually(t, time.Minute, name+" writing "+stream+" no more", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, _ = api.Publish(ctx, subject, make([]byte, 256<<10)) // A new file is due every few MiB.
		return slices.ContainsFunc(broker.StoppedWrites(), func(s stoppedwrites.Stop) bool { return s.Stream == stream })
	})
	eventually(t, time.Minute, "another member leading "+stream, func() bool {
		return slices.ContainsFunc(c.Servers, func(s *js.Server) bool { return s != c.Servers[member] && s.LeadsStream(stream) })
	})
}

// stored is where write, which goes under one id, was kept: made again while nobody acknowledges it, for
// twenty seconds. One that arrives while nobody leads is dropped without a word, and on two busy CPUs a
// stream has elections of its own.
func stored(ctx context.Context, write func(context.Context) (uint64, error)) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		once, done := context.WithTimeout(ctx, 2*time.Second)
		seq, err := write(once)
		done()
		unheard := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, jetstream.ErrNoStreamResponse)
		if !unheard || ctx.Err() != nil {
			return seq, err
		}
	}
}

// asksPastARefusal writes, reads and removes messages of its own on nc, fifteen times over, each
// round within twenty seconds: by the first answer alone, a question through the member that refuses is
// refused 99 times in a hundred, and asked again a second later.
func asksPastARefusal(t *testing.T, name string, nc *nats.Conn, stream, subject string) {
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	leader, err := jsapi.NewLeader(client, stream)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	for range 15 {
		var seqs [2]uint64
		for i := range seqs {
			id := jetstream.WithMsgID(nuid.Next())
			seq, err := stored(t.Context(), func(ctx context.Context) (uint64, error) {
				ack, err := client.Publish(ctx, subject, []byte(name), id)
				if err != nil {
					return 0, err
				}
				return ack.Sequence, nil
			})
			if err != nil {
				t.Errorf("%s: write: %v", name, err)
				return
			}
			seqs[i] = seq
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		msg, lastErr := leader.Last(ctx, subject)
		info, infoErr := leader.Info(ctx)
		// The second finds it gone, as after an answer that was lost.
		removeErr, againErr := leader.Delete(ctx, seqs[0]), leader.Delete(ctx, seqs[0])
		purged, purgeErr := leader.Purge(ctx, jsprovision.Clustered(true).Timing(), subject, 0)
		_, noneErr := leader.Last(ctx, subject)
		cancel()
		if lastErr != nil || msg.Sequence != seqs[1] {
			t.Errorf("%s: the newest message = %d, %v; want %d", name, msg.Sequence, lastErr, seqs[1])
		}
		if infoErr != nil || info.State.LastSeq < seqs[1] {
			t.Errorf("%s: the stream's info = %+v, %v; want it to end at %d or later", name, info, infoErr, seqs[1])
		}
		if removeErr != nil || againErr != nil {
			t.Errorf("%s: remove one message twice: %v, %v", name, removeErr, againErr)
		}
		if purgeErr != nil || purged > 1 {
			t.Errorf("%s: purge the other = %d, %v; want it gone", name, purged, purgeErr)
		}
		if !errors.Is(noneErr, jsapi.ErrNoMessage) {
			t.Errorf("%s: the newest message once both were removed: %v, want none", name, noneErr)
		}
		if t.Failed() {
			return // Fourteen more rounds would say the same, each at its bound.
		}
	}
}
