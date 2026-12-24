package jetstreamtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// ONE RESTART HEALS TWO SHORT COPIES. While both members run, neither copy is refilled, since
// the other is one of the two that would stay. Restarted, one of them starts empty and is
// filled by the whole member, with its alarm raised from the first moment on; then the other
// is refilled with nothing restarted. Each of the three leads afterwards, and every claim is
// still held.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: empty nothing in shortcopy's fill, and both stay short.
func TestOneRestartHealsTwoShortCopies(t *testing.T) {
	const bucket, stream, claims, whole, one, two = "healed_claims", "KV_healed_claims", 50, 0, 1, 2
	c := StartCluster(t, 3, js.Config{SyncAlways: true, RefillSettled: time.Second})
	conn, api := memberAPI(t, c, whole)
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
	for _, member := range []int{one, two} {
		lead(whole)
		c.StopMember(member)
		loseFirstBlock(t, c, member, stream)
		c.restartServer(t, member)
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
	for _, member := range []int{one, two} {
		await(fmt.Sprintf("member %d to say that the other is short too", member), says(member, "have short copies: restart member "+c.Configs[one].ServerName))
	}

	c.StopMember(one)
	c.restartServer(t, one)
	if short := c.Servers[one].ShortCopies(); len(short) != 1 || !strings.HasPrefix(short[0].Refill, "being refilled since") {
		t.Errorf("the member has just started with an empty copy, and its alarm says %+v", short)
	}
	client(one)
	queues[one].RefillShortCopies(t.Context())
	for _, member := range []int{one, two} {
		await(fmt.Sprintf("member %d's copy to be whole", member), func() bool { return len(queues[member].ShortCopies()) == 0 })
		if kept := setAsideOf(t, c, member, stream); len(kept) == 0 {
			t.Errorf("member %d's copy is whole, and nothing of the old one was kept", member)
		}
	}
	for _, member := range []int{one, two, whole} {
		lead(member)
		for i := range claims {
			key := fmt.Sprint("claim", i)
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
	_, api := memberAPI(t, c, whole)
	bucketOfClaims(t, api, bucket, claims)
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
	deadline := time.After(time.Minute)            //fixedwait:liveness
	look := time.NewTicker(200 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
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
