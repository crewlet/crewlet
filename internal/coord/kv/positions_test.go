package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// ONE RECORD THAT DOES NOT DECODE FAILS THE WHOLE LISTING OF WHAT THE REGISTER
// HOLDS OF EACH NODE, naming its key: the gate that asks counts who may read a
// record, and an answer short of one node, or of all of one class, would let a
// writer past a node that can't read it.
//
// Mutation: skip a record of any of the classes that does not decode.
func TestOneUnreadableRecordFailsTheListingOfTheNodesAndIsNamed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openFleet(t, embeddedNATS(t))
	if err := store.PutPositions(ctx, coord.NodePositions{NodeID: "node-1",
		Domains: map[string]coord.DomainPosition{}}); err != nil {
		t.Fatal(err)
	}
	every := coord.NodeRecordsRead{Positions: true, Clocks: true, CaptureStamps: true, Admissions: true, Removals: true}
	for _, key := range []string{coord.PositionKey("node-2"), coord.ClockKey("node-2"), coord.CaptureStampKey("node-2"),
		coord.AdmissionKey("node-2"), coord.NodeRemovalKey("node-2")} {
		if _, err := store.positions.Put(ctx, key, []byte("{")); err != nil {
			t.Fatal(err)
		}
		if nodes, err := store.NodeRecords(ctx, every); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("with %s unreadable the listing answers %+v, %v, want an error that names the key", key, nodes, err)
		}
		if err := store.positions.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if nodes, err := store.NodeRecords(ctx, every); err != nil || len(nodes.Positions) != 1 {
		t.Errorf("with every record readable the listing answers %+v, %v, want node-1's row", nodes, err)
	}
}

// A LATER BUILD'S RECORD OF WHAT IT READS IS AN ANSWER HERE, past every bound
// this build writes one within: refused, it would leave that node unread on
// every older one until the roll ended, and each writer waiting on it with it.
// One naming no fields at all stays refused, for it says nothing, and so does
// one another node or log wrote, which says nothing of this one.
//
// Mutation: hold a record read to PutRecordReads's bounds, or read one without
// holding it to its key, and this is red.
func TestALaterBuildsRecordOfWhatItReadsIsReadPastThisBuildsBounds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openFleet(t, embeddedNATS(t))
	later := coord.RecordReads{Log: "tracker", NodeID: "node-1",
		Fields: []string{"z", strings.Repeat("a", coord.MaxReadFieldBytes+1)}}
	for i := 0; coord.ReadFieldsBytes(later.Fields) <= coord.MaxReadFieldsBytes; i++ {
		later.Fields = append(later.Fields, fmt.Sprintf("Later.Field%d", i))
	}
	if err := store.PutRecordReads(ctx, later); err == nil {
		t.Fatal("this build wrote a record past its own bounds")
	}
	body, err := json.Marshal(later)
	if err != nil {
		t.Fatal(err)
	}
	key := coord.RecordReadsKey(later.Log, later.NodeID)
	if _, err := store.positions.Put(ctx, key, body); err != nil {
		t.Fatalf("write the later build's record: %v", err)
	}
	got, said, err := store.RecordReadsOf(ctx, later.Log, later.NodeID)
	if err != nil || !said || !got.Says(later.Fields) {
		t.Errorf("the later build's record reads %+v, %v, %v, want what it says", got, said, err)
	}

	for what, body := range map[string]string{
		"naming no fields at all": `{"log":"tracker","node_id":"node-1"}`,
		"another node wrote":      `{"log":"tracker","node_id":"node-2","fields":["A.B"]}`,
		"another log is named in": `{"log":"pages","node_id":"node-1","fields":["A.B"]}`,
	} {
		if _, err := store.positions.Put(ctx, key, []byte(body)); err != nil {
			t.Fatalf("write a record %s: %v", what, err)
		}
		if got, said, err := store.RecordReadsOf(ctx, later.Log, later.NodeID); err == nil || said {
			t.Errorf("a record %s reads %+v, %v, want it refused", what, got, said)
		}
	}
}

