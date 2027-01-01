package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// passKV is a REAL bucket whose passes are changed on their way to the listing: what the
// broker's own races, a leader that moves and a connection that drops do to one, made
// deterministic. The index read, the reads by key, the watches and the stream are the
// broker's own.
type passKV struct {
	settledBucket
	// change answers for the nth pass, from 1, given what the broker answered.
	change func(nth int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error)
	passes *atomic.Int32
}

func (k passKV) passUnder(ctx context.Context, keys []string, headers bool, index jsapi.Index) (map[string]jetstream.KeyValueEntry, error) {
	latest, err := k.settledBucket.passUnder(ctx, keys, headers, index)
	if err != nil {
		return nil, err
	}
	return k.change(k.passes.Add(1), latest)
}

// passing is kv with its passes changed.
func passing(kv jetstream.KeyValue,
	change func(int32, map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error)) passKV {
	return passKV{settledBucket: kv.(settledBucket), change: change, passes: new(atomic.Int32)}
}

// losing is kv whose passes never deliver key, which nobody wrote again: what no pass over the
// leader's copy does.
func losing(kv jetstream.KeyValue, key string) passKV {
	return passing(kv, func(_ int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		delete(latest, key)
		return latest, nil
	})
}

// rewritten is kv whose passes miss key because it is written again before its turn: the value
// it held, or its marker, is stored once more and the pass has neither.
func rewritten(ctx context.Context, t *testing.T, kv jetstream.KeyValue, key string) passKV {
	return passing(kv, func(_ int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		var err error
		switch was := latest[key]; {
		case was == nil:
			t.Errorf("premise: the pass did not deliver %q, which was to be written again", key)
		case was.Operation() == jetstream.KeyValuePut:
			_, err = kv.Put(ctx, key, was.Value())
		case was.Operation() == jetstream.KeyValueDelete:
			err = kv.Delete(ctx, key)
		default:
			err = kv.Purge(ctx, key)
		}
		delete(latest, key)
		return latest, err
	})
}

// aging is f's budgets, one of whose scopes goes with every pass, in this order, without a
// marker, as a message past its bucket's age does: the index named it, and the pass has it no more.
func aging(ctx context.Context, t *testing.T, f *FleetStore, scopes ...string) passKV {
	return passing(f.budgets, func(nth int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		if int(nth) > len(scopes) {
			return latest, nil
		}
		scope := scopes[nth-1]
		if latest[encodeKey(scope)] == nil {
			t.Errorf("premise: the pass did not deliver %q, which was to go", scope)
		}
		removeEveryMessage(ctx, t, f, scope)
		delete(latest, encodeKey(scope))
		return latest, nil
	})
}

// failing is kv whose first passes, as many as failed, fail with err after they handed over
// what no listing may answer with.
func failing(kv jetstream.KeyValue, failed int32, err error) passKV {
	return passing(kv, func(nth int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		if nth > failed {
			return latest, nil
		}
		for key := range latest {
			latest[key] = leaderEntry{key: key, value: []byte(`{}`), revision: 1 << 40}
		}
		latest["half.a.pass"] = leaderEntry{key: "half.a.pass", value: []byte(`{}`), revision: 1 << 40}
		return latest, err
	})
}

// scopesOf is latest's live scopes with their counters.
func scopesOf(t *testing.T, latest map[string]jetstream.KeyValueEntry) map[string]int {
	t.Helper()
	out := map[string]int{}
	if err := visitLive(latest, func(kve jetstream.KeyValueEntry) error {
		r, err := decodeTally(kve.Value())
		if err != nil {
			return err
		}
		scope, _ := decodeKey(kve.Key())
		out[scope] = r.Slots[0].Used
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// A BUCKET'S PASS HANDS ON THE REVISION IT MUST REACH: over a copy that ends before it, as that of
// a leader that was replaced does, the pass is lost.
//
// Mutation: in passOf leave UpTo unset.
func TestAPassOfABucketIsLostBeforeTheRevisionItMustReach(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "a", 1)
	_, index, err := keysUnder(t.Context(), f.js, f.budgets, jetstream.AllKeys, false)
	if err != nil {
		t.Fatal(err)
	}
	bucket := f.budgets.(settledBucket)
	from := jsapi.Index{Last: index.Last}
	if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, from); err != nil {
		t.Errorf("a pass over a copy that ends where it must = %v", err)
	}
	from.Last++
	if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, from); !errors.Is(err, jsapi.ErrLedBefore) {
		t.Errorf("a pass over a copy that ends one before = %v, want it lost for that", err)
	}
}

