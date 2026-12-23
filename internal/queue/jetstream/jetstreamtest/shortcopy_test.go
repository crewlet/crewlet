package jetstreamtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A MEMBER WHOSE COPY LOST MESSAGES DOESN'T KEEP A STREAM'S LEAD. It rejoins with the last
// sequence every other member has, so the broker elects it and never refills it, and as the
// leader it takes a create over a key another member still holds (crewlet/crewlet#3267).
// Here the member that lost the block with every held key is handed the lead on purpose: it
// gives it up by itself, and every held key is still held.
//
// NOT PARALLEL, as TestARestartedMemberRejoinsAsItself isn't: the member comes back on the
// route port it had.
//
// Mutation: hand nothing over in shortcopy's record.look, and the short member keeps the
// lead.
func TestAMemberWhoseCopyIsShortGivesUpTheLead(t *testing.T) {
	const bucket, stream, claims = "short_claims", "KV_short_claims", 50
	c := StartCluster(t, 3, js.Config{})
	conn, api := memberAPI(t, c, 0)
	kv, err := api.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3})
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	for i := range claims {
		if _, err := kv.Create(t.Context(), fmt.Sprint("claim", i), []byte("node-a")); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	// Past one block file (8 MiB), so the claims' block is not the one being written.
	for i := range 90 {
		if _, err := kv.Put(t.Context(), fmt.Sprint("busy", i%30), bytes.Repeat([]byte("b"), 100<<10)); err != nil {
			t.Fatalf("fill the bucket: %v", err)
		}
	}
	elected := make(chan string, 64)
	if _, err := conn.Subscribe(server.JSAdvisoryStreamLeaderElectedPre+"."+stream, func(m *nats.Msg) {
		var adv server.JSStreamLeaderElectedAdvisory
		if json.Unmarshal(m.Data, &adv) == nil {
			elected <- adv.Leader
		}
	}); err != nil {
		t.Fatalf("listen for elections: %v", err)
	}

	// Not member 0, whose connection the test reads the elections on.
	short := 1
	if c.Servers[short].LeadsStream(stream) {
		short = 2
	}
	name := c.Configs[short].ServerName
	c.StopMember(short)
	blocks, err := filepath.Glob(filepath.Join(c.Configs[short].StoreDir, "jetstream", "*", "streams", stream, "msgs", "1.blk"))
	if err != nil || len(blocks) != 1 {
		t.Fatalf("the member's first block of %s is %q (%v), want one file", stream, blocks, err)
	}
	if err := os.Remove(blocks[0]); err != nil {
		t.Fatal(err)
	}
	c.restartServer(t, short)

	// Asked again until it wins: the group elects it only once it has caught up.
	deadline := time.After(time.Minute) //fixedwait:liveness
	ask := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: name}})
	if err != nil {
		t.Fatal(err)
	}
	led, after := false, ""
	for after == "" {
		select {
		case leader := <-elected:
			if leader == name {
				led = true
			} else if led {
				after = leader
			}
		case <-ask.C:
			if !led {
				if err := conn.PublishRequest(fmt.Sprintf(server.JSApiStreamLeaderStepDownT, stream), conn.NewInbox(), body); err != nil {
					t.Fatalf("ask for %s to lead: %v", name, err)
				}
			}
		case <-deadline:
			t.Fatalf("%s led: %t; a minute later no other member has the lead of %s back", name, led, stream)
		}
	}
	for i := range claims {
		key := fmt.Sprint("claim", i)
		if _, err := kv.Create(t.Context(), key, []byte("node-b")); !errors.Is(err, jetstream.ErrKeyExists) {
			t.Fatalf("a create over the held %s answers %v, want %v", key, err, jetstream.ErrKeyExists)
		}
	}
}

// memberAPI is a connection to member i and its JetStream API.
func memberAPI(t *testing.T, c *Cluster, i int) (*nats.Conn, jetstream.JetStream) {
	t.Helper()
	conn, err := c.Servers[i].Conn()
	if err != nil {
		t.Fatalf("connect to member %d: %v", i, err)
	}
	t.Cleanup(conn.Close)
	api, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("member %d's JetStream: %v", i, err)
	}
	return conn, api
}
