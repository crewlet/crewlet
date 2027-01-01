package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

type stubWatcher struct{ ch chan jetstream.KeyValueEntry }

func (w stubWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.ch }
func (w stubWatcher) Stop() error                             { return nil }

// openFleetForTest opens a fleet store with retentions long enough that
// nothing lapses under a case that did not ask it to (as TestFleetContract).
func openFleetForTest(t *testing.T, nc *nats.Conn, prefix string) *FleetStore {
	t.Helper()
	return openFleetVia(t, jsOf(nc), InProcess, prefix)
}

// openFleetVia is [openFleetForTest] over a client in any API (a leaf's
// addresses the embedded fleet's domain), reaching the buckets as reach says.
//
// The retentions are the suite's, not production's seven days, which would
// make a "this has lapsed" case wait a week: each is above the broker's
// 100 ms floor and far longer than a case takes.
//
// It keeps the harness pending bucket too, as a data node's boot does; a case
// about a company without one opens [openFleetAlone].
func openFleetVia(t testing.TB, client jetstream.JetStream, reach Reach, prefix string) *FleetStore {
	t.Helper()
	store := openFleetAlone(t, client, reach, prefix)
	if err := store.KeepHarnessPending(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("keep the harness pending bucket: %v", err)
	}
	return store
}

// openFleetAlone is what [OpenFleet] itself opens.
func openFleetAlone(t testing.TB, client jetstream.JetStream, reach Reach, prefix string) *FleetStore {
	t.Helper()
	return openFleetOf(t, client, prefix, func(cfg *FleetConfig) { cfg.Reach = reach })
}

// openFleetOf is a fleet store of prefix, its configuration what set leaves.
func openFleetOf(t testing.TB, client jetstream.JetStream, prefix string, set func(*FleetConfig)) *FleetStore {
	t.Helper()
	cfg := fleetConfigOf(prefix)
	set(&cfg)
	store, err := OpenFleet(context.Background(), client, cfg)
	if err != nil {
		t.Fatalf("OpenFleet: %v", err)
	}
	return jumpable(store, prefix)
}

// fleetConfigOf is what a case opens the fleet's records under prefix with.
func fleetConfigOf(prefix string) FleetConfig {
	return FleetConfig{
		Reach:            InProcess,
		BucketPrefix:     prefix,
		MaxRateWindow:    time.Minute,
		MaxClaimTTL:      10 * time.Minute,
		LedgerRetention:  10 * time.Minute,
		FireRetention:    10 * time.Minute,
		FollowRetention:  10 * time.Minute,
		RebaseRetention:  10 * time.Minute,
		BudgetRetention:  time.Hour,
		StatusFreshness:  10 * time.Minute,
		CustodyRetention: 10 * time.Minute,
	}
}

// jumpable hands store the clock jump every handle on its prefix shares
// ([FleetStore.JumpStoreClock]).
func jumpable(store *FleetStore, prefix string) *FleetStore {
	jump, _ := storeJumps.LoadOrStore(prefix, new(atomic.Int64))
	store.jumped = jump.(*atomic.Int64)
	return store
}

// bucketsByField is every bucket handle f holds, by its field's name: read off
// the fields rather than a list, so a bucket added later is held too.
func bucketsByField(t testing.TB, f *FleetStore) map[string]jetstream.KeyValue {
	t.Helper()
	out := map[string]jetstream.KeyValue{"harnessPending": f.harnessPending.found}
	fields := reflect.ValueOf(f).Elem()
	for i := range fields.NumField() {
		if field := fields.Field(i); field.Type() == reflect.TypeFor[jetstream.KeyValue]() {
			// The field is the package's own, so it is read as itself:
			// reflection hands out no unexported field's value otherwise.
			handle, _ := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(jetstream.KeyValue)
			out[fields.Type().Field(i).Name] = handle
		}
	}
	return out
}

// storeJumps is each store's jump by its prefix, shared by every handle on it
// as its bucket's clock is.
var storeJumps sync.Map

// JumpStoreClock moves the clock every handle on f's store judges by forward
// by d (coordtest.StoreClockJumper). The broker goes on stamping on its own
// clock, so a stamp made after a jump reads d older than it is.
func (f *FleetStore) JumpStoreClock(d time.Duration) { f.jumped.Add(int64(d)) }

// AN EMPTY BUCKET IS NOT AN ERROR: "there are no keys" stays distinguishable from a
// listing that failed.
func TestAnEmptyBucketWalksCleanly(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
	store := openFleetForTest(t, nc, prefix)

	got, err := store.Usage(context.Background(), coord.WindowsAt(fleettime.New(nil, nil), time.UTC))
	if err != nil {
		t.Fatalf("listing an empty bucket: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("empty bucket listed %d rows", len(got))
	}
}

// A VISIT'S ERROR ENDS THE LISTING AND COMES BACK AS IT IS, so its caller knows its own words.
func TestAVisitsErrorComesBackUnwrapped(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"a", "b"} {
		putBudget(t.Context(), t, f.budgets, scope, 1)
	}
	visited, enough := 0, errors.New("the caller gave up on the first record")
	err := f.each(t.Context(), f.budgets, func(jetstream.KeyValueEntry) error { visited++; return enough })
	if err != enough || visited != 1 { //nolint:errorlint // unwrapped is what this holds
		t.Errorf("the listing = %v after %d visits, want the visit's own error after one", err, visited)
	}
}

