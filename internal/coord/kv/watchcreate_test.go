package kv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A WATCH'S CONSUMER CREATE OUTLASTS THE REQUEST TERM (#2468). A loaded member
// took past five seconds to make one on CI, so it waits a metadata write's term
// ([jsprovision.AskTerm]); held to the client's request term, a listing failed
// as an outage while the member was still at it. Here the member holds the
// create until a CANARY, asked behind it and held to the request term, has gone
// unanswered: a create held to that term would have failed first. Decided by
// the canary's own end, never by a clock.
//
// Mutation: in [settledBucket.watch] follow by a timing whose AskTerm is
// [jsapi.RequestTerm], and the watch gives its create up with the canary, as it
// would every one that a loaded member is too late for.
func TestAWatchsConsumerCreateWaitsAMetadataWritesTerm(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	b, ok := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1))).runs.(settledBucket)
	if !ok {
		t.Fatal("the runs bucket is not settled")
	}
	if b.timing.AskTerm != jsprovision.AskTerm(false) {
		t.Fatalf("a solo member's bucket waits %v on a metadata write, want its ask term %v",
			b.timing.AskTerm, jsprovision.AskTerm(false))
	}
	if term := b.js.Options().DefaultTimeout; term != jsapi.RequestTerm {
		t.Fatalf("the client waits %v unbounded, want the request term %v the canary is held to",
			term, jsapi.RequestTerm)
	}
	creates := jsapitest.Hold(t, ns, jsapitest.ConsumerCreate(bucketStream(b)))
	jsapitest.Hold(t, ns, jsapitest.AccountInfo())

	type watched struct {
		w   jetstream.KeyWatcher
		err error
	}
	done := make(chan watched, 1)
	go func() {
		w, err := b.Watch(t.Context(), runRecordKeys)
		done <- watched{w, err}
	}()
	create, err := creates.Next(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.js.AccountInfo(context.WithoutCancel(t.Context()))
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the canary, which nobody answers = %v, want its request term to pass", err)
	}

	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("the watch, its create answered once a request term had passed = %v: "+
			"it waited the request term, not a metadata write's", got.err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	if asked := creates.Count(); asked != 1 {
		t.Errorf("the watch asked for its consumer %d times, want once: it gave the first "+
			"up at the request term", asked)
	}
	if err := got.w.Stop(); err != nil {
		t.Errorf("stop the watch: %v", err)
	}
}

// A LEASE WATCH LIVES AS LONG AS ITS CONTEXT, one with no deadline included:
// a watch ends when the context it was created under does, so one begun under a
// start context of its own, bounded for the create and cancelled once it
// answered, ended as it began. The lease view's watch runs
// on the engine's life, which has no deadline, and every one closed at once.
// The conformance suite's watches carry a deadline, and missed it.
//
// Mutation: create the watch under a bounded context cancelled once it
// answers, and its channel closes with no write delivered.
func TestALeaseWatchWithNoDeadlineHearsTheWritesAfterIt(t *testing.T) {
	t.Parallel()
	s := openStoreAt(t, jsOf(embeddedNATS(t)), InProcess, time.Minute, "livewatch")
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	defer cancel()
	if _, bounded := ctx.Deadline(); bounded {
		t.Fatal("the watch's context carries a deadline; the case is one with none")
	}
	writes, err := s.WatchLive(ctx, coord.ClassNode)
	if err != nil {
		t.Fatalf("WatchLive: %v", err)
	}
	resource := coord.NodeResource("node-a")
	lease, refusal, err := s.TryAcquire(t.Context(), resource,
		coord.AcquireOptions{Owner: "node-a", TTL: time.Minute})
	if err != nil || lease == nil {
		t.Fatalf("acquire %s: %v (%v)", resource, err, refusal)
	}
	for {
		select {
		case w, open := <-writes:
			if !open {
				t.Fatal("the watch closed before the presence claim it began ahead of")
			}
			if w.Resource == resource && w.Epoch == lease.Epoch {
				return
			}
		case <-t.Context().Done():
			t.Fatal("the test ended before the presence claim was heard")
		}
	}
}
