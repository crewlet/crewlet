package jetstreamtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	coordkv "github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A SHORT COPY IS REFILLED WHILE EVERY MEMBER RUNS, one stream after the other: a bucket, a
// mailbox and a state log whose first block one member lost, written to and read from
// meanwhile. Each write goes through, each letter is handed out, and the log's reader gets
// every record in its order; afterwards that member leads the bucket with every claim still
// held, each stream's settings are what they were, and the old blocks are set aside. The
// members that hold what that one lacks know it from the start, and until it has had it
// again for a while.
//
// NOT PARALLEL, as the case above.
//
// Mutation: take no copy anew in shortcopy's mender, and it stays short; compare what the
// others hold with nothing of this member's own, and no member lacks a thing.
func TestAShortCopyIsRefilledWhileItsMemberRuns(t *testing.T) {
	const bucket, stream, mail, claims, letters, short = "refill_claims", "KV_refill_claims", "REFILL_MAIL", 50, 300, 1
	records := js.DomainStream{Name: "REFILL_LOG", Subjects: []string{"refill.log.>"}, MaxBytes: 64 << 20, Duplicates: time.Minute}
	c := StartCluster(t, 3, js.Config{SyncAlways: true, RefillSettled: time.Second})
	conn, api := memberAPI(t, c, 0)
	kv := bucketOfClaims(t, api, bucket, claims)
	mailboxOf(t, api, mail, []string{"one"}, letters)
	first := c.Client(t, 0)
	if err := first.EnsureDomainStream(t.Context(), records); err != nil {
		t.Fatalf("make the state log: %v", err)
	}
	log, err := first.DomainLog(t.Context(), records.Name)
	if err != nil {
		t.Fatalf("open the state log: %v", err)
	}
	appended := uint64(0)
	record := func(size int) {
		if err := landAppend(t.Context(), c, log, records.Name, "refill.log.a", fmt.Sprint("r", appended), make([]byte, size)); err != nil {
			t.Errorf("append record %d: %v", appended+1, err)
			return
		}
		appended++
	}
	for range letters {
		record(64 << 10)
	}
	reader, err := first.DomainConsumer(t.Context(), records.Name, "node-a", 0)
	if err != nil {
		t.Fatalf("open the state log's reader: %v", err)
	}
	before := map[string]jetstream.StreamConfig{}
	for _, name := range []string{stream, mail, records.Name} {
		before[name] = streamConfig(t, api, name)
	}
	restartShort(t, c, api, short, stream, mail, records.Name)
	var queues []*js.Queue
	for i := range c.Servers {
		queues = append(queues, c.Client(t, i))
	}
	// unlike is where a member finds something else than that the others' copies of streams lack messages of
	// its own, or didn't hear them all, and empty where none does.
	unlike := func(streams ...string) string {
		for member, q := range queues {
			want := map[string][]string{}
			for _, name := range streams {
				if member != short {
					want[name] = []string{c.Configs[short].ServerName}
				}
			}
			got, err := q.OthersLack(t.Context())
			if err != nil || len(got.Untold)+len(got.Stopped) > 0 || !maps.Equal(got.Heard, c.runsOthers(member)) ||
				!maps.EqualFunc(got.Lacking, want, slices.Equal) {
				return fmt.Sprintf("member %d finds of the others %+v (%v); want them to lack %v, and an answer from %v",
					member, got, err, want, c.runsOthers(member))
			}
		}
		return ""
	}
	if says := unlike(stream, mail, records.Name); says != "" {
		t.Errorf("right after the start %s", says)
	}
	for _, q := range queues {
		q.RefillShortCopies(t.Context())
	}

	stop := make(chan struct{})
	var writes sync.WaitGroup
	posted := letters
	writes.Go(func() {
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond): //fixedwait:simulated the pace of a mailbox and a log in use
			}
			if _, err := kv.Put(t.Context(), "busy0", []byte(fmt.Sprint(n))); err != nil {
				t.Errorf("write %d while the copies are refilled: %v", n, err)
			}
			record(100)
			if _, err := api.Publish(t.Context(), mail+".one", []byte(fmt.Sprint(n))); err != nil {
				t.Errorf("letter %d while the copies are refilled: %v", n, err)
				continue
			}
			posted++
		}
	})
	applied, written := uint64(0), make(chan uint64, 1)
	var reads sync.WaitGroup
	reads.Go(func() {
		for end := uint64(0); end == 0 || applied < end; {
			select {
			case end = <-written:
			default:
			}
			got, err := reader.Fetch(t.Context(), 20, 0, time.Second)
			if err != nil {
				if t.Context().Err() != nil {
					return
				}
				// As the applier does after any failed fetch.
				if err := reader.ResumeAt(t.Context(), applied); err != nil {
					t.Logf("place the reader after record %d: %v", applied, err)
				}
				continue
			}
			for _, m := range got {
				if m.Seq > applied+1 {
					t.Errorf("the reader was handed record %d after %d", m.Seq, applied)
				}
				applied = max(applied, m.Seq)
				if err := m.Ack(); err != nil {
					t.Logf("acknowledge record %d: %v", m.Seq, err)
				}
			}
		}
	})
	// left is the streams no block is set aside of yet.
	left := func() (out []string) {
		for name := range before {
			blocks, err := filepath.Glob(filepath.Join(c.Configs[short].StoreDir, shortcopy.AsideDir, name, "*", "msgs", "*.blk"))
			if err != nil {
				t.Fatal(err)
			}
			if len(blocks) == 0 {
				out = append(out, name)
			}
		}
		return out
	}
	deadline := time.After(7 * time.Minute) //fixedwait:liveness
	look := time.NewTicker(time.Second)     //fixedwait:liveness
	defer look.Stop()
	for len(queues[short].ShortCopies()) > 0 || len(left()) > 0 {
		select {
		case <-look.C:
		case <-deadline:
			t.Fatalf("seven minutes later still short: %+v; nothing set aside of %v", queues[short].ShortCopies(), left())
		}
	}
	close(stop)
	writes.Wait()
	written <- appended
	reads.Wait()
	for name, was := range before {
		if now := streamConfig(t, api, name); !reflect.DeepEqual(now, was) {
			t.Errorf("%s is configured as %+v now, and was %+v", name, now, was)
		}
	}
	lettersFor(t, api, mail, "one", map[uint64]bool{}, posted)
	// The refilled member leads, so each answer is its own copy's.
	ask := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	for !c.Servers[short].LeadsStream(stream) {
		askToLead(t, conn, stream, c.Configs[short].ServerName)
		select {
		case <-ask.C:
		case <-deadline:
			t.Fatal("the refilled member doesn't get the lead")
		}
	}
	for i := range claims {
		key := fmt.Sprint("claim", i)
		if _, err := kv.Create(t.Context(), key, []byte("node-b")); !errors.Is(err, jetstream.ErrKeyExists) {
			t.Fatalf("with the refilled member leading, a create over the held %s answers %v, want %v", key, err, jetstream.ErrKeyExists)
		}
	}
	// TO THE OTHERS IT IS WHOLE ONCE IT HAS STAYED SO, as after any crash, which a mailbox's takes the longest for.
	regular := time.NewTicker(5 * time.Second) //fixedwait:liveness
	defer regular.Stop()
	for says := unlike(); says != ""; says = unlike() {
		select {
		case <-regular.C:
		case <-deadline:
			t.Fatalf("seven minutes later, with the copies made anew, %s", says)
		}
	}
}

