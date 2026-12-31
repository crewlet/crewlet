package jetstreamtest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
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
	restartShort(t, c, api, short, stream)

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
// Mutation: ask the other members once a minute only, in shortcopy's due and announced, and
// the first round fails; keep the limit through a member's restart, and the second.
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
	for _, short := range []int{2, 1} {
		restartShort(t, c, api, short, stream)
		// The member spoiled next may lead by now, as whole as this one.
		await("the whole member to lead", 500*time.Millisecond, func() bool {
			if !leads(whole) {
				askToLead(t, conn, stream, c.Configs[whole].ServerName)
			}
			return leads(whole)
		})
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
			s, err := api.Stream(t.Context(), stream)
			if err != nil {
				t.Fatalf("every claim was tried, and the leader doesn't say what it holds: %v", err)
			}
			info := s.CachedInfo()
			t.Fatalf("every claim was tried, and %s leads with %d messages from %d on", info.Cluster.Leader, info.State.Msgs, info.State.FirstSeq)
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
	fillBlocks(t, kv)
	return kv
}

// fillBlocks writes to thirty keys of a bucket until what comes next is in another block file, and
// nothing but claims is left in the ones before.
func fillBlocks(t *testing.T, kv jetstream.KeyValue) {
	t.Helper()
	for i := range 90 {
		if _, err := kv.Put(t.Context(), fmt.Sprint("busy", i%30), bytes.Repeat([]byte("b"), 100<<10)); err != nil {
			t.Fatalf("fill the bucket: %v", err)
		}
	}
}

// restartShort restarts a member whose copies of the streams lose their first block file.
//
// ONLY A STOP THAT EMPTIED THEIR RAFT LOGS WILL DO. A server that starts with entries after a
// snapshot cuts the copy back to it and fills it from the log (nats-server,
// prepareStreamRecovery), so one last snapshotted as its stream was made comes back whole. And
// a member with no snapshot takes one as it is elected, after which a whole member that was
// away is given the short one's state.
func restartShort(t *testing.T, c *Cluster, api jetstream.JetStream, member int, streams ...string) {
	t.Helper()
	restartWithout(t, c, api, member, 1, streams...)
}

// restartWithout is [restartShort] for a member that loses the first files block files.
func restartWithout(t *testing.T, c *Cluster, api jetstream.JetStream, member, files int, streams ...string) {
	t.Helper()
	restartLosing(t, c, api, member, 1, func(stream string) {
		brokertest.LoseBlock(t, c.Configs[member].StoreDir, stream, 1)
		for range files - 1 {
			removeFirstBlock(t, c, member, stream)
		}
	}, streams...)
}

// restartLosing is [restartShort] for a member that loses what loses removes of each stream, its block'th file from 1 among that.
func restartLosing(t *testing.T, c *Cluster, api jetstream.JetStream, member, block int, loses func(stream string), streams ...string) {
	t.Helper()
	dir := c.Configs[member].StoreDir
	stopEmptied(t, c, api, member, streams...)
	for _, stream := range streams {
		loses(stream)
	}
	// As after a crash: told by the stop's list of the lost file, the start would have the
	// copy filled at once.
	forgetsItsStop(t, dir)
	c.restartServer(t, member)
	settle(t, c, api, member, streams...)
	for _, stream := range streams {
		if brokertest.HasBlock(t, dir, stream, block) {
			t.Fatalf("member %d has block %d of %s again, so its copy was refilled as it started", member, block, stream)
		}
	}
}

// forgetsItsStop removes what a member's last run left for its next start of its copies, as a crash leaves none.
func forgetsItsStop(t *testing.T, storeDir string) {
	t.Helper()
	for _, name := range []string{"stream-blocks.json", "short-copies.json"} { // As internal/shortcopy calls them.
		if err := os.Remove(filepath.Join(storeDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// stopEmptied stops a member with nothing in the raft logs of the streams but their last
// snapshot. It starts it and stops it again until they are empty: one stop in ten here leaves
// entries, where a log closes before its stream's last snapshot. Another stream's log says
// nothing: that of an empty one can keep an entry through every stop.
func stopEmptied(t *testing.T, c *Cluster, api jetstream.JetStream, member int, streams ...string) {
	t.Helper()
	groups := make([]string, len(streams))
	for i, stream := range streams {
		eventually(t, time.Minute, stream+" looked up", func() bool { // One whose list of streams stopped refuses it at times.
			s, err := api.Stream(t.Context(), stream)
			if err == nil {
				groups[i] = s.CachedInfo().Cluster.RaftGroup
			}
			return err == nil
		})
	}
	holdsEntries := func(group string) bool {
		return !brokertest.LogEmptied(t, c.Configs[member].StoreDir, group)
	}
	settle(t, c, api, member, streams...)
	c.StopMember(member)
	for tries := 1; slices.ContainsFunc(groups, holdsEntries); tries++ {
		if tries == 20 {
			t.Fatalf("%d stops of member %d, and a raft log of %q holds entries after every one", tries, member, streams)
		}
		c.restartServer(t, member)
		settle(t, c, api, member, streams...)
		c.StopMember(member)
	}
}

// settle waits until a member [follows] the leader of each stream.
func settle(t *testing.T, c *Cluster, api jetstream.JetStream, member int, streams ...string) {
	t.Helper()
	for _, stream := range streams {
		eventually(t, time.Minute, fmt.Sprintf("member %d to follow the leader of %s", member, stream), follows(t, c, api, member, stream))
	}
}

// follows is whether a member leads stream, or its leader has heard the member since it was
// asked last, and the member's own copy goes as far as the leader's.
func follows(t *testing.T, c *Cluster, api jetstream.JetStream, member int, stream string) func() bool {
	quiet := time.Duration(0)
	return func() bool {
		s, err := api.Stream(t.Context(), stream)
		if err != nil {
			return false
		}
		info, name := s.CachedInfo(), c.Configs[member].ServerName
		heard := info.Cluster.Leader == name
		for _, p := range info.Cluster.Replicas {
			if p.Name == name {
				heard = p.Current && p.Active < quiet
				quiet = p.Active
			}
		}
		through, err := c.Servers[member].StoredThrough(stream)
		return err == nil && heard && through >= info.State.LastSeq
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

// memberAPI is a connection to member i and its JetStream API, which asks again for a stream or a bucket
// that the cluster can't place yet.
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
	return conn, placingAPI{api}
}

// placingAPI makes a stream and a bucket as the engine does ([jsprovision.Place]): the leader of a cluster
// that has just formed may still count a member as offline, and refuses with "no suitable peers for
// placement" until it doesn't. Only the test's own time limit ends the asking.
type placingAPI struct{ jetstream.JetStream }

func (a placingAPI) CreateStream(ctx context.Context, cfg jetstream.StreamConfig) (made jetstream.Stream, err error) {
	err = jsprovision.Place(ctx, jsprovision.AskTerm(true), func(asking context.Context) (refused error) {
		made, refused = a.JetStream.CreateStream(asking, cfg)
		return refused
	}, nil)
	return made, err
}

func (a placingAPI) CreateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (made jetstream.KeyValue, err error) {
	err = jsprovision.Place(ctx, jsprovision.AskTerm(true), func(asking context.Context) (refused error) {
		made, refused = a.JetStream.CreateKeyValue(asking, cfg)
		return refused
	}, nil)
	return made, err
}
