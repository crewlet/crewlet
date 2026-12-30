package jetstreamtest

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord"
	coordkv "github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/references"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE STARTS THAT IS LINKED TO A MEMBER WHICH STOPPED WRITING COPIES IT LED, AND THAT MEMBER TAKES A
// BACKUP: one of each kind of stream a node opens (its events, a log, both stores' buckets, the files).
// For each one the member answers that nobody leads it, until it restarts; and a start, and a backup
// that reads on from where its own copy ends, go by what the stream's leader says.
//
// NOT PARALLEL, as TestALeaderIsHeardPastAMemberWhoseCopyStoppedAsItLed isn't.
//
// Mutation: leave a refusal standing (internal/jsapi, heard).
func TestANodeStartsAndABackupRunsWhereACopyStoppedAsItLed(t *testing.T) {
	const stopped, prefix = 0, "started"
	tracker := worklet.Domain{}.Stream()
	c := startCluster(t, 3, js.Config{SyncAlways: true}, true)
	broker := c.Client(t, stopped)
	conn, api := memberAPI(t, c, 1)
	start(t, "a member", c.Servers[1], c.Configs[1], prefix) // Which makes them.
	for stream, subject := range map[string]string{
		"CREWLET_EVENTS":           topics.EventsPrefix + "filler",
		tracker.Name:               "crewlet.tracker.log.filler",
		"KV_" + prefix + "_leases": "$KV." + prefix + "_leases.filler",
		"KV_" + prefix + "_claims": "$KV." + prefix + "_claims.filler",
		natsobj.Stream:             "$O." + natsobj.Bucket + ".C.filler",
	} {
		stopAsItLeads(t, c, broker, stopped, conn, api, stream, subject)
	}

	cfg := js.Config{ServerName: "leaf", LeafURLs: c.LeafURLs()[stopped : stopped+1], Replicas: 3,
		FleetAuth: fleetAuth()}
	leaf, err := js.StartServer(t.Context(), cfg)
	if err != nil {
		t.Fatalf("start a leaf of the member whose copies stopped: %v", err)
	}
	t.Cleanup(leaf.Shutdown)
	start(t, "a leaf of the member whose copies stopped", leaf, cfg, prefix)

	at, err := c.Servers[stopped].Conn()
	if err != nil {
		t.Fatalf("connect to the member whose copies stopped: %v", err)
	}
	t.Cleanup(at.Close)
	backUpPastTheCopy(t, at, tracker.Name)
}

