package backup

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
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
	read, err := readRange(t.Context(), js, jsapi.Account(), timing, stream, 0, 3,
		func(uint64, []byte) error { return nil })
	if aerr := <-answered; aerr != nil {
		t.Fatalf("answer the consumer's create: %v", aerr)
	}
	if err != nil || read != 3 {
		t.Fatalf("a read whose consumer was made %v in, past its client's %v, read %d of 3: %v",
			2*bound, bound, read, err)
	}
}

// A READ PAST THE COPY WHOSE CONSUMER WAS LOST WITH A MEMBER ASKS FOR ANOTHER, by
// another name, inside a write's term, and has the one it read through removed.
// The broker here has no peers and is asked as one with peers is.
//
// Mutation: ask as a metadata write is asked, and the read fails at its deadline;
// name the consumer once, and the second ask is for the first over; drop nothing,
// and the consumer is still the stream's.
func TestAReadPastTheCopyWhoseConsumerWasLostAsksForAnother(t *testing.T) {
	t.Parallel()
	srv, nc := domainlessBroker(t)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const name = "CREWLET_READLOST"
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{"readlost.>"}})
	if err != nil {
		t.Fatalf("create stream: %v", err)
	}
	if _, err := js.Publish(t.Context(), "readlost.record", []byte("r")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	creates := jsapitest.Hold(t, srv, jsapitest.ConsumerCreate(name))
	ctx, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true)-jsprovision.ReadTerm)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		read, err := readRange(ctx, js, jsapi.Account(), jsprovision.Clustered(true).Timing(), name, 0, 1,
			func(uint64, []byte) error { return nil })
		if err == nil && read != 1 {
			err = fmt.Errorf("read %d records of 1", read)
		}
		done <- err
	}()
	lost, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the read never asked for a consumer: %v", err)
	}
	again, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("a read whose consumer nobody answered for asked for no other: %v", err)
	}
	if lost.Subject() == again.Subject() {
		t.Errorf("the second create asks for the first one's consumer over, on %s", again.Subject())
	}
	if err := again.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the read given its second consumer: %v", err)
	}
	// ASKED UNTIL IT IS GONE, since the read waited for no answer; one never
	// removed stays for minutes.
	deadline := time.Now().Add(30 * time.Second)
	for {
		info, err := stream.Info(t.Context())
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if info.State.Consumers == 0 {
			return
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatal("the read left its consumer on the stream")
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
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
