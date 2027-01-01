package jetstreamtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A CLUSTER THAT TOOK A LONE SERVER'S BACKUP IS WHOLE WITH ITS CONSUMERS: once nothing is short, all of its servers stop at once, and any
// two of them have each stream, and each reader where it had got to. So has the third, which comes back with an empty store.
//
// EVERY OTHER ONE IS A MAILBOX, whose reader has the third and the fourth of its five messages still out: these two alone are any server's to
// have. AND WHAT THE RESTORE MADE ITSELF counts, though no backup says so.
//
// Mutations: find nothing short; leave out what the restore made; keep the copies that the backup has; want as many copies of every consumer; go by the leader's word.
func TestARestoredClusterMayStopOnceNothingIsShort(t *testing.T) {
	const streams, records, read, servers = 20, 5, 2, 3
	name := func(i int) string { return fmt.Sprintf("CREWLET_PROBE_%02d", i) }
	mailbox := func(i int) bool { return i%2 == 1 }
	confirms := func(reader natsjs.Consumer, which ...int) { // It is given every message.
		t.Helper()
		for at := range records {
			msg, err := reader.Next()
			if err == nil && slices.Contains(which, at+1) {
				err = msg.DoubleAck(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	whole := backupOfAlone(t, name(0), func(from natsjs.JetStream) {
		for i := range streams {
			is := natsjs.StreamConfig{Name: name(i), Subjects: []string{name(i)}}
			if mailbox(i) {
				is.Retention = natsjs.WorkQueuePolicy
			}
			if _, err := from.CreateStream(t.Context(), is); err != nil {
				t.Fatal(err)
			}
			for range records {
				if _, err := from.Publish(t.Context(), name(i), []byte("record")); err != nil {
					t.Fatal(err)
				}
			}
			reader, err := from.CreateConsumer(t.Context(), name(i), natsjs.ConsumerConfig{Durable: "reader", AckPolicy: natsjs.AckExplicitPolicy})
			if err != nil {
				t.Fatal(err)
			}
			if mailbox(i) {
				confirms(reader, 1, 2, 5)
				continue
			}
			for range read {
				msg, err := reader.Next()
				if err == nil {
					err = msg.DoubleAck(t.Context())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		// AS AN ENGINE LEAVES ITS READERS BEHIND: kept by one server alone in a cluster too, and there for longer than anybody waits.
		left, err := from.CreateConsumer(t.Context(), name(0), natsjs.ConsumerConfig{Name: "left", InactiveThreshold: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		if left.CachedInfo().Config.Durable != "" {
			t.Fatal("the premise: the reader that is left behind is durable")
		}
	})

	c := StartCluster(t, servers, js.Config{}) // For its ports and keys: each server starts anew on an empty store.
	brokers := restoreMembers(t, c)
	in, err := whole.RestoreStreams(t.Context(), brokers[1].Conn(), brokers[1].API(), servers, onto(brokers[1], servers), nil)
	if err != nil {
		t.Fatalf("restore into the cluster: %v", err)
	}
	for i := range streams {
		owed := uint64(0)
		for _, some := range in[slices.IndexFunc(in, func(r shortcopy.Restored) bool { return r.Stream == name(i) })].Owed {
			owed += some.Messages
		}
		if mailbox(i) != (owed == 2) {
			t.Errorf("%s owes its readers %d messages, want the 2 that are out of a mailbox", name(i), owed)
		}
	}
	const made = "CREWLET_MADE"
	if _, err := brokers[1].JetStream().CreateStream(t.Context(), natsjs.StreamConfig{Name: made, Subjects: []string{made}, Replicas: servers}); err != nil {
		t.Fatal(err)
	}
	if _, err := brokers[1].JetStream().Publish(t.Context(), made, []byte("record")); err != nil {
		t.Fatal(err)
	}
	if in, err = brokers[1].Counted(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(in, func(r shortcopy.Restored) bool { return r.Stream == made }); i < 0 || in[i].State.Msgs != 1 || len(in) <= streams {
		t.Errorf("of %d streams that are counted %s is at %d, want it with its one record", len(in), made, i)
	}
	eventually(t, 2*time.Minute, "every copy to be whole", func() bool {
		short, err := shortOn(t, brokers[1], in, servers, servers)
		return err == nil && len(short) == 0
	})
	if short, err := shortOn(t, brokers[1], in, servers+1, servers); err != nil || len(short) < streams {
		t.Errorf("of a copy more than there are servers %d streams are short (%v), want every one", len(short), err)
	}
	var all sync.WaitGroup
	for i, broker := range brokers {
		all.Go(func() {
			if err := broker.Seal(time.Minute); err != nil {
				t.Errorf("server %d: %v", i, err)
			}
		})
	}
	all.Wait()
	for i := range servers { // NOBODY COMPARED THE COPIES, so nothing vouches for them.
		if shortcopy.BeforeStart(t.Context(), c.Configs[i].StoreDir, c.Configs[i].ServerName, nil).Clean {
			t.Errorf("server %d's first start takes its copies for whole, unseen", i)
		}
	}

	for _, i := range []int{0, 2} { // ONE STAYS AWAY, as the copies are for: what it alone had is lost.
		c.restartServer(t, i)
	}
	_, api := memberAPI(t, c, 0)
	for i := range streams {
		// A LEADER IS FOUND FIRST, and until then nobody answers for a stream or its reader. How far that one got is then what the two have.
		var is *natsjs.StreamInfo
		var reads *natsjs.ConsumerInfo
		var err error
		eventually(t, time.Minute, "the two to answer for "+name(i)+" and its reader", func() bool {
			var s natsjs.Stream
			if s, err = api.Stream(t.Context(), name(i)); err != nil {
				return false
			}
			is = s.CachedInfo()
			var reader natsjs.Consumer
			if reader, err = s.Consumer(t.Context(), "reader"); err != nil {
				return errors.Is(err, natsjs.ErrConsumerNotFound)
			}
			reads = reader.CachedInfo()
			return true
		})
		if err != nil {
			t.Errorf("the reader of %s: %v", name(i), err)
			continue
		}
		left := uint64(records)
		if mailbox(i) {
			left = 2
		}
		if is.State.Msgs != left || is.Config.Replicas != servers {
			t.Errorf("%s holds %d records in %d copies, want %d in %d", name(i), is.State.Msgs, is.Config.Replicas, left, servers)
		}
		if at := reads.AckFloor.Stream; at != read {
			t.Errorf("the reader of %s stands at %d, want %d", name(i), at, read)
		}
	}

	// THE THIRD COMES BACK WITH NOTHING, as one that lost its store. The metadata group's snapshot doesn't say where a restored reader is.
	// The reader's own log does, since each server wrote it there as it ended (nats-server v2.15.4, monitorConsumer).
	c.Configs[1].StoreDir = brokertest.TempDir(t)
	back, err := js.OpenRestoreMember(t.Context(), c.Configs[1], false)
	if err != nil {
		t.Fatalf("server 1 on an empty store: %v", err)
	}
	t.Cleanup(back.Close)
	eventually(t, 2*time.Minute, "the third to have what the others have", func() bool {
		short, err := shortOn(t, back, in, servers, servers)
		return err == nil && len(short) == 0
	})
}

// onto is the cluster of so many servers that broker is in, as a restore's command has it.
func onto(broker *js.Coordination, servers int) backup.Onto {
	return backup.Onto{Servers: servers, Gone: func(ctx context.Context, stream string) error {
		return broker.AwaitGone(ctx, stream, servers, time.Minute)
	}}
}

// shortOn is broker's Short for one look, which has the 30 seconds that a restore's command gives it: SHORT ASKS UNTIL ITS CONTEXT ENDS where a server
// stays silent, as all others do for one that leads a stream while the ways to the leader are cut, and a test's own context ends with the package.
func shortOn(t *testing.T, broker *js.Coordination, in []shortcopy.Restored, copies, servers int) ([]shortcopy.ShortRestored, error) {
	look, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	return broker.Short(look, in, copies, servers)
}

// restoreMembers has each server of c start anew for a restore, on an empty store.
func restoreMembers(t *testing.T, c *Cluster) (brokers []*js.Coordination) {
	t.Helper()
	servers := len(c.Configs)
	for i := range servers {
		c.StopMember(i)
	}
	for i := range servers {
		c.Configs[i].StoreDir = brokertest.TempDir(t)
		broker, err := js.OpenRestoreMember(t.Context(), c.Configs[i], false)
		if err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		t.Cleanup(broker.Close)
		brokers = append(brokers, broker)
	}
	if err := brokers[1].AwaitCluster(t.Context(), servers); err != nil {
		t.Fatal(err)
	}
	return brokers
}

// A LEADER CALLS A SERVER CURRENT THAT HAS NONE OF A RESTORED STREAM where that one's request for the messages was lost: it has the log's
// entry, and asks again only seconds later. The restore goes by what each server has itself, until all of them have everything.
//
// Mutation: go by the leader's word.
func TestARestoreDoesNotTakeTheLeadersWord(t *testing.T) {
	const stream, records, servers = "CREWLET_PROBE", 5, 3
	const request = "RMSG $JSC.SYNC." // As a route carries it: the subject alone stands in the stream's assignment too.
	whole := backupOfAlone(t, stream, func(from natsjs.JetStream) {
		if _, err := from.CreateStream(t.Context(), natsjs.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
			t.Fatal(err)
		}
		for range records {
			if _, err := from.Publish(t.Context(), stream, []byte("record")); err != nil {
				t.Fatal(err)
			}
		}
	})
	c := StartPartitionableCluster(t, servers, js.Config{}) // For its ports and keys, and for the ways between them.
	brokers := restoreMembers(t, c)
	var lost []func(string) bool
	for from := range servers {
		for to := range servers {
			if from != to {
				lost = append(lost, c.LoseFrom(t, from, to, request, 1))
			}
		}
	}
	in, err := whole.RestoreStreams(t.Context(), brokers[1].Conn(), brokers[1].API(), servers, onto(brokers[1], servers), nil)
	if err != nil {
		t.Fatalf("restore into the cluster: %v", err)
	}
	eventually(t, time.Minute, "a request to be lost and the leader to call every copy current", func() bool { // The premise.
		if !slices.ContainsFunc(lost, func(lost func(string) bool) bool { return lost(request) }) {
			return false
		}
		for _, broker := range brokers { // The leader's own server among them: what another sends it may be lost.
			asking, cancel := context.WithTimeout(t.Context(), time.Second)
			is, err := broker.JetStream().Stream(asking, stream)
			cancel()
			if err != nil {
				continue
			}
			cluster := is.CachedInfo().Cluster
			current := 0
			for _, other := range cluster.Replicas {
				if other.Current && !other.Offline && other.Lag == 0 {
					current++
				}
			}
			return cluster.Leader != "" && current == servers-1
		}
		return false
	})
	if short, err := shortOn(t, brokers[1], in, servers, servers); err != nil || len(short) != 1 {
		t.Errorf("short is %v (%v) while two servers have none of its messages, want the stream", short, err)
	}
	for from := range servers {
		for to := range from {
			c.Reconnect(t, from, to)
		}
	}
	eventually(t, 2*time.Minute, "every copy to be whole", func() bool {
		short, err := shortOn(t, brokers[1], in, servers, servers)
		return err == nil && len(short) == 0
	})
}

// A STREAM THAT LOSES ITS READERS ON THE WAY GETS THEM BACK: nats-server deletes what isn't assigned half a minute after each server's
// start, and the readers of a stream that is coming in are not (v2.15.4, jetstream_cluster.go checkForOrphans). It answers that restore
// as if nothing was.
//
// Mutations: restore no second time; count the readers by the broker's answer.
func TestAStreamThatLosesItsReadersOnTheWayGetsThemBack(t *testing.T) {
	const stream, records, read, servers = "CREWLET_PROBE", 60, 2, 3
	const checked = 30 * time.Second // after a server's start
	whole := backupOfAlone(t, stream, func(from natsjs.JetStream) {
		if _, err := from.CreateStream(t.Context(), natsjs.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
			t.Fatal(err)
		}
		random, record := rand.NewChaCha8([32]byte{}), make([]byte, 128<<10) // What doesn't compress: several chunks each.
		for range records {
			_, _ = random.Read(record)
			if _, err := from.Publish(t.Context(), stream, record); err != nil {
				t.Fatal(err)
			}
		}
		reader, err := from.CreateConsumer(t.Context(), stream, natsjs.ConsumerConfig{Durable: "mail", AckPolicy: natsjs.AckExplicitPolicy})
		if err != nil {
			t.Fatal(err)
		}
		for range read {
			msg, err := reader.Next()
			if err == nil {
				err = msg.DoubleAck(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	brokers := restoreMembers(t, StartCluster(t, servers, js.Config{}))
	slow := brokers[1].Conn().Opts
	until := time.Now().Add(checked + 10*time.Second)
	slow.InProcessServer = slowly{slow.InProcessServer, func() {
		if time.Now().Before(until) { //fixedwait:measure how long the writes are slowed, which makes the scene and decides nothing
			time.Sleep(time.Second) //fixedwait:simulated a backup that takes longer than a server waits for its check
		}
	}}
	into, err := slow.Connect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(into.Close)
	var said []string
	in, err := whole.RestoreStreams(t.Context(), into, brokers[1].API(), servers, onto(brokers[1], servers), func(line string) { said = append(said, line) })
	if err != nil {
		t.Fatalf("restore into the cluster: %v, %q", err, said)
	}
	if !slices.ContainsFunc(said, func(line string) bool { return strings.HasPrefix(line, "restoring stream "+stream+" again") }) { // The premise.
		t.Errorf("the restore says %q, want that it lost the reader at least once: where no server deletes it any more, nothing has to be restored again", said)
	}
	eventually(t, 2*time.Minute, "every copy to be whole", func() bool {
		short, err := shortOn(t, brokers[1], in, servers, servers)
		return err == nil && len(short) == 0
	})
	reader, err := brokers[1].JetStream().Consumer(t.Context(), stream, "mail")
	if err != nil {
		t.Fatal(err)
	}
	if at := reader.CachedInfo().AckFloor.Stream; at != read {
		t.Errorf("the reader stands at %d, want the %d of the backup", at, read)
	}
}

// slowly is a connection inside the process on which each chunk of a restore waits first. BY WHERE IT GOES, never by its size, which is the
// restore's own affair (nats-server v2.15.4, jetstream_api.go jsRestoreDeliverT).
type slowly struct {
	nats.InProcessConnProvider
	wait func()
}

func (s slowly) InProcessConn() (net.Conn, error) {
	conn, err := s.InProcessConnProvider.InProcessConn()
	return &slowConn{conn, s.wait}, err
}

type slowConn struct {
	net.Conn
	wait func()
}

func (c *slowConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("PUB $JS.SNAPSHOT.RESTORE.")) {
		c.wait()
	}
	return c.Conn.Write(b)
}

// A STREAM IS RESTORED AGAIN ONCE EVERY SERVER SAID THAT IT HOLDS NOTHING OF THE FIRST. One that hears nothing missed the deletion, and is
// named. Without that it would have the second one's messages, and its readers at their beginning: it learns of them from the metadata group's
// snapshot then, which leaves out where a restored reader is (nats-server v2.15.4, writeableConsumerAssignment).
//
// Mutations: take the metadata leader's word for all; count one that is silent for one that holds nothing.
func TestAServerThatMissedADeletionHasTheSecondRestore(t *testing.T) {
	const stream, records, read, servers = "CREWLET_PROBE", 5, 2, 3
	mail := natsjs.ConsumerConfig{Durable: "mail", AckPolicy: natsjs.AckExplicitPolicy}
	reads := func(t *testing.T, from natsjs.Consumer) {
		t.Helper()
		for range read {
			msg, err := from.Next()
			for errors.Is(err, nats.ErrNoResponders) { // A member hears a moment later than of the reader that another one answers for it.
				msg, err = from.Next()
			}
			if err == nil {
				err = msg.DoubleAck(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	whole := backupOfAlone(t, stream, func(from natsjs.JetStream) {
		if _, err := from.CreateStream(t.Context(), natsjs.StreamConfig{Name: stream, Subjects: []string{stream}}); err != nil {
			t.Fatal(err)
		}
		publish := func() {
			t.Helper()
			if _, err := from.Publish(t.Context(), stream, []byte("record")); err != nil {
				t.Fatal(err)
			}
		}
		for range records - 1 {
			publish()
		}
		reader, err := from.CreateConsumer(t.Context(), stream, mail)
		if err != nil {
			t.Fatal(err)
		}
		reads(t, reader)
		// One that is to be given only what is new, and nothing was yet that it knows of.
		if _, err := from.CreateConsumer(t.Context(), stream, natsjs.ConsumerConfig{Durable: "feed", DeliverPolicy: natsjs.DeliverNewPolicy,
			AckPolicy: natsjs.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
		publish()
	})
	c := StartPartitionableCluster(t, servers, js.Config{}) // For its ports and keys, and for the ways between them.
	brokers := restoreMembers(t, c)
	asks := brokers[1]
	restore := func() []shortcopy.Restored {
		t.Helper()
		in, err := whole.RestoreStreams(t.Context(), asks.Conn(), asks.API(), servers, onto(asks, servers), nil)
		if err != nil {
			t.Fatalf("restore into the cluster: %v", err)
		}
		eventually(t, 2*time.Minute, "every copy to be as it was restored", func() bool {
			short, err := shortOn(t, asks, in, servers, servers)
			return err == nil && len(short) == 0
		})
		return in
	}
	in := restore()

	// The first one's copies go on, so that what is left of them is known by it.
	reader, err := asks.JetStream().Consumer(t.Context(), stream, "mail")
	if err != nil {
		t.Fatal(err)
	}
	reads(t, reader)
	if _, err := asks.JetStream().Publish(t.Context(), stream, []byte("left over")); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Minute, "the reader that got on to be held against the restore", func() bool {
		short, err := shortOn(t, asks, in, servers, servers)
		return err == nil && len(short) == 1
	})

	// It hears nothing, and is heard: the others count on it still.
	heard := []func(){c.Hold(t, 1, 0), c.Hold(t, 2, 0)}
	if err := jsapi.DeleteStream(t.Context(), jsprovision.Clustered(true).Timing(), asks.JetStream(), stream); err != nil {
		t.Fatal(err)
	}
	given := errors.New("it was ended")
	ended, stop := context.WithTimeoutCause(t.Context(), 10*time.Second, given)
	defer stop()
	for _, wait := range []struct {
		ctx   context.Context
		bound time.Duration
		is    error
	}{{t.Context(), 5 * time.Second, js.ErrStillHeld}, {ended, time.Minute, given}} {
		if err := asks.AwaitGone(wait.ctx, stream, servers, wait.bound); !errors.Is(err, js.ErrStillHeld) || !errors.Is(err, wait.is) ||
			!strings.Contains(err.Error(), `"`+c.Configs[0].ServerName+`" of `+stream) {
			t.Errorf("the wait for a server that hears nothing ends with %v, want its name and the stream's", err)
		}
	}
	<-ended.Done()
	if err := asks.AwaitGone(ended, stream, servers, time.Minute); !errors.Is(err, given) || strings.Contains(err.Error(), c.Configs[1].ServerName) {
		t.Errorf("a wait that ended before anybody could answer ends with %v, want no name of one that said so", err)
	}
	for _, hears := range heard {
		hears()
	}
	if err := asks.AwaitGone(t.Context(), stream, servers, time.Minute); err != nil {
		t.Fatalf("the wait for one that hears again: %v", err)
	}
	restore()
}

// SERVERS THAT WAIT FOR EACH OTHER RUN NO STREAMS: they hear one another on their own addresses, touch nothing in their stores and are in no
// group. An engine that is about to join hears of them all the same, though none answers for a stream. Each then starts in its place.
//
// Mutations: run streams meanwhile; ask an engine's question only where a stream's is answered.
func TestServersWaitForARestoreWithoutStreams(t *testing.T) {
	const servers, subject = 3, "probe.waits"
	c := StartCluster(t, servers, js.Config{}) // For its ports and keys.
	for i := range servers {
		c.StopMember(i)
		c.Configs[i].StoreDir = brokertest.TempDir(t)
	}
	var waits []*js.Coordination
	for i := 1; i < servers; i++ {
		broker, err := js.OpenRestoreWait(t.Context(), c.Configs[i])
		if err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		t.Cleanup(broker.Close)
		waits = append(waits, broker)
	}
	if _, err := waits[1].Conn().Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond([]byte("waits")) }); err != nil {
		t.Fatal(err)
	}
	hears := func(ctx context.Context, conn *nats.Conn) bool {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err := conn.RequestWithContext(ctx, subject, nil)
		return err == nil
	}
	eventually(t, time.Minute, "one that waits to hear the other", func() bool { return hears(t.Context(), waits[0].Conn()) })
	for i, broker := range waits {
		if group, err := broker.Group(); err == nil {
			t.Errorf("server %d is in a group as it waits: %+v", i+1, group)
		}
		if holds, err := os.ReadDir(c.Configs[i+1].StoreDir); err != nil || len(holds) != 0 {
			t.Errorf("server %d has %v in its store as it waits (%v)", i+1, holds, err)
		}
	}

	errWaits := errors.New("somebody waits")
	engine := c.Configs[0]
	engine.MayMeet = func(ctx context.Context, conn *nats.Conn) error {
		if hears(ctx, conn) {
			return errWaits
		}
		return nil
	}
	if srv, err := js.StartServer(t.Context(), engine); !errors.Is(err, errWaits) {
		if err == nil {
			srv.Shutdown()
		}
		t.Errorf("an engine starts beside servers that wait: %v", err)
	}

	var brokers []*js.Coordination
	for i := range servers {
		if i > 0 {
			waits[i-1].Close()
		}
		broker, err := js.OpenRestoreMember(t.Context(), c.Configs[i], true)
		if err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		t.Cleanup(broker.Close)
		brokers = append(brokers, broker)
	}
	if err := brokers[0].AwaitCluster(t.Context(), servers); err != nil {
		t.Error(err)
	}
}