// A LISTING OF SOME OF A BUCKET'S KEYS LEARNS THE BUCKET'S NEWEST MESSAGE beside its index, and its
// pass is shown its copy's end by it: every tick of a node that lists a few keys else waits for a
// heartbeat. One of the whole bucket meets that message by itself and asks for nothing more.
//
// Mutation: in indexUnder ask for it always, or never, or by the index's filter; in passOf hand it
// on to nobody.
func TestAListingOfSomeKeysLearnsTheBucketsNewestMessage(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"a", "b", "c"} {
		putBudget(t.Context(), t, f.budgets, scope, 1)
	}
	a, b, newest := encodeKey("a"), encodeKey("b"), bucketSubjects(f.budgets)+encodeKey("c")
	for _, tc := range []struct {
		keys, names []string
		newest      string
	}{
		{[]string{a}, []string{a}, newest},
		{[]string{a, b}, []string{a, b}, newest},
		{[]string{jetstream.AllKeys}, []string{a, b, encodeKey("c")}, ""},
	} {
		names, index, err := indexUnder(t.Context(), f.js, f.budgets, tc.keys)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		slices.Sort(tc.names)
		if !slices.Equal(names, tc.names) || index.Newest != tc.newest {
			t.Errorf("the index under %q named %q and the newest message on %q, want %q and %q", tc.keys, names, index.Newest, tc.names, tc.newest)
		}
		if pass := f.budgets.(settledBucket).passOf(tc.keys, false, index); pass.Mark != tc.newest || pass.UpTo != index.Last {
			t.Errorf("the pass under %q goes to %d and is shown it by %q, want %d and %q", tc.keys, pass.UpTo, pass.Mark, index.Last, tc.newest)
		}
	}
}

// NO LARGE VALUE IS READ ALONG ACROSS A LINK to show a pass its copy's end: megabytes nobody
// asked for, and a pass of small ones would be taken for lost while they cross. A message that
// the keys asked for cover is met anyway, whatever the pass is told of it.
//
// Mutation: in passOf leave the mark as the index names it, or drop it for headers too.
func TestNoLargeValueIsReadAlongAcrossALink(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	near := f.runs.(settledBucket)
	across := near
	across.pace = AcrossLink.pace()
	claims, claim, run := coord.DocumentFilter(coord.SessionClaimClass), coord.SessionClaimKey("session"), encodeKey("run")
	for _, tc := range []struct {
		name         string
		over         settledBucket
		keys, newest string
		headers      bool
		read         bool
	}{
		{"claims, and a run is the newest", across, claims, run, false, false},
		{"claims' headers, and a run is the newest", across, claims, run, true, true},
		{"claims, and a run is the newest, in process", near, claims, run, false, true},
		{"claims, and a claim is the newest", across, claims, claim, false, true},
		{"runs, and a claim is the newest", across, runRecordKeys, claim, false, true},
		{"runs, and a run is the newest", across, runRecordKeys, run, false, false},
	} {
		newest, want := bucketSubjects(f.runs)+tc.newest, ""
		if tc.read {
			want = newest
		}
		if got := tc.over.passOf([]string{tc.keys}, tc.headers, jsapi.Index{Last: 9, Newest: newest}).Mark; got != want {
			t.Errorf("%s: the pass reads %q along, want %q", tc.name, got, want)
		}
	}
}

