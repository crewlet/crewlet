package statelog_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// listening is the probe applier with a listener of its commits.
type listening struct {
	*probeApplier
	mu sync.Mutex
	on func()
}

func (a *listening) Committed(ctx context.Context) {
	a.mu.Lock()
	on := a.on
	a.mu.Unlock()
	if on != nil {
		on()
	}
	a.probeApplier.Committed(ctx)
}

// hears has on called at each commit from now on.
func (a *listening) hears(on func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.on = on
}

// lackingNode is a node with k1 alone, on a ring that a case gives more keys.
type lackingNode struct {
	*applyHarness
	ring    *keyring.Live[recordseal.Keyring]
	looks   atomic.Int64 // how often it looked for a key
	refused *witnessed
	listens *listening
	logs    *lockedBuffer
}

// lacks is such a node, whose looking for a key does what look says. Nil finds nothing.
func lacks(t *testing.T, domain statelog.Domain, look func(*lackingNode) error) *lackingNode {
	t.Helper()
	return lacksOn(t, domain, store.Options{}, look)
}

// lacksOn is [lacks] over a store opened with opts.
func lacksOn(t *testing.T, domain statelog.Domain, opts store.Options, look func(*lackingNode) error) *lackingNode {
	t.Helper()
	l := &lackingNode{ring: keyring.NewLive(testRing()), refused: &witnessed{}, logs: &lockedBuffer{}}
	verifier, err := recordseal.NewVerifier(domain.Name(), l.ring)
	if err != nil {
		t.Fatal(err)
	}
	l.applyHarness = newApplyHarnessOn(t, domain, opts, func(d *statelog.RunnerDeps) {
		l.listens = &listening{probeApplier: d.Applier.(*probeApplier)}
		d.Applier, d.Verifier, d.Witness = l.listens, verifier, l.refused
		d.Logger = slog.New(slog.NewJSONHandler(l.logs, nil))
		d.LookForKeys = func(context.Context) error {
			l.looks.Add(1)
			if look == nil {
				return nil
			}
			return look(l)
		}
	})
	return l
}

// gets gives the node those keys beside its own, as [sealedUnder] signs under them.
func (l *lackingNode) gets(ids ...string) { l.getsMade("material-this-node-lacks-", ids...) }

// getsMade is [lackingNode.gets] with keys made of other material.
func (l *lackingNode) getsMade(of string, ids ...string) {
	ring := testRing()
	for _, id := range ids {
		ring.Keys = append(ring.Keys, recordseal.Key{ID: id, Material: of + id})
	}
	l.ring.Replace(ring)
}

// offerUnder queues an edit of object at seq, signed under the key called id.
func (l *lackingNode) offerUnder(id string, seq uint64, object string) {
	l.t.Helper()
	l.fetch.offerFramed(seq, sealedUnder(l.t, id, env(seq, "edit", object, fmt.Sprintf("op-%d", seq), nil)))
}

// A KEY THAT THIS NODE LACKS IS LOOKED FOR BEFORE A RECORD UNDER IT IS JUDGED, for as
// long as the fleet's store takes to answer: it may be the newest, which this node hasn't
// heard of. Judged at once, an edit would be kept unread and tell the company of a record
// that nothing is wrong with, and a gate would stop the log for good.
func TestAKeyIsLookedForBeforeARecordUnderItIsJudged(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"edit", "eviction"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			l := lacks(t, gatingDomain{}, func(l *lackingNode) error {
				if l.looks.Load() < 3 {
					return errors.New("the probe store did not answer")
				}
				l.gets("k9")
				return nil
			})
			for seq := uint64(1); seq <= 2; seq++ {
				l.fetch.offerFramed(seq, sealedUnder(t, "k9", env(seq, kind, "a", fmt.Sprintf("op-%d", seq), nil)))
			}
			if err := l.run(2); err != nil {
				t.Fatalf("over records under a key that the fleet has: %v", err)
			}
			if !l.probeRowAt(1) || !l.probeRowAt(2) {
				t.Error("a record under a key that was found is not applied")
			}
			if hooks := l.applier.hooksSeen(); slices.ContainsFunc(hooks, func(hook string) bool { return hook != "committed" }) {
				t.Errorf("its listeners heard %v, want of commits alone: nothing was to be retained", hooks)
			}
			if refused := l.refused.all(); len(refused) != 0 {
				t.Errorf("the company was told of %+v, want nothing", refused)
			}
			if looks := l.looks.Load(); looks != 3 {
				t.Errorf("it looked for the key %d times, want until the store answered, which was the third", looks)
			}
		})
	}
}

