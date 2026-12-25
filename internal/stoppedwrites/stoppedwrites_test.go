package stoppedwrites_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// A BROKER THAT SWITCHED ITS STREAMS OFF WRITES NONE, as nats-server does by itself on a
// full disk: its check then ends before any stream. A stopped one says nothing.
//
// Mutation: ask the check alone.
func TestABrokerThatSwitchedItsStreamsOffWritesNone(t *testing.T) {
	t.Parallel()
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, NoSigs: true,
		StoreDir: brokertest.TempDir(t), JetStreamMaxStore: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("a broker: %v", err)
	}
	t.Cleanup(ns.Shutdown)
	ns.Start()
	if !ns.ReadyForConnections(30 * time.Second) {
		t.Fatal("the broker never came up")
	}
	if got, err := stoppedwrites.Read(ns); err != nil || len(got) != 0 {
		t.Fatalf("a broker without a stream: %+v, %v; want nothing", got, err)
	}
	if got, stopped := stoppedwrites.ReadList(ns); stopped {
		t.Fatalf("its list of streams: %+v, want it written", got)
	}
	if err := ns.ShutdownJetStream(); err != nil {
		t.Fatalf("switch the streams off: %v", err)
	}
	if got, err := stoppedwrites.Read(ns); err != nil || len(got) != 1 || got[0].Scope != stoppedwrites.Broker {
		t.Errorf("with the streams off: %+v, %v; want the broker", got, err)
	}
	if got, stopped := stoppedwrites.ReadList(ns); !stopped || got.Scope != stoppedwrites.Broker {
		t.Errorf("its list with the streams off: %+v, %t; want the broker", got, stopped)
	}
	ns.Shutdown()
	if got, err := stoppedwrites.Read(ns); !errors.Is(err, stoppedwrites.ErrUnread) || len(got) != 0 {
		t.Errorf("a stopped broker: %+v, %v; want ErrUnread", got, err)
	}
	if got, stopped := stoppedwrites.ReadList(ns); stopped {
		t.Errorf("the list of a stopped broker: %+v, want nothing said", got)
	}
}