// A FAILED LISTING NAMES THE LISTING, not the bucket it lives in: many key
// classes share the positions register, and "read crewlet_positions" names
// neither the trim floors nor the trim holds, two very different outages.
func TestAFailedListingNamesTheListingRatherThanTheBucket(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("p%d", bucketSeq.Add(1))
	store := openFleetForTest(t, nc, prefix)

	// A cancelled walk is the cheapest failure both transports share, and
	// its message is composed where every other failure's is.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	const listing = "the trim floors"
	err := store.eachUnder(ctx, store.positions, coord.DocumentFilter(coord.FloorClass), listing,
		func(jetstream.KeyValueEntry) error { return nil })
	if err == nil {
		t.Fatal("a cancelled walk came back clean")
	}
	if !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("err = %v, want it to wrap ErrUnavailable", err)
	}
	if !strings.Contains(err.Error(), listing) {
		t.Errorf("err = %q, which does not name %q. Eight classes share this "+
			"bucket, so a message naming only the bucket is the same sentence "+
			"for all of them", err, listing)
	}
}

// putBudget writes one scope's counter the way the store does.
func putBudget(ctx context.Context, t *testing.T, kv jetstream.KeyValue, scope string, used int) {
	t.Helper()
	if err := writeBudget(ctx, kv, scope, used); err != nil {
		t.Fatalf("put %s: %v", scope, err)
	}
}

// writeBudget is [putBudget] for a goroutine beside the case's own.
func writeBudget(ctx context.Context, kv jetstream.KeyValue, scope string, used int) error {
	var tally coord.Tally
	tally.Slots[0] = coord.Slot{Label: "test", Used: used}
	tally.At = time.Now().UTC()
	raw, err := encodeTally(tally)
	if err != nil {
		return err
	}
	_, err = kv.Put(ctx, encodeKey(scope), raw)
	return err
}

// wireReads counts, ON THE WIRE, the single-key reads a listing sends one
// bucket's stream: the leader's `STREAM.MSG.GET` and the direct gets any
// replica may answer. The wire, not a wrapper, because the question is what
// the broker was ASKED: a wrapper is blind to a second path to the broker,
// the defect these counts guard (a certification sent as a direct get).
type wireReads struct {
	conn   *nats.Conn
	leader *nats.Subscription
	direct []*nats.Subscription
	// values is how many of those counted so far asked for a value itself.
	values int
}

