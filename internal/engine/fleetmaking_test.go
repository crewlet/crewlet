package engine_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// WHAT THE WHOLE FLEET HAS SET GOES BEFORE A NODE'S FILE in what a starting node makes, a later build's new stream above all.
// A stream that is there stays as it is, whichever of the two it has: to change it is the duty's. More copies than the broker
// has servers for keep no node from starting.
//
// Mutations: make streams with the file's own; write what the fleet has into the streams that are there; make them with every
// copy that the fleet is to have.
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
	first, js := start()
	if events, letters := ages(js); events != 24*time.Hour || letters != 24*time.Hour {
		t.Fatalf("control: with nothing set for the fleet the streams keep %v and %v, want the file's day", events, letters)
	}
	set := coord.FleetSettings{Settings: json.RawMessage(`{"stream":{"event_retention_hours":48,"replicas":3}}`), By: "alice",
		ByKind: iam.ActorHuman, At: time.Now()}
	if _, ok, err := first.Fleet.SetFleetSettings(t.Context(), set); err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	if err := js.DeleteStream(t.Context(), "CREWLET_EVENTS"); err != nil {
		t.Fatal(err)
	}
	first.Close(t.Context())
	second, js := start()
	defer second.Close(t.Context())
	if events, letters := ages(js); events != 48*time.Hour || letters != 24*time.Hour {
		t.Errorf("the stream it makes keeps %v and the one that was there %v, want the fleet's 48h and what it had", events, letters)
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
