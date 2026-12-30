package jetstreamtest

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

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

// A SERVER'S BACKUP GOES WHOLE INTO A CLUSTER, whichever member takes each stream: the one that is asked learns only a moment
// after the answer that another one listens for what the backup holds. Asked from inside a member's process, as here, every fifth
// stream met that moment, so this many meet it in all but one run of a thousand.
//
// Mutation: send the first chunk once.
func TestABackupIsRestoredIntoACluster(t *testing.T) {
	const streams, records = 30, 5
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

	c := StartCluster(t, 3, js.Config{})
	into, api := memberAPI(t, c, 1)
	if err := whole.RestoreStreams(t.Context(), into, jsapi.Embedded(), 0, nil); err != nil {
		t.Fatalf("restore into the cluster: %v", err)
	}
	for i := range streams {
		s, err := api.Stream(t.Context(), name(i))
		if err != nil {
			t.Fatalf("read %s: %v", name(i), err)
		}
		if holds := s.CachedInfo().State; holds.Msgs != records || holds.LastSeq != records {
			t.Errorf("%s holds %d records and ends at %d, want the %d of the backup", name(i), holds.Msgs, holds.LastSeq, records)
		}
	}
}
