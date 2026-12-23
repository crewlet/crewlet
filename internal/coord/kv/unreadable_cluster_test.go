package kv

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
)

// A CREATE OF A KEY A FLEET HOLDS REPLACES NOTHING WHERE THE LEADER CANNOT READ IT.
// The leader's check that the key holds nothing passes over the message, so a write at
// zero made on it alone goes to every member, and the two that can store it do: the
// value is gone from the fleet.
//
// Mutation: write at zero before the first read ([createKey]), and the key holds the
// second value.
func TestACreateThroughALeaderThatCannotReadTheKeyReplacesNothing(t *testing.T) {
	t.Parallel()
	c := jetstreamtest.StartCluster(t, 3, js.Config{})
	ctx := t.Context()
	client := func(i int) (*nats.Conn, jetstream.JetStream) {
		t.Helper()
		nc, err := c.Servers[i].Conn()
		if err != nil {
			t.Fatalf("member %d: connect: %v", i, err)
		}
		t.Cleanup(nc.Close)
		client, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("member %d: client: %v", i, err)
		}
		return nc, client
	}
	const bucket, blind = "unreadable_create", 1
	const stream = "KV_" + bucket
	nc, via := client(0)
	if _, _, err := openBucket(ctx, via, true, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3}); err != nil {
		t.Fatalf("open a three-replica bucket: %v", err)
	}
	kv := bindBucket(ctx, t, via, bucket)
	first, err := createKey(ctx, via, kv, "held", []byte("first"), nil)
	if err != nil {
		t.Fatalf("create the key: %v", err)
	}
	storedEverywhere(t, c, stream, first)

	// STARTED AGAIN, so it has nothing of the bucket in memory, and given the lead.
	c.StopMember(blind)
	c.RestartMember(t, blind)
	ask := func(v any, subject string) []byte {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		asked, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		reply, err := nc.RequestWithContext(asked, subject+stream, body)
		if err != nil {
			return []byte(err.Error())
		}
		return reply.Data
	}
	leads := c.Configs[blind].ServerName
	for streamOf(ctx, t, via, stream).Cluster.Leader != leads {
		ask(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: leads}}, "$JS.API.STREAM.LEADER.STEPDOWN.")
		time.Sleep(250 * time.Millisecond) //fixedwait:liveness
	}
	mend := brokertest.Unopenable(t, c.Configs[blind].StoreDir, stream)
	var said server.JSApiMsgGetResponse
	reply := ask(server.JSApiMsgGetRequest{LastFor: "$KV." + bucket + ".held"}, "$JS.API.STREAM.MSG.GET.")
	if err := json.Unmarshal(reply, &said); err != nil || said.Error == nil || !server.IsNatsErr(said.Error, server.JSNoMessageFoundErr) {
		t.Fatalf("the leader answered %s for a key it cannot read: the case's fault is not there", reply)
	}

	short, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if at, err := createKey(short, via, kv, "held", []byte("second"), nil); !errors.Is(err, jsapi.ErrUnread) {
		t.Errorf("a create of the held key = revision %d, %v; want ErrUnread", at, err)
	}
	mend()
	read, err := newLeaderReader(via, kv)
	if err != nil {
		t.Fatal(err)
	}
	if kve, err := read.last(ctx, "held"); err != nil || string(kve.Value()) != "first" || kve.Revision() != first {
		t.Errorf("the key holds %v, %v; want the first value, at %d", kve, err, first)
	}
}