// countWireReads starts counting on nc, which must be the connection the
// listing's client rides: a subscriber sees each request before the broker's
// answer reaches that connection, so a count taken after the listing returns
// has seen every request it made.
func countWireReads(t *testing.T, nc *nats.Conn, kv jetstream.KeyValue) *wireReads {
	t.Helper()
	sub := func(subject string) *nats.Subscription {
		s, err := nc.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("subscribe %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = s.Unsubscribe() })
		return s
	}
	stream := bucketStream(kv)
	w := &wireReads{
		conn:   nc,
		leader: sub(fmt.Sprintf(server.JSApiMsgGetT, stream)),
		direct: []*nats.Subscription{
			sub(fmt.Sprintf(server.JSDirectMsgGetT, stream)),
			sub(fmt.Sprintf(server.JSDirectGetLastBySubjectT, stream, ">")),
		},
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("register the counters: %v", err)
	}
	return w
}

func (w *wireReads) pending(t *testing.T, subs ...*nats.Subscription) int {
	t.Helper()
	if err := w.conn.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	total := 0
	for _, s := range subs {
		n, _, err := s.Pending()
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		total += n
	}
	return total
}

// leaderReads is how many leader reads the stream was sent.
func (w *wireReads) leaderReads(t *testing.T) int { t.Helper(); return w.pending(t, w.leader) }

// directReads is how many direct gets the stream was sent whose answer a copy that is behind could
// give. A question for what is NEWER than a message is none ([jsapi.Leader.Proven]): its answer says
// how far the copy reaches.
func (w *wireReads) directReads(t *testing.T) int {
	t.Helper()
	for left := w.pending(t, w.direct...); left > 0; left = w.pending(t, w.direct...) {
		for _, s := range w.direct {
			if n, _, _ := s.Pending(); n == 0 {
				continue
			}
			msg, err := s.NextMsgWithContext(t.Context())
			if err != nil {
				t.Fatalf("count: %v", err)
			}
			var asked server.JSApiMsgGetRequest
			if json.Unmarshal(msg.Data, &asked) != nil || len(asked.MultiLastFor) == 0 || asked.Seq == 0 {
				w.values++
			}
		}
	}
	return w.values
}

// listScopes walks a budgets bucket and answers scope -> counter.
func listScopes(ctx context.Context, f *FleetStore, kv jetstream.KeyValue) (map[string]int, error) {
	out := map[string]int{}
	err := eachEntry(ctx, f.js, kv, func(kve jetstream.KeyValueEntry) error {
		r, err := decodeTally(kve.Value())
		if err != nil {
			return err
		}
		scope, _ := decodeKey(kve.Key())
		if _, twice := out[scope]; twice {
			return fmt.Errorf("scope %s visited twice", scope)
		}
		out[scope] = r.Slots[0].Used
		return nil
	})
	return out, err
}

// A KEY THE PASS NEVER DELIVERED IS READ BACK INTO THE LISTING.
//
// A key written again before its turn is gone from where the pass would have met
// it, so a busy bucket's pass can end with an undelivered key still in the stream,
// which a trusting listing returned as ABSENT (a live node gone, a raised
// trim floor). The key index names it, and the listing reads it: ONE read,
// and the LEADER's. A direct get (the handle's own Get) may be answered by a
// replica that is behind (TestACertifyingReadIsNeverAnsweredByAReplicaThatIsBehind);
// one server returns the same bytes either way, so this case holds the
// request itself: not one direct get, ever.
func TestAKeyThePassNeverDeliveredIsReadBackIntoTheListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for i, scope := range []string{"org", "seat-a", "seat-b"} {
		putBudget(ctx, t, f.budgets, scope, 10*(i+1))
	}

	wire := countWireReads(t, nc, f.budgets)
	got, err := listScopes(ctx, f, rewritten(ctx, t, f.budgets, encodeKey("seat-a")))
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	want := map[string]int{"org": 10, "seat-a": 20, "seat-b": 30}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v: the key the pass lost is still in the "+
			"stream, and a listing that answers without it reports a live "+
			"record as absent", got, want)
	}
	if n := wire.leaderReads(t); n != 1 {
		t.Errorf("the listing sent the leader %d reads key by key, want exactly "+
			"1 — the one key the pass lost. More is a read per key, which is "+
			"the cost the one pass exists to avoid", n)
	}
	if n := wire.directReads(t); n != 0 {
		t.Errorf("the listing sent %d direct gets, want 0: a direct get is "+
			"answered by whichever replica the broker picks, and one that is "+
			"behind answers \"not found\" for the very key being certified", n)
	}
}

// AND A KEY THAT IS GONE BY THE TIME IT IS READ IS ABSENT, NOT AN ERROR.
//
// The index names a key whose newest message is a delete marker too; the
// certifying read finding nothing is an answer (the key is gone), not an
// unreachable store. Raising it would fail every listing that raced a delete.
// One that leaves no marker, a lease past its bucket's age among them, goes the
// same way: in the one pass, whose copy no other could know better.
//
// Mutation: in certify take a key that holds nothing for unproven, and the
// listing makes passes until it is unavailable.
func TestAKeyThePassLostThatIsGoneByItsReadIsAbsentRatherThanAnError(t *testing.T) {
	t.Parallel()
	for _, gone := range []struct {
		name   string
		remove func(context.Context, jetstream.KeyValue, string) error
	}{
		{"deleted", func(ctx context.Context, kv jetstream.KeyValue, key string) error {
			return kv.Delete(ctx, key)
		}},
		{"purged", func(ctx context.Context, kv jetstream.KeyValue, key string) error {
			return kv.Purge(ctx, key)
		}},
		{"aged", nil},
	} {
		t.Run(gone.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			nc := embeddedNATS(t)
			f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			putBudget(ctx, t, f.budgets, "org", 1)
			putBudget(ctx, t, f.budgets, "seat-a", 2)
			kv := aging(ctx, t, f, "seat-a")
			if gone.remove != nil {
				if err := gone.remove(ctx, f.budgets, encodeKey("seat-a")); err != nil {
					t.Fatalf("remove: %v", err)
				}
				kv = rewritten(ctx, t, f.budgets, encodeKey("seat-a"))
			}

			wire := countWireReads(t, nc, f.budgets)
			got, err := listScopes(ctx, f, kv)
			if err != nil {
				t.Fatalf("a listing whose lost key had been %s failed: %v", gone.name, err)
			}
			if want := map[string]int{"org": 1}; !maps.Equal(got, want) {
				t.Fatalf("listed %v, want %v: the leader holds only a marker for "+
					"the lost key, and a marker is not a record", got, want)
			}
			// ONE THAT LEFT NOTHING may be told gone by the index alone, before or after a leader was asked for it.
			if n := wire.leaderReads(t); n != 1 && gone.remove != nil {
				t.Fatalf("made %d certifying reads, want 1: this case proves "+
					"nothing unless the removed key reached the read it is about", n)
			}
			if n := kv.passes.Load(); n != 1 {
				t.Errorf("the listing made %d passes, want the 1: the key is gone, whoever passes over the rest", n)
			}
		})
	}
}

