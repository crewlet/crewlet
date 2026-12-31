package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
)

const gibibyte = int64(1) << 30

// backedUpStream is a stream of a backup that may hold ceiling bytes and holds so many, kept in one copy.
func backedUpStream(ceiling, holds int64) backup.StreamArtifact {
	return backup.StreamArtifact{Name: "CREWLET_" + fmt.Sprint(ceiling),
		Config: json.RawMessage(fmt.Sprintf(`{"num_replicas":1,"max_bytes":%d}`, ceiling)),
		State:  json.RawMessage(fmt.Sprintf(`{"bytes":%d}`, holds))}
}

// THE BUCKET THAT A BACKUP'S FILES GO INTO MAY HOLD WHAT A NODE GIVES ONE THAT IT MAKES, or half as much again as the files
// where that is more, and leaves the coordination records their room unless the files want that too. What the broker would
// refuse part way is refused, saying what to change; what it would take isn't, to the byte.
//
// Mutations: give the bucket all there is; let it take the records' room at once; count the files' bytes alone; refuse
// what just fits.
func TestABucketForRestoredFilesHasRoomForThem(t *testing.T) {
	t.Parallel()
	takes := func(files int64) int64 { return natsobj.RoomFor(1, files) }
	leaves := func(left int64) func(*restoreRoom) { return func(r *restoreRoom) { r.left = left } }
	stands := func(most int64) func(*restoreRoom) { return func(r *restoreRoom) { r.bucket = most } }
	unstated := func(r *restoreRoom) { r.left, r.source = -1, jetstream.BudgetUnstated }
	few := int64(1 << 20)
	for _, tc := range []struct {
		name    string
		files   int64 // How many bytes, in one file.
		streams []backup.StreamArtifact
		written int64 // store.objects.nats_max_bytes.
		room    func(*restoreRoom)
		want    int64
		refused string // What the refusal says to change.
	}{
		{name: "a few files", files: few, want: 16 * gibibyte},
		{name: "many", files: 20 * gibibyte, want: takes(20*gibibyte) + takes(20*gibibyte)/2},
		{name: "more than leave half as much again", files: 50 * gibibyte, want: 63 * gibibyte},
		{name: "so many that they want the records' room", files: 63*gibibyte + gibibyte/4, want: takes(63*gibibyte + gibibyte/4)},
		{name: "as many as there is room for", files: 20 * gibibyte, room: leaves(takes(20 * gibibyte)), want: takes(20 * gibibyte)},
		{name: "a byte more", files: 20 * gibibyte, room: leaves(takes(20*gibibyte) - 1), refused: "store.objects.backend: s3"},

		{name: "beside streams", files: few, streams: []backup.StreamArtifact{backedUpStream(30*gibibyte, 0), backedUpStream(20*gibibyte, 0)},
			want: 13 * gibibyte},
		{name: "beside streams that leave it the least it has", files: few,
			streams: []backup.StreamArtifact{backedUpStream(63*gibibyte, 0)}, want: gibibyte},
		{name: "beside streams that leave it less", files: few,
			streams: []backup.StreamArtifact{backedUpStream(63*gibibyte+1, 0)}, refused: "store.objects.backend: s3"},
		{name: "streams for all there is", streams: []backup.StreamArtifact{backedUpStream(64*gibibyte+1, 0)}, files: few,
			refused: "stream.store_max_bytes"},
		{name: "beside a full stream, which wants no more than it may hold", files: few,
			streams: []backup.StreamArtifact{backedUpStream(40*gibibyte, 40*gibibyte)}, want: 16 * gibibyte},
		{name: "beside one without a ceiling, which reserves nothing", files: few,
			streams: []backup.StreamArtifact{backedUpStream(0, 64*gibibyte)}, want: 16 * gibibyte},
		{name: "one without a ceiling that holds more than there is", files: few,
			streams: []backup.StreamArtifact{backedUpStream(0, 64*gibibyte+1)}, refused: "stream.store_max_bytes"},

		{name: "a ceiling that was written", files: few, written: 5 * gibibyte, want: 5 * gibibyte},
		{name: "one that the files don't fit into", files: 5 * gibibyte, written: 5 * gibibyte, refused: "store.objects.nats_max_bytes"},
		{name: "one that the broker has no room for", files: few, written: 65 * gibibyte, refused: "store.objects.backend: s3"},

		{name: "a bucket that is there", files: few, written: 5 * gibibyte, room: stands(3 * gibibyte), want: 3 * gibibyte},
		{name: "one that the files don't fit into any more", files: 3 * gibibyte, room: stands(3 * gibibyte), refused: "max_bytes"},

		{name: "a broker that states no limit", files: 100 * gibibyte, streams: []backup.StreamArtifact{backedUpStream(70*gibibyte, 0)},
			room: unstated, want: takes(100*gibibyte) + takes(100*gibibyte)/2},
	} {
		b := testBootstrap(t)
		b.Store.Objects.NatsMaxBytes = tc.written
		m := backup.Manifest{Streams: tc.streams, Objects: &backup.ObjectArtifact{Dir: "objects", Objects: 1, Bytes: tc.files}}
		room := restoreRoom{limit: 64 * gibibyte, left: 64 * gibibyte, source: jetstream.BudgetServerStore}
		if tc.room != nil {
			tc.room(&room)
		}
		got, err := bucketFor(&b, m, room)
		if tc.refused == "" && (err != nil || got != tc.want) {
			t.Errorf("%s: the bucket may hold %d (%v), want %d", tc.name, got, err, tc.want)
		}
		if tc.refused != "" && (!errors.Is(err, ErrRestoreTarget) || !strings.Contains(err.Error(), tc.refused)) {
			t.Errorf("%s = %v, want it refused, naming %s", tc.name, err, tc.refused)
		}

		// FILES THAT GO ELSEWHERE take no room on the broker, whose streams want theirs all the same.
		wants := error(nil)
		if tc.refused == "stream.store_max_bytes" {
			wants = ErrRestoreTarget
		}
		bucket, rides := b, m
		bucket.Store.Objects.Backend, rides.Objects = config.ObjectBackendS3, &backup.ObjectArtifact{Stream: natsobj.Stream}
		if got, err = bucketFor(&bucket, m, room); got != 0 || !errors.Is(err, wants) {
			t.Errorf("%s, into a bucket of the node's: (%d, %v), want none on the broker and %v", tc.name, got, err, wants)
		}
		if got, err = bucketFor(&b, rides, room); got != 0 || !errors.Is(err, wants) {
			t.Errorf("%s, which a stream brings along: (%d, %v), want no other bucket and %v", tc.name, got, err, wants)
		}
	}
}

