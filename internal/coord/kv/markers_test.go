package kv

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// streamMessages is how many messages kv's stream holds: the count a removed
// marker, or a wrongly removed value, shows up in.
func streamMessages(ctx context.Context, t *testing.T, f *FleetStore, kv jetstream.KeyValue) uint64 {
	t.Helper()
	stream, err := f.js.Stream(ctx, bucketStream(kv))
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return info.State.Msgs
}

// THE SWEEP REMOVES EXACTLY THE MARKERS OLDER THAN ITS CUTOFF.
//
// A marker written after the cutoff stays, and a live value is never touched
// at any cutoff. The count is the broker's (messages the purge REMOVED),
// checked against the stream's, so a sweep counting what it asked for fails.
func TestTheSweepRemovesExactlyTheMarkersOlderThanItsCutoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for _, scope := range []string{"live", "old", "young"} {
		putBudget(ctx, t, f.budgets, scope, 1)
	}
	if err := f.budgets.Delete(ctx, encodeKey("old")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// An embedded broker stamps markers with this process's clock: a gap
	// either side of the cutoff keeps the two markers on their sides of it.
	time.Sleep(20 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(20 * time.Millisecond)
	if err := f.budgets.Purge(ctx, encodeKey("young")); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if n := streamMessages(ctx, t, f, f.budgets); n != 3 {
		t.Fatalf("the bucket holds %d messages before the sweep, want 3 — one "+
			"value and two markers", n)
	}

	if swept, err := sweepMarkers(ctx, f.js, f.budgets, cutoff.Add(-time.Hour)); err != nil || swept != 0 {
		t.Fatalf("a sweep with a cutoff before every marker = (%d, %v), want (0, nil)", swept, err)
	}
	swept, err := sweepMarkers(ctx, f.js, f.budgets, cutoff)
	if err != nil || swept != 1 {
		t.Fatalf("a sweep between the two markers = (%d, %v), want (1, nil): "+
			"only the marker written before the cutoff goes", swept, err)
	}
	if n := streamMessages(ctx, t, f, f.budgets); n != 2 {
		t.Fatalf("the bucket holds %d messages after sweeping the older marker, want 2", n)
	}
	swept, err = sweepMarkers(ctx, f.js, f.budgets, time.Now().Add(time.Hour))
	if err != nil || swept != 1 {
		t.Fatalf("a sweep after both markers = (%d, %v), want (1, nil)", swept, err)
	}
	names, _, err := keysUnder(ctx, f.js, f.budgets, jetstream.AllKeys, false)
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	if want := []string{encodeKey("live")}; !slices.Equal(names, want) {
		t.Fatalf("the index names %v after the sweep, want %v: the live value "+
			"and nothing else", names, want)
	}
	if kve, err := f.budgets.Get(ctx, encodeKey("live")); err != nil || kve.Revision() == 0 {
		t.Fatalf("the live value after the sweep = (%v, %v)", kve, err)
	}
}

// THE SWEEP NEVER REMOVES A VALUE WRITTEN AFTER ITS PASS SAW THE MARKER.
//
// The client's PurgeDeletes purges a marker's subject outright, losing a key
// re-created after its watcher saw the marker; the purge here is bounded at the
// marker's revision by the broker, so the later value survives. The pass is
// replayed from before the re-creation, forcing that interleaving every time.
func TestTheSweepNeverRemovesAValueWrittenAfterItsPassSawTheMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(ctx, t, f.budgets, "seat-a", 1)
	if err := f.budgets.Purge(ctx, encodeKey("seat-a")); err != nil {
		t.Fatalf("purge: %v", err)
	}
	before := recordPass(ctx, t, f.budgets)
	if !markerIn(before, encodeKey("seat-a")) {
		t.Fatal("the recorded pass holds no marker for seat-a, so the sweep has nothing to race")
	}
	putBudget(ctx, t, f.budgets, "seat-a", 7)

	swept, err := sweepMarkers(ctx, f.js, replayKV{KeyValue: f.budgets, pass: before}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if swept != 0 {
		t.Errorf("the sweep reports removing %d messages, want 0: the marker it "+
			"saw was already replaced by the value written after it", swept)
	}
	got, err := listScopes(ctx, f, f.budgets)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if want := map[string]int{"seat-a": 7}; !maps.Equal(got, want) {
		t.Fatalf("listed %v after the sweep, want %v: the value written after "+
			"the sweep's pass saw the marker was removed with it", got, want)
	}
}

// EVERY BUCKET THE BROKER NEVER AGES IS SWEPT, and no other.
//
// The set is DERIVED from each bucket's retention, held here against the
// broker's account of every stream the store made: a hand-kept list would miss
// a new ageless bucket and keep sweeping one that took an age.
func TestEveryBucketTheBrokerNeverAgesIsSwept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
	f := openFleetForTest(t, nc, prefix)

	var ageless, aged []string
	streams := f.js.ListStreams(ctx)
	for info := range streams.Info() {
		bucket, ok := strings.CutPrefix(info.Config.Name, "KV_"+prefix+"_")
		if !ok {
			continue
		}
		if info.Config.MaxAge == 0 {
			ageless = append(ageless, bucket)
		} else {
			aged = append(aged, bucket)
		}
	}
	if err := streams.Err(); err != nil {
		t.Fatalf("list streams: %v", err)
	}
	buckets, err := f.sweptBuckets(ctx)
	if err != nil {
		t.Fatalf("the buckets a sweep walks: %v", err)
	}
	var swept []string
	for _, kv := range buckets {
		swept = append(swept, strings.TrimPrefix(kv.Bucket(), prefix+"_"))
	}
	slices.Sort(ageless)
	slices.Sort(swept)
	if !slices.Equal(swept, ageless) {
		t.Fatalf("the sweep covers %v, and the buckets the broker never ages "+
			"are %v", swept, ageless)
	}
	for _, must := range []string{"sandbox_runs", "secrets", "mailboxes", "chat_reads", "statelog_positions",
		"harness_pending"} {
		if !slices.Contains(swept, must) {
			t.Errorf("the %s bucket removes records and has no age, and the sweep does not cover it", must)
		}
	}
	// AND A BUCKET WITH AN AGE IS LEFT TO IT: sweeping the broker-aged
	// token counters' windows would be a second retention.
	if slices.Contains(swept, "budgets") {
		t.Error("the sweep covers the budgets bucket, which the broker ages")
	}
	if len(aged) == 0 {
		t.Fatal("no bucket with an age was found, so this case cannot tell a derived set from every bucket")
	}
}