// A BUCKET WHOSE KEYS AGE ALL THE TIME IS LISTED all the same: where each pass finds another key
// gone that its index named, no listing waits for one that finds none.
//
// Mutation: as above, and it is unavailable.
func TestABucketWhoseKeysAgeAllTheTimeIsListed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(ctx, t, f.budgets, "stays", 1)
	var scopes []string
	for i := range 40 {
		scopes = append(scopes, fmt.Sprintf("ages-%02d", i))
		putBudget(ctx, t, f.budgets, scopes[i], 1)
	}
	kv := aging(ctx, t, f, scopes...)
	const listings = 5
	for range listings {
		got, err := listScopes(ctx, f, kv)
		if err != nil {
			t.Fatalf("a listing of a bucket whose keys age: %v", err)
		}
		// Each pass so far took one key, and its own is in no answer.
		if made := int(kv.passes.Load()); got["stays"] != 1 || len(got) != 1+len(scopes)-made {
			t.Errorf("listed %d keys after %d passes, want the one that stays and the %d that have not aged",
				len(got), made, len(scopes)-made)
		}
	}
	if n := kv.passes.Load(); n != listings {
		t.Errorf("%d listings made %d passes, want one each", listings, n)
	}
}

// A MISSED KEY IS GONE, OR AS IT IS, BY A COPY THAT REACHES ITS PASS, and by no other. A leader that was
// replaced holds nothing on a key written since, or its old value, and says either as this one
// would: the key would be missing from the listing, or old in it.
//
// Mutation: in [jsapi.Leader.Proven] take an index that ends before the pass did, or a message on a
// copy that does.
func TestAMissedKeyIsReadFromACopyThatReachesItsPass(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	// The copy an older leader goes on with: it ends before this one's keys were written.
	before := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, before.budgets, "old", 1)
	for _, scope := range []string{"other", "old", "new"} {
		putBudget(t.Context(), t, f.budgets, scope, 2)
	}
	_, index, err := keysUnder(t.Context(), f.js, f.budgets, jetstream.AllKeys, false)
	if err != nil {
		t.Fatal(err)
	}
	putBudget(t.Context(), t, f.budgets, "since", 3)
	for _, tc := range []struct {
		name, scope string
		kv          jetstream.KeyValue
		short       bool // its copy never reaches the pass, so the read ends with its caller
		found       bool
	}{
		{"written since", "since", f.budgets, false, true},
		{"gone", "nobody", f.budgets, false, false},
		{"not written since", "new", f.budgets, false, true},
		{"held by nobody as the older leader has it", "new", before.budgets, true, false},
		{"an older leader's value", "old", before.budgets, true, false},
	} {
		read, err := newLeaderReader(f.js, tc.kv)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := t.Context(), func() {}
		if tc.short {
			ctx, cancel = context.WithTimeout(ctx, time.Second)
		}
		latest := map[string]jetstream.KeyValueEntry{}
		err = certify(ctx, read, "the budgets", latest, []string{encodeKey(tc.scope)}, index.Last)
		cancel()
		if errors.Is(err, coord.ErrUnavailable) != tc.short || !tc.short && err != nil {
			t.Errorf("%s: certifying it = %v, want it unavailable %t", tc.name, err, tc.short)
		}
		if _, found := latest[encodeKey(tc.scope)]; found != tc.found {
			t.Errorf("%s: it is in the listing %t, want %t", tc.name, found, tc.found)
		}
	}
}

// replayKV is a REAL bucket whose pass is one RECORDED EARLIER, as what follows a pass
// finds it: the real broker's entries (revision, headers, timestamp), and a bucket that
// has moved on. Everything else is the broker's own.
type replayKV struct {
	jetstream.KeyValue
	pass []jetstream.KeyValueEntry
}

func (k replayKV) passUnder(context.Context, []string, bool, jsapi.Index) (map[string]jetstream.KeyValueEntry, error) {
	latest := map[string]jetstream.KeyValueEntry{}
	for _, kve := range k.pass {
		latest[kve.Key()] = kve
	}
	return latest, nil
}

func (k replayKV) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	ch := make(chan jetstream.KeyValueEntry, len(k.pass)+1)
	for _, kve := range k.pass {
		ch <- kve
	}
	ch <- nil // the end of the initial values
	return stubWatcher{ch: ch}, nil
}

// askTerm is the wrapped bucket's, so its sweep purges as the bucket's own would.
func (k replayKV) askTerm() time.Duration { return k.KeyValue.(askTermer).askTerm() }

// watchHeaders is [replayKV.Watch] of the one filter its sweep watches: a
// recorded pass is handed whole.
func (k replayKV) watchHeaders(ctx context.Context, keys []string) (jetstream.KeyWatcher, error) {
	return k.Watch(ctx, keys[0])
}

