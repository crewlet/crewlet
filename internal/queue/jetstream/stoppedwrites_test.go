package jetstream_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A STREAM THE BROKER REFUSES TO WRITE IS NAMED UNTIL THE BROKER STARTS AGAIN, on a disk
// that is well by then. The writer hears nothing and reads go on, so nothing else says
// so; and the words this goes by are the server's, which a release may change.
//
// Mutations: look for other words; take the disk's repair for the end of it; leave the
// watch off a member.
func TestAStreamNoLongerWrittenIsNamedUntilTheBrokerStartsAgain(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	open := func() (*js.Server, *js.Queue, jetstream.JetStream) {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the broker: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		q, err := srv.Client(t.Context())
		if err != nil {
			t.Fatalf("a client: %v", err)
		}
		api, err := jetstream.New(q.Conn())
		if err != nil {
			t.Fatalf("its API: %v", err)
		}
		return srv, q, api
	}
	srv, q, api := open()
	for _, name := range []string{"FAILS", "WELL"} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"},
			MaxBytes: 64 << 20}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	brokertest.StopWrites(t, api, dir, "FAILS", "FAILS.a", func(err error) bool {
		return errors.Is(err, context.DeadlineExceeded)
	})
	if _, err := api.Publish(t.Context(), "WELL.a", nil); err != nil {
		t.Errorf("a write to the other stream: %v", err)
	}
	if _, err := api.Stream(t.Context(), "FAILS"); err != nil {
		t.Errorf("the stream's information: %v, want it answered as ever", err)
	}
	got := q.StoppedWrites()
	if len(got) != 1 || got[0].Scope != stoppedwrites.Stream || got[0].Stream != "FAILS" || got[0].Copies != 1 {
		t.Fatalf("no longer written: %+v, want FAILS alone, of one copy", got)
	}

	srv.Shutdown()
	_, q, api = open()
	if _, err := api.Publish(t.Context(), "FAILS.a", nil); err != nil {
		t.Errorf("a write once the broker started again: %v", err)
	}
	if got := q.StoppedWrites(); len(got) != 0 {
		t.Errorf("no longer written once the broker started again: %+v, want nothing", got)
	}
}
