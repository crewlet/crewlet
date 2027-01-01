package jetstreamtest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// A SERVER'S BACKUP GOES WHOLE INTO A CLUSTER, in the copies it has or as many as the restore says, whichever member takes each stream: the
// one that is asked learns only a moment after the answer that another one listens for what the backup holds. Asked from inside a member's
// process, and with one copy each, every fifth stream met that moment, so this many meet it in all but one run of a thousand.
//
// ITS READERS ARE THERE WITH IT, each where it was: the cluster names them only after it has answered, and one that is made meanwhile, as it
// isn't found, may have read nothing. Of a stream in three copies every ninth one had, as what it gets next shows, so of the seventy-two
// here none does in one run of five thousand. Every other stream has its list read alone, which gives the cluster the time.
//
// Mutations: send the first chunk once; go on to the next stream with a restore's answer; keep the copies that the backup has.
func TestABackupIsRestoredIntoACluster(t *testing.T) {
	const streams, records, readers, read, copies = 36, 5, 4, 2, 3
	name := func(i int) string { return fmt.Sprintf("CREWLET_PROBE_%02d", i) }
	reader := func(r int) natsjs.ConsumerConfig {
		return natsjs.ConsumerConfig{Durable: fmt.Sprint("reader-", r), AckPolicy: natsjs.AckExplicitPolicy}
	}
	whole := backupOfAlone(t, name(0), func(from natsjs.JetStream) {
		for i := range streams {
			if _, err := from.CreateStream(t.Context(), natsjs.StreamConfig{Name: name(i), Subjects: []string{name(i)}}); err != nil {
				t.Fatal(err)
			}
			for range records {
				if _, err := from.Publish(t.Context(), name(i), []byte("record")); err != nil {
					t.Fatal(err)
				}
			}
			for r := range readers {
				from, err := from.CreateConsumer(t.Context(), name(i), reader(r))
				if err != nil {
					t.Fatal(err)
				}
				for range read {
					msg, err := from.Next()
					if err == nil {
						err = msg.DoubleAck(t.Context())
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
		}
	})

	brokers := restoreMembers(t, StartCluster(t, 3, js.Config{}))
	into, api := brokers[1].Conn(), brokers[1].JetStream()
	for _, given := range []int{0, copies} {
		restored := 0
		if _, err := whole.RestoreStreams(t.Context(), into, jsapi.Embedded(), given, backup.Onto{Servers: 3}, func(line string) {
			stream, in := strings.CutPrefix(line, "restored stream ")
			if !in {
				t.Log(line) // Again, since a server lost where a reader was.
				return
			}
			stream, _, _ = strings.Cut(stream, ":")
			restored++
			if given == 0 {
				return
			}
			if restored%2 == 0 {
				// EACH BY NAME, which its own leader answers. The list of them comes from the metadata's leader, which may write one down later.
				// One that says nothing isn't missing: its group may be choosing a leader again.
				for r := range readers {
					var err error
					eventually(t, 2*time.Minute, fmt.Sprintf("a word of reader %d of %s", r, stream), func() bool {
						_, err = api.Consumer(t.Context(), stream, reader(r).Durable)
						return !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrNoResponders)
					})
					if err != nil {
						t.Errorf("%q without its reader %d: %v", line, r, err)
					}
				}
				return
			}
			for r := range readers {
				if err := madeSureOf(t.Context(), api, stream, reader(r)); err != nil {
					t.Errorf("make sure of reader %d of %s: %v", r, stream, err)
				}
			}
		}); err != nil {
			t.Fatalf("restore into the cluster: %v", err)
		}
		if restored != streams {
			t.Errorf("%d streams are said to be restored, want %d", restored, streams)
		}
		for i := range streams {
			s, err := api.Stream(t.Context(), name(i))
			if err != nil {
				t.Fatalf("read %s: %v", name(i), err)
			}
			if holds := s.CachedInfo().State; holds.Msgs != records || holds.LastSeq != records {
				t.Errorf("%s holds %d records and ends at %d, want the %d of the backup", name(i), holds.Msgs, holds.LastSeq, records)
			}
			if in := s.CachedInfo().Config.Replicas; in != max(given, 1) {
				t.Errorf("%s is kept in %d copies, want %d", name(i), in, max(given, 1))
			}
			for r := range readers {
				from, err := api.Consumer(t.Context(), name(i), reader(r).Durable)
				if err != nil {
					t.Fatalf("read a reader of %s: %v", name(i), err)
				}
				next, err := from.Next()
				for errors.Is(err, nats.ErrNoResponders) { // A member hears a moment later than of the reader that another one answers for it.
					next, err = from.Next()
				}
				if err != nil {
					t.Fatalf("read on from reader %d of %s: %v", r, name(i), err)
				}
				if at, err := next.Metadata(); err != nil || at.Sequence.Stream != read+1 {
					t.Errorf("reader %d of %s goes on at %+v, want %d, after the %d that it had read (%v): it stood at %+v, made %s",
						r, name(i), at, read+1, read, err, from.CachedInfo().AckFloor, from.CachedInfo().Created)
				}
			}
			if err := api.DeleteStream(t.Context(), name(i)); err != nil {
				t.Fatalf("make room for the next restore: %v", err)
			}
		}
	}
}

// madeSureOf has the reader is on stream as an engine has that starts ([js.Queue.EnsureSubscription]): it makes it only where the cluster
// says that there is none, and asks again where that doesn't answer.
func madeSureOf(ctx context.Context, api natsjs.JetStream, stream string, is natsjs.ConsumerConfig) error {
	for {
		asking, cancel := context.WithTimeout(ctx, time.Second)
		_, err := api.Consumer(asking, stream, is.Durable)
		if errors.Is(err, natsjs.ErrConsumerNotFound) {
			_, err = api.CreateConsumer(asking, stream, is)
		}
		cancel()
		if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
}

// backupOfAlone is the backup of a server on its own that has what fill put there, with the stream called log for the company's log.
func backupOfAlone(t *testing.T, log string, fill func(from natsjs.JetStream)) backup.Verified {
	t.Helper()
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
	fill(from)
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "store.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	fleet, logs := memory.NewFleet(), logsOfABackup(log)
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
	return whole
}
