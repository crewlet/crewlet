package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// losing is kv whose passes never deliver key: one written again before its turn.
func losing(kv jetstream.KeyValue, key string) passKV {
	return passing(kv, func(_ int32, latest map[string]jetstream.KeyValueEntry) (map[string]jetstream.KeyValueEntry, error) {
		delete(latest, key)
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
// Mutation: leave the pass's UpTo or its Prove unset in passOf, and it is red.
func TestAPassOfABucketIsLostBeforeTheRevisionItMustReach(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "a", 1)
	_, index, err := keysUnder(t.Context(), f.js, f.budgets, jetstream.AllKeys)
	if err != nil {
		t.Fatal(err)
	}
	bucket := f.budgets.(settledBucket)
	if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, jsapi.Index{Last: index.Last}); err != nil {
		t.Errorf("a pass over a copy that ends where it must = %v", err)
	}
	if _, err := bucket.passUnder(t.Context(), []string{jetstream.AllKeys}, false, jsapi.Index{Last: index.Last + 1}); !errors.Is(err, jsapi.ErrPassLost) {
		t.Errorf("a pass over a copy that ends one before = %v, want it lost", err)
	}
}

// A PASS ALWAYS KNOWS HOW FAR IT GOES, or a heartbeat between two deliveries ends it; and its copy
// has to show that it goes there only while a member is away, or every listing of a few keys waits
// for a heartbeat.
//
// Mutation: hand UpTo on only where the leader is not settled, or set Prove always, and it is red.
func TestAPassOfABucketKnowsItsEndAndProvesItOnlyWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	bucket := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1))).budgets.(settledBucket)
	for _, settled := range []bool{true, false} {
		pass := bucket.passOf([]string{jetstream.AllKeys}, false, jsapi.Index{Last: 7, Settled: settled})
		if pass.UpTo != 7 || pass.Prove == settled {
			t.Errorf("a pass whose leader heard from every member (%v) goes to %d and shows it: %v, want 7 and %v",
				settled, pass.UpTo, pass.Prove, !settled)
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

// A READ-BACK TAKES NOTHING OLDER WHERE NOTHING CAN PROVE IT, on a broker of somebody else's with a
// member away: the record was just stored, so whoever takes itself for the leader and holds the one
// before it is not to be believed. Any other read there has no better word, and takes it.
//
// Mutation: in [leaderReader.proven] fall back on [leaderReader.led] for every read.
func TestAReadBackThatNothingProvesTakesNothingOlder(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, "others")
	before, err := f.budgets.Put(t.Context(), "k", []byte("before"))
	if err != nil {
		t.Fatal(err)
	}
	revision, err := f.budgets.Put(t.Context(), "k", []byte("stored"))
	if err != nil {
		t.Fatal(err)
	}
	stream, subject := bucketStream(f.budgets), bucketSubjects(f.budgets)+"k"
	old, err := json.Marshal(server.JSApiMsgGetResponse{
		Message: &server.StoredMsg{Subject: subject, Sequence: before, Data: []byte("before")}})
	if err != nil {
		t.Fatal(err)
	}
	for question, answer := range map[string]func(*jsapitest.Read) error{
		jsapitest.StreamInfo(stream): func(asked *jsapitest.Read) error {
			return asked.Changed(func(info *server.StreamInfo) {
				info.Cluster = &server.ClusterInfo{Name: "theirs", Leader: "a", Replicas: []*server.PeerInfo{
					{Name: "b", Current: true, Active: time.Millisecond}, {Name: "c", Offline: true, Active: time.Hour}}}
			})
		},
		jsapitest.MsgGet(stream):         func(asked *jsapitest.Read) error { return nc.Publish(asked.Reply(), old) },
		"$JS.API.DIRECT.GET." + stream:   func(asked *jsapitest.Read) error { return asked.Refuse(server.NewJSNoMessageFoundError()) },
		jsapitest.ConsumerCreate(stream): func(asked *jsapitest.Read) error { return nc.Publish(asked.Reply(), []byte(`{"config":{}}`)) },
	} {
		held := jsapitest.Hold(t, ns, question)
		go func() {
			for {
				asked, err := held.Next(t.Context())
				if err != nil {
					return
				}
				_ = answer(asked)
			}
		}()
	}
	read, err := newLeaderReader(f.js, f.budgets)
	if err != nil {
		t.Fatal(err)
	}
	if kve, err := read.since(t.Context(), "k", revision); !errors.Is(err, jsapi.ErrOtherCopy) {
		t.Errorf("read back at %d = %v, %v; want it said that another copy may have answered", revision, kve, err)
	}
	if kve, err := read.last(t.Context(), "k"); err != nil || kve.Revision() != before {
		t.Errorf("any other read = %v, %v; want what whoever leads there says", kve, err)
	}
}
