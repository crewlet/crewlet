package jetstreamtest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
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
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, 0)
	kv := bucketOfClaims(t, api, bucket, claims)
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
	loseFirstBlock(t, c, short, stream)
	c.restartServer(t, short)

	// Asked again until it wins: the group elects it only once it has caught up.
	deadline := time.After(time.Minute)           //fixedwait:liveness
	ask := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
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
				askToLead(t, conn, stream, name)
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

// A WHOLE MEMBER THAT COMES BACK GETS THE LEAD AT ONCE. While it is away the two short ones
// have nobody that holds more, so one leads and lets the claims others hold be taken. Back,
// it gets the lead before the next look of a minute, and back again within that minute it
// does too: a hand-over's limit ends where the member started anew. Judged by the claims
// taken, tried twice a second: a minute's wait gives away a hundred.
//
// NOT PARALLEL, as the case above.
//
// Mutation: find nobody unheard in shortcopy's record, and the first round fails; keep the
// limit through a member's restart, and the second.
func TestAWholeMemberThatComesBackGetsTheLead(t *testing.T) {
	const bucket, stream, whole, claims, tries = "returned_claims", "KV_returned_claims", 0, 75, 25
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, whole)
	bucketOfClaims(t, api, bucket, claims)
	await := func(what string, every time.Duration, ok func() bool) {
		t.Helper()
		deadline := time.After(time.Minute) //fixedwait:liveness
		look := time.NewTicker(every)       //fixedwait:liveness
		defer look.Stop()
		for !ok() {
			select {
			case <-look.C:
			case <-deadline:
				t.Fatalf("waited a minute for %s", what)
			}
		}
	}
	leads := func(member int) bool { return c.Servers[member].LeadsStream(stream) }
	lead := func(member int) {
		t.Helper()
		await(fmt.Sprintf("member %d to lead", member), 500*time.Millisecond, func() bool {
			if !leads(member) {
				askToLead(t, conn, stream, c.Configs[member].ServerName)
			}
			return leads(member)
		})
	}
	// A leader that never compacted its raft log does so when it is elected, and a member
	// that was away then is given its state: elected first while the whole member is away, a
	// short one would make that one as short, and nobody could tell. A stop compacts too,
	// but not every time. So each member leads while all are whole.
	for _, member := range []int{1, 2, whole} {
		lead(member)
		await(fmt.Sprintf("member %d to compact its raft log", member), 20*time.Millisecond, func() bool {
			snapshots, err := filepath.Glob(filepath.Join(c.Configs[member].StoreDir, "jetstream", "$SYS", "_js_", "S-*", "snapshots", "snap.*"))
			if err != nil {
				t.Fatal(err)
			}
			return len(snapshots) > 0
		})
	}
	for _, short := range []int{2, 1} {
		c.StopMember(short)
		loseFirstBlock(t, c, short, stream)
		c.restartServer(t, short)
		// The member spoiled next may lead by now, as whole as this one.
		lead(whole)
	}
	_, api = memberAPI(t, c, 1)
	kv, err := jsprovision.LookupBucket(t.Context(), api, bucket)
	if err != nil {
		t.Fatalf("open the bucket on a short member: %v", err)
	}
	next := 0
	// taken is whether a create over the next held claim was let through.
	taken := func() bool {
		if next == claims {
			t.Fatal("every claim was tried")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, err := kv.Create(ctx, fmt.Sprint("claim", next), []byte("node-b"))
		if err == nil || errors.Is(err, jetstream.ErrKeyExists) {
			next++ // Else there was no leader to ask, and the claim is tried again.
		}
		return err == nil
	}
	for round := range 2 {
		c.StopMember(whole)
		await("a short member to lead", 20*time.Millisecond, func() bool { return leads(1) || leads(2) })
		await("the short leader to let a held claim be taken", 20*time.Millisecond, taken)
		c.restartServer(t, whole)
		again := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
		for tried := 0; !leads(whole); tried++ {
			if tried == tries {
				t.Fatalf("round %d: the whole member is back, and %d tries at held claims later a short one still leads", round, tries)
			}
			<-again.C
			taken()
		}
		again.Stop()
	}
	if taken() {
		t.Error("the whole member leads, and a held claim was taken")
	}
}

// bucketOfClaims is a bucket of three copies with the keys claim0 to claimN held, and more
// after them than one block file (8 MiB), so the claims' block isn't the one being written.
func bucketOfClaims(t *testing.T, api jetstream.JetStream, bucket string, claims int) jetstream.KeyValue {
	t.Helper()
	kv, err := api.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bucket, Replicas: 3})
	if err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	for i := range claims {
		if _, err := kv.Create(t.Context(), fmt.Sprint("claim", i), []byte("node-a")); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
	}
	for i := range 90 {
		if _, err := kv.Put(t.Context(), fmt.Sprint("busy", i%30), bytes.Repeat([]byte("b"), 100<<10)); err != nil {
			t.Fatalf("fill the bucket: %v", err)
		}
	}
	return kv
}

// loseFirstBlock removes the first block file of a stopped member's copy of stream, and
// what the member's stop left for its next start, as after a crash: it starts with what it has.
func loseFirstBlock(t *testing.T, c *Cluster, member int, stream string) {
	t.Helper()
	removeFirstBlock(t, c, member, stream)
	if err := shortcopy.Forget(c.Configs[member].StoreDir); err != nil {
		t.Fatal(err)
	}
}

// removeFirstBlock removes the first block file there is: a copy that was filled may begin at
// a later one than 1.blk.
func removeFirstBlock(t *testing.T, c *Cluster, member int, stream string) {
	t.Helper()
	blocks, err := filepath.Glob(filepath.Join(c.Configs[member].StoreDir, "jetstream", "*", "streams", stream, "msgs", "*.blk"))
	if err != nil || len(blocks) == 0 {
		t.Fatalf("member %d has no block of %s (%v)", member, stream, err)
	}
	first := slices.MinFunc(blocks, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) })
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	t.Logf("member %d lost %s of %d blocks of %s", member, filepath.Base(first), len(blocks), stream)
}

// askToLead asks stream's leader, whichever it is, to hand its lead to the member name.
func askToLead(t *testing.T, conn *nats.Conn, stream, name string) {
	t.Helper()
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: name}})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(fmt.Sprintf(server.JSApiStreamLeaderStepDownT, stream), conn.NewInbox(), body); err != nil {
		t.Fatalf("ask for %s to lead %s: %v", name, stream, err)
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
