package sandbox

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A BOX IS KEPT HOWEVER LONG ITS HOME TAKES TO READ within the scan's own bound, and one
// whose keep used all of its time is still reclaimed: the record after the scan and the
// reclaim after a keep that failed each have a time of their own.
//
// Mutations: bound the whole keep by one teardown's grace, or write the record or reclaim
// the box on the context the scan ran under, and a case loses its box or leaves it running.
func TestAKeepOfMinutesIsKeptAndAFailedOneReclaimed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		takes time.Duration
		kept  bool
	}{
		"a scan of minutes":       {takes: keepScanTimeout, kept: true},
		"a scan past every bound": {takes: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				provider.onKeep = func(ctx context.Context) error {
					select {
					case <-time.After(tc.takes):
						return nil
					case <-ctx.Done():
						return context.Cause(ctx)
					}
				}
				if err := rig.coordinator.finishEnding(t.Context(), run, rigLease, true, true); err != nil || !rig.gone("t2") {
					t.Fatalf("the ending = %v, want its row deleted", err)
				}
				_, recorded := store.record(run.SandboxID)
				if killed := slices.Contains(provider.KilledIDs(), run.SandboxID); recorded != tc.kept || killed == tc.kept {
					t.Errorf("the box is recorded %v and killed %v, want it kept: %v", recorded, killed, tc.kept)
				}
			})
		})
	}
}

// stoppingProvider is a keeping provider whose keep stops the box first, as a container's does:
// nothing reaches a stopped box until it is run again.
type stoppingProvider struct {
	*keepingProvider
	stopped atomic.Bool
}

func (p *stoppingProvider) KeepBox(ctx context.Context, id string, secrets []string, handing Handing) (KeptFacts, error) {
	p.stopped.Store(true)
	return p.keepingProvider.KeepBox(ctx, id, secrets, handing)
}

func (p *stoppingProvider) Connect(ctx context.Context, id string) (Sandbox, error) {
	if p.stopped.Load() {
		return nil, errors.New("the container is not running")
	}
	return p.keepingProvider.Connect(ctx, id)
}

func (p *stoppingProvider) ReopenBox(context.Context, string) error {
	p.stopped.Store(false)
	return nil
}

// A KEEP THE ENGINE'S STOP CUTS LOSES NOBODY'S BOX: on a turn's own frame, whose context the
// stop does not end, it ends within the stop's one grace, reclaims nothing, and its row still
// says the box is to be kept, which the next process does.
//
// Mutations: hold the keep to no stop, and the frame outlives the engine's; take the cut for a
// box that cannot be kept, and the turn's work is deleted; go on in the box the cut keep
// stopped without running it again, and the next process cannot keep it.
func TestAKeepCutByAStopLeavesItsBoxToTheNextProcess(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var cell *stoppingProvider
		rig, logbook, provider, store, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			cell = &stoppingProvider{keepingProvider: p}
			return cell
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		provider.onKeep = func(ctx context.Context) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}
		began, ended := time.Now(), make(chan error, 1)
		go func() { ended <- rig.coordinator.finishEnding(t.Context(), run, rigLease, true, true) }()
		synctest.Wait()
		rig.coordinator.Stop()
		if err := <-ended; !errors.Is(err, errStopGrace) {
			t.Errorf("the ending the stop cut = %v, want the stop's word", err)
		}
		if took := time.Since(began); took > discardGrace {
			t.Errorf("the ending outlived the stop by %s, want at most its grace of %s", took, discardGrace)
		}
		if row := rig.get("t2"); !row.KeepingBox() || slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Fatalf("the cut keep left its box killed %v and to be kept %v, want it there and to be kept",
				provider.KilledIDs(), row.KeepingBox())
		}

		old := rig.coordinator
		rig.restart(t, rig.queue, "node-a", rigLease, nil)
		rig.coordinator.SetManager(m)
		rig.coordinator.keep, rig.coordinator.sessions, rig.coordinator.restore = old.keep, old.sessions, old.restore
		rig.coordinator.kept.heads, rig.coordinator.kept.meter = headsSpy{}, meter
		provider.onKeep = nil
		if !keeps(t, rig.coordinator, rig.get("t2")) {
			t.Error("the next process did not keep the box")
		}
		if _, recorded := store.record(run.SandboxID); !recorded {
			t.Error("the box the next process kept has no record")
		}
	})
}