// ON A CLUSTER A BACKUP TAKES ITS ROOM ON EVERY SERVER, in as many copies as the cluster keeps, whatever it was kept in: here that was one. A server
// that hasn't the room refuses the restore by its name.
//
// Mutations: count what the backup has in as many copies alone; ask only some of the servers, or none.
func TestABackupHasRoomOnEveryServerOfACluster(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Stream.Replicas = 3
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222", "nats://node-2.example:6222"}}
	m := backup.Manifest{Streams: []backup.StreamArtifact{backedUpStream(30*gibibyte, 0), backedUpStream(20*gibibyte, 0)}}
	enough := restoreServer{Limit: 64 * gibibyte, Left: 50 * gibibyte, Set: jetstream.BudgetServerStore}
	little := enough
	little.Left--
	r := &restoreCluster{}
	for _, tc := range []struct {
		have  map[string]restoreServer
		names string // who hasn't the room
	}{
		{have: map[string]restoreServer{"node-1": enough, "node-2": enough}},
		{have: map[string]restoreServer{"node-1": little, "node-2": enough}, names: "node-1"},
		{have: map[string]restoreServer{"node-1": enough, "node-2": little}, names: "node-2"},
	} {
		err := r.roomOnOthers(&b, m, tc.have)
		if tc.names == "" && err != nil || tc.names != "" && (!errors.Is(err, ErrRestoreTarget) || !strings.Contains(err.Error(), "on "+tc.names+":")) {
			t.Errorf("the room on the others: %v, want it refused for %q", err, tc.names)
		}
	}
}