// A CREATE OVER A MARKER THE SWEEP REMOVES MID-WAY STILL CREATES.
//
// The interleaving [createKey] exists for: it reads a marker, the sweep removes
// it, and the write at the marker's revision is refused against an empty
// subject. The client's Create reported that as the key existing (a removed
// mailbox still registered, a released claim never retaken); read again from
// the leader, the key holds nothing, and the create writes at zero and wins.
func TestACreateOverAMarkerTheSweepRemovesMidWayStillCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	key := encodeKey("turn-1")
	if _, err := f.runs.Put(ctx, key, []byte(`{"status":"done"}`)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := f.runs.Purge(ctx, key); err != nil {
		t.Fatalf("purge: %v", err)
	}
	purge, err := newLeaderPurge(f.js, f.runs)
	if err != nil {
		t.Fatalf("purger: %v", err)
	}
	racing := &racedCreate{KeyValue: f.runs, sweep: func(ctx context.Context, key string, revision uint64) error {
		_, err := purge.through(ctx, key, revision)
		return err
	}}

	revision, err := createKey(ctx, f.js, racing, key, []byte(`{"status":"running"}`), nil)
	if err != nil {
		t.Fatalf("a create over a marker swept between its read and its write = %v, "+
			"want it created: the key holds nothing at all", err)
	}
	if racing.sweeps != 1 {
		t.Fatalf("the sweep ran %d times inside the create, want 1 — this case "+
			"proves nothing unless the create reached the write over the marker", racing.sweeps)
	}
	kve, err := f.runs.Get(ctx, key)
	if err != nil || kve.Revision() != revision || string(kve.Value()) != `{"status":"running"}` {
		t.Fatalf("the created run reads back as (%v, %v), want revision %d", kve, err, revision)
	}
}

// racedCreate is a bucket whose first conditional write at a NON-ZERO revision
// (only ever a create stepping over the marker it read) first purges the
// subject through that revision, exactly as [sweepMarkers] would.
type racedCreate struct {
	jetstream.KeyValue
	sweep  func(ctx context.Context, key string, revision uint64) error
	sweeps int
}

func (k *racedCreate) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if revision != 0 && k.sweeps == 0 {
		k.sweeps++
		if err := k.sweep(ctx, key, revision); err != nil {
			return 0, err
		}
	}
	return k.KeyValue.Update(ctx, key, value, revision)
}