// A SEAT'S RECOVERY WAITS FOR NO KEEP: an ending the last process left with its box still to
// keep is this node's retry's to finish, the recovery returning first, and the retry keeps it.
//
// Until then the run holds its slot and its conversation, and no other of the seat's mail.
//
// Mutations: finish it on the recovery's own frame, and taking the seat takes the scan's
// minutes; owe it as an ending that failed, and the whole seat's mail waits; count the run
// gone, and its conversation's next turn starts beside the keep.
func TestARecoveredSeatDoesNotWaitForAKeep(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		provider.onKeep = func(context.Context) error { time.Sleep(keepScanTimeout); return nil }
		rig.coordinator.seatCap = func(string) int { return 2 }
		held := func() (holding int, conversation, seat bool) {
			c := rig.coordinator
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.runs["swe"].holding, c.busyLocked("swe", run.ConversationKey), c.wantsHoldLocked("swe")
		}
		began := time.Now()
		if err := rig.recoverSeat(t.Context(), rigLease.Owner, rigLease.Epoch); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("the recovery took %s, want none of the keep's %s", took, keepScanTimeout)
		}
		if _, recorded := store.record(run.SandboxID); recorded {
			t.Fatal("the premise: the box was kept before the retry ran")
		}
		if holding, conversation, seat := held(); holding != 1 || !conversation || seat {
			t.Errorf("while its box waits to be kept the run holds %d slots, its conversation %v and the whole seat %v, "+
				"want its slot and its conversation alone", holding, conversation, seat)
		}
		if rig.fireRetries() == 0 {
			t.Fatal("the recovery left no retry to keep the box")
		}
		synctest.Wait()
		if _, recorded := store.record(run.SandboxID); !recorded || !rig.gone("t2") {
			t.Errorf("the retry kept the box: %v, and finished the ending: %v; want both", recorded, rig.gone("t2"))
		}
		if holding, conversation, seat := held(); holding != 0 || conversation || seat {
			t.Errorf("once its box is kept the run holds %d slots, its conversation %v and the whole seat %v, want none",
				holding, conversation, seat)
		}
	})
}

// A COUNT THAT FAILED IS NOT A FULL BUDGET: records that cannot be read are an error of their
// own, where a box too large for the budget is an answer.
//
// Mutation: answer false for both, and a store's bad moment is logged as a budget to raise.
func TestAFailedCountIsNotAFullBudget(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, _, store, _, m := keepingNode(t, 1<<30)
		c := rig.coordinator
		if fits, err := c.roomFor(t.Context(), m, c.diskKeeperOf(Direct), 2<<30); fits || err != nil {
			t.Errorf("a box past the budget = %v, %v, want it not to fit and no error", fits, err)
		}
		store.listErr = errRefusedCall
		if fits, err := c.roomFor(t.Context(), m, c.diskKeeperOf(Direct), 1); fits || !errors.Is(err, errRefusedCall) {
			t.Errorf("unread records = %v, %v, want the read's own error", fits, err)
		}
	})
}