// WHERE A MEMBER THAT HELD NONE GETS THE NEW COPY, THE FIRST ONE'S ALARM ENDS, for a mailbox as for a bucket, though it holds neither any
// more: the second refill waits for the first, so both have to end. Each new copy is judged where it is, and found whole. The old blocks stay.
//
// NOT PARALLEL, as the case above.
//
// Mutation: have the member that let its copy go wait until it finds the new one whole, and the alarm of the mailbox stands for good.
func TestACopyRefilledOnAnotherMemberIsJudgedThere(t *testing.T) {
	const bucket, stream, mail, letters, read = "spare_claims", "KV_spare_claims", "SPARE_MAIL", 300, 40
	c := StartCluster(t, 5, js.Config{SyncAlways: true, RefillSettled: time.Second})
	_, api := memberAPI(t, c, 0)
	bucketOfClaims(t, api, bucket, 50)
	mailboxOf(t, api, mail, []string{"one"}, letters)
	// Without its first letters, or a copy of it would show by itself that it has lost none.
	had := map[uint64]bool{}
	lettersFor(t, api, mail, "one", had, read)
	// holders is which members the leader of a stream counts.
	holders := func(name string) (out []int) {
		s, err := api.Stream(t.Context(), name)
		if err != nil {
			t.Logf("look up %s: %v", name, err)
			return nil
		}
		group := s.CachedInfo().Cluster
		for i, cfg := range c.Configs {
			if group != nil && (group.Leader == cfg.ServerName || slices.ContainsFunc(group.Replicas, func(p *jetstream.PeerInfo) bool { return p.Name == cfg.ServerName })) {
				out = append(out, i)
			}
		}
		return out
	}
	was := map[string][]int{stream: holders(stream), mail: holders(mail)}
	both := slices.IndexFunc(was[mail], func(i int) bool { return slices.Contains(was[stream], i) })
	if both < 0 {
		t.Fatalf("no member holds a copy of both: %v", was)
	}
	short := was[mail][both]
	_, api = memberAPI(t, c, (short+1)%len(c.Servers))
	restartShort(t, c, api, short, stream, mail)
	var queues []*js.Queue
	for i := range c.Servers {
		queues = append(queues, c.Client(t, i))
	}
	for _, q := range queues {
		q.RefillShortCopies(t.Context())
	}
	// open is what isn't over yet, and empty once all is.
	open := func() string {
		if alarms := queues[short].ShortCopies(); len(alarms) > 0 {
			return fmt.Sprintf("member %d's alarm stands: %+v", short, alarms)
		}
		for name, before := range was {
			now := holders(name)
			fresh := slices.DeleteFunc(slices.Clone(now), func(i int) bool { return slices.Contains(before, i) })
			if slices.Contains(now, short) || len(now) != 3 || len(fresh) != 1 {
				return fmt.Sprintf("%s is held by %v, and was by %v with member %d's short", name, now, before, short)
			}
			stores, err := c.Servers[fresh[0]].Stores(t.Context())
			if err != nil || !slices.ContainsFunc(stores, func(m shortcopy.Member) bool {
				return m.Node == c.Configs[fresh[0]].ServerName && m.Copies[name].Whole
			}) {
				return fmt.Sprintf("member %d doesn't call its new copy of %s whole (%v)", fresh[0], name, err)
			}
		}
		return ""
	}
	deadline := time.After(7 * time.Minute) //fixedwait:liveness
	look := time.NewTicker(time.Second)     //fixedwait:liveness
	defer look.Stop()
	for says := open(); says != ""; says = open() {
		select {
		case <-look.C:
		case <-deadline:
			t.Fatalf("seven minutes later %s", says)
		}
	}
	for name := range was {
		blocks, err := filepath.Glob(filepath.Join(c.Configs[short].StoreDir, shortcopy.AsideDir, name, "*", "msgs", "*.blk"))
		if err != nil || len(blocks) == 0 {
			t.Errorf("the old blocks of %s are gone from member %d (%v)", name, short, err)
		}
	}
	lettersFor(t, api, mail, "one", had, letters)
}