// recordPass is the pass kv delivers now, markers included, for a replayKV to
// hand to a listing taken later.
func recordPass(ctx context.Context, t *testing.T, kv jetstream.KeyValue) []jetstream.KeyValueEntry {
	t.Helper()
	w, err := kv.Watch(ctx, jetstream.AllKeys)
	if err != nil {
		t.Fatalf("record the pass: %v", err)
	}
	defer func() { _ = w.Stop() }()
	var pass []jetstream.KeyValueEntry
	for kve := range w.Updates() {
		if kve == nil {
			return pass
		}
		pass = append(pass, kve)
	}
	t.Fatal("the recorded pass ended without its end marker")
	return nil
}

// markerIn reports whether pass delivered key as a delete or purge marker —
// the premise of every case that replays one.
func markerIn(pass []jetstream.KeyValueEntry, key string) bool {
	for _, kve := range pass {
		if kve.Key() == key {
			return kve.Operation() != jetstream.KeyValuePut
		}
	}
	return false
}

// A TOMBSTONE COSTS A LISTING ITS DELIVERY AND NO READ: the pass is the leader's own copy,
// so a marker in it is the leader's word that the key is gone. And sweeping it changes no
// answer. ON THE MEETS BUCKET, which has no age (the budgets bucket's age ages its markers, so
// the sweep leaves it alone); the values are a counter's only because the listing helper
// reads them.
//
// Mutation: have [certify] read each marker again.
func TestATombstoneCostsAListingNoRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"org", "seat-a", "seat-b", "gone-1", "gone-2", "purged"} {
		putBudget(ctx, t, f.meets, scope, 1)
	}
	for _, scope := range []string{"gone-1", "gone-2"} {
		if err := f.meets.Delete(ctx, encodeKey(scope)); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if err := f.meets.Purge(ctx, encodeKey("purged")); err != nil {
		t.Fatalf("purge: %v", err)
	}
	want := map[string]int{"org": 1, "seat-a": 1, "seat-b": 1}

	wire := countWireReads(t, nc, f.meets)
	got, err := listScopes(ctx, f, f.meets)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
	if n := wire.leaderReads(t) + wire.directReads(t); n != 0 {
		t.Errorf("a listing over three markers made %d reads key by key, want 0", n)
	}

	swept, err := f.SweepMarkers(ctx, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if swept != 3 {
		t.Fatalf("the sweep removed %d markers, want the 3 the bucket held", swept)
	}
	wire = countWireReads(t, nc, f.meets)
	got, err = listScopes(ctx, f, f.meets)
	if err != nil {
		t.Fatalf("listing after the sweep: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v after the sweep, want %v: removing the markers "+
			"changed the answer", got, want)
	}
	if n := wire.leaderReads(t) + wire.directReads(t); n != 0 {
		t.Errorf("a listing of a swept bucket nobody was writing made %d reads "+
			"key by key, want 0", n)
	}
}

// A LISTING BEGINS NO PASS UNTIL ITS KEY INDEX HAS ANSWERED ([answerUnder]).
// Across a link the index's reply crosses behind whatever the consumer is
// already delivering, so asked beside a run's value at its bound it waited
// the minutes the value takes and failed the listing at the lookup ceiling.
// An index that never answers shows the order without a race: no pass.
//
// Mutation: read the index in a goroutine beside the pass, and it is red.
func TestAPassOpensNoConsumerUntilItsKeyIndexAnswers(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "org", 1)
	// Its API requests find no responder, so the index never answers.
	blind, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	bucket := losing(f.budgets, "")
	err = eachEntryUnder(ctx, blind, bucket, jetstream.AllKeys, "the budgets",
		func(jetstream.KeyValueEntry) error { return nil })
	if !errors.Is(err, coord.ErrUnavailable) || !strings.Contains(err.Error(), "key index") {
		t.Fatalf("err = %v, want ErrUnavailable naming the key index", err)
	}
	if n := bucket.passes.Load(); n != 0 {
		t.Errorf("the listing made %d passes before its key index answered, want none: "+
			"across a link the index's reply then crosses behind the deliveries", n)
	}
}

