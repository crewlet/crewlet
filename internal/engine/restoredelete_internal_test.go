package engine

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A FORCED RESTORE'S STREAM DELETION IS GIVEN A WRITE'S TERM (#2482). Deleting
// a stream is file-store work a loaded member takes past the client's five
// seconds, and held to them the restore failed while the member was still at
// it. The broker answers the deletion twice the client's bound late; it must
// still succeed, and a stream a second ask finds gone is the first's deletion.
//
// Mutation: delete as one request under the caller's context, and the restore
// fails at the client's bound.
func TestARestoresStreamDeletionIsGivenAWritesTerm(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	srv := startDomainlessBroker(t)
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := natsjs.New(nc, natsjs.WithDefaultTimeout(bound))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const stream = "CREWLET_REPLACED"
	if _, err := js.CreateStream(t.Context(), natsjs.StreamConfig{
		Name: stream, Subjects: []string{"replaced.>"},
	}); err != nil {
		t.Fatalf("create stream: %v", err)
	}
	held := jsapitest.Hold(t, srv, fmt.Sprintf(server.JSApiStreamDeleteT, stream))
	answered := make(chan error, 1)
	go func() {
		r, err := held.Next(t.Context())
		if err == nil {
			time.Sleep(2 * bound) //fixedwait:simulated a loaded member removing the stream's store past its client's bound
			held.Release()
			err = r.Answer()
		}
		answered <- err
	}()
	timing := jsprovision.Clustered(false).Timing()
	timing.AskTerm = 4 * bound
	err = jsapi.DeleteStream(t.Context(), timing, js, stream)
	if aerr := <-answered; aerr != nil {
		t.Fatalf("answer the deletion: %v", aerr)
	}
	if err != nil {
		t.Fatalf("a deletion answered %v in, past its client's %v, failed: %v", 2*bound, bound, err)
	}
	if _, err := js.Stream(t.Context(), stream); !errors.Is(err, natsjs.ErrStreamNotFound) {
		t.Fatalf("the stream after its deletion = %v, want it gone", err)
	}
	if err := jsapi.DeleteStream(t.Context(), timing, js, stream); err != nil {
		t.Fatalf("a deletion of a stream already gone = %v, want the first ask's deletion", err)
	}
}

// startDomainlessBroker is a solo broker with no listener and no JetStream
// domain, whose API requests jsapitest can hold (its package doc).
func startDomainlessBroker(t *testing.T) *server.Server {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		ServerName:        "engine-restoredelete-test",
		JetStream:         true,
		DontListen:        true,
		StoreDir:          brokertest.TempDir(t),
		JetStreamMaxStore: brokertest.StoreMaxBytes,
	})
	if err != nil {
		t.Fatalf("configure the broker: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(30 * time.Second) {
		srv.Shutdown()
		t.Fatal("the broker did not become ready")
	}
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	return srv
}
