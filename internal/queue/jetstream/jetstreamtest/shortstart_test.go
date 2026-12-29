package jetstreamtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// runsOthers is the process that runs each member but member, by raft peer id.
func (c *Cluster) runsOthers(member int) map[string]string {
	out := map[string]string{}
	for i, cfg := range c.Configs {
		if i != member {
			out[raftpeer.IDOf(cfg.ServerName)] = cfg.Process
		}
	}
	return out
}

// ONE RESTART HEALS TWO SHORT COPIES. While both members run, neither copy is refilled, since
// the other is one of the two that would stay. Both alarms name the member that holds less,
// though it comes second by name, and that one may stop: no other lacks anything of its copy.
// Restarted, it starts empty and is filled by the whole member, with its alarm raised from the
// first moment on; then the other is refilled with nothing restarted. Each of the three leads
// afterwards, and every claim is still held. Its answers name the process that runs it, before
// and after.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: empty nothing in shortcopy's fill, and both stay short; or name the first by name;
// or leave the process out of what the server says of itself.
func TestOneRestartHealsTwoShortCopies(t *testing.T) {
	const bucket, stream, claims, whole, fuller, poorer = "healed_claims", "KV_healed_claims", 50, 0, 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true, RefillSettled: time.Second})
	conn, api := memberAPI(t, c, whole)
	kv := bucketOfClaims(t, api, bucket, claims)
	late := []string{"late0", "late1", "late2"} // In the next block file.
	for _, key := range late {
		if _, err := kv.Create(t.Context(), key, []byte("node-a")); err != nil {
			t.Fatal(err)
		}
	}
	fillBlocks(t, kv)
	deadline := time.After(6 * time.Minute)        //fixedwait:liveness
	look := time.NewTicker(500 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
	await := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-look.C:
			case <-deadline:
				t.Fatalf("waited in vain for %s", what)
			}
		}
	}
	lead := func(member int) {
		t.Helper()
		await(fmt.Sprintf("member %d to lead", member), func() bool {
			if !c.Servers[member].LeadsStream(stream) {
				askToLead(t, conn, stream, c.Configs[member].ServerName)
			}
			return c.Servers[member].LeadsStream(stream)
		})
	}
	queues := make([]*js.Queue, len(c.Servers))
	client := func(member int) {
		queues[member] = c.Client(t, member)
	}
	client(whole)
	for _, member := range []int{fuller, poorer} {
		lead(whole)
		restartWithout(t, c, api, member, member, stream) // One file, then two.
		client(member)
	}
	for _, q := range queues {
		q.RefillShortCopies(t.Context())
	}
	says := func(member int, what string) func() bool {
		return func() bool {
			short := queues[member].ShortCopies()
			return len(short) == 1 && strings.Contains(short[0].Refill, what)
		}
	}
	name := func(member int) string { return c.Configs[member].ServerName }
	for _, member := range []int{fuller, poorer} {
		await(fmt.Sprintf("member %d to say that the other is short too", member), says(member, "have short copies: restart member "+name(poorer)))
	}
	othersLack := func(when string, member int, want map[string][]string) {
		t.Helper()
		got, err := queues[member].OthersLack(t.Context())
		if err != nil || len(got.Untold)+len(got.Stopped) > 0 || !maps.Equal(got.Heard, c.runsOthers(member)) ||
			!maps.EqualFunc(got.Lacking, want, slices.Equal) {
			t.Errorf("%s, member %d finds of the others %+v (%v); want them to lack %v, and an answer from %v",
				when, member, got, err, want, c.runsOthers(member))
		}
	}
	othersLack("before one stops", poorer, nil)
	othersLack("before one stops", fuller, map[string][]string{stream: {name(poorer)}})

	c.StopMember(poorer)
	c.Configs[poorer].Process = name(poorer) + ":2"
	c.restartServer(t, poorer)
	if short := c.Servers[poorer].ShortCopies(); len(short) != 1 || !strings.HasPrefix(short[0].Refill, "being refilled since") {
		t.Errorf("the member has just started with an empty copy, and its alarm says %+v", short)
	}
	client(poorer)
	queues[poorer].RefillShortCopies(t.Context())
	for _, member := range []int{poorer, fuller} {
		await(fmt.Sprintf("member %d's copy to be whole", member), func() bool { return len(queues[member].ShortCopies()) == 0 })
		if kept := setAsideOf(t, c, member, stream); len(kept) == 0 {
			t.Errorf("member %d's copy is whole, and nothing of the old one was kept", member)
		}
	}
	othersLack("with every copy whole", fuller, nil)
	held := late
	for i := range claims {
		held = append(held, fmt.Sprint("claim", i))
	}
	for _, member := range []int{poorer, fuller, whole} {
		lead(member)
		for _, key := range held {
			if _, err := kv.Create(t.Context(), key, []byte("node-b")); !errors.Is(err, jetstream.ErrKeyExists) {
				t.Fatalf("with member %d leading, a create over the held %s answers %v, want %v", member, key, err, jetstream.ErrKeyExists)
			}
		}
	}
}