// A LISTING THAT CANNOT BE CERTIFIED IS NOT A LISTING. The pass alone cannot
// tell a complete answer from one that lost a key, so a failure of either
// certifying read is the third answer, naming the listing: never the pass's
// answer as if whole, and never a partial visit before the error.
func TestAListingThatCannotBeCertifiedIsUnavailable(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)

	t.Run("the_key_index_cannot_be_read", func(t *testing.T) {
		t.Parallel()
		f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
		ctx := context.Background()
		putBudget(ctx, t, f.budgets, "org", 1)
		// A client that cannot reach the stream's index: it addresses a
		// domain this raw broker does not serve, so every API request finds
		// no responder, while the pass goes through the handle it holds.
		blind, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("client: %v", err)
		}
		shortCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var visited int
		err = eachEntryUnder(shortCtx, blind, f.budgets, jetstream.AllKeys, "the budgets",
			func(jetstream.KeyValueEntry) error { visited++; return nil })
		if !errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable: a pass nobody could certify "+
				"was handed over as the whole bucket", err)
		}
		if !strings.Contains(err.Error(), "the budgets") || !strings.Contains(err.Error(), "key index") {
			t.Errorf("err = %q, want it to name the listing and the index read "+
				"that failed", err)
		}
		if visited != 0 {
			t.Errorf("visited %d entries of a listing that failed", visited)
		}
	})

	t.Run("a_certifying_read_fails", func(t *testing.T) {
		t.Parallel()
		f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
		putBudget(t.Context(), t, f.budgets, "org", 1)
		putBudget(t.Context(), t, f.budgets, "seat-a", 1)
		// The index and the pass go through the working client and the certifying read
		// through one whose API no responder serves.
		blind, err := jsapi.Embedded().Client(nc)
		if err != nil {
			t.Fatalf("client: %v", err)
		}
		read, err := newLeaderReader(blind, f.budgets)
		if err != nil {
			t.Fatalf("reader: %v", err)
		}
		var visited int
		err = listUnder(t.Context(), f.js, read, rewritten(t.Context(), t, f.budgets, encodeKey("seat-a")),
			[]string{jetstream.AllKeys}, "the budgets", false,
			func(jetstream.KeyValueEntry) error { visited++; return nil })
		if !errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, nats.ErrNoResponders) {
			t.Fatalf("err = %v, want ErrUnavailable wrapping the read's own "+
				"failure: the key it could not read may well be live", err)
		}
		if !strings.Contains(err.Error(), "the budgets") || !strings.Contains(err.Error(), encodeKey("seat-a")) {
			t.Errorf("err = %q, want it to name the listing and the key it could not read", err)
		}
		if visited != 0 {
			t.Errorf("visited %d entries of a listing that failed", visited)
		}
	})
}

// churnFor runs write in tight loops, one goroutine per key, until the
// returned stop is called; stop reports how many writes landed and the first
// failure. A failed write ends its loop: the case asserts about keys live
// THROUGHOUT, and a failed renew is a key that may not be.
func churnFor(t *testing.T, keys []string, write func(key string) error) (stop func() (int64, error)) {
	t.Helper()
	var (
		wg     sync.WaitGroup
		writes atomic.Int64
		mu     sync.Mutex
		first  error
	)
	done := make(chan struct{})
	for _, key := range keys {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := write(key); err != nil {
					mu.Lock()
					if first == nil {
						first = fmt.Errorf("%s: %w", key, err)
					}
					mu.Unlock()
					return
				}
				writes.Add(1)
			}
		})
	}
	return func() (int64, error) {
		close(done)
		wg.Wait()
		return writes.Load(), first
	}
}

// churnListings is how many listings a churn case takes: an uncertified walk
// lost a live lease on 23% of ListLive calls against three tight renewers, so
// this many passes lose one with certainty, and certified every one is whole.
const churnListings = 300

// A LEASE RENEWED THROUGHOUT A LISTING IS IN IT.
//
// Every membership read is ListLive. A renew is an overwrite, and on a bucket
// keeping one revision per key, overwriting a key the pass has not reached
// removes the revision it was about to deliver: a live node read as gone.
//
// The listing runs on its OWN store over the same buckets, its lease bucket
// counted, so the case proves the race happened: a run in which no listing
// needed a certifying read never overlapped a pass, and would pass whatever
// the walk did.
func TestAListingNeverMissesALeaseBeingRenewed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("r%d", bucketSeq.Add(1))
	// Longer than the case runs on any box: the two that nobody renews are live throughout.
	const ttl = 15 * time.Minute
	open := func() *Store {
		s, err := Open(ctx, jsOf(nc), jsOf(nc), Config{TTL: ttl, BucketPrefix: prefix, Reach: InProcess})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		return s
	}
	writer, reader := open(), open()
	wire := countWireReads(t, nc, reader.leases.kv)

	nodes := []string{"n0", "n1", "n2", "n3", "n4"}
	leases := map[string]*coord.Lease{}
	for _, n := range nodes {
		l, _, err := writer.TryAcquire(ctx, coord.NodeResource(n), coord.AcquireOptions{
			Owner: n + ":1", TTL: ttl, Ungated: true,
		})
		if err != nil || l == nil {
			t.Fatalf("claim %s: (%v, %v)", n, l, err)
		}
		leases[n] = l
	}

	stop := churnFor(t, []string{"n0", "n2", "n4"}, func(n string) error {
		l := leases[n]
		held, err := writer.Renew(ctx, l.Resource, l.Owner, l.Epoch, ttl)
		if err == nil && !held {
			err = errors.New("the renew reported the lease lost")
		}
		return err
	})
	var misses []string
	for range churnListings {
		live, err := reader.ListLive(ctx, coord.ClassNode)
		if err != nil {
			_, _ = stop()
			t.Fatalf("ListLive: %v", err)
		}
		if got := resourcesOf(live); !slices.Equal(got, []string{
			"node:n0", "node:n1", "node:n2", "node:n3", "node:n4",
		}) && len(misses) < 5 {
			misses = append(misses, strings.Join(got, ","))
		}
	}
	renewals, err := stop()
	if err != nil {
		t.Fatalf("a renewer stopped, so its lease was not live throughout: %v", err)
	}
	if len(misses) > 0 {
		t.Fatalf("ListLive(ClassNode) answered without a lease renewed "+
			"throughout the listing; first answers: %v", misses)
	}
	if wire.leaderReads(t) == 0 {
		t.Fatalf("%d renewals across %d listings and not one listing needed a "+
			"certifying read, so the renewals never raced a pass and this run "+
			"proves nothing about one that does", renewals, churnListings)
	}
}