// A REFILL THAT HALTS THE STREAM SAYS WHOM TO RESTART. On a stream nobody writes, a member
// whose raft log can't be opened to write shows only as the short copy leaves, which is the
// next entry: its log closes, the two that stay confirm nothing, and nobody leads. That
// member answers all the while and goes on naming the leader there was. The refilling one's
// alarm says that the stream takes no writes with nobody away and which member to restart,
// that one's own that its broker stopped writing, and once it is back all three copies are
// whole.
//
// NOT PARALLEL, as the case above.
//
// Mutation: believe every leader that a copy names in shortcopy's haltedBy, and the alarm
// says only since when the copy is being refilled.
func TestARefillThatMeetsAClosedLogSaysTheStreamIsHalted(t *testing.T) {
	const bucket, stream, claims, leads, short, closed = "closed_claims", "KV_closed_claims", 50, 0, 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true, RefillSettled: time.Second})
	conn, api := memberAPI(t, c, leads)
	kv := bucketOfClaims(t, api, bucket, claims)
	deadline := time.After(6 * time.Minute)        //fixedwait:liveness
	look := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
	await := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-look.C:
			case <-deadline:
				t.Fatalf("six minutes later: %s", what)
			}
		}
	}
	lead := func() {
		t.Helper()
		await("the lead isn't where the test wants it", func() bool {
			if !c.Servers[leads].LeadsStream(stream) {
				askToLead(t, conn, stream, c.Configs[leads].ServerName)
			}
			return c.Servers[leads].LeadsStream(stream)
		})
	}
	lead()
	restartShort(t, c, api, short, stream)
	lead()
	// Last, so that nothing is written after it. Its log is left with one entry after its last
	// snapshot, which is what keeps its server from opening a file as it starts: with none it
	// begins one at once, and then never notices that the log can't be opened.
	dir := c.Configs[closed].StoreDir
	stopEmptied(t, c, api, closed, stream)
	c.restartServer(t, closed)
	if _, err := kv.Put(t.Context(), "busy0", []byte("an entry")); err != nil {
		t.Fatalf("write to the bucket: %v", err)
	}
	settle(t, c, api, closed, stream)
	mendSnapshots := brokertest.UnopenableSnapshots(t, dir)
	c.StopMember(closed)
	mendSnapshots()
	stopped := brokertest.LogFiles(t, dir)
	c.restartServer(t, closed)
	settle(t, c, api, closed, stream)
	if started := brokertest.LogFiles(t, dir); !maps.Equal(started, stopped) {
		t.Fatalf("the member's log was %v while it was stopped and is %v now, so its server has a file of it open", stopped, started)
	}
	mend := brokertest.UnopenableLog(t, dir)
	var queues []*js.Queue
	for i := range c.Servers {
		q := c.Client(t, i)
		q.RefillShortCopies(t.Context())
		queues = append(queues, q)
	}

	await("the short member doesn't say that the stream is halted", func() bool {
		says := queues[short].ShortCopies()
		return len(says) == 1 && says[0].Halt != ""
	})
	names := fmt.Sprintf(": the broker of %q no longer writes its copy: restart that member", c.Configs[closed].ServerName)
	if says := queues[short].ShortCopies(); len(says) != 1 || !strings.HasPrefix(says[0].Halt, names) || !strings.HasPrefix(says[0].Refill, "being refilled since") {
		t.Errorf("the short member says %+v, want nobody away, the one to restart named and the copy being refilled", says)
	}
	if stops := queues[closed].StoppedWrites(); len(stops) != 1 || stops[0].Stream != stream {
		t.Errorf("the member whose log closed no longer writes %+v, want its copy of %s", stops, stream)
	}
	c.StopMember(closed)
	mend()
	queues[closed] = c.RestartMember(t, closed)
	queues[closed].RefillShortCopies(t.Context())
	await("a copy is still short", func() bool {
		return !slices.ContainsFunc(queues, func(q *js.Queue) bool { return len(q.ShortCopies()) > 0 || len(q.StoppedWrites()) > 0 })
	})
	for i := range claims {
		key := fmt.Sprint("claim", i)
		if _, err := kv.Create(t.Context(), key, []byte("node-b")); !errors.Is(err, jetstream.ErrKeyExists) {
			t.Fatalf("a create over the held %s answers %v, want %v", key, err, jetstream.ErrKeyExists)
		}
	}
}