// A COPY THAT LOST A FILE WHILE ITS MEMBER WAS STOPPED IS KNOWN AT THE START, and never leads
// with what is left. With the others up it starts empty and is filled; with one of them
// stopped too it starts as it is. Either way the alarm stands from the first moment.
//
// NOT PARALLEL, as the case above.
//
// Mutation: leave no list in shortcopy's LeaveList, and neither start raises the alarm.
func TestACopyThatLostAFileWhileStoppedIsFilledAtTheStart(t *testing.T) {
	const bucket, stream, claims, whole, lost, third = "listed_claims", "KV_listed_claims", 50, 0, 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, whole)
	bucketOfClaims(t, api, bucket, claims)
	look := time.NewTicker(200 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
	// ANOTHER MEMBER LEADS: with the one that is stopped leading, the others would elect a new leader first,
	// which can outlast the start's question who leads.
	elected := time.After(time.Minute) //fixedwait:liveness
	for !c.Servers[whole].LeadsStream(stream) {
		askToLead(t, conn, stream, c.Configs[whole].ServerName)
		select {
		case <-look.C:
		case <-elected:
			t.Fatalf("a minute later member %d doesn't lead", whole)
		}
	}
	restart := func(says string) (kept []string) {
		t.Helper()
		c.StopMember(lost)
		removeFirstBlock(t, c, lost, stream)
		c.restartServer(t, lost)
		if short := c.Servers[lost].ShortCopies(); len(short) != 1 || short[0].Stream != stream || !strings.HasPrefix(short[0].Refill, says) {
			t.Errorf("the alarm says %+v at the start, want %q", short, says)
		}
		return setAsideOf(t, c, lost, stream)
	}
	if kept := restart("being refilled since "); len(kept) == 0 {
		t.Error("the others are up, and nothing was set aside")
	}
	end, err := c.Servers[whole].StoredThrough(stream)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(time.Minute) //fixedwait:liveness
	for filled := uint64(0); filled < end; {
		select {
		case <-look.C:
		case <-deadline:
			t.Fatalf("a minute later the empty copy goes to %d of %d", filled, end)
		}
		if filled, err = c.Servers[lost].StoredThrough(stream); err != nil {
			t.Fatal(err)
		}
	}
	once := len(setAsideOf(t, c, lost, stream))
	c.StopMember(third)
	if kept := restart("not refilled at this node's start: "); len(kept) != once {
		t.Errorf("a member is stopped, and more was set aside: %q", kept)
	}
}

// THE ONE WRITE THAT FORBIDS IT. The leader has it in its log, the short member acknowledged
// it and was stopped, and that answer is still on its way; the third member hasn't got the
// write. All three streams end at the same place, since none takes up what isn't confirmed.
// Emptied, the short member would forget the write, and the leader, once the answer arrives,
// would confirm what it alone holds.
//
// NOT PARALLEL, as the cases above.
//
// Mutation: hold no log's end against the leader's in shortcopy's behind, and the copy is
// emptied.
func TestNoCopyIsEmptiedWhileAWriteIsTheLeadersAndItsAlone(t *testing.T) {
	const bucket, stream, claims, leads, short, third = "underway_claims", "KV_underway_claims", 50, 0, 1, 2
	c := StartPartitionableCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, leads)
	bucketOfClaims(t, api, bucket, claims)
	deadline := time.After(2 * time.Minute)       //fixedwait:liveness
	look := time.NewTicker(20 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
	await := func(what string, ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-look.C:
			case <-deadline:
				t.Fatalf("waited in vain for %s", what)
			}
		}
	}
	ends := func() (out []uint64) {
		for i, s := range c.Servers {
			end, err := s.StoredThrough(stream)
			if err != nil {
				t.Fatalf("member %d's copy: %v", i, err)
			}
			out = append(out, end)
		}
		return out
	}
	await("the first member to lead a stream that ends alike everywhere", func() bool {
		if !c.Servers[leads].LeadsStream(stream) {
			askToLead(t, conn, stream, c.Configs[leads].ServerName)
			return false
		}
		at := ends()
		return at[0] == at[1] && at[1] == at[2]
	})
	log := raftLogSize(t, c, short)
	releases := []func(){c.Hold(t, leads, third), c.Hold(t, short, leads)}
	confirmed := make(chan error, 1)
	in := conn.NewInbox()
	if _, err := conn.Subscribe(in, func(m *nats.Msg) { confirmed <- jetstreamError(m) }); err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest("$KV."+bucket+".underway", in, []byte("node-a")); err != nil {
		t.Fatal(err)
	}
	await("the short member to have the write in its log", func() bool { return raftLogSize(t, c, short) > log })
	c.StopMember(short)
	removeFirstBlock(t, c, short, stream)
	c.restartServer(t, short)
	if kept := setAsideOf(t, c, short, stream); len(kept) > 0 {
		t.Errorf("the copy was emptied: %q", kept)
	}
	if known := c.Servers[short].ShortCopies(); len(known) != 1 || !strings.HasPrefix(known[0].Refill, "not refilled at this node's start: ") {
		t.Errorf("the alarm says %+v", known)
	}
	for _, release := range releases {
		release()
	}
	select {
	case err := <-confirmed:
		if err != nil {
			t.Errorf("the write under way: %v", err)
		}
	case <-deadline:
		t.Error("nobody answered the write under way")
	}
}

