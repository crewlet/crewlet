package backup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

const (
	logStream   = "CREWLET_PROBE_LOG"
	probeBucket = "crewlet_probe"
	// probeBucketStream is the stream JetStream keeps the bucket in, the name a
	// manifest lists it under.
	probeBucketStream = "KV_" + probeBucket
	records           = 1000
	consumed          = 300
	// probeHeader is a header every record carries beside its operation id,
	// so a restore that kept the id and lost the rest of a record's headers
	// is seen.
	probeHeader = "Crewlet-Probe"
	// duplicates is the log's duplicate window: wider than any run of this
	// test however loaded the machine, so every retry below is inside it
	// and only the restored stream's own window can collapse one.
	duplicates = 30 * time.Minute
)

// opID is record i's operation id, the Nats-Msg-Id a state log publishes every
// append under.
func opID(i int) string { return fmt.Sprintf("op-%04d", i) }

// broker starts a solo JetStream with NO LISTENER, in the fleet's domain, as
// every embedded member runs — a restore has to be asked inside the process
// for exactly the reason a snapshot does.
func broker(t *testing.T, name string) *nats.Conn {
	t.Helper()
	return brokerIn(t, name, brokertest.TempDir(t)).conn
}

// soloBroker is one running broker and the connection to it.
type soloBroker struct {
	ns   *server.Server
	conn *nats.Conn
}

// brokerIn is [broker] on the store directory dir, so the broker can be
// stopped and started again on what it stored — the start of a node whose
// broker was restored for that purpose.
func brokerIn(t *testing.T, name, dir string) soloBroker {
	t.Helper()
	return brokerFor(t, name, dir, brokertest.StoreMaxBytes)
}

// brokerFor is [brokerIn] whose streams may reserve no more than most between them.
func brokerFor(t *testing.T, name, dir string, most int64) soloBroker {
	t.Helper()
	ns, err := server.NewServer(&server.Options{
		ServerName:        name,
		JetStream:         true,
		JetStreamDomain:   jsapi.Domain,
		Port:              -1,
		DontListen:        true,
		StoreDir:          dir,
		JetStreamMaxStore: most,
	})
	if err != nil {
		t.Fatalf("configure the broker %s: %v", name, err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(30 * time.Second) {
		ns.Shutdown()
		t.Fatalf("the broker %s did not become ready", name)
	}
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	conn, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatalf("connect to the broker %s: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return soloBroker{ns: ns, conn: conn}
}

// stop closes the connection and shuts the broker down, waiting until it has.
func (b soloBroker) stop() {
	b.conn.Close()
	b.ns.Shutdown()
	b.ns.WaitForShutdown()
}

// publishOp appends one record under the operation id id, as a state log
// appends, and answers the broker's acknowledgement.
func publishOp(ctx context.Context, t *testing.T, conn *nats.Conn, id string) *jetstream.PubAck {
	t.Helper()
	ack, err := backup.SetupClient(t, conn).PublishMsg(ctx, &nats.Msg{
		Subject: "crewlet.probe.log.a", Data: []byte("operation " + id),
	}, jetstream.WithMsgID(id))
	if err != nil {
		t.Fatalf("publish operation %s: %v", id, err)
	}
	return ack
}

// source is what the restore has to bring back: a log of a thousand records
// across two subjects, stamped by its create as the engine's queue stamps every
// stream, each record published as a state log publishes an append — under its
// operation id (Nats-Msg-Id), with a header of its own beside it; a durable
// reader that has acknowledged the first three hundred; and a
// coordination-shaped bucket holding a key written twice. It answers the
// bucket key's revision.
func source(t *testing.T, conn *nats.Conn) uint64 {
	t.Helper()
	ctx := t.Context()
	js := backup.SetupClient(t, conn)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:       logStream,
		Subjects:   []string{"crewlet.probe.log.>"},
		Storage:    jetstream.FileStorage,
		Duplicates: duplicates,
		Metadata:   statelog.StampCreatedAt(nil, time.Now()),
	}); err != nil {
		t.Fatalf("create the log: %v", err)
	}
	for i := range records {
		msg := &nats.Msg{
			Subject: []string{"crewlet.probe.log.a", "crewlet.probe.log.b"}[i%2],
			Data:    fmt.Appendf(nil, "record-%d", i),
			Header:  nats.Header{probeHeader: []string{fmt.Sprintf("value-%d", i)}},
		}
		ack, err := js.PublishMsg(ctx, msg, jetstream.WithMsgID(opID(i)))
		if err != nil {
			t.Fatalf("publish record %d: %v", i, err)
		}
		if ack.Sequence != uint64(i+1) || ack.Duplicate {
			t.Fatalf("record %d landed at %d (duplicate %v), want %d", i, ack.Sequence,
				ack.Duplicate, i+1)
		}
	}
	reader, err := js.CreateConsumer(ctx, logStream, jetstream.ConsumerConfig{
		Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("create the reader: %v", err)
	}
	batch, err := reader.Fetch(consumed, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	read := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge record %d: %v", read, err)
		}
		read++
	}
	if read != consumed {
		t.Fatalf("the reader was handed %d records, want %d", read, consumed)
	}

	kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: probeBucket})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Create(ctx, "lease", []byte("first holder")); err != nil {
		t.Fatalf("create the key: %v", err)
	}
	revision, err := kv.Put(ctx, "lease", []byte("second holder"))
	if err != nil {
		t.Fatalf("put the key: %v", err)
	}
	return revision
}