// A STREAM LEFT ONE COPY SHORT GETS IT BACK, wherever the member that lowered it for a refill
// stopped: before it left the group, or after. Its leader raises the count again, takes the
// mark off, and the stream has three copies. So it does where the leader itself stopped once
// that member had left, which stops the stream until it is back, and where the member that
// lowered it did, whose copy the server then lets go or another's. And so does one that was
// sealed meanwhile, as the bucket of the company's files is when they move to another store.
//
// NOT PARALLEL, as the case above.
//
// Mutation: raise nothing in shortcopy's raiseLeft, and the streams keep two copies.
func TestAStreamLeftLoweredIsRaisedByItsLeader(t *testing.T) {
	const lowered, left, leaderStopped, memberStopped, sealed = "LEFT_LOWERED", "LEFT_THE_GROUP", "LEFT_AND_ITS_LEADER_STOPPED", "LOWERED_AND_STOPPED", "LOWERED_AND_SEALED"
	const gone, leads = 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, 0)
	was := map[string]jetstream.StreamConfig{}
	ask := time.NewTicker(200 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	deadline := time.After(3 * time.Minute) //fixedwait:liveness
	// Made before any member stops: a stream is placed only on members that have been heard.
	for _, name := range []string{lowered, left, leaderStopped, memberStopped, sealed} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Replicas: 3,
			Metadata: map[string]string{"kept": "yes"}}); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
		was[name] = streamConfig(t, api, name)
	}
	lower := func(name string) {
		t.Helper()
		for !c.Servers[leads].LeadsStream(name) {
			askToLead(t, conn, name, c.Configs[leads].ServerName)
			select {
			case <-ask.C:
			case <-deadline:
				t.Fatalf("member %d doesn't get the lead of %s", leads, name)
			}
		}
		cfg := was[name]
		cfg.Replicas, cfg.Metadata = 2, map[string]string{"kept": "yes", jsprovision.RefillCopies: "3"}
		// Asked again where nobody answers: a broker drops the request without a word where the
		// lead of the cluster or of the stream changes hands under it, as after a restart.
		for {
			_, err := api.UpdateStream(t.Context(), cfg)
			if err == nil {
				return
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lower %s: %v", name, err)
			}
			select {
			case <-deadline:
				t.Fatalf("lower %s: nobody answers for three minutes: %v", name, err)
			default:
			}
		}
	}
	leave := func(name string) {
		t.Helper()
		body, err := json.Marshal(server.JSApiStreamRemovePeerRequest{Peer: c.Configs[gone].ServerName})
		if err != nil {
			t.Fatal(err)
		}
		reply, err := conn.Request(fmt.Sprintf(server.JSApiStreamRemovePeerT, name), body, 5*time.Second)
		if err != nil {
			t.Fatalf("leave the group of %s: %v", name, err)
		}
		var resp server.JSApiStreamRemovePeerResponse
		err = json.Unmarshal(reply.Data, &resp)
		// Out of the group already is what this asks for: lowering a stream drops one member,
		// and it may have been this one.
		dropped := resp.Error != nil && resp.Error.ErrCode == uint16(server.JSClusterPeerNotMemberErr)
		if err != nil || !resp.Success && !dropped {
			t.Fatalf("leave the group of %s: %s (%v)", name, reply.Data, err)
		}
	}
	lower(leaderStopped)
	leave(leaderStopped)
	c.StopMember(leads)
	c.restartServer(t, leads)
	lower(memberStopped)
	c.StopMember(gone)
	c.restartServer(t, gone)
	lower(lowered)
	lower(sealed)
	seals := streamConfig(t, api, sealed)
	seals.Sealed = true
	if _, err := api.UpdateStream(t.Context(), seals); err != nil {
		t.Fatalf("seal %s: %v", sealed, err)
	}
	seals = streamConfig(t, api, sealed)
	if !seals.Sealed || seals.Metadata[jsprovision.RefillCopies] != "3" {
		t.Fatalf("the sealed stream is %+v, want it lowered still", seals)
	}
	seals.Replicas, seals.Metadata = was[sealed].Replicas, was[sealed].Metadata
	was[sealed] = seals
	lower(left)
	leave(left)
	for i := range c.Servers {
		c.Client(t, i).RefillShortCopies(t.Context())
	}
	for name, want := range was {
		for {
			var now *jetstream.StreamInfo
			s, err := api.Stream(t.Context(), name)
			if err == nil {
				if now = s.CachedInfo(); reflect.DeepEqual(now.Config, want) && now.Cluster != nil && len(now.Cluster.Replicas) == 2 {
					break
				}
			}
			select {
			case <-ask.C:
			case <-deadline:
				t.Fatalf("three minutes later %s is %+v (%v), want the configuration %+v and three copies", name, now, err, want)
			}
		}
	}
}

