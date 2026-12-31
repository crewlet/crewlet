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
// a leader that was replaced does, the pass is lost, whomever the leader of the index has heard
// from. One that was taken out of the group while it hung is named by nobody.
//
// Mutation: in passOf leave UpTo unset, or set it only where the leader is not settled.
func TestAPassOfABucketIsLostBeforeTheRevisionItMustReach(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "a", 1)
	_, index, err := keysUnder(t.Context(), f.js, f.budgets, jetstream.AllKeys, false)
	if err != nil {
		t.Fatal(err)
	}
	bucket := f.budgets.(settledBucket)
	for _, settled := range []bool{true, false} {
		from := jsapi.Index{Last: index.Last, Settled: settled}
		if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, from); err != nil {
			t.Errorf("settled %t: a pass over a copy that ends where it must = %v", settled, err)
		}
		from.Last++
		if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, from); !errors.Is(err, jsapi.ErrLedBefore) {
			t.Errorf("settled %t: a pass over a copy that ends one before = %v, want it lost for that", settled, err)
		}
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
		names, index, err := indexUnder(t.Context(), f.js, f.budgets, tc.keys, "the budgets")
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
		{"all but the last lost", passesMost - 1, jsapi.ErrPassLost, passesMost, 0},
		{"every one lost", 1 << 30, jsapi.ErrPassLost, passesMost, 4},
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

// A PASS THAT MISSED A KEY THE LEADER ANSWERS FOR AS THE INDEX HAD IT is made again: whoever
// answers so has not got what the pass missed the key for.
//
// Mutation: in answerUnder take what certify could not prove for the answer, or for a failure.
func TestAPassWithoutAKeyThatNobodyWroteAgainIsMadeAgain(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	want := map[string]int{"a": 1, "b": 2}
	for scope, used := range want {
		putBudget(t.Context(), t, f.budgets, scope, used)
	}
	kv := passing(f.budgets, func(nth int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		if nth == 1 {
			delete(latest, encodeKey("a"))
		}
		return latest, nil
	})
	got, err := listScopes(t.Context(), f, kv)
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("listed %v, %v; want %v", got, err, want)
	}
	if n := kv.passes.Load(); n != 2 {
		t.Errorf("the listing made %d passes, want 2", n)
	}
}