func resourcesOf(leases []coord.Lease) []string {
	out := make([]string, 0, len(leases))
	for _, l := range leases {
		out = append(out, l.Resource)
	}
	return out
}

// A POSITIONS ROW HEARTBEATED THROUGHOUT A LISTING IS IN IT, ONCE.
//
// The trim takes a MINIMUM across these rows, so a missed row raises the
// floor and deletes log records its node has not applied. And the pass can
// deliver one row at two revisions, which an appending listing returns twice:
// two rows for one node, one of them stale.
func TestAPositionsListingNeverMissesOrRepeatsARowBeingHeartbeated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("r%d", bucketSeq.Add(1))
	writer, reader := openFleetForTest(t, nc, prefix), openFleetForTest(t, nc, prefix)
	wire := countWireReads(t, nc, reader.positions)

	nodes := []string{"n0", "n1", "n2", "n3", "n4"}
	var seq atomic.Uint64
	heartbeat := func(n string) error {
		s := seq.Add(1)
		return writer.PutPositions(ctx, coord.NodePositions{
			NodeID:  n,
			Domains: map[string]coord.DomainPosition{"tracker": {Seq: s, AppliedThrough: s}},
		})
	}
	for _, n := range nodes {
		if err := heartbeat(n); err != nil {
			t.Fatalf("PutPositions %s: %v", n, err)
		}
	}

	stop := churnFor(t, []string{"n0", "n2", "n4"}, heartbeat)
	var wrong []string
	for range churnListings {
		rows, _, err := reader.ReadablePositions(ctx)
		if err != nil {
			_, _ = stop()
			t.Fatalf("Positions: %v", err)
		}
		got := make([]string, 0, len(rows))
		for _, r := range rows {
			got = append(got, r.NodeID)
		}
		slices.Sort(got)
		if !slices.Equal(got, nodes) && len(wrong) < 5 {
			wrong = append(wrong, strings.Join(got, ","))
		}
	}
	beats, err := stop()
	if err != nil {
		t.Fatalf("a heartbeat failed: %v", err)
	}
	if len(wrong) > 0 {
		t.Fatalf("Positions did not answer every node exactly once while three "+
			"of them heartbeated; first answers: %v", wrong)
	}
	if wire.leaderReads(t) == 0 {
		t.Fatalf("%d heartbeats across %d listings and not one listing needed a "+
			"certifying read, so this run proves nothing about a pass that races "+
			"one", beats, churnListings)
	}
}

// A LEADER READ DECODES A KEY EXACTLY AS THE CLIENT'S OWN READS DO.
//
// The certifying read decodes the stored message itself, and a different
// decoding would list a key the pass dropped or drop one it listed. On one
// server the client's direct get is exact, so the two agree field by field: a
// live key's value, revision and time, delete and purge markers as what they
// are, and a never-written key as not found.
func TestALeaderReadDecodesAKeyExactlyAsTheClientDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(ctx, t, f.budgets, "live", 7)
	putBudget(ctx, t, f.budgets, "deleted", 1)
	putBudget(ctx, t, f.budgets, "purged", 1)
	if err := f.budgets.Delete(ctx, encodeKey("deleted")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := f.budgets.Purge(ctx, encodeKey("purged")); err != nil {
		t.Fatalf("purge: %v", err)
	}
	read, err := newLeaderReader(f.js, f.budgets)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}

	// The client's view of each key: Get for a live one, its watcher for a
	// marker, since Get folds every marker into "not found" and the
	// operation has to agree.
	clientView := func(key string) jetstream.KeyValueEntry {
		t.Helper()
		w, err := f.budgets.Watch(ctx, key)
		if err != nil {
			t.Fatalf("watch %s: %v", key, err)
		}
		defer func() { _ = w.Stop() }()
		kve := <-w.Updates()
		if kve == nil {
			t.Fatalf("the client's watcher holds nothing for %s", key)
		}
		return kve
	}

	for _, scope := range []string{"live", "deleted", "purged"} {
		key := encodeKey(scope)
		got, err := read.last(ctx, key)
		if err != nil {
			t.Fatalf("leader read of %s: %v", scope, err)
		}
		want := clientView(key)
		if got.Operation() != want.Operation() || got.Revision() != want.Revision() ||
			got.Key() != want.Key() || got.Bucket() != want.Bucket() ||
			string(got.Value()) != string(want.Value()) || !got.Created().Equal(want.Created()) {
			t.Errorf("%s: the leader read decoded {%v rev %d key %q bucket %q value %q at %v}, "+
				"the client {%v rev %d key %q bucket %q value %q at %v}", scope,
				got.Operation(), got.Revision(), got.Key(), got.Bucket(), got.Value(), got.Created(),
				want.Operation(), want.Revision(), want.Key(), want.Bucket(), want.Value(), want.Created())
		}
	}
	if kve, err := f.budgets.Get(ctx, encodeKey("live")); err != nil || string(kve.Value()) != string(clientView(encodeKey("live")).Value()) {
		t.Fatalf("the client's Get and watcher disagree about a quiet key: (%v, %v)", kve, err)
	}
	if got, err := read.last(ctx, encodeKey("never-written")); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Errorf("a key with no message read as (%v, %v), want ErrKeyNotFound — "+
			"the answer certify reads as absent rather than as a failure", got, err)
	}
}