// start opens what a node opens at the broker srv as it starts, each to be found made, and answers
// the queue it opened them through, which stops with the case.
func start(t *testing.T, who string, srv *js.Server, cfg js.Config, prefix string) *js.Queue {
	t.Helper()
	leaf, reach := len(cfg.LeafURLs) > 0, coordkv.InProcess
	if leaf {
		reach = coordkv.AcrossLink
	}
	q, err := srv.Client(t.Context())
	if err != nil {
		t.Fatalf("%s: its streams: %v", who, err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	tracker := worklet.Domain{}.Stream()
	if err := q.EnsureDomainStream(t.Context(), js.DomainStream{Name: tracker.Name, Subjects: tracker.Subjects,
		MaxBytes: 256 << 20, Duplicates: tracker.Duplicates}); err != nil {
		t.Fatalf("%s: a log: %v", who, err)
	}
	if _, err := q.DomainLog(t.Context(), tracker.Name); err != nil {
		t.Fatalf("%s: open the log: %v", who, err)
	}
	if ceiling, there, err := q.DomainStreamCeiling(t.Context(), tracker.Name); err != nil || !there || ceiling != 256<<20 {
		t.Fatalf("%s: the log's ceiling = %d, %t, %v; want 256 MiB", who, ceiling, there, err)
	}
	if _, err := coordkv.Open(t.Context(), q.JetStream(), q.JetStream(), coordkv.Config{TTL: 30 * time.Second,
		Clustered: true, Replicas: 3, BucketPrefix: prefix, Reach: reach}); err != nil {
		t.Fatalf("%s: the leases: %v", who, err)
	}
	if _, err := coordkv.OpenFleet(t.Context(), q.JetStream(), coordkv.FleetConfig{
		BucketPrefix: prefix, Replicas: 3, Clustered: true, Reach: reach,
		MaxRateWindow: time.Minute, MaxClaimTTL: 10 * time.Minute,
		LedgerRetention: 10 * time.Minute, FireRetention: 10 * time.Minute,
		FollowRetention: 10 * time.Minute, RebaseRetention: 10 * time.Minute,
		BudgetRetention: coord.BudgetRetention,
		StatusFreshness: 10 * time.Minute, CustodyRetention: 10 * time.Minute,
	}); err != nil {
		t.Fatalf("%s: the fleet's store: %v", who, err)
	}
	files := natsobj.Config{Replicas: 3, Clustered: true, AcrossLink: leaf, MaxBytes: 256 << 20, Explicit: true}
	if leaf {
		files.Window, files.Link = q.LinkWindow(), q.LinkMeter()
	}
	if _, err := natsobj.Open(t.Context(), q.JetStream(), files); err != nil {
		t.Fatalf("%s: the files: %v", who, err)
	}
	return q
}

// backUpPastTheCopy takes a backup over nc of an estate whose own copy of log ends three records
// before the log does, so that it reads on from there.
func backUpPastTheCopy(t *testing.T, nc *nats.Conn, log string) {
	t.Helper()
	client, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	ring := recordseal.OneKey("suite", "a-backup-past-a-stopped-copy")
	signer, err := recordseal.NewSigner(worklet.Domain{}.Name(), ring)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := worklet.EncodeBarrier(statelog.Envelope{Kind: statelog.BarrierKind})
	if err != nil {
		t.Fatal(err)
	}
	var first uint64
	for range 4 {
		ack, err := client.Publish(t.Context(), "crewlet.tracker.log.barrier", signer.Seal(payload))
		if err != nil {
			t.Fatalf("append to the log: %v", err)
		}
		if first == 0 {
			first = ack.Sequence
		}
	}
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "store.db"), store.Options{}, 1)
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO statelog_cursor (stream, generation, seq, stream_created_at, updated_at, applied_fields)
			VALUES (?, 1, ?, ?, 0, '[]')`, log, int64(first), store.EncodeTime(time.Time{}))
		return err
	}); err != nil {
		t.Fatalf("where the estate's copy of the log ends: %v", err)
	}
	fleet := memory.NewFleet()
	service, err := backup.New(backup.Options{
		Store: db, Estate: backup.HoldsReplicated, NodeID: "member", Holds: fleet, Register: fleet, Backups: fleet,
		Conn: nc, API: jsapi.Embedded(), Timing: jsprovision.Clustered(true).Timing(),
		Keyring: ring, Logs: logsOfABackup(log), Now: time.Now, Clock: fleettime.New(time.Now, nil),
	})
	if err != nil {
		t.Fatalf("a backup's service: %v", err)
	}
	manifest, err := service.Take(t.Context(), filepath.Join(t.TempDir(), "backup"))
	if err != nil {
		t.Fatalf("a backup over the member whose copies stopped: %v", err)
	}
	if !slices.ContainsFunc(manifest.Streams, func(s backup.StreamArtifact) bool { return s.Name == log }) {
		t.Errorf("the backup holds %v, not the log", manifest.Streams)
	}
}

// logsOfABackup is log and every log that a table naming a file is written from, without which a backup of a data node is refused.
func logsOfABackup(log string) []string {
	logs := []string{log}
	for _, table := range references.All {
		if table.Log != "" && !slices.Contains(logs, table.Log) {
			logs = append(logs, table.Log)
		}
	}
	return logs
}