// A BOX NOBODY COULD LOOK AT IS NOT A BOX THAT CANNOT BE KEPT: while the cluster's API opens no
// exec the box stays, its conversation alone waiting, and it is kept once one opens; an API
// away for longer than a take would ask it costs the box, so no conversation waits for ever.
//
// Mutations: take an unopened exec for a refusal, and a moment's silence deletes the work; end
// the steps before the scan as their first exec is given up, and it is told as cut; owe the
// ending as one that failed, and the whole seat waits; try for ever, and the last case never
// ends; count from the decision, and a node that was off has spent the time before its first
// look; count from each look, and it never ends either.
func TestABoxNobodyCouldLookAtStaysUntilOneCan(t *testing.T) {
	t.Parallel()
	unopened := Because(WhyProviderUnavailable, errKubeUnopened)
	for name, tc := range map[string]struct {
		before bool          // in the steps before the scan, not at it
		old    time.Duration // how long ago the ending was decided at the first look
		after  time.Duration
		opens  bool
		kept   bool
	}{
		"at the scan":            {opens: true, kept: true},
		"before the scan":        {before: true, opens: true, kept: true},
		"decided long ago":       {old: 10 * keepUnlookedFor, opens: true, kept: true},
		"away longer than asked": {after: keepUnlookedFor},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				c, away := rig.coordinator, true
				c.seatCap = func(string) int { return 2 }
				rig.now = run.Ending.At.Add(tc.old)
				silent := func(ctx context.Context) error {
					if !away {
						return nil
					}
					select {
					case <-time.After(kubeCallBudget):
						return unopened
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if tc.before {
					rig.provider.ConnectFunc = func(ctx context.Context, _ string) error {
						if away {
							time.Sleep(discardGrace / 2) // what came before the exec
						}
						return silent(ctx)
					}
				} else {
					provider.onKeep = silent
				}
				again := ending{fence: rigLease, whileIn: Active, launch: EveryLaunch}
				if _, err := c.endRecord(t.Context(), run, again); err != nil {
					t.Fatalf("the ending of a box nobody could look at = %v, want it tried again", err)
				}
				c.mu.Lock()
				seat := c.wantsHoldLocked("swe")
				c.mu.Unlock()
				if row := rig.get("t2"); !row.KeepingBox() || seat || slices.Contains(provider.KilledIDs(), run.SandboxID) {
					t.Fatalf("the box is to be kept %v, killed %v, and the whole seat waits %v; want it there, to be "+
						"kept, and only its conversation waiting", row.KeepingBox(), provider.KilledIDs(), seat)
				}
				if !tc.opens { // A SECOND LOOK, half way, that starts the count no second time
					rig.now = rig.now.Add(tc.after / 2)
					if rig.fireRetries(); slices.Contains(provider.KilledIDs(), run.SandboxID) {
						t.Fatal("the box is gone before its cell was asked for as long as a take asks")
					}
				}
				away, rig.now = !tc.opens, rig.now.Add(tc.after/2)
				if rig.fireRetries() == 0 {
					t.Fatal("nothing tries the keep again")
				}
				_, recorded := store.record(run.SandboxID)
				if killed := slices.Contains(provider.KilledIDs(), run.SandboxID); recorded != tc.kept || killed == tc.kept || !rig.gone("t2") {
					t.Errorf("tried again the box is recorded %v, killed %v, its ending finished %v; want it kept: %v",
						recorded, killed, rig.gone("t2"), tc.kept)
				}
			})
		})
	}
}

// A KEEP HOLDS ITS CONVERSATION ALONE, WHOEVER MEETS IT: the seat's lease lapses and comes back
// while its last holding's keep still reads, and neither the retry nor another ending of the run
// that finds it at work holds the rest of the seat's mail for the minutes it takes.
//
// Mutations: owe the ending the retry met at work, or the one another caller did, and the whole
// seat waits for the scan.
func TestAnAttemptBesideAKeepHoldsNoMoreOfTheSeat(t *testing.T) {
	t.Parallel()
	for name, asks := range map[string]bool{"the seat's own retry": true, "another ending of the run": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				c := rig.coordinator
				c.seatCap = func(string) int { return 2 }
				var keeps atomic.Int32
				read := make(chan struct{})
				provider.onKeep = func(context.Context) error { keeps.Add(1); <-read; return nil }
				ended := make(chan error, 1)
				go func() {
					_, err := c.finishOnce(t.Context(), run, rigLease, true, true)
					ended <- err
				}()
				synctest.Wait()
				c.ReleaseSeat("swe")
				if err := rig.recoverSeat(t.Context(), rigLease.Owner, rigLease.Epoch); err != nil {
					t.Fatalf("RecoverSeat: %v", err)
				}
				if asks {
					rig.fireRetries()
				} else if _, err := c.endRecord(t.Context(), run, ending{fence: rigLease, whileIn: Active, launch: EveryLaunch}); err != nil {
					t.Errorf("the ending beside the keep = %v, want it left to that keep", err)
				}
				c.mu.Lock()
				holding, conversation, seat := c.runs["swe"].holding, c.busyLocked("swe", run.ConversationKey), c.wantsHoldLocked("swe")
				c.mu.Unlock()
				if keeps.Load() != 1 || holding != 1 || !conversation || seat {
					t.Errorf("beside %d keeps the run holds %d slots, its conversation %v and the whole seat %v; want one keep, "+
						"its slot and its conversation alone", keeps.Load(), holding, conversation, seat)
				}
				close(read)
				if err := <-ended; err != nil {
					t.Errorf("the keep's own ending = %v", err)
				}
				rig.fireRetries()
				if _, recorded := store.record(run.SandboxID); !recorded || !rig.gone("t2") || keeps.Load() != 1 {
					t.Errorf("the box is recorded %v after %d keeps, its ending finished %v; want one keep and both",
						recorded, keeps.Load(), rig.gone("t2"))
				}
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.runs["swe"].holding != 0 || c.wantsHoldLocked("swe") || len(c.retries) != 0 {
					t.Errorf("once the ending is finished the seat holds %d runs, waits %v and has %d retries; want none",
						c.runs["swe"].holding, c.wantsHoldLocked("swe"), len(c.retries))
				}
			})
		})
	}
}