// A FLEET WHOSE LAST RUN LEFT A STREAM LOWERED COMES UP ALL THE SAME, also where the start itself has to change that stream: every
// member was stopped in the middle of a refill, all three start at once, and the bucket of the duties is younger than the longest one.
// Only what a node starts afterwards lifts the mark, so a start that waited for that would wait for ever.
//
// NOT PARALLEL, as the case above.
//
// Mutations: have a start wait for the mark, or refuse to write while it is there; raise nothing in shortcopy's raiseLeft.
func TestAFleetStartsOverAMarkThatARefillLeft(t *testing.T) {
	const prefix, bucket, stream = "marked", "marked_duties", "KV_marked_duties"
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	if _, err := api.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: bucket, TTL: time.Hour, Replicas: 3}); err != nil {
		t.Fatalf("make the bucket of the duties: %v", err)
	}
	cfg := streamConfig(t, api, stream)
	cfg.Replicas, cfg.Metadata = 2, map[string]string{jsprovision.RefillCopies: "3"}
	if _, err := api.UpdateStream(t.Context(), cfg); err != nil {
		t.Fatalf("lower %s: %v", stream, err)
	}
	for i := range c.Servers {
		c.StopMember(i)
	}
	for i := range c.Servers {
		c.restartServer(t, i)
	}
	queues, errs := make([]*js.Queue, len(c.Servers)), make([]error, len(c.Servers))
	var starts sync.WaitGroup
	for i, srv := range c.Servers {
		starts.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			q, err := srv.Client(t.Context())
			if err != nil {
				errs[i] = err
				return
			}
			c.life.Cleanup(func() { _ = q.Stop(context.Background()) })
			queues[i] = q
			_, errs[i] = coordkv.Open(ctx, q.JetStream(), q.JetStream(),
				coordkv.Config{TTL: 45 * time.Second, BucketPrefix: prefix, Replicas: 3, Clustered: true, Reach: coordkv.InProcess})
		})
	}
	starts.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the fleet doesn't come up: %v", err)
	}
	_, api = memberAPI(t, c, 0)
	if now := streamConfig(t, api, stream); now.MaxAge != coord.MaxDutyTTL || now.Replicas != 2 || now.Metadata[jsprovision.RefillCopies] != "3" {
		t.Errorf("after the start it is %+v, want it kept for %s and lowered still", now, coord.MaxDutyTTL)
	}
	for _, q := range queues {
		q.RefillShortCopies(t.Context())
	}
	ask := time.NewTicker(200 * time.Millisecond) //fixedwait:liveness
	defer ask.Stop()
	deadline := time.After(3 * time.Minute) //fixedwait:liveness
	for {
		s, err := api.Stream(t.Context(), stream)
		if err == nil {
			now := s.CachedInfo()
			_, marked := now.Config.Metadata[jsprovision.RefillCopies]
			if !marked && now.Config.Replicas == 3 && now.Config.MaxAge == coord.MaxDutyTTL && now.Cluster != nil && len(now.Cluster.Replicas) == 2 {
				return
			}
		}
		select {
		case <-ask.C:
		case <-deadline:
			t.Fatalf("three minutes later the mark still stands, or something else than it changed: %+v (%v)", s, err)
		}
	}
}

