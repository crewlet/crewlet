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
// value is gone from the fleet. So the leader's word that there is none, by itself, is
// never an answer either ([namedByLeader]).
//
// Mutation: write at zero before the first read ([createKey]), and the key holds the
// second value; or answer [jetstream.ErrKeyNotFound] for a leader that names 0.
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
	if _, _, err := openBucket(ctx, via, true, jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3,
		MaxBytes: 100 << 10}); err != nil {
		t.Fatalf("open a three-replica bucket: %v", err)
	}
	kv := bindBucket(ctx, t, via, bucket)
	first, err := createKey(ctx, via, kv, "held", []byte("first"), nil)
	if err != nil {
		t.Fatalf("create the key: %v", err)
	}
	// Files of a bucket this small end at 32 KB, so the key's is not the last one,
	// which a server reads as it starts.
	last := first
	for _, key := range []string{"b", "c", "d"} {
		if last, err = createKey(ctx, via, kv, key, make([]byte, 20<<10), nil); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
	}
	storedEverywhere(t, c, stream, last)

	// UNOPENABLE BEFORE THE MEMBER STARTS, or it still has the file's subjects in
	// memory (for two minutes after their last use), and its check of a write sees
	// the key by them though a read cannot return it. Then it is given the lead.
	c.StopMember(blind)
	mend := brokertest.UnopenableBlock(t, c.Configs[blind].StoreDir, stream, 1)
	c.RestartMember(t, blind)
	// ask is what was answered, or why nobody was heard.
	ask := func(v any, subject string) (reply []byte, heard bool) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		asked, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		msg, err := nc.RequestWithContext(asked, subject+stream, body)
		if err != nil {
			return []byte(err.Error()), false
		}
		return msg.Data, true
	}
	leads := c.Configs[blind].ServerName
	for streamOf(ctx, t, via, stream).Cluster.Leader != leads {
		ask(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: leads}}, "$JS.API.STREAM.LEADER.STEPDOWN.")
		time.Sleep(250 * time.Millisecond) //fixedwait:liveness
	}
	// ASKED AGAIN WHILE THE ANSWER IS ONE THAT PASSES: a leader that has only just taken over can refuse
	// a read, or leave it, until it serves the stream.
	var said server.JSApiMsgGetResponse
	var reply []byte
	serving, over := context.WithTimeout(ctx, 30*time.Second)
	defer over()
	for ; ; time.Sleep(250 * time.Millisecond) { //fixedwait:liveness
		said = server.JSApiMsgGetResponse{}
		var heard bool
		if reply, heard = ask(server.JSApiMsgGetRequest{LastFor: "$KV." + bucket + ".held"}, "$JS.API.STREAM.MSG.GET."); heard {
			if err := json.Unmarshal(reply, &said); err != nil {
				t.Fatalf("the leader answered %s: %v", reply, err)
			}
		}
		passes := !heard || said.Error != nil && server.IsNatsErr(said.Error, server.JSClusterNotAvailErr)
		if !passes || serving.Err() != nil {
			break
		}
	}
	if said.Error == nil || !server.IsNatsErr(said.Error, server.JSNoMessageFoundErr) {
		t.Fatalf("the leader answered %s for a key it cannot read: the case's fault is not there", reply)
	}

	short, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if at, err := createKey(short, via, kv, "held", []byte("second"), nil); !errors.Is(err, jetstream.ErrKeyExists) {
		t.Errorf("a create of the held key = revision %d, %v; want ErrKeyExists, as another member's copy says", at, err)
	}
	asked := settled(via, kv, InProcess, true, positionsHolding)
	if kve, err := namedByLeader(short, asked, "held"); err == nil || errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Errorf("the held key by its leader's word = %v, %v; want that it can't be told", kve, err)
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
