package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/queue"
	queuemem "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// serveChecks answers the checks of node's reads in hand with answer until the
// case ends.
func serveChecks(t *testing.T, q *queuemem.Queue, node string, answer queue.AnswerFunc) {
	t.Helper()
	stop, err := q.Serve(t.Context(), boxReadHeldSubject(node), queue.ConcurrentAnswers, answer)
	if err != nil {
		t.Fatalf("serve the checks: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
}

// A READ OF A HOST NOBODY IS LEFT TO MAKE ENDS LONG BEFORE ITS BUDGET, which
// allows a slow host over an hour: at once where nobody serves the host's reads,
// after three checks where the host went or came back without the read. A slow
// host keeps its whole budget, and so does one whose checks go unanswered: its
// answer may be crossing a slow link ahead of them.
//
// Mutations, each red: ask on a subject every node serves; never check; stop at
// the first no; take an unanswered check for a no; answer yes whatever is in hand.
func TestAReadWaitsOnlyWhileItsHostHasItInHand(t *testing.T) {
	t.Parallel()
	const budget = time.Hour
	const spent = boxReadMisses * boxReadCheckEvery
	for name, tc := range map[string]struct {
		// serves has q serve node-c, whose reads never end before release does.
		serves func(t *testing.T, q *queuemem.Queue, release <-chan struct{})
		want   time.Duration
	}{
		"gone before the ask": {func(*testing.T, *queuemem.Queue, <-chan struct{}) {}, 0},
		"gone during it": {func(t *testing.T, q *queuemem.Queue, release <-chan struct{}) {
			serveSilentReads(t, q, release)
		}, spent},
		"restarted during it": {func(t *testing.T, q *queuemem.Queue, release <-chan struct{}) {
			serveSilentReads(t, q, release)
			again, err := newBoxReads(hostRing, "node-c", nil, func() *sandbox.Coordinator { return nil },
				signedasktest.Uncounted)
			if err != nil {
				t.Fatal(err)
			}
			serveChecks(t, q, "node-c", again.answerHeld)
		}, spent},
		"its checks unanswered": {func(t *testing.T, q *queuemem.Queue, release <-chan struct{}) {
			serveSilentReads(t, q, release)
			serveChecks(t, q, "node-c", func(context.Context, []byte) ([]byte, error) {
				<-release
				return nil, errors.New("too late")
			})
		}, budget},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				_, _, b, broker := hostFleetOn(t)
				b.reads.budget = flatBudget(budget)
				release := make(chan struct{})
				q := broker.Client()
				if err := q.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				tc.serves(t, q, release)
				t.Cleanup(func() { close(release) }) // before the withdrawals, which wait for the answers
				run := remoteRun("t1")
				run.LaunchNode = "node-c"

				asked := time.Now()
				_, _, err := b.reads.ReadBox(t.Context(), run, sandbox.BoxReadCollect)
				if !errors.Is(err, sandbox.ErrBoxHostSilent) || errors.Is(err, sandbox.ErrBoxNotAsked) {
					t.Errorf("ReadBox = %v; want a silent host, asked", err)
				}
				if waited := time.Since(asked); waited != tc.want { //fixedwait:measure the bubble's clock, exact
					t.Errorf("the asker waited %v, want %v", waited, tc.want)
				}
			})
		})
	}
}

// serveSilentReads has q take node-c's box reads and answer none before release.
func serveSilentReads(t *testing.T, q *queuemem.Queue, release <-chan struct{}) {
	t.Helper()
	stop, err := q.Serve(t.Context(), boxReadSubject("node-c"), queue.ConcurrentAnswers,
		func(context.Context, []byte) ([]byte, error) {
			<-release
			return nil, errors.New("this host is gone")
		})
	if err != nil {
		t.Fatalf("serve the reads: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
}

// A SLOW HOST'S READ IS IN HAND FROM ITS ARRIVAL UNTIL ITS ANSWER IS OUT, one
// waiting for a slot as much as one being made, so neither is given up however
// long it takes. Once answered it is in hand no more.
//
// Mutations, each red: put a read in hand only once it has its slot; let it go
// before its reply is written; never let it go.
func TestASlowHostHasItsReadsInHandUntilTheyAreAnswered(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const slow = 40 * time.Minute
		_, a, b, _ := hostFleetServing(t, 1, 1)
		b.reads.budget = flatBudget(3 * time.Hour)
		reads := (&watchedReads{hold: 2}).watch(a)
		var asking sync.WaitGroup
		for _, turn := range []string{"t1", "t2"} {
			asking.Go(func() {
				got, _, err := b.reads.ReadBox(t.Context(), remoteRun(turn), sandbox.BoxReadCollect)
				if err != nil || got.Text != "read on node-a" {
					t.Errorf("%s's read = %+v, %v; want the slow host's account", turn, got, err)
				}
			})
			synctest.Wait()
		}
		if n := len(a.reads.inHand.ids); n != 2 {
			t.Errorf("the host has %d reads in hand, want the one it makes and the one that waits", n)
		}
		time.Sleep(slow)
		close(reads.release)
		asking.Wait()
		synctest.Wait()
		if n := len(a.reads.inHand.ids); n != 0 {
			t.Errorf("the host still has %d reads in hand, want none once they are answered", n)
		}

		// THE ANSWER FIRST: held until the reply is written, not only read.
		ctx, replied := queue.Replying(t.Context())
		a.reads.inHand.hold(ctx, "r1")()
		if !a.reads.inHand.has("r1") {
			t.Error("a read is out of hand with its answer not written yet")
		}
		replied()
		if a.reads.inHand.has("r1") {
			t.Error("a read is in hand with its answer written")
		}
	})
}

