package kv

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// A WATCH'S CONSUMER CREATE OUTLASTS THE REQUEST TERM (#2468). The create is a
// metadata write, file-store work a loaded member took past five seconds on
// CI, so it waits a metadata write's term ([jsprovision.AskTerm]); held to the
// client's request term, a listing failed as an outage while the member was
// still at it. Here the link holds the create's answer back until a CANARY,
// asked behind the create on the same connection and held to the request
// term, has gone unanswered: a request held to that term would have failed
// first. Decided by the canary's own end, never by a clock.
//
// Mutation: hand the watch's push context [jsapi.RequestTerm], and the watch
// gives its create up with the canary and asks for another, as it would for one
// a loaded member is always too late for.
func TestAWatchsConsumerCreateWaitsAMetadataWritesTerm(t *testing.T) {
	t.Parallel()
	member, leaf, link := overASlowLeaf(t, runLinkRate)
	b, ok := leaf.runs.(settledBucket)
	if !ok {
		t.Fatalf("the runs bucket is a %T, not settled", leaf.runs)
	}
	if b.timing.AskTerm != jsprovision.AskTerm(false) {
		t.Fatalf("a solo member's bucket waits %v on a metadata write, want its ask term %v",
			b.timing.AskTerm, jsprovision.AskTerm(false))
	}
	if term := b.js.Options().DefaultTimeout; term != jsapi.RequestTerm {
		t.Fatalf("the leaf's client waits %v unbounded, want the request term %v the canary is held to",
			term, jsapi.RequestTerm)
	}
	nc, broker := b.js.Conn(), member.js.Conn()
	creates, err := broker.SubscribeSync(jsapitest.ConsumerCreate(bucketStream(member.runs)))
	if err != nil {
		t.Fatal(err)
	}
	if err := broker.Flush(); err != nil {
		t.Fatal(err)
	}

	link.Blackhole(server.DEFAULT_GLOBAL_ACCOUNT)
	mend := sync.OnceFunc(func() { link.Mend(server.DEFAULT_GLOBAL_ACCOUNT) })
	t.Cleanup(mend)

	type watched struct {
		w   jetstream.KeyWatcher
		err error
	}
	done := make(chan watched, 1)
	sent := nc.Stats().OutMsgs
	go func() {
		w, err := b.Watch(t.Context(), runRecordKeys)
		done <- watched{w, err}
	}()
	// THE CREATE IS ON ITS WAY, the first message the watch publishes: the
	// canary is asked behind it, so its term ends after the create's would.
	pollUntil(t, "the watch's consumer create to be sent", func() bool {
		return nc.Stats().OutMsgs > sent
	})
	_, err = b.js.AccountInfo(context.WithoutCancel(t.Context()))
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the canary across the held link = %v, want its request term to pass unanswered", err)
	}

	mend()
	got := <-done
	if got.err != nil {
		t.Fatalf("the watch, its create answered once a request term had passed = %v: "+
			"it waited the request term, not a metadata write's", got.err)
	}
	// ANSWERED BY THE CREATE IT SENT FIRST, the one the member was given: every
	// one sent before the answer crossed the link behind it.
	if err := broker.Flush(); err != nil {
		t.Fatal(err)
	}
	if asked, _, err := creates.Pending(); err != nil || asked != 1 {
		t.Errorf("the watch asked for its consumer %d times (%v), want once: it gave the first "+
			"up at the request term", asked, err)
	}
	if err := got.w.Stop(); err != nil {
		t.Errorf("stop the watch: %v", err)
	}
}

// A LEASE WATCH LIVES AS LONG AS ITS CONTEXT, one with no deadline included:
// the client ends a watch when the context it was created under ends, so a
// watch begun under a start context of its own, bounded for the create and
// cancelled once it answered, ended as it began. The lease view's watch runs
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