// A PASS THAT DID NOT COME TO ITS END IS THROWN AWAY AND MADE AGAIN, nothing of it kept, and
// where none comes to its end every key is read from the leader by itself, said once in the
// log: slow, and never short, wrong or an error. A server whose passes are not the leader's
// is asked for one and no more.
//
// Mutation: keep what a lost pass handed over, or take a pass of another copy, and it is red.
func TestAPassThatDidNotComeToItsEndIsMadeAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed int32
		err    error
		passes int32
		reads  int
	}{
		{"none lost", 0, nil, 1, 0},
		{"one lost", 1, jsapi.ErrPassLost, 2, 0},
		{"all but the last lost", jsapi.PassesMost - 1, jsapi.ErrPassLost, jsapi.PassesMost, 0},
		{"every one lost", 1 << 30, jsapi.ErrPassLost, jsapi.PassesMost, 4},
		{"another copy's", 1 << 30, jsapi.ErrOtherCopy, 1, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nc := embeddedNATS(t)
			f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			want := map[string]int{"a": 1, "b": 2, "c": 3}
			for scope, used := range want {
				putBudget(t.Context(), t, f.budgets, scope, used)
			}
			putBudget(t.Context(), t, f.budgets, "gone", 1)
			if err := f.budgets.Delete(t.Context(), encodeKey("gone")); err != nil {
				t.Fatal(err)
			}
			wire := countWireReads(t, nc, f.budgets)
			read, err := newLeaderReader(f.js, f.budgets)
			if err != nil {
				t.Fatal(err)
			}
			kv := failing(f.budgets, tc.failed, fmt.Errorf("the pass: %w", tc.err))
			found, err := answerUnder(t.Context(), f.js, read, kv, []string{jetstream.AllKeys}, "the budgets", false)
			if err != nil {
				t.Fatalf("the listing = %v", err)
			}
			if got := scopesOf(t, found.latest); !maps.Equal(got, want) {
				t.Errorf("listed %v, want %v", got, want)
			}
			if n := kv.passes.Load(); n != tc.passes {
				t.Errorf("the listing made %d passes, want %d", n, tc.passes)
			}
			if n := wire.leaderReads(t); n != tc.reads {
				t.Errorf("the listing read %d keys by themselves, want %d", n, tc.reads)
			}
			said := true
			read.of.said.wholly.Do(func() { said = false })
			if want := tc.reads > 0; said != want {
				t.Errorf("the log says that every key was read by itself: %t, want %t", said, want)
			}
		})
	}
}

// A KEY THAT A PASS MISSED IS READ BY ITSELF though nobody wrote it again, and is in the listing: the
// answer shows how far its copy reaches, so it needs no second pass.
//
// Mutation: in certify leave out what the pass did not deliver.
func TestAKeyThatAPassMissedIsReadByItself(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	want := map[string]int{"a": 1, "b": 2}
	for scope, used := range want {
		putBudget(t.Context(), t, f.budgets, scope, used)
	}
	kv := passing(f.budgets, func(_ int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		delete(latest, encodeKey("a"))
		return latest, nil
	})
	got, err := listScopes(t.Context(), f, kv)
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("listed %v, %v; want %v", got, err, want)
	}
	if n := kv.passes.Load(); n != 1 {
		t.Errorf("the listing made %d passes, want 1", n)
	}
}

// A LISTING WHOSE PASSES ARE LOST READS EVERY KEY BY ITSELF, whatever they were lost to, a server that
// led before among it: that one answers for as long as its disk hangs, and no pass would be whole until
// then. Each key's answer shows how far its copy reaches, so it needs no pass to be sure of.
//
// Mutations: in answerUnder make passes until one is whole; take what a lost one delivered.
func TestAListingWhosePassesAreLostReadsEveryKeyByItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		why    error
		passes int32
	}{
		"lost":                          {jsapi.ErrPassLost, jsapi.PassesMost},
		"lost to a server led before":   {fmt.Errorf("%w: %w", jsapi.ErrPassLost, jsapi.ErrLedBefore), jsapi.PassesMost},
		"the server makes no such pass": {jsapi.ErrOtherCopy, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
			want := map[string]int{"a": 1, "b": 2}
			for scope, used := range want {
				putBudget(t.Context(), t, f.budgets, scope, used)
			}
			kv := failing(f.budgets, 1<<30, tc.why)
			got, err := listScopes(t.Context(), f, kv)
			if err != nil || !maps.Equal(got, want) {
				t.Errorf("listed %v, %v; want %v", got, err, want)
			}
			if n := kv.passes.Load(); n != tc.passes {
				t.Errorf("the listing made %d passes, want %d", n, tc.passes)
			}
		})
	}
}

// A PASS THAT FAILED FOR GOOD IS NO LISTING, and nor is one nobody could finish by key: the
// caller is told that the store could not be read, never the part that was.
func TestAListingWhosePassFailsIsUnavailableRatherThanShort(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "a", 1)
	blind, err := jsapi.Embedded().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	read, err := newLeaderReader(blind, f.budgets)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{context.Canceled, jsapi.ErrPassLost} {
		err := listUnder(t.Context(), f.js, read, failing(f.budgets, 1<<30, failure), []string{jetstream.AllKeys},
			"the budgets", false, func(kve jetstream.KeyValueEntry) error {
				t.Errorf("handed over %s of a listing that failed", kve.Key())
				return nil
			})
		if !errors.Is(err, coord.ErrUnavailable) || !strings.Contains(err.Error(), "the budgets") {
			t.Errorf("a listing whose passes end with %v, and whose leader nobody reaches = %v, "+
				"want it unavailable and named", failure, err)
		}
	}
}

