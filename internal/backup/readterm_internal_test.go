package backup

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// A READ PAST THE COPY IS GIVEN A WRITE'S TERM TO BEGIN (#2482). Its ordered
// consumer's create is file-store work a loaded member takes past the client's
// five seconds, and held to them the backup failed while the member was still
// at it. The broker answers the create twice the client's bound late; the read
// must still read every record.
//
// Mutation: create the consumer as one request under the caller's context,
// and the read fails at the client's bound.
func TestAReadPastTheCopyIsGivenAWritesTermToBegin(t *testing.T) {
	t.Parallel()
	const bound = time.Second
	srv, nc := domainlessBroker(t)
	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(bound))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const stream = "CREWLET_READTERM"
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: stream, Subjects: []string{"readterm.>"},
	}); err != nil {
		t.Fatalf("create stream: %v", err)
	}
	for range 3 {
		if _, err := js.Publish(t.Context(), "readterm.record", []byte("r")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	held := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate(stream))
	answered := make(chan error, 1)
	go func() {
		r, err := held.Next(t.Context())
		if err == nil {
			time.Sleep(2 * bound) //fixedwait:simulated a loaded member making the consumer past its client's bound
			held.Release()
			err = r.Answer()
		}
		answered <- err
	}()
	timing := soloTiming
	timing.AskTerm = 4 * bound
	read, err := readRange(t.Context(), js, timing, stream, 0, 3, func(uint64, []byte) error { return nil })
	if aerr := <-answered; aerr != nil {
		t.Fatalf("answer the consumer's create: %v", aerr)
	}
	if err != nil || read != 3 {
		t.Fatalf("a read whose consumer was made %v in, past its client's %v, read %d of 3: %v",
			2*bound, bound, read, err)
	}
}

// domainlessBroker is a solo broker with no listener and no JetStream domain,
// whose API requests jsapitest can hold (its package doc).
func domainlessBroker(t *testing.T) (*server.Server, *nats.Conn) {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		ServerName:        "backup-readterm-test",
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
	nc, err := nats.Connect("", nats.InProcessServer(srv))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return srv, nc
}