// BEFORE A NODE'S BROKER RUNS its limit is what it will start under: the one written, or its share of the disk, where all
// that it keeps counts as free, since that goes, and each file once by whatever names. What is still to come onto that disk
// doesn't, nor does what others have in the same directory, which stays.
//
// Mutations: leave out what the broker holds; leave out what is still to come; count what it keeps twice; count all that is
// in the directory.
func TestTheRoomThatABrokerWillStartWithIsKnownBefore(t *testing.T) {
	t.Parallel()
	ctx, b := t.Context(), testBootstrap(t)
	b.Stream.StoreDir = filepath.Join(t.TempDir(), "stream")
	const held = int64(4) << 40 // A file with a hole in it: more than the disk has free.
	holds := func(at ...string) string {
		t.Helper()
		file := filepath.Join(append([]string{b.Stream.StoreDir}, at...)...)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, nil, 0o600), os.Truncate(file, held)); err != nil {
			t.Fatal(err)
		}
		return file
	}
	holds("crewlet.db")
	if room := roomOnceStarted(ctx, &b, 0); room.limit >= unstatedLimit(held) || room.left != room.limit {
		t.Errorf("with a database there that stays there is room for %+v", room)
	}
	block := holds("jetstream", "$G", "streams", "S", "msgs", "2.blk")
	if room := roomOnceStarted(ctx, &b, 0); room.limit < unstatedLimit(held) || room.limit >= unstatedLimit(2*held) || room.left != room.limit ||
		room.source != jetstream.BudgetServerStore || room.bucket != 0 {
		t.Errorf("with %d bytes of streams that go there is room for %+v", held, room)
	}
	if room := roomOnceStarted(ctx, &b, held); room.limit >= unstatedLimit(held) || room.left != room.limit {
		t.Errorf("with as much still to come there is room for %+v", room)
	}
	holds("last-whole", "S", "msgs", "1.blk")
	if err := os.Link(block, filepath.Join(b.Stream.StoreDir, "last-whole", "S", "msgs", "2.blk")); err != nil {
		t.Fatal(err)
	}
	if room := roomOnceStarted(ctx, &b, 0); room.limit < unstatedLimit(2*held) || room.limit >= unstatedLimit(3*held) {
		t.Errorf("with as much kept of whole copies there is room for %+v", room)
	}
	b.Stream.StoreMaxBytes = 5 * gibibyte
	if room := roomOnceStarted(ctx, &b, held); room != (restoreRoom{limit: 5 * gibibyte, left: 5 * gibibyte, source: jetstream.BudgetServerStore}) {
		t.Errorf("a broker told to hold 5 GiB has room for %+v", room)
	}
	b.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://broker.example:4222"}
	if room := roomOnceStarted(ctx, &b, 0); room.left >= 0 || room.source != jetstream.BudgetUnstated {
		t.Errorf("a broker that isn't this node's has room for %+v before it is asked", room)
	}
}