// THE LEADER IS ASKED FOR SO MANY KEYS AT A TIME, and no more: one after another, a few
// hundred keys across a link are past any caller's deadline, and all of them together wait
// in the server.
//
// So is a batch of messages looked up in the completion ledger.
//
// Mutation: read the keys one by one, or all at once, and it is red.
func TestAReadOfManyAsksItsLeaderForSoManyKeysAtATime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reach  Reach
		runs   bool
		ledger bool
	}{
		{name: "small values", reach: InProcess},
		{name: "small values across a link", reach: AcrossLink},
		{name: "runs in process", reach: InProcess, runs: true},
		{name: "a batch's marks across a link", reach: AcrossLink, ledger: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ns, nc := embeddedServer(t)
			f := openFleetVia(t, jsOf(nc), tc.reach, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			kv := f.budgets
			switch {
			case tc.runs:
				kv = f.runs
			case tc.ledger:
				kv = f.ledger
			}
			var names, keys []string
			for i := range 2*readsAtOnce + 1 {
				names = append(names, fmt.Sprintf("k%02d", i))
				keys = append(keys, encodeKey(names[i]))
				if tc.ledger {
					keys[i] = ledgerKey("swe", names[i])
				}
				if _, err := kv.Put(t.Context(), keys[i], []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
			}
			read, err := newLeaderReader(f.js, kv)
			if err != nil {
				t.Fatal(err)
			}
			held := jsapitest.Hold(t, ns, jsapitest.MsgGet(bucketStream(kv)))
			type answer struct {
				found int
				err   error
			}
			done := make(chan answer, 1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			go func() {
				if tc.ledger {
					by, err := f.WorkedBy(ctx, "swe", names)
					done <- answer{len(by), err}
					return
				}
				found, err := read.each(ctx, keys, 0)
				done <- answer{len(found), err}
			}()
			// ONE ASKED AGAIN, held for longer than a read waits, is the key it was.
			asked := map[string]*jsapitest.Read{}
			take := func() {
				r, err := held.Next(ctx)
				if err != nil {
					t.Fatalf("%d keys asked for before any was answered, want %d: %v", len(asked), readsAtOnce, err)
				}
				var q server.JSApiMsgGetRequest
				if err := json.Unmarshal(r.Request(), &q); err != nil {
					t.Fatal(err)
				}
				asked[q.LastFor] = r
			}
			for len(asked) < readsAtOnce {
				take()
			}
			for range readsAtOnce { // each asked again, so any other key was by now
				take()
			}
			if len(asked) != readsAtOnce {
				t.Errorf("%d keys were asked for before any was answered, want %d", len(asked), readsAtOnce)
			}
			held.Release()
			for _, r := range asked {
				if err := r.Answer(); err != nil {
					t.Fatal(err)
				}
			}
			if got := <-done; got.err != nil || got.found != len(keys) {
				t.Errorf("read %d of %d keys, %v", got.found, len(keys), got.err)
			}
		})
	}
}

// A VALUE THAT IS GIVEN ITS OWN CROSSING IS ASKED FOR BY ITSELF across a link, since beside
// another it would take both's: the next is asked for once it has come.
//
// Mutation: read a run's records together across a link, and it is red.
func TestARunIsAskedForByItselfAcrossALink(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetVia(t, jsOf(nc), AcrossLink, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	keys := make([]string, readsAtOnce)
	for i := range keys {
		keys[i] = encodeKey(fmt.Sprintf("k%02d", i))
		if _, err := f.runs.Put(t.Context(), keys[i], []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	read, err := newLeaderReader(f.js, f.runs)
	if err != nil {
		t.Fatal(err)
	}
	held := jsapitest.Hold(t, ns, jsapitest.MsgGet(bucketStream(f.runs)))
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	go func() {
		found, err := read.each(ctx, keys, 0)
		if err == nil && len(found) != len(keys) {
			err = fmt.Errorf("%d of %d keys were read", len(found), len(keys))
		}
		done <- err
	}()
	for i := range keys {
		r, err := held.Next(ctx)
		if err != nil {
			t.Fatalf("after %d of %d keys: %v", i, len(keys), err)
		}
		if beside, err := held.Fence(ctx, nc); err != nil || beside != 0 {
			t.Fatalf("%d runs were asked for beside the one that had not come, %v", beside, err)
		}
		if err := r.Pass(); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// aroundKV is a REAL bucket with something done before a watch's watcher and between that and its listing.
type aroundKV struct {
	settledBucket
	before, between func()
}

func (k aroundKV) watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error) {
	k.before()
	w, err := k.settledBucket.watchPast(ctx, keys, revision)
	k.between()
	return w, err
}

// A WATCH KNOWS WHAT IS WRITTEN AS IT BEGINS, and says it once: a value, a new key and a removal each,
// before its watcher and between that and its listing.
//
// Mutations: take every delivery for news ([watching.news]); begin with the listing and then watch from
// now on.
func TestAWatchKnowsWhatIsWrittenAsItBegins(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"rewritten", "removed-1", "removed-2", "kept"} {
		putBudget(t.Context(), t, f.budgets, scope, 1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	written := func(n int) func() {
		return func() {
			putBudget(ctx, t, f.budgets, "rewritten", 1+n)
			putBudget(ctx, t, f.budgets, fmt.Sprintf("new-%d", n), n)
			if err := f.budgets.Delete(ctx, encodeKey(fmt.Sprintf("removed-%d", n))); err != nil {
				t.Fatal(err)
			}
		}
	}
	on, err := watchUnder(ctx, f.js, aroundKV{settledBucket: f.budgets.(settledBucket), before: written(1), between: written(2)},
		jetstream.AllKeys, "the budgets")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = on.w.Stop() }()
	if got, want := scopesOf(t, on.latest), map[string]int{"rewritten": 3, "new-1": 1, "new-2": 2, "kept": 1}; !maps.Equal(got, want) {
		t.Errorf("the watch began with %v, want %v", got, want)
	}
	putBudget(ctx, t, f.budgets, "after", 4)
	if kve, ok := on.next(ctx); !ok || kve.Key() != encodeKey("after") {
		t.Errorf("the first news of the watch is %v, %t; want what was written after it began", kve, ok)
	}
}

// WHAT A WATCH ALREADY KNOWS IS NO NEWS when it is delivered: a revision its key had, and one from
// before the listing of a key the leader no longer held.
//
// Mutation: in [watching.known] leave out either half.
func TestWhatAWatchAlreadyKnowsIsNoNews(t *testing.T) {
	t.Parallel()
	on := &watching{answer: answer{upTo: 10}, seen: 10,
		held: map[string]heard{"read-late": {revision: 14}, "listed": {revision: 7}}}
	for _, tc := range []struct {
		key      string
		revision uint64
		want     bool
	}{
		{"listed", 7, false},
		{"gone-by-then", 9, false},
		{"new", 11, true},
		{"new", 11, false},
		{"read-late", 12, false},
		{"read-late", 14, false},
		{"read-late", 15, true},
		{"listed", 16, true},
	} {
		if got := on.news(leaderEntry{key: tc.key, revision: tc.revision}); got != tc.want {
			t.Errorf("%s at %d is news: %t, want %t", tc.key, tc.revision, got, tc.want)
		}
	}
	if on.news(nil) {
		t.Error("the end of a watcher's first answer is news")
	}
}

// WHAT A LISTING READS BY ITSELF REACHES AS FAR AS ITS PASS DID, though the node went by an earlier end
// a moment before: a leader that was replaced answers for the key with what it held, and is held to the
// listing's own index.
//
// Mutation: in [leaderReader.each] leave out the revision that the pass reached.
func TestAListingsOwnReadIsHeldToItsIndex(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f, peer := openFleetForTest(t, nc, "listed"), openFleetForTest(t, nc, "listed")
	putBudget(t.Context(), t, f.budgets, "a", 1)
	old := oldLeaderOf(t, ns, f.budgets, encodeKey("a"))
	read, err := newLeaderReader(f.js, f.budgets)
	if err != nil {
		t.Fatal(err)
	}
	// AN END THAT NO TIME ENDS, the one from before the other node's write: sent an hour from now, it is
	// gone by for as long as the case runs.
	read.of.proof.Wrote(1, time.Now().Add(time.Hour))
	putBudget(t.Context(), t, peer.budgets, "a", 2)
	old.left.Store(1 << 30)
	found, err := answerUnder(t.Context(), f.js, read, losing(f.budgets, encodeKey("a")), []string{jetstream.AllKeys}, "the budgets", false)
	old.left.Store(0)
	if err != nil {
		t.Fatalf("the listing = %v", err)
	}
	if got := scopesOf(t, found.latest); !maps.Equal(got, map[string]int{"a": 2}) {
		t.Errorf("listed %v, want a at the 2 that another node wrote", got)
	}
}