// A KEY THAT NOBODY HAS IS LOOKED FOR ONCE, and of names that somebody makes up only so
// many: the log waits for each answer.
func TestAKeyThatNobodyHasIsLookedForOnce(t *testing.T) {
	t.Parallel()
	madeUp := make([]string, 2*statelog.MaxWitnessedKeys)
	for i := range madeUp {
		madeUp[i] = fmt.Sprintf("made-up-%d", i)
	}
	for name, tc := range map[string]struct {
		under []string
		looks int64
	}{
		"two keys lost": {under: []string{"k9", "k9", "k8", "k9"}, looks: 2},
		"names made up": {under: madeUp, looks: statelog.MaxWitnessedKeys},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := lacks(t, probeDomain{}, nil)
				for i, id := range tc.under {
					l.offerUnder(id, uint64(i+1), fmt.Sprintf("o%d", i))
				}
				l.looping(t)
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if got := l.retainedCount(); got != int64(len(tc.under)) {
					t.Errorf("retained %d, want all %d", got, len(tc.under))
				}
				if looks := l.looks.Load(); looks != tc.looks {
					t.Errorf("it looked for a key %d times, want %d", looks, tc.looks)
				}
				if walks := logRecords(t, l.logs.Bytes(), "statelog_retained_reprocessed"); len(walks) != 0 {
					t.Errorf("it walked over what it retained %d times, and no key came", len(walks))
				}
			})
		})
	}
}

// WHAT WAITED FOR A KEY IS APPLIED ONCE IT IS THERE, by the loop that retained it, and
// what waited behind it after it. A listener that asks at that commit what this node still
// lacks hears of nothing: no later commit may come to tell it.
func TestWhatWaitedForAKeyIsAppliedOnceItIsThere(t *testing.T) {
	t.Parallel()
	l := lacks(t, probeDomain{}, nil)
	var lacking atomic.Bool
	l.listens.hears(func() {
		_, is := l.runner.Deferred()
		lacking.Store(is)
	})
	l.offerUnder("k9", 1, "a")
	l.fetch.offer(2, env(2, "edit", "a", "op-2", nil))
	l.fetch.offer(3, env(3, "edit", "b", "op-3", nil))
	l.looping(t)
	until(t, "the record under k9 and the one behind it retained", func() bool { return l.retainedCount() == 2 && lacking.Load() })
	l.gets("k9")
	until(t, "a listener hearing that nothing is lacking", func() bool { return !lacking.Load() })
	if got := l.retainedCount(); got != 0 {
		t.Errorf("retained %d with the key there, want none", got)
	}
	var order []uint64
	for _, at := range l.applier.seen() {
		order = append(order, at.Seq)
	}
	if want := []uint64{3, 1, 2}; !slices.Equal(order, want) {
		t.Errorf("applied in the order %v, want %v", order, want)
	}
}

