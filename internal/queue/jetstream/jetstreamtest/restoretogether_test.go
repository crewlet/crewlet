package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A CLUSTER THAT TOOK A LONE SERVER'S BACKUP IS WHOLE WITH ITS CONSUMERS: once nothing is short, all of its servers stop at once, and any
// two of them have each stream, and each reader where it had got to.
//
// Mutations: find nothing short; keep the copies that the backup has; want as many copies of every consumer.
func TestARestoredClusterMayStopOnceNothingIsShort(t *testing.T) {
	const streams, records, read, servers = 20, 5, 2, 3
	one, err := js.StartServer(t.Context(), js.Config{ServerName: "crewlet-test-alone", StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: fleetAuth()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Shutdown)
	conn, err := one.Conn()
	if err != nil {
		t.Fatal(err)
	}
	from, err := jsapi.Embedded().Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	name := func(i int) string { return fmt.Sprintf("CREWLET_PROBE_%02d", i) }
	for i := range streams {
		if _, err := from.CreateStream(t.Context(), natsjs.StreamConfig{Name: name(i), Subjects: []string{name(i)}}); err != nil {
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
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "store.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	fleet, logs := memory.NewFleet(), logsOfABackup(name(0))
	service, err := backup.New(backup.Options{Store: db, Estate: backup.HoldsReplicated, Conn: conn, API: jsapi.Embedded(),
		Timing: jsprovision.Clustered(false).Timing(), NodeID: "alone", Holds: fleet, Register: fleet, Backups: fleet,
		Keyring: recordseal.OneKey("alone", "alone-material"), Logs: logs, Clock: fleettime.New(time.Now, nil)})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backup")
	if _, err := service.Take(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	whole, err := backup.Verify(t.Context(), dir, logs, nil)
	if err != nil {
		t.Fatal(err)
	}

	c := StartCluster(t, servers, js.Config{}) // For its ports and keys: each server starts anew on an empty store.
	var brokers []*js.Coordination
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
	if err := whole.RestoreStreams(t.Context(), brokers[1].Conn(), brokers[1].API(), servers, nil); err != nil {
		t.Fatalf("restore into the cluster: %v", err)
	}
	eventually(t, 2*time.Minute, "every copy to be whole", func() bool {
		short, err := brokers[1].Short(t.Context(), servers)
		return err == nil && len(short) == 0
	})
	if short, err := brokers[1].Short(t.Context(), servers+1); err != nil || len(short) < streams {
		t.Errorf("of a copy more than there are servers %d streams are short (%v), want every one", len(short), err)
	}
	var all sync.WaitGroup
	for i, broker := range brokers {
		all.Go(func() {
			if err := broker.Seal(); err != nil {
				t.Errorf("server %d: %v", i, err)
			}
		})
	}
	all.Wait()
	for i := range servers { // NOBODY COMPARED THE COPIES, so nothing vouches for them.
		if shortcopy.BeforeStart(t.Context(), c.Configs[i].StoreDir, c.Configs[i].ServerName, nil) {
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
		if is.State.Msgs != records || is.Config.Replicas != servers {
			t.Errorf("%s holds %d records in %d copies, want %d in %d", name(i), is.State.Msgs, is.Config.Replicas, records, servers)
		}
		if at := reads.AckFloor.Stream; at != read {
			t.Errorf("the reader of %s stands at %d, want %d", name(i), at, read)
		}
	}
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