// A POSITIONS ROW THAT DOESN'T DECODE IS NAMED WITH WHEN IT WAS STORED to a reader that asks for it, beside every other
// record, and fails one that doesn't: it would take that node for one that never had a row. So is each of several.
//
// Mutations: name it to every reader; fail for every reader; leave its instant out; end the pass at it; name the first alone.
func TestARowThatDoesntDecodeIsNamedToAReaderThatAsks(t *testing.T) {
	t.Parallel()
	ctx, store := t.Context(), openFleet(t, embeddedNATS(t))
	for _, node := range []string{"node-a", "node-c"} {
		if err := errors.Join(store.PutPositions(ctx, coord.NodePositions{NodeID: node}),
			store.PutClock(ctx, coord.NodeClock{NodeID: node, At: time.Now().UTC()})); err != nil {
			t.Fatal(err)
		}
	}
	var want []coord.NodePositions
	for _, node := range []string{"node-b", "node-d"} {
		if _, err := store.positions.Put(ctx, coord.PositionKey(node), []byte("{")); err != nil {
			t.Fatal(err)
		}
		entry, err := store.positions.Get(ctx, coord.PositionKey(node))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, coord.NodePositions{NodeID: node, StoredAt: stampOf[coord.InPositions](entry)})
	}
	read := coord.NodeRecordsRead{Positions: true, Clocks: true}
	if got, err := store.NodeRecords(ctx, read); !errors.Is(err, coord.ErrPositionsUnreadable) {
		t.Errorf("a reader that doesn't ask for it reads %+v (%v), want the row's fault", got, err)
	}
	read.Unread = true
	got, err := store.NodeRecords(ctx, read)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Unread, want) || len(got.Positions) != 2 || len(got.Clocks) != 2 {
		t.Errorf("a reader that asks for it reads %+v, want %+v unread and two nodes' rows and clocks", got, want)
	}
}