// A WALK OVER WHAT WAITED THAT FAILS IS TAKEN UP AGAIN, not left until the next key, and
// its failure ends with it, though the loop goes on with nothing but barriers.
func TestAWalkOverWhatWaitedIsTakenUpAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, hold := lacks(t, probeDomain{}, nil), make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		l.applier.failOnce = 2
		l.offerUnder("k9", 1, "a")
		l.offerUnder("k9", 2, "b")
		l.looping(t)
		defer release()
		until(t, "both retained", func() bool { return l.retainedCount() == 2 })
		synctest.Wait()
		commits := 0
		l.listens.hears(func() {
			// The first walk's one commit, then the second walk's: from there a barrier keeps the loop
			// from an end of its log at which every failure would end.
			if commits++; commits == 2 {
				l.listens.hears(func() { <-hold })
				l.fetch.offer(3, barrierEnv())
			}
		})
		l.gets("k9")
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !l.probeRowAt(1) || !l.probeRowAt(2) {
			t.Error("a record that waited is not applied after a walk that failed at the second")
		}
		for _, line := range []string{"statelog_apply_retrying", "statelog_apply_recovered"} {
			if said := logRecords(t, l.logs.Bytes(), line); len(said) != 1 {
				t.Errorf("%s was logged %d times over one failure that ended, want once", line, len(said))
			}
		}
		release()
		until(t, "the barrier committed", func() bool { return l.runner.Committed().Seq == 3 })
	})
}

// A KEY THAT COMES WHILE A WALK RUNS HAS ANOTHER WALK: this one is past the record that
// waited for it.
func TestAKeyThatComesDuringAWalkHasAnother(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := lacks(t, probeDomain{}, nil)
		l.offerUnder("k8", 1, "a")
		l.offerUnder("k9", 2, "b")
		l.looping(t)
		until(t, "both retained", func() bool { return l.retainedCount() == 2 })
		synctest.Wait() // Or the listener would hear of the commit that retained them.
		l.listens.hears(func() {
			l.listens.hears(nil)
			l.gets("k8", "k9")
		})
		l.gets("k9")
		until(t, "the one that the walk was past applied too", func() bool { return l.retainedCount() == 0 })
	})
}

// AN APPLIER IS ASKED ONE THING AT A TIME, so what waited for a key waits until it has
// heard of a record delivered again, whose acknowledgement is committed beside the loop.
func TestWhatWaitedForAKeyWaitsForARedeliveryBeside(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, hold := lacks(t, probeDomain{}, nil), make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		first := env(1, "edit", "b", "op-1", nil)
		l.fetch.offer(1, first)
		l.offerUnder("k9", 2, "a")
		l.looping(t)
		defer release()
		until(t, "the record under k9 retained", func() bool { return l.fetch.ackCount(2) == 1 })
		var busy atomic.Bool
		l.listens.hears(func() {
			l.listens.hears(nil)
			busy.Store(true)
			<-hold
		})
		l.fetch.offer(1, first)
		until(t, "a listener hearing of the redelivery's commit", busy.Load)
		l.fetch.offer(1, first) // A second one, which waits behind it.
		time.Sleep(time.Second)
		l.gets("k9")
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if l.probeRowAt(2) {
			t.Error("the record was applied while the applier was busy with another commit")
		}
		release()
		until(t, "the record applied", func() bool { return l.probeRowAt(2) && l.retainedCount() == 0 })
		until(t, "both redeliveries acknowledged", func() bool { return l.fetch.ackCount(1) == 3 })
	})
}

