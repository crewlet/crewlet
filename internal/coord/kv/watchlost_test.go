package kv

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// clusteredFleet is the API an [openClusteredFleet] speaks, one process of one node.
func clusteredFleet() jsapi.API { return jsapi.Account().For("kv.node", "kv-process") }

// openClusteredFleet is a fleet store asking its broker as one with peers is,
// over a broker that has none: what is lost here, the case loses.
func openClusteredFleet(t *testing.T) (*FleetStore, func(subject string) *jsapitest.Held) {
	t.Helper()
	ns, nc := embeddedServer(t)
	js, err := clusteredFleet().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	f := openFleetOf(t, js, fmt.Sprintf("f%d", bucketSeq.Add(1)), func(cfg *FleetConfig) {
		cfg.Clustered = true
	})
	return f, func(subject string) *jsapitest.Held { return jsapitest.Hold(t, ns, subject) }
}

// listed is the scopes a listing of bucket hands over.
func listed(ctx context.Context, f *FleetStore, bucket jetstream.KeyValue) ([]string, error) {
	var keys []string
	err := f.each(ctx, bucket, func(kve jetstream.KeyValueEntry) error {
		keys = append(keys, kve.Key())
		return nil
	})
	return keys, err
}

// A LISTING WHOSE CONSUMER WAS LOST WITH A MEMBER ASKS FOR ANOTHER: the create
// is a request to the metadata leader, and one it had when it left is answered
// by nobody. The listing has less time than a create's term, as a question
// about the fleet does, and is answered inside it. And the lost one is given up
// beside the one it read: its member makes it once it is back, for nobody.
//
// Mutation: ask once and wait a metadata write's term, and the listing fails at
// its deadline; give up only a watcher that was made, and the lost one is not.
func TestAListingWhoseConsumerWasLostAsksForAnother(t *testing.T) {
	t.Parallel()
	f, hold := openClusteredFleet(t)
	putBudget(t.Context(), t, f.meets, "org", 1)
	creates := hold(jsapitest.ConsumerCreate(bucketStream(f.meets)))
	removals := hold(jsapitest.ConsumerDelete(bucketStream(f.meets)))

	ctx, cancel := context.WithTimeout(t.Context(), jsprovision.AskTerm(true)-jsprovision.ReadTerm)
	defer cancel()
	type answer struct {
		keys []string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		keys, err := listed(ctx, f, f.meets)
		done <- answer{keys, err}
	}()
	lost, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the listing never asked for a consumer: %v", err)
	}
	again, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("a listing whose consumer nobody answered for never asked for another: %v", err)
	}
	if lost.Subject() == again.Subject() {
		t.Errorf("the second request asks for the first one's consumer over, on %s, which stays with "+
			"the member that has it", again.Subject())
	}
	if err := again.Pass(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || len(got.keys) != 1 {
		t.Errorf("the listing handed over %v, %v, want its one key", got.keys, got.err)
	}
	if err := removals.GivenUp(ctx, lost, again); err != nil {
		t.Errorf("the listing is over: %v", err)
	}
}

// A BUCKET WATCH'S CONSUMER SAYS WHOSE IT IS, its node's and its process's: what
// the node's next process knows it by, should this one be killed
// ([jsapi.ClearLeft]).
//
// Mutation: let the client name it, and nobody can tell it is left.
func TestABucketWatchsConsumerSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	f, hold := openClusteredFleet(t)
	creates := hold(jsapitest.ConsumerCreate(bucketStream(f.meets)))
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		w, err := f.meets.Watch(ctx, jetstream.AllKeys)
		if err == nil {
			err = w.Stop()
		}
		done <- err
	}()
	create, err := creates.Next(ctx)
	if err != nil {
		t.Fatalf("the watch never asked for a consumer: %v", err)
	}
	whose := clusteredFleet().OwnConsumer("bucket", "")
	if name := create.Consumer(); !strings.HasPrefix(name, whose) || name == whose {
		t.Errorf("the watch asked for the consumer %q, want one of its own under %q", name, whose)
	}
	if err := create.Pass(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("the watch = %v", err)
	}
}

