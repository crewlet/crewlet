package kv

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// quietKV is a bucket whose pass hands over the entries it was given and then
// GOES QUIET: no further entry, no end-of-initial-values marker and no close.
//
// The client hands back such a watcher when every pending message is REMOVED
// before the pass reaches it (an age, a purge, a swept marker): it sends its
// end marker on a delivery, so with nothing left it never sends one. The stream is
// the broker's own.
type quietKV struct {
	jetstream.KeyValue
	pass []jetstream.KeyValueEntry
}

// watchHeaders is the pass a sweep makes ([watchWalk]).
func (k quietKV) watchHeaders(context.Context, []string, time.Duration) (jetstream.KeyWatcher, error) {
	ch := make(chan jetstream.KeyValueEntry, len(k.pass))
	for _, kve := range k.pass {
		ch <- kve
	}
	return stubWatcher{ch: ch}, nil
}

// askTerm is the wrapped bucket's, so its sweep purges as the bucket's own would.
func (k quietKV) askTerm() time.Duration { return k.KeyValue.(askTermer).askTerm() }

// A SWEEP WHOSE PASS GOES QUIET ENDS, removing the markers it was handed.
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

	ctx, cancel := context.WithTimeout(t.Context(), 4*jsapi.PassIdle)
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
