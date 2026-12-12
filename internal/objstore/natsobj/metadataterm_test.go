package natsobj_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
)

// A BUCKET'S PURGE OUTLASTS THE CLIENT'S REQUEST TERM (#2482). A delete's and
// an abandon's purges are metadata writes, file-store work a loaded member took
// past five seconds on CI; held to the client's term, each failed as an outage
// while the member was still at it, and the collector kept what it had decided
// to remove. The link holds the purge's answer back until a CANARY, asked
// behind it on the same connection and held to that term, has gone unanswered.
// Decided by the canary's own end, never by a clock.
//
// Mutation: purge as one request under the caller's context, and the abandon
// fails with the canary.
func TestABucketsPurgeOutlastsTheRequestTerm(t *testing.T) {
	t.Parallel()
	across := kvtest.SlowLeaf(t, 1<<30)
	js := client(t, across.LeafBroker)
	b := openWith(t, js, acrossLink())
	if term := js.Options().DefaultTimeout; term != jsapi.RequestTerm {
		t.Fatalf("the leaf's client waits %v unbounded, want the request term %v the canary is held to",
			term, jsapi.RequestTerm)
	}
	nc := js.Conn()
	across.Link.Blackhole(dataLink)
	mend := sync.OnceFunc(func() { across.Link.Mend(dataLink) })
	t.Cleanup(mend)

	done := make(chan error, 1)
	sent := nc.Stats().OutMsgs
	go func() {
		done <- b.Abandon(context.WithoutCancel(t.Context()), objstore.Pending{ID: "abandoned"})
	}()
	// THE PURGE IS ON ITS WAY, the first message the abandon publishes: the
	// canary is asked behind it, so its term ends after the purge's would.
	deadline := time.Now().Add(time.Minute)
	for nc.Stats().OutMsgs <= sent {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatal("the abandon's purge was never sent")
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
	_, err := js.AccountInfo(context.WithoutCancel(t.Context()))
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the canary across the held link = %v, want its request term to pass unanswered", err)
	}
	mend()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the abandon, its purge answered once a request term had passed = %v: "+
				"it waited the request term, not a metadata write's", err)
		}
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the abandon was not answered within a minute of the link mending")
	}
}
