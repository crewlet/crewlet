package jetstreamtest

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A MEMBER THAT CRASHED IS WAITED FOR UNTIL ITS COPY HAS STAYED WHOLE, half a minute after it was first
// seen so, and says of itself how long it has been up. One that stopped cleanly is taken for whole at
// once. And one that crashed and lost a block is never taken for whole, asked from its first answer on, also
// after a clean stop right after it came back.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: have the server not say how the run before ended, or always say that it ended cleanly; believe the
// first look; or have any clean stop end a crash.
func TestAMemberThatCrashedIsWaitedForUntilItsCopyStaysWhole(t *testing.T) {
	const bucket, stream, back = "crashed_claims", "KV_crashed_claims", 1
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	bucketOfClaims(t, api, bucket, 50)
	asks, name, dir := c.Client(t, 0), c.Configs[back].ServerName, c.Configs[back].StoreDir
	// asked asks until done, of each answer in which the member had a part.
	asked := func(what string, done func(shortcopy.Others) bool) {
		t.Helper()
		eventually(t, 2*time.Minute, what, func() bool {
			got, err := asks.OthersLack(t.Context())
			_, heard := got.Heard[raftpeer.IDOf(name)]
			return err == nil && heard && done(got)
		})
	}
	crashes := func() { // A crash leaves no list of what the member held.
		t.Helper()
		if err := shortcopy.Forget(dir); err != nil {
			t.Fatal(err)
		}
		c.restartServer(t, back)
	}

	c.StopMember(back)
	c.restartServer(t, back)
	asked("a member that stopped cleanly to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			t.Fatalf("%+v is waited for after a clean stop", got.Settling)
		}
		return len(got.Uncompared) == 0
	})

	c.StopMember(back)
	crashes()
	up := time.Duration(0)
	asked("a member that crashed to be whole", func(got shortcopy.Others) bool {
		if len(got.Settling) > 0 {
			up = got.Settling[0].Up
		}
		return len(got.Settling)+len(got.Uncompared)+len(got.Lacking) == 0
	})
	if up < 25*time.Second { // An asking may take three.
		t.Errorf("a member that crashed is whole after it was up for %v", up)
	}

	stopEmptied(t, c, api, back, stream)
	brokertest.LoseBlock(t, dir, stream, 1)
	crashes()
	c.StopMember(back)
	c.restartServer(t, back)
	asked("the copy that lost a block to be found short", func(got shortcopy.Others) bool {
		lacks := slices.Contains(got.Lacking[stream], name)
		if !lacks && !slices.ContainsFunc(got.Settling, func(s shortcopy.Settling) bool { return s.Member == name }) {
			t.Fatalf("a copy that lost a block is taken for whole: %+v", got)
		}
		return lacks
	})
}

// OF A MAILBOX IN USE A WHOLE COPY IS LET GO after a crash though single looks call it short now and then, AND A SHORT
// ONE NEVER IS though some call it whole: not after a clean stop either, nor by another member, which has only just
// started and saw nothing of the crash.
//
// NOT PARALLEL, as TestAMemberWhoseCopyIsShortGivesUpTheLead.
//
// Mutation: look at it no closer; judge it by its count alone; or have any clean stop end a crash.
func TestAShortMailboxInUseIsNeverTakenForWhole(t *testing.T) {
	const stream, back, other = "MAIL", 1, 2
	const lost = 2 // One between others, so the copy that lost it begins and ends as a whole one.
	c := StartCluster(t, 3, js.Config{SyncAlways: true})
	_, api := memberAPI(t, c, 0)
	made, err := api.CreateStream(t.Context(), jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"}, Replicas: 3, Retention: jetstream.InterestPolicy})
	if err != nil {
		t.Fatal(err)
	}
	readers := map[string]jetstream.Consumer{}
	for _, name := range []string{"waits", "busy"} {
		if readers[name], err = made.CreateConsumer(t.Context(), jetstream.ConsumerConfig{Durable: name, FilterSubject: stream + "." + name, AckPolicy: jetstream.AckExplicitPolicy, Replicas: 3}); err != nil {
			t.Fatal(err)
		}
	}
	for range 40 { // Two blocks that nobody reads.
		if _, err := api.Publish(t.Context(), stream+".waits", make([]byte, 500_000), jetstream.WithRetryAttempts(50)); err != nil {
			t.Fatal(err)
		}
	}
	using, stop := context.WithCancel(t.Context())
	var uses sync.WaitGroup
	defer uses.Wait()
	defer stop()
	for range 4 {
		uses.Go(func() {
			for using.Err() == nil {
				got, err := readers["busy"].Fetch(16, jetstream.FetchMaxWait(time.Second))
				if err != nil {
					continue // A member is on its way down or up.
				}
				for m := range got.Messages() {
					_ = m.Ack()
				}
			}
		})
	}
	// The whole copy is looked at while some twenty letters a second come, for the more there are the seldomer two
	// members rest at the same entry: how long the proof takes under more of them is not shown here. The short one is
	// looked at while as many come as the members take.
	var heavy atomic.Bool
	for range 8 {
		uses.Go(func() {
			next := time.NewTicker(400 * time.Millisecond) //fixedwait:simulated the time between two letters of one writer
			defer next.Stop()
			for using.Err() == nil {
				_, _ = api.Publish(using, stream+".busy", make([]byte, 100))
				if heavy.Load() {
					continue
				}
				select {
				case <-next.C:
				case <-using.Done():
				}
			}
		})
	}

	name, dir := c.Configs[back].ServerName, c.Configs[back].StoreDir
	crashes := func(costs func()) {
		t.Helper()
		c.StopMember(back)
		if err := shortcopy.Forget(dir); err != nil {
			t.Fatal(err)
		}
		costs()
		c.restartServer(t, back)
	}
	// asked asks member until done, of each answer in which the one that crashed had a part.
	asked := func(member int, what string, done func(shortcopy.Others) bool) {
		t.Helper()
		asks := c.Client(t, member)
		eventually(t, 2*time.Minute, what, func() bool {
			got, err := asks.OthersLack(t.Context())
			_, heard := got.Heard[raftpeer.IDOf(name)]
			return err == nil && heard && done(got)
		})
	}
	crashes(func() {})
	asked(0, "a mailbox that lost nothing to be whole", func(got shortcopy.Others) bool {
		return len(got.Settling)+len(got.Lacking) == 0 && !slices.Contains(got.Uncompared[stream], name)
	})

	heavy.Store(true)
	short := func(got shortcopy.Others) bool {
		lacks := slices.Contains(got.Lacking[stream], name)
		if !lacks && !slices.Contains(got.Uncompared[stream], name) {
			t.Fatalf("a mailbox that lost a block is taken for whole: %+v", got)
		}
		return lacks
	}
	crashes(func() { brokertest.LoseBlock(t, dir, stream, lost) })
	asked(0, "a mailbox that lost a block to be found short", short)
	c.StopMember(back)
	c.StopMember(other)
	c.restartServer(t, other)
	c.restartServer(t, back)
	asked(other, "it to be found short after a clean stop", short)
	if brokertest.HasBlock(t, dir, stream, lost) {
		t.Error("the block that was lost is back, so nothing here was short")
	}
}