// WHAT A RUNNING BROKER HAS ROOM FOR is its limit less what the streams may hold that a restore leaves there: none on the
// node's own, and on another's each that it doesn't replace, of which the files' bucket is said by itself. One that rests
// has no size to hold them to, since it is given one with the files.
//
// Mutations: count what goes; count nothing on another's broker; take a bucket that goes for one that stays, or one that
// rests for one of that size.
func TestTheRoomOnABrokerIsWhatARestoreLeavesOfIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limit := brokertest.StoreMaxBytes
	own, external, unstated := testBootstrap(t), testBootstrap(t), testBootstrap(t)
	brokertest.StoreIn(&own.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	external.Stream = config.Stream{Type: config.StreamNATS, Token: externaltest.Token,
		URL: externaltest.Start(t, queue.MaxPayloadBytes).URL()}
	unstated.Stream = config.Stream{Type: config.StreamNATS, Token: externaltest.Token,
		URL: externaltest.StartUnstated(t, queue.MaxPayloadBytes).URL()}
	goes := []string{"CREWLET_GOES", "CREWLET_WAS_NEVER_THERE"}
	for _, tc := range []struct {
		name    string
		on      *config.Bootstrap
		replace []string
		bucket  int64 // how much the files' may hold
		want    restoreRoom
	}{
		{"the node's own", &own, goes, 4 * gibibyte, restoreRoom{limit: limit, left: limit, source: jetstream.BudgetServerStore}},
		{"another's", &external, goes, 4 * gibibyte,
			restoreRoom{limit: limit, left: limit - 7*gibibyte, source: jetstream.BudgetAccount, bucket: 4 * gibibyte}},
		{"another's, whose bucket goes", &external, append(slices.Clone(goes), natsobj.Stream), 4 * gibibyte,
			restoreRoom{limit: limit, left: limit - 3*gibibyte, source: jetstream.BudgetAccount}},
		{"another's, whose bucket rests", &external, goes, natsobj.AtRest,
			restoreRoom{limit: limit, left: limit - 3*gibibyte - natsobj.AtRest, source: jetstream.BudgetAccount}},
		{"another's that states no limit", &unstated, goes, 4 * gibibyte,
			restoreRoom{left: -1, source: jetstream.BudgetUnstated, bucket: 4 * gibibyte}},
	} {
		broker, err := openRestoreBroker(ctx, tc.on, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for name, ceiling := range map[string]int64{"CREWLET_GOES": 2 * gibibyte, "ACME_STAYS": 3 * gibibyte, natsobj.Stream: tc.bucket} {
			if _, err = broker.JetStream().CreateOrUpdateStream(ctx, natsjs.StreamConfig{Name: name,
				Subjects: []string{strings.ToLower(name) + ".>"}, Storage: natsjs.FileStorage, MaxBytes: ceiling}); err != nil {
				t.Fatalf("%s: make the stream %s: %v", tc.name, name, err)
			}
		}
		room, err := roomOn(ctx, tc.on, broker, tc.replace)
		if tc.want.limit == 0 && room.limit > 0 {
			tc.want.limit = room.limit // Whatever this node's disk says.
		}
		if err != nil || room != tc.want {
			t.Errorf("%s has room for %+v (%v), want %+v", tc.name, room, err, tc.want)
		}
		broker.Close()
	}
}

// keepsAFile has e store what a seat's run left, and a row name it.
func keepsAFile(t *testing.T, e *Engine, what string) objstore.Object {
	t.Helper()
	ctx, now, turn := t.Context(), time.Now(), uuid.NewString()
	file, err := e.objects.store.Put(ctx, strings.NewReader(what), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	kept, err := e.ExecutorWriter().Capture(ctx, executordomain.Call{By: iam.Actor{Name: "sandbox", Kind: iam.ActorSystem},
		OpID: executordomain.CaptureOpID(now, "ceo", turn, "launch-1", 1)}, executordomain.NewCapture{
		Handle: "ceo", Turn: turn, ConversationKey: "chat:room", Harness: "claude-code", SessionID: "s-1", Object: file,
		ContentKey: "k1", ArchiveFormat: 1, LaunchSeq: 1, CaptureSeq: 1, SeatBudget: 1 << 20})
	if err != nil || kept.Outcome != statelog.OutcomeApplied || !kept.Recorded {
		t.Fatalf("name the file in a row = %+v, %v", kept, err)
	}
	if err = e.WaitReached(ctx, kept.Position); err != nil {
		t.Fatal(err)
	}
	return file
}

// A COMPANY WHOSE FILES WERE IN A BUCKET IS RESTORED ONTO A NODE THAT KEEPS THEM ON ITS BROKER, as one does whose own file says
// nothing of a store: the broker's bucket is made there with the room that a node gives it, and the fleet's record names that
// one alone, whatever others the backup's did as its files were being moved, so that the node starts. A broker with a byte
// less than all of it takes is refused before anything is written, and so is one that starts with less than it seemed to have.
//
// Mutations: judge the room once the first write is done, or before the broker runs alone; make no bucket; leave the record
// as the backup has it.
func TestFilesOutOfABucketAreRestoredOntoTheBroker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := s3fake.Start(t, "files")
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID, b.Coordination.Type = coverageNodeID, config.CoordinationEmbeddedKV
		b.Store.Objects = bucketOn(srv)
	})
	applyIdentityRecord(t, e)
	// AS ITS FILES ARE BEING MOVED: some may still be in the broker's bucket, which this node has by that. Nobody moves them on,
	// or the record would be another one by the time anybody looks.
	e.objects.mover.stop()
	record := inStores(t, bucketOn(srv))
	record.Also = []coord.ObjectBackend{toldEntry(t, config.StoreObjects{})}
	version := recordFiles(t, e.backends.Fleet, record)
	waitFor(t, "the node to reach the broker's bucket too", func() bool {
		is := e.backends.Objects.State()
		return is.Version == version && len(is.Unopened) == 0
	})
	const left = "what a run left"
	file := keepsAFile(t, e, left)
	dir, manifest := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())
	if o := manifest.Objects; o == nil || o.Dir == "" || backupNames(manifest, natsobj.Stream) {
		t.Fatalf("the premise: the backup has the files as %+v, and the broker's bucket: %t", o, backupNames(manifest, natsobj.Stream))
	}

	_, takes, err := manifest.StreamsRoom(1, false)
	if err != nil {
		t.Fatal(err)
	}
	enough := takes + config.NatsObjectsMaxBytesFloor
	onto := func(files config.StoreObjects, limit int64) *config.Bootstrap {
		b := restoreTarget(t, boot)
		b.Store.Objects, b.Stream.StoreMaxBytes = files, limit
		return b
	}
	for name, b := range map[string]*config.Bootstrap{
		"a broker that is a byte too small":       onto(config.StoreObjects{}, enough-1),
		"a bucket that the broker can't make":     onto(config.StoreObjects{NatsMaxBytes: brokertest.StoreMaxBytes}, brokertest.StoreMaxBytes),
		"a broker that is too small for the logs": onto(bucketOn(srv), takes-1),
	} {
		for _, dry := range []bool{true, false} {
			if _, err = Restore(ctx, b, RestoreOptions{From: dir, DryRun: dry}); !errors.Is(err, ErrRestoreTarget) {
				t.Errorf("a restore onto %s (a dry run: %t) = %v, want it refused", name, dry, err)
			}
		}
		wroteNothing(t, b)
	}
	less := onto(bucketOn(srv), brokertest.StoreMaxBytes)
	before := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		less.Stream.StoreMaxBytes = takes - 1 // The bucket is reached once the room was judged, and before the broker starts.
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(before.Close)
	less.Store.Objects.S3.Endpoint = before.URL
	if _, err = Restore(ctx, less, RestoreOptions{From: dir}); !errors.Is(err, ErrRestoreTarget) || errors.Is(err, ErrPartlyRestored) {
		t.Errorf("a restore onto a broker that starts with less than it seemed to have = %v, want it refused before the first write", err)
	}

	was := boot.Store.Objects.Identity()
	for _, tc := range []struct {
		name          string
		b             *config.Bootstrap
		moved, record string
		files         backup.ObjectsRestored
		least, most   int64 // How much the bucket on the broker may hold.
	}{
		{"with just enough room", onto(config.StoreObjects{}, enough), was, "nats", backup.ObjectsRestored{Put: 1}, gibibyte, gibibyte},
		{"with the room of a node", onto(config.StoreObjects{}, brokertest.StoreMaxBytes), was, "nats", backup.ObjectsRestored{Put: 1},
			gibibyte, brokertest.StoreMaxBytes / 4},
		{"back into its bucket", onto(bucketOn(srv), brokertest.StoreMaxBytes), "", was, backup.ObjectsRestored{Held: 1}, 0, 0},
	} {
		report, err := Restore(ctx, tc.b, RestoreOptions{From: dir})
		if err != nil || report.MovedObjectStore != tc.moved || report.Objects != tc.files {
			t.Fatalf("%s: a restore = %v, its files %+v and their record was of %q, want %+v and %q", tc.name, err,
				report.Objects, report.MovedObjectStore, tc.files, tc.moved)
		}
		restored, err := New(ctx, Options{Bootstrap: tc.b, Company: directoryConfig(t)})
		if err != nil {
			t.Fatalf("%s: boot the restored node: %v", tc.name, err)
		}
		held, _, err := restored.backends.Fleet.ObjectBackends(ctx)
		if named := held.Named(); err != nil || len(named) != 1 || restored.backends.objectsIn() != tc.record {
			t.Errorf("%s: the files are in %s by a record of %d stores (%v), want %s alone", tc.name,
				restored.backends.objectsIn(), len(named), err, tc.record)
		}
		var is []byte
		stored, err := restored.OpenObject(ctx, file)
		if err == nil {
			is, err = io.ReadAll(stored)
			_ = stored.Close()
		}
		if err != nil || string(is) != left {
			t.Errorf("%s: the file reads %q (%v), want %q", tc.name, is, err, left)
		}
		most := int64(0)
		if bucket, err := jetStreamOf(t, restored.backends).Stream(ctx, natsobj.Stream); err == nil {
			most = bucket.CachedInfo().Config.MaxBytes
		} else if !errors.Is(err, natsjs.ErrStreamNotFound) {
			t.Errorf("%s: ask for the broker's bucket: %v", tc.name, err)
		}
		if most < tc.least || most > tc.most {
			t.Errorf("%s: the broker's bucket may hold %d bytes, want %d to %d", tc.name, most, tc.least, tc.most)
		}
		restored.Stop(context.Background())
	}
}