// A CREATE OVER A LIVE VALUE IS REFUSED AS THE KEY EXISTING, read from the
// leader; A CREATE OVER A MARKER CREATES.
//
// "Marker or value?" is asked of the stream LEADER, never by a direct get: a
// lagging replica still holds a removed value, and the client's Create
// reported a key the leader had removed as held.
//
// AND BEFORE ANYTHING IS WRITTEN AT ZERO: the broker's check that the key holds
// nothing passes over a value it cannot read, so a create that left the question to
// it replaced a held lease or claim, once a file of the bucket failed to open.
//
// Mutation: write at zero first and read once refused, and the live key is written.
func TestACreateAsksTheLeaderWhatTheKeyHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	if _, err := f.runs.Put(ctx, encodeKey("live"), []byte(`{}`)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if _, err := f.runs.Put(ctx, encodeKey("removed"), []byte(`{}`)); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := f.runs.Delete(ctx, encodeKey("removed")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	wire := countWireReads(t, nc, f.runs)
	runs := &writtenAt{KeyValue: f.runs}
	_, err := createKey(ctx, f.js, runs, encodeKey("live"), []byte(`{"again":true}`), nil)
	if !errors.Is(err, jetstream.ErrKeyExists) {
		t.Fatalf("a create over a live value = %v, want ErrKeyExists", err)
	}
	if _, err := createKey(ctx, f.js, runs, encodeKey("removed"), []byte(`{"again":true}`), nil); err != nil {
		t.Fatalf("a create over a marker = %v, want it created", err)
	}
	if n := wire.leaderReads(t); n != 2 {
		t.Errorf("the two creates asked the leader %d times, want 2 — once each, "+
			"before anything was written", n)
	}
	if _, err := createKey(ctx, f.js, runs, encodeKey("never"), []byte(`{}`), nil); err != nil {
		t.Fatalf("a create of a key nobody wrote = %v, want it created", err)
	}
	if want := []uint64{3, 0}; !slices.Equal(runs.revisions, want) {
		t.Errorf("the three creates wrote over the revisions %v, want %v: nothing over the "+
			"live value, once over the marker, once at zero", runs.revisions, want)
	}
	if n := wire.directReads(t); n != 0 {
		t.Errorf("the creates sent %d direct gets, want 0: a replica that is "+
			"behind answers one with a value the leader has removed", n)
	}
}

// writtenAt is a bucket that records the revision each write is conditional on.
type writtenAt struct {
	jetstream.KeyValue
	revisions []uint64
}

func (k *writtenAt) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	k.revisions = append(k.revisions, revision)
	return k.KeyValue.Update(ctx, key, value, revision)
}

// NOTHING IN THIS PACKAGE CREATES THROUGH THE BUCKET HANDLE, OR SWEEPS THROUGH
// THE CLIENT.
//
// Both look right: the bucket's Create conditions on a marker the sweep may
// remove and asks a replica whether the key is one; PurgeDeletes purges a
// subject outright and takes a value written after it looked (markers.go says
// both). Neither fails a test on one server, so the source is read: no call to
// a method named Create or PurgeDeletes in this package's own code.
func TestNothingCreatesThroughTheBucketHandleOrSweepsThroughTheClient(t *testing.T) {
	t.Parallel()
	found := callsInPackage(t, func(method string, _ *ast.CallExpr) bool {
		return method == "Create" || method == "PurgeDeletes"
	})
	if len(found) > 0 {
		t.Errorf("these calls reach past createKey or sweepMarkers:\n  %s\n"+
			"a create goes through createKey and a marker sweep through "+
			"sweepMarkers — see markers.go for what each of these costs",
			strings.Join(found, "\n  "))
	}
}

// NOTHING WATCHES A SETTLED BUCKET THROUGH THE CLIENT. Its watch beats every
// five seconds and resets when nothing arrived in two, so across a link a
// value longer to cross is cut and asked for again for ever (bucketwatch.go);
// on one server it passes every case, so the source is read: no call on a
// handle's embedded KeyValue of a method the client serves through that
// watch (Watch, WatchAll, WatchFiltered, Keys, ListKeys, ListKeysFiltered,
// History).
//
// Mutation: let settledBucket.Watch delegate to b.KeyValue.Watch.
func TestNothingWatchesASettledBucketThroughTheClient(t *testing.T) {
	t.Parallel()
	found := callsInPackage(t, func(method string, call *ast.CallExpr) bool {
		switch method {
		case "Watch", "WatchAll", "WatchFiltered", "Keys", "ListKeys", "ListKeysFiltered", "History":
			on, ok := call.Fun.(*ast.SelectorExpr).X.(*ast.SelectorExpr)
			return ok && on.Sel.Name == "KeyValue"
		}
		return false
	})
	if len(found) > 0 {
		t.Errorf("these calls watch a settled bucket through the client's watcher:\n  %s\n"+
			"a watch goes through settledBucket.Watch, which takes no value that is still crossing for a loss",
			strings.Join(found, "\n  "))
	}
}