// backUp takes a backup of conn's streams through internal/backup's own
// snapshot — the artefact a restore is handed — and answers its directory
// and manifest.
func backUp(t *testing.T, conn *nats.Conn) (string, backup.Manifest) {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	fleet := memory.NewFleet()
	service, err := backup.New(backup.Options{
		Store: db, Estate: backup.HoldsNodeOnly, Conn: conn, API: jsapi.Embedded(), Timing: soloTiming,
		NodeID: "restore-probe", Holds: fleet, Register: fleet, Backups: fleet, Clock: fleettime.New(nil, nil),
	})
	if err != nil {
		t.Fatalf("backup.New: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "backup")
	manifest, err := service.Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("take the backup: %v", err)
	}
	return dir, manifest
}

func snapshotted(ctx context.Context, t *testing.T, conn *nats.Conn, name string) *jetstream.StreamInfo {
	t.Helper()
	s, err := backup.SetupClient(t, conn).Stream(ctx, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return s.CachedInfo()
}

// A RESTORED STREAM HOLDS WHAT WAS SNAPSHOTTED: every record at its own
// sequence with its subject, headers, body and storage instant, the duplicate
// window the Nats-Msg-Id headers rebuild (at restore and next start), the
// stream's identity, a durable reader's position, and a bucket's revisions.
//
// Rows name records by sequence and the checkpoint by the broker's instant.
// Rows are keyed to the stream's identity, which the broker does NOT keep (it
// dates a restored stream to the restore), so it is the creator's stamp,
// carried in the configuration the restore hands back. A mailbox restored at
// its first record redelivers everything acknowledged. Create-only and
// compare-and-set records are judged by revision, so other revisions take a
// create over a live record.
func TestARestoredStreamHoldsWhatWasSnapshotted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	src := broker(t, "source")
	revision := source(t, src)
	dir, manifest := backUp(t, src)

	dstDir := brokertest.TempDir(t)
	restored := brokerIn(t, "restored", dstDir)
	dst := restored.conn
	if _, err := backup.Unverified(dir, manifest).RestoreStreams(ctx, dst, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil); err != nil {
		t.Fatalf("restore: %v", err)
	}

	before, after := snapshotted(ctx, t, src, logStream), snapshotted(ctx, t, dst, logStream)
	if after.State.FirstSeq != before.State.FirstSeq || after.State.LastSeq != before.State.LastSeq ||
		after.State.Msgs != before.State.Msgs {
		t.Fatalf("the restored log holds %d..%d (%d records), the snapshotted one %d..%d (%d)",
			after.State.FirstSeq, after.State.LastSeq, after.State.Msgs,
			before.State.FirstSeq, before.State.LastSeq, before.State.Msgs)
	}
	original, err := statelog.StreamCreatedAt(before)
	if err != nil {
		t.Fatalf("identify the snapshotted log: %v", err)
	}
	restoredAt, err := statelog.StreamCreatedAt(after)
	if err != nil {
		t.Fatalf("identify the restored log: %v", err)
	}
	if !restoredAt.Equal(original) {
		t.Fatalf("the restored log is identified as created at %v and the snapshotted one at "+
			"%v — every node restored from this backup would refuse its own log as recreated",
			restoredAt, original)
	}
	sameRecords(ctx, t, backup.SetupClient(t, src), backup.SetupClient(t, dst), before.State.LastSeq)

	// THE DUPLICATE WINDOW IS REBUILT AT THE RESTORE: an operation the
	// restored log holds, repeated before its broker has started again,
	// collapses onto the record it landed as. A fact about the server
	// (nats-server 2.15.3 rebuilds it when the restore ends; 2.15.0 did not
	// until the broker next started) pinned here because the package doc and
	// the runbook's paragraph on the window rest on it: the day it stops
	// holding, both have to say a restored stream serves without a window
	// until its broker starts again.
	probe := publishOp(ctx, t, dst, opID(records-1))
	if !probe.Duplicate || probe.Sequence != records {
		t.Fatalf("operation %s repeated on the stream just restored answered sequence %d "+
			"(duplicate %v), want the duplicate at %d — the server no longer rebuilds a "+
			"restored stream's duplicate window at the restore, so the package doc and the "+
			"runbook's paragraph saying it does are stale", opID(records-1), probe.Sequence,
			probe.Duplicate, records)
	}

	// AND IT IS STILL THERE ONCE THE BROKER STARTS AGAIN on what it restored,
	// as a node's does: an operation repeated inside the window collapses onto
	// the record it landed as, the identity is the one the restore kept, and a
	// new operation is appended where the log ends.
	restored.stop()
	restored = brokerIn(t, "restored", dstDir)
	dst = restored.conn
	const retried = records / 2
	if ack := publishOp(ctx, t, dst, opID(retried)); !ack.Duplicate || ack.Sequence != retried+1 {
		t.Fatalf("operation %s repeated on the restored log answered sequence %d "+
			"(duplicate %v), want the duplicate at %d — the restored log has no "+
			"duplicate window over the records it holds, so an append repeated "+
			"inside it lands twice", opID(retried), ack.Sequence, ack.Duplicate, retried+1)
	}
	if ack := publishOp(ctx, t, dst, opID(records)); ack.Duplicate || ack.Sequence != records+1 {
		t.Fatalf("a new operation on the restored log answered sequence %d (duplicate "+
			"%v), want %d", ack.Sequence, ack.Duplicate, records+1)
	}
	if again, err := statelog.StreamCreatedAt(snapshotted(ctx, t, dst, logStream)); err != nil ||
		!again.Equal(original) {
		t.Fatalf("started again, the restored log is identified as created at %v (%v), "+
			"the snapshotted one at %v", again, err, original)
	}

	reader, err := backup.SetupClient(t, dst).Consumer(ctx, logStream, "reader")
	if err != nil {
		t.Fatalf("the restored log has no reader: %v", err)
	}
	if got := reader.CachedInfo().AckFloor.Stream; got != consumed {
		t.Fatalf("the restored reader has acknowledged through %d, want %d — a restored "+
			"mailbox would deliver what it had already handed over", got, consumed)
	}

	kv, err := backup.SetupClient(t, dst).KeyValue(ctx, probeBucket)
	if err != nil {
		t.Fatalf("the restored broker has no bucket: %v", err)
	}
	entry, err := kv.Get(ctx, "lease")
	if err != nil {
		t.Fatalf("read the restored key: %v", err)
	}
	if entry.Revision() != revision || string(entry.Value()) != "second holder" {
		t.Fatalf("the restored key is %q at revision %d, want %q at %d",
			entry.Value(), entry.Revision(), "second holder", revision)
	}
	if _, err := kv.Create(ctx, "lease", []byte("an usurper")); !errors.Is(err, jetstream.ErrKeyExists) {
		t.Fatalf("a create over the restored key = %v, want ErrKeyExists", err)
	}
	if _, err := kv.Update(ctx, "lease", []byte("third holder"), revision); err != nil {
		t.Fatalf("a compare-and-set at the restored revision was refused: %v", err)
	}
}

// sameRecords holds every record of two logs to one another: subject, headers,
// body and the broker's storage instant, at every sequence through last.
func sameRecords(ctx context.Context, t *testing.T, a, b jetstream.JetStream, last uint64) {
	t.Helper()
	sa, err := a.Stream(ctx, logStream)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.Stream(ctx, logStream)
	if err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= last; seq++ {
		want, err := sa.GetMsg(ctx, seq)
		if err != nil {
			t.Fatalf("read snapshotted record %d: %v", seq, err)
		}
		got, err := sb.GetMsg(ctx, seq)
		if err != nil {
			t.Fatalf("read restored record %d: %v", seq, err)
		}
		if got.Subject != want.Subject || !bytes.Equal(got.Data, want.Data) || !got.Time.Equal(want.Time) {
			t.Fatalf("restored record %d is %s %q at %v, the snapshotted one %s %q at %v",
				seq, got.Subject, got.Data, got.Time, want.Subject, want.Data, want.Time)
		}
		// THE HEADERS, the operation id among them — and never vacuously: a
		// snapshotted record without its own is a source this case did not
		// build.
		if want.Header.Get(jetstream.MsgIDHeader) == "" || want.Header.Get(probeHeader) == "" {
			t.Fatalf("snapshotted record %d carries headers %v, want its operation id "+
				"and %s", seq, want.Header, probeHeader)
		}
		if !maps.EqualFunc(got.Header, want.Header, slices.Equal) {
			t.Fatalf("restored record %d carries headers %v, the snapshotted one %v",
				seq, got.Header, want.Header)
		}
	}
}

// A BROKER TAKES EVERY STREAM OF A BACKUP WHERE IT MAY RESERVE ALL THAT EACH MAY HOLD, and besides what one without a ceiling
// holds: to the byte, so that a restore that asks first refuses none that would take them and tries none that wouldn't. How
// full a stream is counts for nothing beside its ceiling.
//
// Mutations: count what a stream holds beside its ceiling; leave out the one without one, or reserve for it.
func TestTheRoomThatStreamsNeedIsWhatABrokerWants(t *testing.T) {
	t.Parallel()
	const ceiling, piece = int64(8 << 20), 128 << 10
	src := broker(t, "source")
	js := backup.SetupClient(t, src)
	for _, s := range []struct {
		name         string
		most, pieces int64
	}{{"CREWLET_EMPTY", ceiling, 0}, {"OBJ_crewlet_full", ceiling, 56}, {"OBJ_crewlet_open", -1, 8}} {
		if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: s.name, Subjects: []string{s.name + ".>"},
			Storage: jetstream.FileStorage, MaxBytes: s.most}); err != nil {
			t.Fatal(err)
		}
		for i := range s.pieces {
			if _, err := js.Publish(t.Context(), s.name+".piece", bytes.Repeat([]byte{byte(i)}, piece)); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir, m := backUp(t, src)
	needs, takes, err := m.StreamsRoom()
	if open := needs - takes; err != nil || takes != 2*ceiling || open < 8*piece || open > 9*piece {
		t.Fatalf("StreamsRoom = (%d, %d, %v), want the %d that two may hold, and beside that what the third does", needs, takes, err, 2*ceiling)
	}
	onto := func(most int64) (soloBroker, error) {
		dst := brokerFor(t, "restored", brokertest.TempDir(t), most)
		_, err := backup.Unverified(dir, m).RestoreStreams(t.Context(), dst.conn, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil)
		return dst, err
	}
	if _, refused := onto(needs - 1); refused == nil {
		t.Errorf("a broker with less than the %d bytes took them all", needs)
	}
	dst, err := onto(needs)
	if err != nil {
		t.Fatalf("onto a broker with the %d bytes: %v", needs, err)
	}
	if is, err := dst.ns.Jsz(&server.JSzOptions{}); err != nil || is.ReservedStore != uint64(takes) {
		t.Errorf("the broker has reserved %+v (%v) for them, want %d bytes", is, err, takes)
	}
}

// A STREAM GOES BACK IN AS MANY COPIES AS THE RESTORE SAYS, whatever it was kept in: one server keeps one copy, and refuses more. How many
// there were is still read from the backup, for whoever is told, and what the streams take is counted of them all.
//
// Mutations: restore each as the backup has it; take a number that no stream can have; say how many copies the first has.
func TestAStreamGoesBackInAsManyCopiesAsTheRestoreSays(t *testing.T) {
	t.Parallel()
	const ceiling = int64(8 << 20)
	src := broker(t, "source")
	js := backup.SetupClient(t, src)
	for _, name := range []string{"CREWLET_ONE", "CREWLET_TWO"} {
		if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"},
			Storage: jetstream.FileStorage, MaxBytes: ceiling}); err != nil {
			t.Fatal(err)
		}
	}
	dir, m := backUp(t, src)
	if copies, err := m.StreamsCopies(); err != nil || copies != 1 {
		t.Fatalf("StreamsCopies = (%d, %v), want 1", copies, err)
	}
	var config map[string]any
	if err := json.Unmarshal(m.Streams[1].Config, &config); err != nil {
		t.Fatal(err)
	}
	config["num_replicas"] = 3
	three, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	m.Streams[1].Config = three

	if copies, err := m.StreamsCopies(); err != nil || copies != 3 {
		t.Errorf("StreamsCopies = (%d, %v) with one that was kept in 3", copies, err)
	}
	if needs, takes, err := m.StreamsRoom(); err != nil || needs != 2*ceiling || takes != 2*ceiling {
		t.Errorf("StreamsRoom = (%d, %d, %v), want what both may hold", needs, takes, err)
	}
	for copies, taken := range map[int]bool{-1: false, 0: false, 1: true, 3: false} {
		onto := broker(t, fmt.Sprint("restored-", copies))
		_, err := backup.Unverified(dir, m).RestoreStreams(t.Context(), onto, jsapi.Embedded(), copies, backup.Onto{Servers: 1}, nil)
		if (err == nil) != taken {
			t.Errorf("one server given %d copies of each = %v, want them taken: %t", copies, err, taken)
		}
		for _, name := range []string{"CREWLET_ONE", "CREWLET_TWO"} {
			switch stream, err := backup.SetupClient(t, onto).Stream(t.Context(), name); {
			case !taken && !errors.Is(err, jetstream.ErrStreamNotFound):
				t.Errorf("%s is there (%v) after a restore of %d copies that was refused", name, err, copies)
			case taken && err != nil:
				t.Errorf("read %s, restored in one copy: %v", name, err)
			case taken && stream.CachedInfo().Config.Replicas != 1:
				t.Errorf("%s is kept in %d copies, want 1", name, stream.CachedInfo().Config.Replicas)
			}
		}
	}
	if copies, err := (backup.Manifest{}).StreamsCopies(); err != nil || copies != 0 {
		t.Errorf("StreamsCopies = (%d, %v) of a backup without streams", copies, err)
	}
}

