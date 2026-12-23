package kvtest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// Runs names the bucket the sandbox's run records are kept in, for [Unreadable].
const Runs = "sandbox_runs"

// Unreadable is a fleet store whose server holds everything seed wrote and can
// open no file of bucket until mend ([brokertest.Unopenable]). The broker is
// started again between the two, so it has nothing of the bucket in memory; and the
// case fails here unless the server then answers "no message" for every key it
// holds, which is the answer the store under test must not pass on.
func Unreadable(t testing.TB, bucket string, seed func(*kv.FleetStore)) (store *kv.FleetStore, mend func()) {
	t.Helper()
	dir := brokertest.TempDir(t)
	start := func() *js.Server {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the broker: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		return srv
	}
	first := start()
	seed(open(t, client(t, "member", first), kv.InProcess))
	first.Shutdown()

	c := client(t, "member", start())
	store = open(t, c, kv.InProcess)
	stream := "KV_slowleaf_" + bucket
	mend = brokertest.Unopenable(t, dir, stream)
	leader, err := jsapi.NewLeader(c, stream)
	if err != nil {
		t.Fatalf("a reader of %s: %v", stream, err)
	}
	get, err := jsapi.Embedded().Subject(fmt.Sprintf(server.JSApiMsgGetT, stream))
	if err != nil {
		t.Fatalf("the read of a message of %s: %v", stream, err)
	}
	held := 0
	if err := leader.Subjects(t.Context(), "$KV.>", func(page map[string]uint64) error {
		for subject := range page {
			held++
			ask, err := json.Marshal(server.JSApiMsgGetRequest{LastFor: subject})
			if err != nil {
				return err
			}
			reply, err := c.Conn().RequestWithContext(t.Context(), get, ask)
			if err != nil {
				return err
			}
			var said server.JSApiMsgGetResponse
			if err := json.Unmarshal(reply.Data, &said); err != nil {
				return err
			}
			if said.Error == nil || !server.IsNatsErr(said.Error, server.JSNoMessageFoundErr) {
				t.Fatalf("the server answered %s for %s, a message it cannot read: the case's fault is not there",
					reply.Data, subject)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("what %s holds: %v", stream, err)
	}
	if held == 0 {
		t.Fatalf("%s holds nothing, so nothing in it is unread", stream)
	}
	return store, mend
}