// A MEMBER THAT NOBODY CAN NAME IS STILL ONE OF THE GROUP. Both others started anew while it was
// down, so they list it by its peer id alone. Its copy that lost a file is filled at its start
// all the same, and so is one whose refill had only begun. The raft log goes with the blocks: on
// blocks without it, the copy could lead by its last sequence. Only where the group did let the
// member go does the log go alone, since the server drops that copy itself.
//
// NOT PARALLEL, as the cases above.
//
// Mutation: in shortcopy's copiesIn, take a member by the name it is listed under, and no copy
// is filled; start no tidy in its Watch, and the alarm of the copy let go stays.
func TestAMemberThatNobodyCanNameIsFilledAtItsStart(t *testing.T) {
	const lost, begun, letGo, away = "UNNAMED_LOST_A_FILE", "UNNAMED_REFILL_BEGUN", "LET_GO_REFILL_BEGUN", 1
	others := []int{0, 2}
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, others[0])
	streams := []string{lost, begun, letGo}
	groups := map[string]string{}
	for _, stream := range streams {
		streamOfBlocks(t, api, stream)
		s, err := api.Stream(t.Context(), stream)
		if err != nil {
			t.Fatal(err)
		}
		groups[stream] = s.CachedInfo().Cluster.RaftGroup
	}
	settle(t, c, api, away, streams...)
	lowered := streamConfig(t, api, letGo)
	lowered.Replicas = 2
	c.StopMember(away)
	begunIn := map[string]string{}
	for _, stream := range streams {
		if stream != lost {
			begunIn[stream] = beginRefill(t, c, away, stream, groups[stream])
		}
		brokertest.LoseBlock(t, c.Configs[away].StoreDir, stream, 1)
	}
	// ASKED UNTIL IT IS ANSWERED: the member that stopped may have led the list of streams, and nobody
	// answers before another one does.
	eventually(t, time.Minute, letGo+" lowered to two copies", func() bool {
		_, err := api.UpdateStream(t.Context(), lowered)
		if err != nil {
			t.Logf("lower %s: %v", letGo, err)
		}
		return err == nil
	})
	// listed is whether the leader of stream lists n others, and none by the name of the one away.
	listed := func(stream string, n int) func() bool {
		return func() bool {
			s, err := api.Stream(t.Context(), stream)
			if err != nil || s.CachedInfo().Cluster.Leader == "" {
				return false
			}
			replicas := s.CachedInfo().Cluster.Replicas
			return len(replicas) == n && !slices.ContainsFunc(replicas, func(p *jetstream.PeerInfo) bool { return p.Name == c.Configs[away].ServerName })
		}
	}
	eventually(t, time.Minute, "the group to let the member go", listed(letGo, 1))
	for _, other := range others {
		c.StopMember(other)
		c.restartServer(t, other)
	}
	_, api = memberAPI(t, c, others[0])
	eventually(t, time.Minute, "the leader to list the member without its name", listed(lost, 2))
	eventually(t, time.Minute, "the leader to list the member without its name", listed(begun, 2))
	eventually(t, time.Minute, "the group without the member to have a leader", listed(letGo, 1))

	c.restartServer(t, away)
	says := map[string]string{}
	for _, s := range c.Servers[away].ShortCopies() {
		says[s.Stream] = s.Refill
	}
	aside := filepath.Join(c.Configs[away].StoreDir, shortcopy.AsideDir)
	in := func(dir, name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	for _, stream := range []string{lost, begun} {
		dirs, err := filepath.Glob(filepath.Join(aside, stream, "*"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(says[stream], "being refilled since ") || len(dirs) != 1 || dirs[0] == begunIn[stream] || !in(dirs[0], "msgs") || !in(dirs[0], "log") {
			t.Errorf("%s's alarm says %q; set aside: %q, with a refill begun in %q", stream, says[stream], dirs, begunIn[stream])
		}
		leader, err := c.Servers[others[0]].StoredThrough(stream)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, stream+" to be filled", func() bool {
			end, err := c.Servers[away].StoredThrough(stream)
			return err == nil && end >= leader
		})
	}
	if said, there := says[letGo]; !there || said != "" || !in(begunIn[letGo], "log") {
		t.Errorf("the group let the copy of %s go: its alarm says %q, and its log went: %t", letGo, said, in(begunIn[letGo], "log"))
	}
	eventually(t, 2*time.Minute, "a member that refills nothing to forget the copy that its group let go", func() bool {
		return !slices.ContainsFunc(c.Servers[away].ShortCopies(), func(s shortcopy.Short) bool { return s.Stream == letGo })
	})
}

// NO COPY IS EMPTIED THAT HOLDS MORE THAN THE LEADER'S. The member stopped with a copy known to be
// short, and the one that had held more has lost still more since, so what is left here is the
// fullest there is. Where the third member holds as much, that one leads, and the copy is made
// anew from it.
//
// NOT PARALLEL, as the cases above.
//
// Mutation: hold no count against the leader's in shortcopy's heldMore, and the first copy is
// emptied.
func TestNoCopyIsEmptiedThatHoldsMoreThanTheLeaders(t *testing.T) {
	const fullest, even, here, poorer, third = "THE_FULLEST_COPY", "AS_FULL_AS_THE_THIRD", 0, 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	conn, api := memberAPI(t, c, here)
	for _, stream := range []string{fullest, even} {
		streamOfBlocks(t, api, stream)
	}
	dir := func(member int) string { return c.Configs[member].StoreDir }
	lead := func(conn *nats.Conn, member int, stream string) {
		t.Helper()
		eventually(t, time.Minute, fmt.Sprintf("member %d to lead %s", member, stream), func() bool {
			if !c.Servers[member].LeadsStream(stream) {
				askToLead(t, conn, stream, c.Configs[member].ServerName)
			}
			return c.Servers[member].LeadsStream(stream)
		})
	}
	for member, lost := range []map[string]int{poorer: {fullest: 2, even: 2}, third: {fullest: 3}} {
		if member == here {
			continue
		}
		lead(conn, here, fullest)
		lead(conn, here, even)
		stopEmptied(t, c, api, member, fullest, even)
		for stream, blocks := range lost {
			for block := range blocks {
				brokertest.LoseBlock(t, dir(member), stream, block+1)
			}
		}
		if err := shortcopy.Forget(dir(member)); err != nil {
			t.Fatal(err)
		}
		// A clean stop's list, but for what was lost: nobody empties a copy for a leader that has just crashed.
		if err := os.WriteFile(filepath.Join(dir(member), "stream-blocks.json"), []byte(`{"settled":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		c.restartServer(t, member)
		settle(t, c, api, member, fullest, even)
	}
	known := map[string]any{}
	for _, stream := range []string{fullest, even} {
		s, err := api.Stream(t.Context(), stream)
		if err != nil {
			t.Fatal(err)
		}
		known[stream] = map[string]any{"stream": stream, "group": s.CachedInfo().Cluster.RaftGroup,
			"member": raftpeer.IDOf(c.Configs[poorer].ServerName), "missing": 200, "since": time.Now().UTC()}
	}
	c.StopMember(here)
	body, err := json.Marshal(known)
	if err != nil {
		t.Fatal(err)
	}
	// As its last looks leave it once a difference has stood for a minute.
	if err := os.WriteFile(filepath.Join(dir(here), "short-copies.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	conn, _ = memberAPI(t, c, third)
	lead(conn, poorer, fullest)
	lead(conn, third, even)
	for _, held := range []struct {
		member int
		stream string
		first  int
	}{{here, fullest, 1}, {poorer, fullest, 3}, {third, fullest, 4}, {here, even, 1}, {poorer, even, 3}, {third, even, 1}} {
		if !brokertest.HasBlock(t, dir(held.member), held.stream, held.first) || held.first > 1 && brokertest.HasBlock(t, dir(held.member), held.stream, held.first-1) {
			t.Fatalf("member %d's copy of %s doesn't begin with block %d, so this shows nothing", held.member, held.stream, held.first)
		}
	}
	c.restartServer(t, here)
	says := map[string]string{}
	for _, s := range c.Servers[here].ShortCopies() {
		says[s.Stream] = s.Refill
	}
	if kept := setAsideOf(t, c, here, fullest); len(kept) > 0 || says[fullest] != "not refilled at this node's start: this node's copy held messages that the leader doesn't" {
		t.Errorf("the leader has fewer messages: set aside %q, and the alarm says %q", kept, says[fullest])
	}
	if kept := setAsideOf(t, c, here, even); len(kept) == 0 || !strings.HasPrefix(says[even], "being refilled since ") {
		t.Errorf("the leader has as many messages: set aside %q, and the alarm says %q", kept, says[even])
	}
}

// streamOfBlocks is a stream of three copies whose messages take four blocks of 32 KB: the
// server's blocks are a quarter of what a stream may hold, and no smaller.
func streamOfBlocks(t *testing.T, api jetstream.JetStream, name string) {
	t.Helper()
	if _, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 3, MaxBytes: 120_000}); err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	for i := range 800 {
		if _, err := api.PublishAsync(name, bytes.Repeat([]byte("m"), 100-len(name))); err != nil {
			t.Fatalf("message %d of %s: %v", i, name, err)
		}
	}
	select {
	case <-api.PublishAsyncComplete():
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatalf("%d messages of %s are still not confirmed", api.PublishAsyncPending(), name)
	}
}

// beginRefill leaves on a stopped member what a refill does before the member leaves the group
// (shortcopy's setAside): a second name for each block, a note, and the marks. It answers the
// directory.
func beginRefill(t *testing.T, c *Cluster, member int, stream, group string) string {
	t.Helper()
	storeDir, now := c.Configs[member].StoreDir, time.Now().UTC()
	dir := filepath.Join(storeDir, shortcopy.AsideDir, stream, now.Format("20060102T150405.000Z"))
	if err := os.MkdirAll(filepath.Join(dir, "msgs"), 0o700); err != nil {
		t.Fatal(err)
	}
	blocks, err := filepath.Glob(filepath.Join(storeDir, "jetstream", "*", "streams", stream, "msgs", "*.blk"))
	if err != nil || len(blocks) == 0 {
		t.Fatalf("member %d has no block of %s (%v)", member, stream, err)
	}
	for _, block := range blocks {
		if err := os.Link(block, filepath.Join(dir, "msgs", filepath.Base(block))); err != nil {
			t.Fatal(err)
		}
	}
	note, err := json.Marshal(map[string]any{"stream": stream, "group": group, "at": now, "since": now, "missing": 1})
	if err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{
		filepath.Join(dir, "note.json"):                                                  string(note),
		filepath.Join(filepath.Dir(filepath.Dir(blocks[0])), "crewlet-set-aside"):        filepath.Base(dir),
		filepath.Join(storeDir, "jetstream", "$SYS", "_js_", group, "crewlet-set-aside"): filepath.Base(dir),
	} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// jetstreamError is what a publish's answer refuses it with.
func jetstreamError(m *nats.Msg) error {
	if strings.Contains(string(m.Data), `"error"`) {
		return errors.New(string(m.Data))
	}
	return nil
}

// raftLogSize is how many bytes a member's raft logs of streams take: with every write synced,
// it has what its log grew by.
func raftLogSize(t *testing.T, c *Cluster, member int) (sum int64) {
	t.Helper()
	logs := filepath.Join(c.Configs[member].StoreDir, "jetstream", "$SYS", "_js_")
	groups, err := os.ReadDir(logs)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if !strings.HasPrefix(g.Name(), "S-") {
			continue
		}
		blocks, err := filepath.Glob(filepath.Join(logs, g.Name(), "msgs", "*.blk"))
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range blocks {
			info, err := os.Stat(b)
			if err != nil {
				t.Fatal(err)
			}
			sum += info.Size()
		}
	}
	return sum
}

// setAsideOf is the blocks a member has set aside of stream.
func setAsideOf(t *testing.T, c *Cluster, member int, stream string) []string {
	t.Helper()
	blocks, err := filepath.Glob(filepath.Join(c.Configs[member].StoreDir, shortcopy.AsideDir, stream, "*", "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	return blocks
}