// WHAT A RESTORE REFUSES.
//
// A restore creates its streams, so one into a broker already holding the
// stream is refused by name; and a stream that does not end where the manifest
// says its snapshot ended is refused naming both, since that figure is the one
// any restore must keep.
func TestARestoreRefusesWhatItCannotRestoreWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	src := broker(t, "source")
	source(t, src)
	dir, manifest := backUp(t, src)

	t.Run("a stream the broker already holds", func(t *testing.T) {
		t.Parallel()
		dst := broker(t, "occupied")
		if _, err := backup.Unverified(dir, manifest).RestoreStreams(ctx, dst, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil); err != nil {
			t.Fatalf("the first restore: %v", err)
		}
		_, err := backup.Unverified(dir, manifest).RestoreStreams(ctx, dst, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil)
		if err == nil || !slices.ContainsFunc(manifest.Streams, func(a backup.StreamArtifact) bool { return strings.Contains(err.Error(), a.Name) }) {
			t.Fatalf("a restore over streams the broker holds = %v, want a refusal naming one", err)
		}
	})

	t.Run("a snapshot changed since it was verified", func(t *testing.T) {
		t.Parallel()
		dst := broker(t, "changed")
		changed := filepath.Join(t.TempDir(), "backup")
		if err := os.CopyFS(changed, os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		var file string
		for _, a := range manifest.Streams {
			if a.Name == logStream {
				file = filepath.Join(changed, a.File)
			}
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		body[len(body)/2] ^= 0xff
		if err := os.WriteFile(file, body, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = backup.Unverified(changed, manifest).RestoreStreams(ctx, dst, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil)
		if !errors.Is(err, backup.ErrUnverified) || !strings.Contains(err.Error(), logStream) {
			t.Fatalf("a restore of a snapshot changed since it was verified = %v, want "+
				"ErrUnverified naming %s", err, logStream)
		}
		if _, err := backup.SetupClient(t, dst).Stream(ctx, logStream); !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatalf("the broker kept the changed snapshot's stream: %v", err)
		}
	})

	t.Run("a stream ending elsewhere than its snapshot", func(t *testing.T) {
		t.Parallel()
		dst := broker(t, "short")
		tampered := manifest
		tampered.Streams = append([]backup.StreamArtifact(nil), manifest.Streams...)
		for i, artifact := range tampered.Streams {
			if artifact.Name != logStream {
				continue
			}
			var state server.StreamState
			if err := json.Unmarshal(artifact.State, &state); err != nil {
				t.Fatalf("read the log's recorded state: %v", err)
			}
			state.LastSeq++
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			tampered.Streams[i].State = raw
		}
		_, err := backup.Unverified(dir, tampered).RestoreStreams(ctx, dst, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil)
		want := fmt.Sprintf("its snapshot ended at %d", records+1)
		if err == nil || !strings.Contains(err.Error(), logStream) || !strings.Contains(err.Error(), want) {
			t.Fatalf("a restore ending short of its recorded snapshot = %v, want a refusal "+
				"naming %s and %q", err, logStream, want)
		}
	})
}
