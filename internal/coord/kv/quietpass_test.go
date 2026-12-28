package kv

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// quietKV is a bucket whose pass hands over the entries it was given and then
// GOES QUIET: no further entry, no end-of-initial-values marker and no close.
//
// The client hands back such a watcher when every pending message is REMOVED
// before the pass reaches it (an age, a purge, a swept marker): it sends its
// end marker on a delivery, so with nothing left it never sends one. The index
// read, the certifying reads and the stream are the broker's own.
type quietKV struct {
	jetstream.KeyValue
	pass []jetstream.KeyValueEntry
}

func (k quietKV) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	ch := make(chan jetstream.KeyValueEntry, len(k.pass))
	for _, kve := range k.pass {
		ch <- kve
	}
	return stubWatcher{ch: ch}, nil
}

// askTerm is the wrapped bucket's, so its sweep purges as the bucket's own would.
func (k quietKV) askTerm() time.Duration { return k.KeyValue.(askTermer).askTerm() }

// watchHeaders is [quietKV.Watch] of the one filter its sweep watches: the
// sweep's pass goes quiet the same way.
func (k quietKV) watchHeaders(ctx context.Context, keys []string, _ time.Duration) (jetstream.KeyWatcher, error) {
	return k.Watch(ctx, keys[0])
}

// A LISTING WHOSE PASS GOES QUIET ENDS, AND THE INDEX SUPPLIES WHAT THE PASS
// DID NOT DELIVER.
//
// Ended after [passIdle] rather than waiting on the client's marker, the
// listing is still complete: the keys the pass did not deliver are exactly
// what the certification reads from the leader, one read each and no more.
//
// THE CALLER'S CONTEXT IS BOUNDED, at four quiet intervals, so a regression
// fails here as this case rather than as the package's timeout.
func TestAListingWhosePassGoesQuietEndsWithEveryLiveKey(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for i, scope := range []string{"org", "seat-a", "seat-b"} {
		putBudget(t.Context(), t, f.budgets, scope, 10*(i+1))
	}
	pass := recordPass(t.Context(), t, f.budgets)
	if len(pass) != 3 {
		t.Fatalf("setup: the recorded pass holds %d entries, want 3", len(pass))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*passIdle)
	defer cancel()
	wire := countWireReads(t, nc, f.budgets)
	started := time.Now()
	got, err := listScopes(ctx, f, quietKV{KeyValue: f.budgets, pass: pass[:1]})
	elapsed := time.Since(started)

	if err != nil {
		t.Fatalf("a listing whose pass went quiet after one entry held its "+
			"caller for %v and failed: %v", elapsed, err)
	}
	want := map[string]int{"org": 10, "seat-a": 20, "seat-b": 30}
	if !maps.Equal(got, want) {
		t.Fatalf("listed %v, want %v: the keys the quiet pass never delivered "+
			"are in the index, and a listing without them reports live records "+
			"as absent", got, want)
	}
	if n := wire.leaderReads(t); n != 3 {
		t.Errorf("the listing sent the leader %d reads, want 3: one for each key the "+
			"pass did not deliver, one that finds nothing past them, and none for "+
			"the key it did deliver", n)
	}
}

// AND A SWEEP WHOSE PASS GOES QUIET ENDS, removing the markers it was handed.
//
// Nothing certifies a sweep (a missed marker is swept next tick), so its quiet
// counts from the start. Waiting on the client's marker would hold the
// maintenance duty on the bucket for the duty's whole context.
func TestASweepWhosePassGoesQuietEndsWithWhatItWasHanded(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	putBudget(t.Context(), t, f.budgets, "gone", 10)
	if err := f.budgets.Delete(t.Context(), encodeKey("gone")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	pass := recordPass(t.Context(), t, f.budgets)
	if len(pass) != 1 || pass[0].Operation() == jetstream.KeyValuePut {
		t.Fatalf("setup: the recorded pass is %v, want the one delete marker", pass)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*passIdle)
	defer cancel()
	swept, err := sweepMarkers(ctx, f.js, quietKV{KeyValue: f.budgets, pass: pass},
		time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("a sweep whose pass went quiet failed rather than ending: %v", err)
	}
	if swept != 1 {
		t.Errorf("the sweep removed %d messages, want the 1 marker its pass "+
			"handed over before going quiet", swept)
	}
}