// A RESTORED REGISTER SAYS WHAT THE BACKUP READ BEFORE ITS FIRST COPY: a row written since is put back as its
// node stamped it then, with no acknowledgement to measure a clock by, one that can't be read is replaced, and a node
// that wrote its first since has none. Of the rows that the backup couldn't read, one written again since goes too, and
// one that still can't be read stays, for its node. A ROW NOBODY WROTE SINCE KEEPS THE STORE'S INSTANT: a new one would say that a
// removed node had come back.
//
// Mutations: write every row; keep the acknowledgement; drop the stamp; leave the newcomer's row, or the one written again; remove the unread.
func TestARestoredRegisterSaysWhatWasReadBeforeTheCopies(t *testing.T) {
	t.Parallel()
	ctx, store := t.Context(), openFleet(t, embeddedNATS(t))
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	put := func(node string, at time.Time, seq uint64) coord.NodePositions {
		t.Helper()
		row := coord.NodePositions{NodeID: node, At: at, AckWithin: time.Millisecond,
			Domains: map[string]coord.DomainPosition{"iam": {Seq: seq, AppliedThrough: seq}}}
		if err := store.PutPositions(ctx, row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	rows := map[string]coord.NodePositions{}
	for _, node := range []string{"removed", "busy", "damaged"} {
		rows[coord.PositionKey(node)] = put(node, at, 3)
	}
	removed, _, err := store.PositionsOf(ctx, "removed")
	if err != nil {
		t.Fatal(err)
	}
	put("busy", at.Add(time.Minute), 9)
	put("newcomer", at.Add(time.Minute), 9)
	put("written-again", at.Add(time.Minute), 9)
	for _, node := range []string{"damaged", "still.unread"} {
		if _, err := store.positions.Put(ctx, coord.PositionKey(node), []byte("{")); err != nil {
			t.Fatal(err)
		}
	}

	unread := []string{"still.unread", "written-again"}
	if changed, err := store.RestorePositions(ctx, rows, unread); err != nil || changed != 4 {
		t.Fatalf("the restore changed %d rows (%v), want busy's, damaged's, newcomer's and written-again's", changed, err)
	}
	if _, left, err := store.ReadablePositions(ctx); err != nil || !slices.Equal(left, unread[:1]) {
		t.Errorf("the rows that can't be read are %v's (%v), want %v's", left, err, unread[:1])
	}
	if err := store.positions.Purge(ctx, coord.PositionKey(unread[0])); err != nil {
		t.Fatal(err)
	}
	got, _, err := store.ReadablePositions(ctx)
	if err != nil || len(got) != len(rows) {
		t.Fatalf("the register holds %+v (%v), want a row for each of %d nodes", got, err, len(rows))
	}
	for _, row := range got {
		if row.Domains["iam"].Seq != 3 {
			t.Errorf("%s's row stands at %d, want 3", row.NodeID, row.Domains["iam"].Seq)
		}
		if !row.At.Equal(at) {
			t.Errorf("%s's row says that its node stamped it at %v, want %v", row.NodeID, row.At, at)
		}
		if row.NodeID == "removed" {
			if row.StoredAt != removed.StoredAt {
				t.Errorf("the removed node's row is from %v, want it as it was at %v", row.StoredAt, removed.StoredAt)
			}
		} else if row.AckWithin != 0 {
			t.Errorf("%s's row measures a clock: acknowledged within %v", row.NodeID, row.AckWithin)
		}
	}
}

// THE POSITIONS REGISTER HAS NO TTL, and this is the case that says why.
//
// Every other bucket expires its keys (that is what a lease, claim or window
// IS). Here a vanished key reads as a fact: a node whose position expired has
// applied NOTHING, and the trim takes a MINIMUM across rows, so the floor
// collapses to zero and the fleet stops trimming, or trims past a merely quiet
// node.
//
// The test opens the store with a one-second TTL and writes a lease and a
// position together: the lease must be gone while the position is not.
func TestThePositionRegisterSurvivesASweepThatExpiresEverythingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	const ttl = time.Second
	leases := openStore(t, nc, ttl)
	s := openFleetWithTTL(t, nc, ttl)

	if _, _, err := leases.TryAcquire(ctx, "seat:ceo", coord.AcquireOptions{
		Owner: "node-a:1", TTL: ttl,
	}); err != nil {
		t.Fatalf("TryAcquire: %v", err)
	}
	want := coord.NodePositions{
		NodeID: "node-a",
		Domains: map[string]coord.DomainPosition{
			"tracker": {Seq: 4096, Generation: 2, AppliedThrough: 4096},
		},
	}
	if err := s.PutPositions(ctx, want); err != nil {
		t.Fatalf("PutPositions: %v", err)
	}

	// Long enough that every bucket with this store's TTL has reaped.
	time.Sleep(ttl + 500*time.Millisecond)

	if got, err := leases.Get(ctx, "seat:ceo"); err != nil || got != nil {
		t.Fatalf("the lease survived its TTL, so this run proves nothing about "+
			"what did NOT expire: (%v, %v)", got, err)
	}

	rows, _, err := s.ReadablePositions(ctx)
	if err != nil {
		t.Fatalf("ReadablePositions: %v", err)
	}
	row, found := rowFor(rows, "node-a")
	if !found {
		t.Fatalf("the position row expired with the leases: %v — a node that "+
			"went quiet for a second now reads as a node that has applied "+
			"nothing, and the trim takes a minimum across these rows", rows)
	}
	if got := row.Domains["tracker"].Seq; got != 4096 {
		t.Errorf("the row came back with seq %d, want 4096", got)
	}
	if row.At.IsZero() {
		t.Error("the row carries no timestamp, so nothing can tell a fresh " +
			"position from a year-old one")
	}
}

// rowFor picks one node's row out of the register's listing.
func rowFor(rows []coord.NodePositions, node string) (coord.NodePositions, bool) {
	for _, row := range rows {
		if row.NodeID == node {
			return row, true
		}
	}
	return coord.NodePositions{}, false
}

// openFleetWithTTL opens a fleet store whose expiring buckets all reap at ttl,
// so a case can prove what did NOT expire beside something that did.
func openFleetWithTTL(t *testing.T, nc *nats.Conn, ttl time.Duration) *FleetStore {
	t.Helper()
	store, err := OpenFleet(context.Background(), jsOf(nc), FleetConfig{
		Reach:            InProcess,
		BucketPrefix:     fmt.Sprintf("p%d", bucketSeq.Add(1)),
		MaxRateWindow:    ttl,
		MaxClaimTTL:      ttl,
		LedgerRetention:  ttl,
		FireRetention:    ttl,
		FollowRetention:  ttl,
		RebaseRetention:  ttl,
		BudgetRetention:  ttl,
		StatusFreshness:  ttl,
		CustodyRetention: ttl,
	})
	if err != nil {
		t.Fatalf("OpenFleet: %v", err)
	}
	return store
}

// THE BROKER FILTERS THE CLASS, AND THE WALK ONLY SEES ITS OWN.
//
// Many classes share the positions register. A key is
// coord.DocumentKey(class, id), dotted because a key IS a subject token path,
// so the class is a token the broker can match.
//
// Asserts the NARROWING through the walk every class listing takes
// ([FleetStore.eachPositionKey]): each class read sees only its own keys, AND
// the filter the walk asks the broker to watch hands back only its own. The
// walk drops a neighbour's key itself, so rows stay right whether or not the
// broker narrowed; only the filter says whether every class crossed the wire.
// It must be counted through the walk's own filter, not one the test builds.
func TestAPositionClassWalkSeesOnlyItsOwnClass(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("p%d", bucketSeq.Add(1))
	store := openFleetForTest(t, nc, prefix)
	ctx := context.Background()

	// One key per class, all in the one register, and `fleet_settings` beside
	// `fleet_settings_state` is the adversarial pair: one class name is a
	// STRING PREFIX of the other, so a filter built by concatenation rather
	// than by the grammar would hand the state to a walk of the settings. A
	// subject wildcard matches per TOKEN, so it does not — and that is the
	// property this pair pins.
	classes := []string{
		coord.PositionClass, coord.FloorClass, coord.HoldClass, coord.BackupPointClass,
		coord.FleetSettingsClass, coord.AdmissionClass, coord.FleetSettingsStateClass, coord.SeatPauseClass,
		coord.ConversationHoldClass, coord.AtlasWakeClass,
	}
	for _, class := range classes {
		key := coord.DocumentKey(class, "n-1")
		if _, err := store.positions.Put(ctx, key, []byte(`{}`)); err != nil {
			t.Fatalf("seed %s: %v", class, err)
		}
	}
	spy := &watchSpy{KeyValue: store.positions}
	store.positions = spy

	for _, class := range classes {
		var kept int
		err := store.eachPositionKey(ctx, class, class,
			func(key string, _ []byte, _ coord.Stored[coord.InPositions]) error {
				if segs, ok := coord.DocumentSegments(key); ok && segs[0] == class {
					kept++
				}
				return nil
			})
		if err != nil {
			t.Fatalf("walk %s: %v", class, err)
		}
		if kept != 1 {
			t.Errorf("class %s saw %d of its own keys, want 1", class, kept)
		}
		// THE NARROWING ITSELF. Every record the broker hands back for the
		// filter the walk asked for is moved over the wire, so a filter that
		// did not narrow shows up here as the whole bucket even though the
		// rows the walk yields are still correct.
		if reached := spy.handedBack(ctx, t, store); reached != 1 {
			t.Errorf("class %s's walk asks the broker for %d records for the 1 it "+
				"wanted; the broker is not filtering and the walk is moving the "+
				"other classes too", class, reached)
		}
	}
}

// A CLASS FILTER MATCHES A KEY OF ANY DEPTH, which is the whole difference
// between the `>` [coord.DocumentFilter] ends in and the `*` that would look
// equivalent today.
//
// Most key classes in this register are two segments deep, and a class
// filtered with `*` would match those and silently return nothing for the
// one that composes a third segment: the operator's backup
// acknowledgements, filed under their log.
// A walk that finds no rows and a class that has no rows are the same answer
// at every caller, so the day that happens there is no symptom to notice.
func TestAClassFilterMatchesAKeyOfAnyDepth(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("p%d", bucketSeq.Add(1))
	store := openFleetForTest(t, nc, prefix)
	ctx := context.Background()

	want := map[string]bool{
		coord.DocumentKey(coord.PositionClass, "n-1"):               false,
		coord.DocumentKey(coord.PositionClass, "n-2", "shard-a"):    false,
		coord.DocumentKey(coord.PositionClass, "n-3", "shard", "b"): false,
	}
	for key := range want {
		if _, err := store.positions.Put(ctx, key, []byte(`{}`)); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}

	err := store.eachUnder(ctx, store.positions, coord.DocumentFilter(coord.PositionClass), coord.PositionClass,
		func(kve jetstream.KeyValueEntry) error {
			if _, ok := want[kve.Key()]; !ok {
				t.Errorf("the walk was handed %q, which it did not seed", kve.Key())
				return nil
			}
			want[kve.Key()] = true
			return nil
		})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	for key, seen := range want {
		if !seen {
			t.Errorf("the class filter did not match %q; a filter that matches only "+
				"one depth stops selecting a class the day it grows a segment, and "+
				"an empty listing is indistinguishable from an empty class", key)
		}
	}
}

// watchSpy is the positions register as a listing reaches it, keeping the
// filter each pass asks the broker to watch.
type watchSpy struct {
	jetstream.KeyValue
	mu      sync.Mutex
	watched []string
}

func (s *watchSpy) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (
	jetstream.KeyWatcher, error) {

	s.mu.Lock()
	s.watched = append(s.watched, keys)
	s.mu.Unlock()
	return s.KeyValue.Watch(ctx, keys, opts...)
}

// handedBack is how many records the broker hands back for the one filter the
// listing since the last call watched: a walk of the register over that same
// filter, counted from inside the walk, before any class test of the
// listing's could drop one.
func (s *watchSpy) handedBack(ctx context.Context, t *testing.T, store *FleetStore) int {
	t.Helper()
	s.mu.Lock()
	watched := s.watched
	s.watched = nil
	s.mu.Unlock()
	if len(watched) != 1 {
		t.Fatalf("the listing watched %q, want exactly one filter", watched)
	}
	var reached int
	if err := store.eachUnder(ctx, s.KeyValue, watched[0], "the spy's count",
		func(jetstream.KeyValueEntry) error {
			reached++
			return nil
		}); err != nil {
		t.Fatalf("walk %q: %v", watched[0], err)
	}
	return reached
}

// holdFor is the hold owner holds in holds, and whether there is one.
func holdFor(holds []coord.TrimHold, owner string) (coord.TrimHold, bool) {
	for _, h := range holds {
		if h.Owner == owner {
			return h, true
		}
	}
	return coord.TrimHold{}, false
}

// putHoldReason writes owner's hold on one stream, saying why.
func putHoldReason(ctx context.Context, t *testing.T, f *FleetStore, owner, reason string) {
	t.Helper()
	if err := f.PutHold(ctx, coord.TrimHold{Owner: owner, Reason: reason,
		Streams: map[string]coord.Position{"S": {Stream: "S", Seq: 1}},
	}); err != nil {
		t.Fatalf("put %s's hold (%s): %v", owner, reason, err)
	}
}

// A TRIM HOLD A MEMBER HANDS BACK STALE IS READ FROM THE LEADER.
//
// The pass reads one random member's copy, and the listing trusts a live Put
// it delivers. The trim ignores a hold whose one write it has watched stand
// unrenewed past its bound, so a member still holding a write the holder has
// since renewed would have it ignore a live pin. Each listed hold is read
// again from the leader: its newest write, with that write's revision.
func TestATrimHoldAMemberHandsBackStaleIsReadFromTheLeader(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleet(t, nc)
	owner := coord.HoldOwner("n0", "backup")
	putHoldReason(ctx, t, f, owner, "first")
	behind := recordPass(ctx, t, f.positions)
	putHoldReason(ctx, t, f, owner, "second")
	read, err := newLeaderReader(f.js, f.positions)
	if err != nil {
		t.Fatalf("address the leader: %v", err)
	}
	newest, err := read.live(ctx, coord.HoldKey(owner))
	if err != nil {
		t.Fatalf("read the renewal from the leader: %v", err)
	}

	f.positions = replayKV{KeyValue: f.positions, pass: behind}
	holds, err := f.Holds(ctx)
	if err != nil {
		t.Fatalf("Holds: %v", err)
	}
	got, ok := holdFor(holds, owner)
	if !ok || got.Reason != "second" {
		t.Fatalf("the listing holds %+v, want %s's renewal (\"second\"): the "+
			"write a member that is behind handed back is one the holder has "+
			"since replaced", holds, owner)
	}
	if got.Revision != newest.Revision() {
		t.Fatalf("the renewal was listed at revision %d, want the leader's %d: "+
			"the trim names a write by its revision, and an older one reads as "+
			"a pin left unrenewed", got.Revision, newest.Revision())
	}
}

// A TRIM HOLD RELEASED SINCE A MEMBER'S COPY IS NOT LISTED.
//
// A released hold a member still hands back as live is the holder's last
// write standing unrenewed for ever: the trim would watch it and ignore it,
// or pin on it, but either way it reads a pin nobody holds. The leader's
// answer, that the key holds no live value, is the listing's.
func TestATrimHoldReleasedSinceAMembersCopyIsNotListed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleet(t, nc)
	owner := coord.HoldOwner("n0", "backup")
	putHoldReason(ctx, t, f, owner, "copying the log")
	behind := recordPass(ctx, t, f.positions)
	if err := f.ReleaseHold(ctx, owner); err != nil {
		t.Fatalf("ReleaseHold: %v", err)
	}

	f.positions = replayKV{KeyValue: f.positions, pass: behind}
	holds, err := f.Holds(ctx)
	if err != nil {
		t.Fatalf("Holds: %v", err)
	}
	if len(holds) != 0 {
		t.Fatalf("the listing holds %+v after %s released its hold: the live "+
			"Put a member that is behind handed back is not the leader's answer",
			holds, owner)
	}
}