// EVERY CLIENT WATCH A SETTLED BUCKET'S HANDLE WOULD PROMOTE IS REFUSED. The
// client serves Keys, ListKeys, ListKeysFiltered and History through its own
// KV watch, whose heartbeat cuts a value still crossing a link; a call to one
// compiles and passes on one server, so each is refused on every server alike
// ([errClientWatch]). WatchFiltered is served by the bucket's own watcher.
//
// Mutation: drop any of the four overrides, and the client's answer comes back.
func TestEveryClientWatchOfASettledBucketIsRefused(t *testing.T) {
	t.Parallel()
	f := openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()
	key := encodeKey("t1")
	if _, err := f.runs.Put(ctx, key, []byte("{}")); err != nil {
		t.Fatalf("put: %v", err)
	}
	for method, call := range map[string]func() error{
		"Keys": func() error { _, err := f.runs.Keys(ctx); return err },
		"ListKeys": func() error {
			l, err := f.runs.ListKeys(ctx)
			if l != nil {
				_ = l.Stop()
			}
			return err
		},
		"ListKeysFiltered": func() error {
			l, err := f.runs.ListKeysFiltered(ctx, key)
			if l != nil {
				_ = l.Stop()
			}
			return err
		},
		"History": func() error { _, err := f.runs.History(ctx, key); return err },
	} {
		if err := call(); !errors.Is(err, errClientWatch) {
			t.Errorf("%s on a settled bucket = %v, want it refused as %v", method, err, errClientWatch)
		}
	}
}

// NOTHING IN THIS PACKAGE READS A KEY THROUGH A DIRECT GET.
//
// The rule that every single-key read is the LEADER's ([getLatest] or a
// [leaderReader]; package doc, "Every single-key read is the leader's") is held
// by behaviour only in part: a direct get's replica is current in every
// conformance case, and shared_cluster_test.go's partition case covers only
// the lease reader and [FleetStore.get]. A CALL SITE moved onto its bucket
// handle's Get passes every case and answers a quorum-held record as absent on
// a lagging replica. So the source is read: no bucket Get (two arguments; the
// one-argument Gets are a header's and the logger's) or GetRevision, and no
// stream GetMsg or GetLastMsgForSubject, the same direct get by other names. The one
// there is asks for a revision the leader just named ([namedByLeader]).
func TestNothingReadsAKeyThroughADirectGet(t *testing.T) {
	t.Parallel()
	found := callsInPackage(t, func(method string, call *ast.CallExpr) bool {
		switch method {
		case "Get":
			return len(call.Args) > 1
		case "GetRevision", "GetMsg", "GetLastMsgForSubject":
			return true
		}
		return false
	})
	named := func(at string) bool {
		return strings.HasPrefix(at, "refused.go:") && strings.HasSuffix(at, ".GetRevision(")
	}
	if i := slices.IndexFunc(found, named); i < 0 {
		t.Error("refused.go reads no revision that the leader named: this gate's one exception is for nothing")
	} else {
		found = slices.Delete(found, i, i+1)
	}
	if len(found) > 0 {
		t.Errorf("these calls read a key from whichever replica answers:\n  %s\n"+
			"a single-key read goes through FleetStore.get, getLatest or a "+
			"leaderReader — see kv.go, \"Every single-key read is the leader's\"",
			strings.Join(found, "\n  "))
	}
}

// callsInPackage parses this package's own non-test source and answers the
// position of every method call match accepts, by the method's name.
//
// It fails outright on too few files to be this package: a gate that parsed
// nothing certifies nothing.
func callsInPackage(t *testing.T, match func(method string, call *ast.CallExpr) bool) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	read := 0
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		read++
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && match(sel.Sel.Name, call) {
				found = append(found, fmt.Sprintf("%s: .%s(", fset.Position(call.Pos()), sel.Sel.Name))
			}
			return true
		})
	}
	if read < 5 {
		t.Fatalf("read %d source files, which is not this package — the check certified nothing", read)
	}
	return found
}
