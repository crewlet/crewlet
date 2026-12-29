package engine_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// WHAT THE WHOLE FLEET HAS SET GOES BEFORE A NODE'S FILE in what a starting node makes, a later build's new stream above all.
// A stream that is there stays as it is, whichever of the two it has: to change it is the duty's. More copies than the broker
// has servers for, or a size that it has no room for, keep no node from starting.
//
// Mutations: make streams with the file's own; write what the fleet has into the streams that are there; make them with every
// copy, or of the size, that the fleet is to have.
func TestANodeMakesItsStreamsWithWhatTheFleetHasSet(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(brokertest.TempDir(t), "stream")
	start := func() (*engine.Backends, natsjs.JetStream) {
		t.Helper()
		back, err := openBackends(t, bootstrap(t, func(b *config.Bootstrap) {
			brokertest.StoreIn(&b.Stream, dir)
			b.Stream.EventRetentionHours = 24
		}))
		if err != nil {
			t.Fatalf("start the node: %v", err)
		}
		js, err := back.API().Client(back.Conn())
		if err != nil {
			t.Fatal(err)
		}
		return back, js
	}
	ages := func(js natsjs.JetStream) (events, letters time.Duration) {
		t.Helper()
		of := func(name string) time.Duration {
			s, err := js.Stream(t.Context(), name)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			return s.CachedInfo().Config.MaxAge
		}
		return of("CREWLET_EVENTS"), of("CREWLET_DLQ")
	}
	files := func(js natsjs.JetStream) int64 {
		t.Helper()
		s, err := js.Stream(t.Context(), natsobj.Stream)
		if err != nil {
			t.Fatalf("read the files' bucket: %v", err)
		}
		return s.CachedInfo().Config.MaxBytes
	}
	first, js := start()
	size := files(js)
	if events, letters := ages(js); events != 24*time.Hour || letters != 24*time.Hour {
		t.Fatalf("control: with nothing set for the fleet the streams keep %v and %v, want the file's day", events, letters)
	}
	set := coord.FleetSettings{Settings: json.RawMessage(`{"stream":{"event_retention_hours":48,"replicas":3},` +
		`"store":{"objects":{"nats_max_bytes":70368744177664}}}`), By: "alice", ByKind: iam.ActorHuman, At: time.Now()}
	if fleet, err := config.ReadFleetSettings(set.Settings); err != nil || len(fleet.Values()) != 3 {
		t.Fatalf("control: of what the fleet has set a node goes by %v (%v), want all three", fleet.Values(), err)
	}
	if _, ok, err := first.Fleet.SetFleetSettings(t.Context(), set); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	for _, name := range []string{"CREWLET_EVENTS", natsobj.Stream} {
		if err := js.DeleteStream(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	first.Close(t.Context())
	second, js := start()
	defer second.Close(t.Context())
	if events, letters := ages(js); events != 48*time.Hour || letters != 24*time.Hour {
		t.Errorf("the stream it makes keeps %v and the one that was there %v, want the fleet's 48h and what it had", events, letters)
	}
	if again := files(js); again != size || size <= 0 {
		t.Errorf("the bucket it makes is given %d bytes, want the %d that its own file comes to", again, size)
	}
}

// A NODE THAT IS TOLD THAT THE COMPANY'S FILES ARE ON THE BROKER FINDS THEM THERE, though its own file names a bucket. One that isn't told, and
// only sees that the others have them there, is refused as before.
//
// Mutations: go by the file whatever a node is told; go by the record whether it is told or not.
func TestANodeFindsTheFilesOnTheBrokerWhereItIsTold(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(brokertest.TempDir(t), "stream")
	start := func(objects config.StoreObjects) (*engine.Backends, error) {
		t.Helper()
		return openBackends(t, bootstrap(t, func(b *config.Bootstrap) {
			brokertest.StoreIn(&b.Stream, dir)
			b.Store.Objects = objects
		}))
	}
	files := func(back *engine.Backends) *objstore.Store {
		t.Helper()
		store, err := objstore.NewStoreKept(back.Objects, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	first, err := start(config.StoreObjects{})
	if err != nil {
		t.Fatal(err)
	}
	file, err := files(first).Put(t.Context(), strings.NewReader("a file"), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	first.Close(t.Context())

	elsewhere := config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
		Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: "files", PathStyle: true}}
	var mismatch *engine.ObjectStoreMismatchError
	if back, err := start(elsewhere); !errors.As(err, &mismatch) {
		if back != nil {
			back.Close(t.Context())
		}
		t.Fatalf("a node that isn't told starts with %v, want it refused over its own file", err)
	}

	tells, err := start(config.StoreObjects{})
	if err != nil {
		t.Fatal(err)
	}
	record := tells.Objects.Record()
	record.In.Told = true
	if _, ok, err := tells.Fleet.SetObjectBackends(t.Context(), record); err != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
	}
	tells.Close(t.Context())

	told, err := start(elsewhere)
	if err != nil {
		t.Fatalf("a node that is told starts with %v", err)
	}
	defer told.Close(t.Context())
	if is, err := files(told).Stat(t.Context(), file.Key); err != nil || is.Size != file.Size {
		t.Errorf("it finds the file as (%+v, %v), want its %d bytes", is, err, file.Size)
	}
}

// A NODE WHOSE DISK MAY FALL BEHIND GOES BY WHAT THE WHOLE FLEET HAS SET, not by the copies that its own file makes streams
// with, nor by what the streams have still: they come to what is set while it runs.
//
// Mutation: look at the streams that it holds alone.
func TestASyncWindowNeedsTheFleetToKeepThreeCopies(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(brokertest.TempDir(t), "stream")
	first, err := openBackends(t, bootstrap(t, func(b *config.Bootstrap) { brokertest.StoreIn(&b.Stream, dir) }))
	if err != nil {
		t.Fatalf("start the node: %v", err)
	}
	set := coord.FleetSettings{Settings: json.RawMessage(`{"stream":{"replicas":1}}`), By: "alice",
		ByKind: iam.ActorHuman, At: time.Now()}
	if _, ok, err := first.Fleet.SetFleetSettings(t.Context(), set); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	first.Close(t.Context())
	second, err := openBackends(t, bootstrap(t, func(b *config.Bootstrap) {
		brokertest.StoreIn(&b.Stream, dir)
		b.Stream.Sync, b.Stream.Replicas = "30s", 3
	}))
	if err == nil {
		second.Close(t.Context())
	}
	if err == nil || !strings.Contains(err.Error(), "a stream made now is kept in 1") {
		t.Errorf("its start ends with %v, want it refused by what the fleet has set", err)
	}
}