// A LISTING OVER A CLIENT BUILT ANY WAY BUT internal/jsapi FAILS AS A WIRING
// MISTAKE. Its certifying read is addressed in the API the client speaks
// ([jsapi.Of]), so a client that speaks neither is named before the broker is
// asked anything, not left to fail only listings that raced a write and be
// retried for ever as though the store were down.
func TestAListingOverAMisbuiltClientIsAWiringError(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	must := func(js jetstream.JetStream, err error) jetstream.JetStream {
		t.Helper()
		if err != nil {
			t.Fatalf("client: %v", err)
		}
		return js
	}

	t.Run("a_misbuilt_client_fails_every_listing", func(t *testing.T) {
		f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
		putBudget(context.Background(), t, f.budgets, "org", 1)
		elsewhere := must(jetstream.NewWithDomain(nc, "elsewhere"))
		err := eachEntry(context.Background(), elsewhere, f.budgets,
			func(jetstream.KeyValueEntry) error { return nil })
		if err == nil || errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("err = %v, want a wiring error that is NOT ErrUnavailable: "+
				"nothing about this client improves on a retry", err)
		}
	})
}

// embeddedNATSServing is [embeddedNATS] for a broker that serves its JetStream
// under a domain, which is how every member of the engine's embedded fleet
// runs.
func embeddedNATSServing(t *testing.T, domain string) *nats.Conn {
	t.Helper()
	ns, err := server.NewServer(&server.Options{
		ServerName:        "coordkv-domain-test",
		JetStream:         true,
		JetStreamDomain:   domain,
		Port:              -1,
		DontListen:        true,
		StoreDir:          brokertest.TempDir(t),
		JetStreamMaxStore: brokertest.StoreMaxBytes,
	})
	if err != nil {
		t.Fatalf("configure embedded server: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(30 * time.Second) {
		ns.Shutdown()
		t.Fatal("embedded nats server did not become ready")
	}
	t.Cleanup(func() {
		ns.Shutdown()
		ns.WaitForShutdown()
	})
	nc, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatalf("connect to embedded server: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// AND ON THE EMBEDDED FLEET'S OWN DOMAIN THE READ IS ANSWERED.
//
// The case above holds which API is chosen; this one holds the address it
// produces, end to end, on the fleet's domain: the only address a leaf's
// client has, since a leaf runs no JetStream. Addressed anywhere else, a
// leader read finds no responder and every listing that raced a write fails.
// (A member answers its account's API too, hence the choice is held above.)
func TestAKeyThePassLostIsReadBackOnTheEmbeddedFleetsDomain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATSServing(t, jsapi.Domain)
	js, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	store, err := OpenFleet(ctx, js, FleetConfig{
		Reach:         InProcess,
		BucketPrefix:  fmt.Sprintf("d%d", bucketSeq.Add(1)),
		MaxRateWindow: time.Minute, MaxClaimTTL: 10 * time.Minute,
		LedgerRetention: 10 * time.Minute, FireRetention: 10 * time.Minute,
		FollowRetention: 10 * time.Minute, BudgetRetention: time.Minute, RebaseRetention: 10 * time.Minute,
		StatusFreshness:  10 * time.Minute,
		CustodyRetention: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("OpenFleet: %v", err)
	}
	putBudget(ctx, t, store.budgets, "org", 1)
	putBudget(ctx, t, store.budgets, "seat-a", 2)

	got, err := listScopes(ctx, store, rewritten(ctx, t, store.budgets, encodeKey("seat-a")))
	if err != nil {
		t.Fatalf("a listing on the fleet's domain whose pass lost a key: %v", err)
	}
	if want := map[string]int{"org": 1, "seat-a": 2}; !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
}