// A MARK THAT THE BROKER DOESN'T LET ANYBODY LIFT KEEPS NO SETTING OUT once it is known to be left: the member that let its copy go in a
// refill is away for good, or is back without the room for it. Every setting arrives then, fewer copies too, and the smaller size is what
// has the third copy come.
//
// NOT PARALLEL, as the cases above.
//
// Mutations: refuse a setting for as long as the mark stands; or leave the mark with another number of copies.
func TestASettingReachesAStreamWhoseMarkNobodyCanLift(t *testing.T) {
	const sized, fewer, gone = "SIZED", "FEWER", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, 0)
	c.Client(t, 0) // It makes the engine's own streams, for which all three have to be there.
	leave, err := json.Marshal(server.JSApiStreamRemovePeerRequest{Peer: c.Configs[gone].ServerName})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{sized, fewer} {
		if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Replicas: 2,
			MaxBytes: 2 << 30, Metadata: map[string]string{jsprovision.RefillCopies: "3"}}); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
		if _, err := conn.Request(fmt.Sprintf(server.JSApiStreamRemovePeerT, name), leave, 10*time.Second); err != nil {
			t.Fatalf("have %s's group let the member go: %v", name, err)
		}
		eventually(t, time.Minute, name+" is on the other two", func() bool {
			s, err := api.Stream(t.Context(), name)
			if err != nil {
				return false
			}
			on := s.CachedInfo().Cluster
			return on != nil && on.Leader != "" && on.Leader != c.Configs[gone].ServerName && len(on.Replicas) == 1 &&
				on.Replicas[0].Name != c.Configs[gone].ServerName && on.Replicas[0].Current
		})
	}
	c.StopMember(gone)
	for _, i := range []int{2, 0} { // Neither has heard the third since, so the broker gives it no copy.
		c.StopMember(i)
		c.restartServer(t, i)
		_, api = memberAPI(t, c, i)
		eventually(t, time.Minute, "the streams answer again", func() bool {
			_, sizedErr := api.Stream(t.Context(), sized)
			_, fewerErr := api.Stream(t.Context(), fewer)
			return sizedErr == nil && fewerErr == nil
		})
	}
	stuck := func(name string) {
		t.Helper()
		cfg := streamConfig(t, api, name)
		cfg.Replicas, cfg.Metadata = 3, nil
		eventually(t, time.Minute, "the broker refuses "+name+" a third copy", func() bool { // It may still be finding its leader.
			_, err := api.UpdateStream(t.Context(), cfg)
			if err == nil {
				t.Fatalf("the premise: the broker gives %s a third copy", name)
			}
			return jsprovision.Unplaceable(err) || jsprovision.OutOfCapacity(err)
		})
	}
	stuck(sized)
	stuck(fewer)
	q := c.Client(t, 0)
	if err := q.SetStreamAge(t.Context(), sized, time.Hour, false); !errors.Is(err, js.ErrCopyTakenAnew) {
		t.Errorf("a mark that may have a refill behind it lets an age through: %v", err)
	}
	if err := q.SetStreamAge(t.Context(), sized, time.Hour, true); err != nil {
		t.Errorf("with the member away the age doesn't arrive: %v", err)
	}
	if err := q.SetStreamCopies(t.Context(), fewer, 1, true); err != nil {
		t.Errorf("with the member away fewer copies don't arrive: %v", err)
	}
	if now := streamConfig(t, api, sized); now.MaxAge != time.Hour || now.Replicas != 2 || now.Metadata[jsprovision.RefillCopies] != "3" {
		t.Errorf("%s is %+v, want its age written and the mark left to its leader", sized, now)
	}
	if now := streamConfig(t, api, fewer); now.Replicas != 1 || now.Metadata[jsprovision.RefillCopies] != "" {
		t.Errorf("%s is %+v, want one copy and none to go back to", fewer, now)
	}

	back := c.RestartMemberWith(t, gone, func(cfg *js.Config) { cfg.StoreMaxBytes = 1 << 30 })
	stuck(sized)
	for _, member := range []*js.Queue{q, back, c.Client(t, 2)} {
		member.RefillShortCopies(t.Context())
	}
	if err := q.SetStreamSize(t.Context(), sized, 512<<20, true); err != nil {
		t.Fatalf("the size that makes the room doesn't arrive: %v", err)
	}
	eventually(t, 3*time.Minute, "the third copy comes once there is room", func() bool {
		s, err := api.Stream(t.Context(), sized)
		if err != nil {
			return false
		}
		now := s.CachedInfo().Config
		return now.Replicas == 3 && now.Metadata[jsprovision.RefillCopies] == "" && now.MaxBytes == 512<<20 && now.MaxAge == time.Hour
	})
	if now := streamConfig(t, api, fewer); now.Replicas != 1 {
		t.Errorf("%s went back to %d copies, want the one that was asked for", fewer, now.Replicas)
	}
}

func streamConfig(t *testing.T, api jetstream.JetStream, name string) jetstream.StreamConfig {
	t.Helper()
	s, err := onceLed(func() (jetstream.Stream, error) { return api.Stream(t.Context(), name) })
	if err != nil {
		t.Fatalf("read stream %s: %v", name, err)
	}
	return s.CachedInfo().Config
}