// ONLY THE NAMED HOST'S SIGNED WORD IS A NO. A reply another fleet's key sealed,
// one from another node, or none is no word of the read, and the host answers no
// check that is unsigned or names another node.
//
// Mutations, each red: take any reply for the host's; answer for another node.
func TestOnlyTheHostsOwnWordSaysAReadIsGone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, a, b, broker := hostFleetOn(t)
		if !b.reads.readGone(t.Context(), "node-a", "never-taken") {
			t.Error("node-a's no is not heard")
		}
		a.reads.inHand.hold(t.Context(), "taken")
		if b.reads.readGone(t.Context(), "node-a", "taken") {
			t.Error("a read node-a has in hand is said to be gone")
		}
		if _, err := a.reads.answerHeld(t.Context(), []byte(`{"read":"taken"}`)); err == nil {
			t.Error("node-a answered an unsigned check")
		}
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		sealed, err := b.reads.heldWire.SealRequest(boxReadHeldRequest{ID: signedask.NewID(),
			Deadline: time.Now().Add(boxReadCheckEvery), Node: "node-c", Read: "never-taken"})
		if err != nil {
			t.Fatal(err)
		}
		if reply, said := a.reads.answerHeld(t.Context(), sealed); !errors.Is(said, errBoxReadNotHere) || reply != nil {
			t.Errorf("node-a said %q, %v to a check of node-c, want nothing: it answers for itself alone", reply, said)
		}
		// NODE-C'S CHECKS REACH NODE-A.
		serveChecks(t, q, "node-c", a.reads.answerHeld)
		if b.reads.readGone(t.Context(), "node-c", "never-taken") {
			t.Error("node-a's answer to a check of node-c is taken for node-c's")
		}
		// A LIAR ON THE BROKER, holding the fleet's key or not, is not node-d.
		serveChecks(t, q, "node-d", func(_ context.Context, raw []byte) ([]byte, error) {
			admitted := b.reads.heldWire.Admit(raw, b.reads.heldTaken, time.Now())
			return b.reads.heldWire.SealReply(boxReadHeldReply{Request: admitted.ID, Node: "node-a"})
		})
		serveChecks(t, q, "node-e", func(context.Context, []byte) ([]byte, error) {
			return []byte(`{"node":"node-e","held":false}`), nil
		})
		for _, node := range []string{"node-d", "node-e"} {
			if b.reads.readGone(t.Context(), node, "never-taken") {
				t.Errorf("a reply that is not %s's is taken for its no", node)
			}
		}
	})
}

// A STOPPING HOST SAYS YES UNTIL ITS LAST READ IS ANSWERED: its reads are
// withdrawn first, which waits for those under way, and the checks after them.
//
// Mutation: withdraw the checks first, and an asker whose answer is on its way
// may give the read up.
func TestAStoppingHostWithdrawsItsReadsBeforeTheirChecks(t *testing.T) {
	t.Parallel()
	var order []string
	withdraws := func(what string) queue.Unsubscribe {
		return func(context.Context) error { order = append(order, what); return nil }
	}
	e := &Engine{stopBoxReadServe: withdraws("reads"), stopBoxReadChecks: withdraws("checks"),
		stopNudgeListen: withdraws("nudges")}
	e.stopSandboxHost(t.Context())
	if want := []string{"reads", "checks", "nudges"}; !slices.Equal(order, want) {
		t.Errorf("withdrawn in the order %v, want %v", order, want)
	}
}