// A BUCKET THAT RESTS TAKES THE FILES OF A COMPANY THAT IS RESTORED ONTO ITS BROKER, as where they had left it for a provider's and are to go into the
// broker's own again: it is given as much room as a node gives one that it makes, before the first of them goes there.
//
// Mutations: hold the files to what it keeps at rest; leave it as small as that; give it no more than they need.
func TestABucketAtRestTakesRestoredFiles(t *testing.T) {
	t.Parallel()
	ctx, srv, bucket := t.Context(), externaltest.Start(t, queue.MaxPayloadBytes), s3fake.Start(t, "files")
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID, b.Coordination.Type = coverageNodeID, config.CoordinationEmbeddedKV
		b.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
		b.Store.Objects = bucketOn(bucket)
	})
	applyIdentityRecord(t, e)
	file := keepsAFile(t, e, "what a run left")
	js := jetStreamOf(t, e.backends)
	if _, err := natsobj.Open(ctx, js, natsobj.Config{Replicas: 1, MaxBytes: natsobj.AtRest}); err != nil {
		t.Fatal(err)
	}
	dir, _ := backUp(t, e)
	target := restoreTarget(t, *e.boot)
	target.Stream, target.Store.Objects = e.boot.Stream, config.StoreObjects{}
	e.StopInstead() // By what runs it, so that nobody waits for it.
	e.Stop(context.Background())

	report, err := Restore(ctx, target, RestoreOptions{From: dir})
	if err != nil || report.Objects != (backup.ObjectsRestored{Put: 1}) {
		t.Fatalf("a restore onto it = %v, and its files %+v, want the one of them put there", err, report.Objects)
	}
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	most, err := mayHold(ctx, broker, natsobj.Stream)
	if err != nil || most < config.NatsObjectsMaxBytesFloor {
		t.Errorf("it may hold %d bytes by then (%v), want as many as a new one", most, err)
	}
	restored, err := natsobj.Bind(ctx, broker.JetStream(), natsobj.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if is, err := restored.Stat(ctx, file.Key.Name()); err != nil || is.Size != file.Size {
		t.Errorf("the file is there as %+v (%v), want its %d bytes", is, err, file.Size)
	}
}