// NO KEY IS READ BY ITSELF ONCE A PASS MET A SERVER THAT LED BEFORE, though the leader has heard
// from every member: it answers beside the leader, and would answer for one key too, without a
// word of whose copy it is. The listing makes another pass, and where none is whole within its
// own bound it is unavailable.
//
// Mutation: in answerUnder let a settled leader's third lost pass read by key whatever it was
// lost to, a pass of another copy whatever came before it, go by the last pass alone, or take an
// unproven answer for no sign of such a server.
func TestNoKeyIsReadByItselfOnceAnOlderLeaderAnswered(t *testing.T) {
	t.Parallel()
	met := fmt.Errorf("%w: %w", jsapi.ErrPassLost, jsapi.ErrLedBefore)
	for _, tc := range []struct {
		name string
		lost func(nth int32) error
		why  error // what an unavailable listing says, or nil for one that is answered
		// missed is a first pass without the key, which nobody wrote again.
		missed bool
	}{
		{"until one is whole", func(nth int32) error {
			if nth <= passesMost+1 {
				return met
			}
			return nil
		}, nil, false},
		{"every one of them", func(int32) error { return met }, jsapi.ErrLedBefore, false},
		{"the first, and the others are lost", func(nth int32) error {
			if nth == 1 {
				return met
			}
			return jsapi.ErrPassLost
		}, jsapi.ErrPassLost, false},
		{"the first, and the others are no leader's", func(nth int32) error {
			if nth == 1 {
				return met
			}
			return jsapi.ErrOtherCopy
		}, jsapi.ErrOtherCopy, false},
		{"none, but the first missed a key it answers for as before", func(nth int32) error {
			if nth == 1 {
				return nil
			}
			return jsapi.ErrPassLost
		}, jsapi.ErrPassLost, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nc := embeddedNATS(t)
			// A caller without a deadline: a listing goes on for as long as its client waits.
			client, err := jetstream.New(nc, jetstream.WithDefaultTimeout(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			f := openFleetOf(t, client, fmt.Sprintf("f%d", bucketSeq.Add(1)), func(*FleetConfig) {})
			putBudget(t.Context(), t, f.budgets, "a", 1)
			wire := countWireReads(t, nc, f.budgets)
			read, err := newLeaderReader(f.js, f.budgets)
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			if tc.missed {
				reads = 1
			}
			kv := passing(f.budgets, func(nth int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
				if tc.missed && nth == 1 {
					delete(latest, encodeKey("a"))
				}
				return latest, tc.lost(nth)
			})
			found, err := answerUnder(t.Context(), f.js, read, kv, []string{jetstream.AllKeys}, "the budgets", false)
			switch {
			case tc.why == nil && (err != nil || !maps.Equal(scopesOf(t, found.latest), map[string]int{"a": 1})):
				t.Errorf("listed %v, %v; want the first whole pass's", scopesOf(t, found.latest), err)
			case tc.why != nil && (!errors.Is(err, coord.ErrUnavailable) || !errors.Is(err, tc.why)):
				t.Errorf("the listing = %v, want it unavailable for %v", err, tc.why)
			}
			if n := kv.passes.Load(); n <= passesMost {
				t.Errorf("the listing made %d passes, want more than %d", n, passesMost)
			}
			if n := wire.leaderReads(t); n != reads {
				t.Errorf("the listing read %d keys by themselves, want %d", n, reads)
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
// Mutation: read the keys one by one, or all at once, and it is red.
func TestAListingAsksItsLeaderForSoManyKeysAtATime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach Reach
		runs  bool
	}{
		{"small values", InProcess, false},
		{"small values across a link", AcrossLink, false},
		{"runs in process", InProcess, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ns, nc := embeddedServer(t)
			f := openFleetVia(t, jsOf(nc), tc.reach, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			kv := f.budgets
			if tc.runs {
				kv = f.runs
			}
			var keys []string
			for i := range 2*readsAtOnce + 1 {
				keys = append(keys, encodeKey(fmt.Sprintf("k%02d", i)))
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
				found []jetstream.KeyValueEntry
				err   error
			}
			done := make(chan answer, 1)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			go func() {
				found, err := read.each(ctx, keys, read.led)
				done <- answer{found, err}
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
			if got := <-done; got.err != nil || len(got.found) != len(keys) {
				t.Errorf("read %d of %d keys, %v", len(got.found), len(keys), got.err)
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
		found, err := read.each(ctx, keys, read.led)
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

// betweenKV is a REAL bucket that is written between a watch's listing and its watcher.
type betweenKV struct {
	settledBucket
	write func()
}

func (k betweenKV) watchPast(ctx context.Context, keys string, revision uint64) (jetstream.KeyWatcher, error) {
	k.write()
	return k.settledBucket.watchPast(ctx, keys, revision)
}

// A WATCH HEARS WHAT WAS WRITTEN BETWEEN ITS FIRST ANSWER AND ITS WATCHER: a value, a new key
// and a removal each. Nothing says them again.
//
// Mutation: watch from now on ([settledBucket.watchUpdates]), and it hears none of them.
func TestAWatchHearsWhatWasWrittenBetweenItsAnswerAndItsWatcher(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"rewritten", "removed", "kept"} {
		putBudget(t.Context(), t, f.budgets, scope, 1)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	on, err := watchUnder(ctx, f.js, betweenKV{settledBucket: f.budgets.(settledBucket), write: func() {
		putBudget(ctx, t, f.budgets, "rewritten", 2)
		putBudget(ctx, t, f.budgets, "new", 3)
		if err := f.budgets.Delete(ctx, encodeKey("removed")); err != nil {
			t.Fatal(err)
		}
	}}, jetstream.AllKeys, "the budgets")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = on.w.Stop() }()
	if got, want := scopesOf(t, on.latest), map[string]int{"rewritten": 1, "removed": 1, "kept": 1}; !maps.Equal(got, want) {
		t.Fatalf("premise: the first answer = %v, want %v, as it was before the writes", got, want)
	}
	for len(on.held) < 4 || on.latest[encodeKey("removed")].Operation() == jetstream.KeyValuePut {
		select {
		case kve := <-on.w.Updates():
			if on.news(kve) {
				on.latest[kve.Key()] = kve
			}
		case <-ctx.Done():
			t.Fatalf("the watch heard %v of the writes before its watcher", scopesOf(t, on.latest))
		}
	}
	if got, want := scopesOf(t, on.latest), map[string]int{"rewritten": 2, "new": 3, "kept": 1}; !maps.Equal(got, want) {
		t.Errorf("the watch knows %v, want %v", got, want)
	}
}

// WHAT A WATCH ALREADY KNOWS IS NO NEWS, however late a copy that is behind delivers it: a
// revision its key had, and one from before the listing of a key the leader no longer held.
//
// Mutation: in [watching.news] leave out either half of the comparison.
func TestWhatAWatchAlreadyKnowsIsNoNews(t *testing.T) {
	t.Parallel()
	on := &watching{answer: answer{upTo: 10}, held: map[string]uint64{"read-late": 14, "listed": 7}}
	for _, tc := range []struct {
		key      string
		revision uint64
		want     bool
	}{
		{"gone-by-then", 9, false},
		{"listed", 7, false},
		{"read-late", 12, false},
		{"read-late", 14, false},
		{"read-late", 15, true},
		{"read-late", 15, false},
		{"new", 11, true},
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

// WHAT A LISTING READS BY ITSELF WHILE A MEMBER IS AWAY SHOWS THAT IT IS CURRENT, as its pass did: a
// leader that was replaced isn't asked for it, neither because it says it leads nor on a word that was
// good before the member went.
//
// Mutations: in [answerUnder] have every such key read by [leaderReader.led], or by [leaderReader.last].
func TestAListingsOwnReadIsHeldToItsIndexWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f, peer := openFleetForTest(t, nc, "listed"), openFleetForTest(t, nc, "listed")
	putBudget(t.Context(), t, f.budgets, "a", 1)
	old := oldLeaderOf(t, ns, f.budgets, encodeKey("a"))
	// BY ANOTHER NODE, so that this one's own writes say nothing of it.
	putBudget(t.Context(), t, peer.budgets, "a", 2)
	var away atomic.Bool
	infos := jsapitest.Hold(t, ns, jsapitest.StreamInfo(bucketStream(f.budgets)))
	go func() {
		for {
			asked, err := infos.Next(t.Context())
			if err != nil {
				return
			}
			if !away.Load() {
				_ = asked.Pass()
				continue
			}
			_ = asked.Changed(func(info *server.StreamInfo) {
				info.Cluster = &server.ClusterInfo{Name: "three", Leader: "a", Replicas: []*server.PeerInfo{
					{Name: "b", Current: true, Active: time.Millisecond}, {Name: "c", Offline: true, Active: time.Hour}}}
			})
		}
	}()
	read, err := newLeaderReader(f.js, f.budgets)
	if err != nil {
		t.Fatal(err)
	}
	// THE WORD FROM BEFORE is kept by a read of a key that isn't there.
	if _, err := read.last(t.Context(), encodeKey("none")); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("read of a key that isn't there = %v", err)
	}
	away.Store(true)
	old.left.Store(1 << 30)
	found, err := answerUnder(t.Context(), f.js, read, losing(f.budgets, encodeKey("a")), []string{jetstream.AllKeys}, "the budgets", false)
	if err != nil {
		t.Fatalf("the listing = %v", err)
	}
	if got := scopesOf(t, found.latest); !maps.Equal(got, map[string]int{"a": 2}) {
		t.Errorf("listed %v, want a at the 2 that another node wrote", got)
	}
	if n := old.held.Count(); n != 0 {
		t.Errorf("whoever takes itself for the leader was asked for the key %d times, want never", n)
	}
}

// A NODE'S OWN WRITE COUNTS WHERE NOTHING CAN PROVE A READ, on a broker of somebody else's with a
// member away: the record was just stored, so whoever takes itself for the leader and holds the one
// before it is not to be believed, and is asked until one that holds it answers. A node that didn't
// write it has no better word there, and takes what it hears.
//
// Mutation: in [jsapi.Leader.Proven] take the last resort's answer as it comes.
func TestAReadThatNothingProvesIsHeldToTheNodesOwnWrite(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f, peer := openFleetForTest(t, nc, "others"), openFleetForTest(t, nc, "others")
	var before, stored uint64
	heard := 0
	// THE ONE IN TWENTY IS ENOUGH: on a box as slow as that the write may be old before it is read back.
	for i := 0; i < 20 && heard == 0; i++ {
		key := fmt.Sprintf("k%d", i)
		var err error
		if before, err = f.budgets.Put(t.Context(), key, []byte("before")); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			theirs(t, ns, f.budgets)
		}
		old := oldLeaderOf(t, ns, f.budgets, key)
		if stored, err = f.budgets.Put(t.Context(), key, []byte("stored")); err != nil {
			t.Fatal(err)
		}
		old.left.Store(2)
		kve, err := f.get(t.Context(), f.budgets, key)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if kve.Revision() == stored && old.left.Load() <= 0 {
			heard++
		}
		old.left.Store(1)
		if kve, err := peer.get(t.Context(), peer.budgets, key); err != nil || kve.Revision() != before {
			t.Errorf("the read of a node that didn't write it = %v, %v; want what whoever leads there says, revision %d",
				kve, err, before)
		}
		old.held.Release()
	}
	if heard == 0 {
		t.Errorf("no read back passed over the record before its write")
	}
}