// THAT TRANSACTION'S FAILURE IS ITS OWN, whoever waits for it. The walk that did takes back
// what it left, and leaves its failure to its next commit, which alone ends it.
func TestAWalkLeavesTheTransactionBesideItsFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		hold := storetest.HoldCommits(t)
		l := lacksOn(t, probeDomain{}, store.Options{WrapDriver: hold.Wrap}, nil)
		first := env(1, "edit", "b", "op-1", nil)
		l.fetch.offer(1, first)
		l.offerUnder("k9", 2, "a")
		l.looping(t)
		until(t, "the record under k9 retained", func() bool { return l.fetch.ackCount(2) == 1 })
		hold.Arm()
		defer hold.Release()
		l.fetch.offer(1, first)
		if err := hold.AwaitHeld(ctx, 1); err != nil {
			t.Fatalf("the redelivery's transaction: %v", err)
		}
		l.gets("k9")
		time.Sleep(time.Second)
		synctest.Wait()
		// From the walk's own commit on they are held again, so the redelivery's second try is.
		l.listens.hears(func() {
			l.listens.hears(nil)
			hold.Arm()
		})
		hold.ReleaseFailing(errors.New("the disk did not answer"))
		until(t, "the record applied", func() bool { return l.probeRowAt(2) })
		if err := hold.AwaitHeld(ctx, 1); err != nil {
			t.Fatalf("the redelivery, once its transaction had failed: %v", err)
		}
		ended := func() int { return len(logRecords(t, l.logs.Bytes(), "statelog_apply_recovered")) }
		if got := ended(); got != 0 {
			t.Errorf("%d failures were said to be over before the transaction that failed committed, want none", got)
		}
		hold.Release()
		until(t, "the failure over", func() bool { return ended() == 1 && l.fetch.ackCount(1) == 2 })
	})
}

// A RECORD IN HAND OPENS BY THE KEY THAT CAME MEANWHILE. Held above a hole as one that this
// node can't open, and retained as that once the hole closes, it would wait for the next key:
// what waited for this one is applied already.
func TestARecordInHandOpensByTheKeyThatCameMeanwhile(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := lacks(t, probeDomain{}, nil)
		l.offerUnder("k9", 1, "a")
		l.looping(t)
		until(t, "the record under k9 retained", func() bool { return l.retainedCount() == 1 })
		l.offerUnder("k8", 3, "b")
		until(t, "the record above the hole judged", func() bool { return len(l.refused.all()) == 2 })
		l.gets("k9", "k8")
		until(t, "the retained one applied", func() bool { return l.retainedCount() == 0 })
		l.fetch.offer(2, env(2, "edit", "c", "op-2", nil))
		until(t, "the hole closed", func() bool { return l.runner.Committed().Seq == 3 })
		if got := l.retainedCount(); got != 0 || !l.probeRowAt(3) {
			t.Errorf("retained %d, and the record that was in hand is applied: %v; want it applied", got, l.probeRowAt(3))
		}
	})
}

// A RECORD THAT FAILS UNDER ITS KEY ONCE THAT IS THERE STOPS THE RUNNING LOOP, retained or
// in hand, and says so as any stop does.
func TestARecordThatFailsUnderTheKeyThatCameStopsTheLoop(t *testing.T) {
	t.Parallel()
	for name, offer := range map[string]func(*lackingNode) (closes func()){
		"retained": func(l *lackingNode) func() {
			l.offerUnder("k9", 1, "a")
			return func() {}
		},
		"in hand": func(l *lackingNode) func() {
			l.offerUnder("k9", 2, "a")
			return func() { l.fetch.offer(1, env(1, "edit", "b", "op-1", nil)) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := lacks(t, probeDomain{}, nil)
				closes, ended := offer(l), l.stopping(t)
				until(t, "the record judged", func() bool { return len(l.refused.all()) == 1 })
				l.getsMade("the-fleets-real-", "k9")
				closes()
				select {
				case err := <-ended:
					if !errors.Is(err, statelog.ErrStopped) {
						t.Fatalf("the loop ended with %v, want a stop", err)
					}
				case <-time.After(heldBudget):
					t.Fatal("the loop goes on past a record that fails under its key")
				}
				if halt, stands := l.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopForged {
					t.Errorf("Halted = %+v (%v), want %s", halt, stands, statelog.StopForged)
				}
				refused, counted := l.refused.all(), l.counter(metrics.StatelogRecordsTampered)
				if len(refused) != 2 || refused[1].Verdict != recordseal.Tampered || counted != 1 {
					t.Errorf("the company was told of %+v and %d forgeries were counted, want the one in both", refused, counted)
				}
			})
		})
	}
}
