package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A SERVER THAT IS TO BE EMPTIED WAITS WHILE ANOTHER ONE FILLS, though the cluster has its majority: the first of two that a restore left its
// mark on was emptied and runs again, and has no messages yet, as every request for them is lost. Were the second emptied now, all of it would
// be on the third's disk alone. Once the first has everything the second may go, and the two do without the third as soon as that one has
// everything too, with what was written meanwhile.
//
// THE FIRST JOINS WHILE BOTH OTHERS RUN, as the restore's own wait has it. Beside one alone it would get no stream at all: an empty server's vote
// counts only where every server of the group has voted (v2.15.4, raft.go runAsCandidate), so nobody would lead.
//
// Mutations: wait for nothing, as if the restore's end were enough; go by the leader's word.
func TestAServerKeepsItsCopiesWhileAnotherFills(t *testing.T) {
	const stream, records, read, servers = "CREWLET_PROBE", 40, 7, 3
	const request = "RMSG $JSC.SYNC." // for a stream's messages, as a route carries it
	c := StartPartitionableCluster(t, servers, js.Config{})
	third := c.Client(t, 2).JetStream()
	if _, err := third.CreateStream(t.Context(), natsjs.StreamConfig{Name: stream, Subjects: []string{stream}, Replicas: servers}); err != nil {
		t.Fatal(err)
	}
	write := func() {
		t.Helper()
		eventually(t, time.Minute, "a write to be taken", func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := third.Publish(ctx, stream, make([]byte, 32<<10))
			return err == nil
		})
	}
	for range records {
		write()
	}
	reader, err := third.CreateConsumer(t.Context(), stream, natsjs.ConsumerConfig{Durable: "mail", AckPolicy: natsjs.AckExplicitPolicy})
	if err != nil {
		t.Fatal(err)
	}
	for range read {
		msg, err := reader.Next()
		for errors.Is(err, nats.ErrNoResponders) { // A member hears a moment later than of the reader that another one answers for it.
			msg, err = reader.Next()
		}
		if err == nil {
			err = msg.DoubleAck(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	// A LOG THAT STILL HAS ALL OF THE MESSAGES would give them to the emptied server by itself. Each server cuts its own short as it stops.
	for _, i := range []int{0, 2} {
		c.StopMember(i)
		api := c.RestartMember(t, i).JetStream()
		if i == 2 {
			third = api
		}
		inEveryGroup(t, api, c.Configs[i].ServerName)
	}
	c.StopMember(1)
	c.Configs[1].StoreDir = brokertest.TempDir(t)
	toFirst, toThird := c.Misdirect(t, 1, 0, request), c.Misdirect(t, 1, 2, request)
	c.restartServer(t, 1)
	eventually(t, 2*time.Minute, "the first to ask for the messages in vain", func() bool { return toFirst()+toThird() > 0 })
	inEveryGroup(t, third, c.Configs[1].ServerName)
	c.StopMember(0)

	second, err := js.OpenRestoreWait(t.Context(), c.Configs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	said, mayGo := make(chan string, 1024), make(chan error, 1)
	go func() {
		mayGo <- second.HeldElsewhere(t.Context(), c.Configs[0].ServerName, servers-1,
			shortcopy.Stood{At: time.Now(), Ends: map[string]uint64{stream: records}}, func(missing string) { said <- missing })
	}()
	lacks := fmt.Sprintf("%s hasn't all of %q", c.Configs[1].ServerName, stream)
	late := time.After(2 * time.Minute) //fixedwait:liveness ends a wait for words that never come
	for waits := false; !waits; {
		select {
		case <-late:
			t.Fatalf("it never says that %s", lacks)
		case missing := <-said:
			t.Logf("it waits: %s", missing)
			waits = strings.Contains(missing, lacks)
		case err := <-mayGo:
			t.Fatalf("it may let go while another one has none of the messages: %v", err)
		}
	}
	c.Reconnect(t, 1, 2)
	write()
	select {
	case err := <-mayGo:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Minute): //fixedwait:liveness ends a wait that has no end of its own
		t.Fatal("it may not let go though the first can get everything")
	}
	second.Close()
	c.Reconnect(t, 0, 1)
	c.Configs[0].StoreDir = brokertest.TempDir(t)
	left := c.RestartMember(t, 0).JetStream()
	inEveryGroup(t, third, c.Configs[0].ServerName)
	c.StopMember(2)
	var is natsjs.StreamState
	var at *natsjs.ConsumerInfo
	eventually(t, 2*time.Minute, "the two that were emptied to lead the stream and its reader", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		info, err := jsapi.LookupStream(ctx, left, stream)
		if err != nil {
			return false
		}
		is = info.State
		one, err := left.Consumer(ctx, stream, "mail")
		if err != nil {
			return false
		}
		at = one.CachedInfo()
		return true
	})
	if is.Msgs < records+1 || at.AckFloor.Stream != read {
		t.Errorf("once the third is gone the two have %d messages up to %d, read up to %d, want at least %d and %d", is.Msgs, is.LastSeq, at.AckFloor.Stream, records+1, read)
	}
}

// inEveryGroup waits until the leader of every stream calls the copy of peer current, and so does each reader's: it votes in each group then,
// though it may still lack a stream's messages.
func inEveryGroup(t *testing.T, api natsjs.JetStream, peer string) {
	t.Helper()
	meta, err := jsapi.NewMeta(api)
	if err != nil {
		t.Fatal(err)
	}
	in := func(cluster *natsjs.ClusterInfo) bool {
		return cluster != nil && (cluster.Leader == peer || cluster.Leader != "" && slices.ContainsFunc(cluster.Replicas, func(p *natsjs.PeerInfo) bool {
			return p.Name == peer && p.Current && !p.Offline && p.Lag == 0
		}))
	}
	eventually(t, 2*time.Minute, peer+" to be in every group", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		count := 0
		return meta.StreamNames(ctx, func(name string) error {
			count++
			is, err := api.Stream(ctx, name)
			if err != nil || !in(is.CachedInfo().Cluster) {
				return errors.New("not yet")
			}
			readers := is.ListConsumers(ctx)
			for one := range readers.Info() {
				if !in(one.Cluster) {
					err = errors.New("not yet")
				}
			}
			return errors.Join(err, readers.Err())
		}) == nil && count > 0
	})
}