// A WATCH NOBODY IS THERE TO HEAR IS ASKED FOR AGAIN, as every read is: a node
// whose link to the broker is down hears so at once, and one that is back inside
// the watch's time answers it. The client it is made through says this in a word
// of its own, which reads as a broker that serves no JetStream. Counted by the
// removals, one for each ask nobody answered, at a broker that does not serve the
// domain they are asked in.
//
// Mutation: take the client's word for a refusal, and it is asked for once, and
// taken to have made nothing.
func TestAWatchNobodyIsThereToHearIsAskedForAgain(t *testing.T) {
	t.Parallel()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	own, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	blind, err := jsapi.Embedded().Client(own)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	b, ok := f.meets.(settledBucket)
	if !ok {
		t.Fatalf("the fleet's bucket is a %T", f.meets)
	}
	b.js = blind
	removals, err := own.SubscribeSync("$JS." + jsapi.Domain + ".API.CONSUMER.DELETE.>")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*jsprovision.ReAsk)
	defer cancel()
	if _, err = b.Watch(ctx, jetstream.AllKeys); !errors.Is(err, nats.ErrNoResponders) {
		t.Errorf("a watch nobody was there to hear = %v, want it said so", err)
	}
	if err := own.Flush(); err != nil {
		t.Fatal(err)
	}
	if asks, _, err := removals.Pending(); err != nil || asks < 2 {
		t.Errorf("a watch nobody was there to hear was asked for %d times (%v) in %v, want again every %v",
			asks, err, 4*jsprovision.ReAsk, jsprovision.ReAsk)
	}
}

// A WATCH ACROSS A LINK GIVES ITS CONSUMER'S REPLY ITS CROSSING before it asks for
// another ([jsapi.Across]), which one on a member's own connection need not.
//
// Mutation: settle every bucket at a member's timing, and the link's goes red.
func TestAWatchAcrossALinkGivesItsConsumersReplyItsCrossing(t *testing.T) {
	t.Parallel()
	for reach, want := range map[Reach]time.Duration{
		InProcess:  jsprovision.ReadTerm,
		AcrossLink: jsapi.RequestTerm,
	} {
		b := settled(termed{term: jsapi.RequestTerm}, named{KeyValue: &deadlined{}, bucket: "meets"},
			reach, true, wholeValues).(settledBucket)
		if got := b.timing.OwnTerm; got != want {
			t.Errorf("reach %v: a watch's consumer is taken for lost after %v, want %v", reach, got, want)
		}
	}
}

// A LISTING IS OVER ONCE IT HAS ITS ANSWER, not once the broker has said its
// consumer is gone: a removal is a proposal to the metadata leader too, and one
// lost with a member that left held a listing that had read everything for a
// write's whole term.
//
// Mutation: have [bucketWatcher.Stop] unsubscribe and wait, and the listing is
// still running when its removal has been asked for and not answered.
func TestAListingDoesNotWaitForItsConsumersRemoval(t *testing.T) {
	t.Parallel()
	f, hold := openClusteredFleet(t)
	putBudget(t.Context(), t, f.meets, "org", 1)
	removals := hold(jsapitest.ConsumerDelete(bucketStream(f.meets)))

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := listed(ctx, f, f.meets)
		done <- err
	}()
	if _, err := removals.Next(ctx); err != nil {
		t.Fatalf("the listing never had its consumer removed: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the listing = %v", err)
		}
	case <-time.After(jsprovision.ReadTerm * 5): //fixedwait:liveness
		t.Fatal("the listing had its answer and still waits for its consumer's removal")
	}
}

// A STOPPED WATCH NOBODY READS LETS GO of what it was handing over. A listing
// given up partway leaves more entries coming than the watcher has room for, and
// a delivery that waits for its reader waits on the client's one goroutine for
// the subscription: it never saw the watch end, and kept the buffer for good.
//
// Mutation: hand an entry over without watching for the end, and the watcher is
// never finished.
func TestAStoppedWatchNobodyReadsLetsItsDeliveryGo(t *testing.T) {
	t.Parallel()
	f, _ := openClusteredFleet(t)
	for i := range watchBuffer + 2 {
		putBudget(t.Context(), t, f.meets, fmt.Sprintf("scope-%03d", i), 1)
	}
	watcher, err := f.meets.Watch(t.Context(), jetstream.AllKeys)
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	w, ok := watcher.(*bucketWatcher)
	if !ok {
		t.Fatalf("the bucket's watcher is a %T", watcher)
	}
	pollUntil(t, "a delivery to wait for the watch's reader", func() bool {
		if w.mu.TryLock() {
			w.mu.Unlock()
			return false
		}
		return len(w.updates) == cap(w.updates)
	})
	if err := w.Stop(); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, "the stopped watch to let its delivery go", func() bool {
		if !w.mu.TryLock() {
			return false
		}
		defer w.mu.Unlock()
		return w.finished
	})
	entries := 0
	for range w.Updates() {
		entries++
	}
	if entries > cap(w.updates) {
		t.Errorf("the stopped watch handed over %d entries, more than it had room for", entries)
	}
}
