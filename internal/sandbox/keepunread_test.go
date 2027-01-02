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

// endUnanswered ends run as its settle does, which a box still to keep never fails.
func endUnanswered(t *testing.T, rig *coordRig, run PendingRun) {
	t.Helper()
	again := ending{fence: rigLease, whileIn: Active, launch: EveryLaunch}
	if _, err := rig.coordinator.endRecord(t.Context(), run, again); err != nil {
		t.Fatalf("the ending of a box still to keep = %v, want it tried again", err)
	}
}

// keepHolds is the slots run holds, whether its conversation waits, and whether its whole seat does.
func keepHolds(rig *coordRig, run PendingRun) (slots int, conversation, seat bool) {
	c := rig.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs["swe"].holding, c.busyLocked("swe", run.ConversationKey), c.wantsHoldLocked("swe")
}

// AN ANSWER THAT DID NOT COME DECIDES NOTHING ABOUT A BOX: whichever read or write of its keep
// gets none, the box stays, only its conversation waiting, and it is kept once one comes, its
// home read once. NONE IS ASKED FOR EVER: past [keepUnlookedFor] the box goes, and with the
// conversation's head unread it is kept, which costs nobody's work; the run's slot is free either way.
//
// Mutations: let the box go on any one of them at once, and its work is deleted; ask any one for as
// long as it is silent, and the run holds its slot; let it go for a head unread; scan again for a record or a count that failed, and
// the next turn is not told what the scan removed; hold the seat for it, and its mail waits; count
// the box as needed ([PendingRun.needsBox]), and a node that is to stop waits for it.
func TestAnUnansweredKeepLeavesItsBox(t *testing.T) {
	t.Parallel()
	store := func(call string) func(*coordRig, *keptStore, bool) {
		return func(rig *coordRig, _ *keptStore, silent bool) {
			rig.coordinator.pending = rig.pending
			if silent {
				rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{call}}
			}
		}
	}
	silence := errors.New("no answer")
	for name, tc := range map[string]struct {
		ask func(rig *coordRig, records *keptStore, silent bool)
		// kept is what becomes of the box where the silence lasts.
		kept bool
	}{
		"the runs bucket's clock":            {ask: store("RunsNow")},
		"what the box was handed":            {ask: store("Handed")},
		"the record of what it holds now":    {ask: store("JoinHanded")},
		"the count of the boxes held beside": {ask: store("ListActive")},
		"the conversation's head": {kept: true, ask: func(rig *coordRig, _ *keptStore, silent bool) {
			rig.coordinator.kept.heads = headsSpy{}
			if silent {
				rig.coordinator.kept.heads = headsSpy{err: silence}
			}
		}},
		"the kept boxes' records": {ask: func(_ *coordRig, records *keptStore, silent bool) {
			records.listErr = nil
			if silent {
				records.listErr = silence
			}
		}},
		"the write of its record": {ask: func(_ *coordRig, records *keptStore, silent bool) {
			records.failKeep = nil
			if silent {
				records.failKeep = func() (bool, error) { return false, silence }
			}
		}},
	} {
		for _, long := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", for long"}[long], func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
					launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
					run := decideSettled(t, rig, "t2", CaptureLanded)
					rig.coordinator.seatCap = func(string) int { return 2 }
					var scans atomic.Int32
					provider.onKeep = func(context.Context) error { scans.Add(1); return nil }
					killed := func() bool { return slices.Contains(provider.KilledIDs(), run.SandboxID) }

					tc.ask(rig, records, true)
					endUnanswered(t, rig, run)
					slots, conversation, seat := keepHolds(rig, run)
					if row := rig.get("t2"); !row.KeepingBox() || killed() || slots != 1 || !conversation || seat {
						t.Fatalf("with no answer the box is still to keep %v, killed %v, the run holding %d slots, its "+
							"conversation %v and the whole seat %v; want it there and its conversation alone waiting",
							row.KeepingBox(), killed(), slots, conversation, seat)
					}
					if rig.get("t2").needsBox() {
						t.Error("the box still to keep holds its node from a stop, its job's result collected")
					}
					if long {
						rig.now = rig.now.Add(keepUnlookedFor - time.Second)
						if rig.fireRetries(); killed() || rig.gone("t2") {
							t.Fatalf("a second before its time the box is killed %v and its ending finished %v, want neither",
								killed(), rig.gone("t2"))
						}
						rig.now = rig.now.Add(time.Second)
						rig.fireRetries()
						_, recorded := records.record(run.SandboxID)
						slots, conversation, seat = keepHolds(rig, run)
						if killed() == tc.kept || recorded != tc.kept || !rig.gone("t2") || slots != 0 || conversation || seat {
							t.Errorf("with no answer for long the box is killed %v and recorded %v, its ending finished %v, "+
								"%d slots, the conversation %v and the seat %v held; want it kept %v and nothing held",
								killed(), recorded, rig.gone("t2"), slots, conversation, seat, tc.kept)
						}
						return
					}
					tc.ask(rig, records, false)
					if rig.fireRetries() == 0 {
						t.Fatal("nothing tries the keep again")
					}
					r, recorded := records.record(run.SandboxID)
					if !recorded || killed() || !rig.gone("t2") {
						t.Errorf("once answered the box is recorded %v, killed %v, its ending finished %v; want it kept",
							recorded, killed(), rig.gone("t2"))
					}
					if scans.Load() != 1 || !slices.Equal(r.Removed, provider.removed) {
						t.Errorf("its home was scanned %d times and its record tells %v removed, want once and %v",
							scans.Load(), r.Removed, provider.removed)
					}
					rig.coordinator.mu.Lock()
					defer rig.coordinator.mu.Unlock()
					if len(rig.coordinator.scanned) != 0 {
						t.Errorf("a box recorded kept is still held as scanned: %v", rig.coordinator.scanned)
					}
				})
			})
		}
	}
}

// A SILENT STORE LETS NO BOX GO ON THE COUNT OF WHAT WAS SILENT BEFORE IT: the node's records did
// not answer, then the runs bucket's clock for longer than the records are asked for. The box
// stays, and is kept once both answer.
//
// Mutation: count every silence from the first try that got no answer, and the clock's deletes it.
func TestAStoresSilenceAfterTheRecordsLeavesTheBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		records.listErr = errors.New("no answer")
		endUnanswered(t, rig, run)
		if rig.coordinator.keepSilencesOf(run).cell.IsZero() {
			t.Fatal("the premise: the records' silence is not counted")
		}
		records.listErr = nil
		rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		rig.now = rig.now.Add(2 * keepUnlookedFor)
		rig.fireRetries()
		if slices.Contains(provider.KilledIDs(), run.SandboxID) || rig.gone("t2") {
			t.Fatal("the box went on the clock's silence, counted from the records'")
		}
		rig.coordinator.pending = rig.pending
		rig.fireRetries()
		if _, kept := records.record(run.SandboxID); !kept || !rig.gone("t2") {
			t.Errorf("once both answered the box is recorded %v, its ending finished %v; want it kept", kept, rig.gone("t2"))
		}
	})
}

// TWO SHORT SILENCES ARE NOT A LONG ONE, whatever the keep waited for between them: each counts from
// its own start, so the box stays and is kept.
//
// Mutations: leave a count standing once its question is answered, or while nobody is asked.
func TestTwoShortSilencesCostNoBox(t *testing.T) {
	t.Parallel()
	silence := errors.New("no answer")
	for name, between := range map[string]func(*coordRig, *keptStore) (end func()){
		"the records silent between": func(_ *coordRig, records *keptStore) func() {
			records.listErr = silence
			return func() { records.listErr = nil }
		},
		"the log silent between": func(rig *coordRig, _ *keptStore) func() {
			rig.coordinator.kept.heads = headsSpy{err: silence}
			return func() { rig.coordinator.kept.heads = headsSpy{} }
		},
		"a read of the job at work between": func(rig *coordRig, _ *keptStore) func() {
			end, begun := rig.coordinator.readUnlessRead(rig.get("t2"))
			if !begun {
				rig.t.Fatal("the premise: the job is read already")
			}
			return end
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				silent := func(on bool) {
					rig.coordinator.pending = rig.pending
					if on {
						rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
					}
				}
				silent(true)
				endUnanswered(t, rig, run)
				silent(false)
				end := between(rig, records)
				for range 3 {
					rig.now = rig.now.Add(keepUnlookedFor / 4)
					rig.fireRetries()
				}
				end()
				silent(true)
				rig.now = rig.now.Add(keepUnlookedFor)
				rig.fireRetries()
				if slices.Contains(provider.KilledIDs(), run.SandboxID) || rig.gone("t2") {
					t.Fatal("the box went on two short silences")
				}
				silent(false)
				rig.fireRetries()
				if _, kept := records.record(run.SandboxID); !kept || !rig.gone("t2") {
					t.Errorf("once all answered the box is recorded %v, its ending finished %v; want it kept", kept, rig.gone("t2"))
				}
			})
		})
	}
}

// A LOG THAT TAKES NO END COSTS THE SEAT NO SLOT, however long: the box is decided on without it, and
// then the run waits with its conversation alone, on this node and on the seat's next holder. Its
// end is recorded, and the conversation goes on, once the log takes it.
//
// Mutations: owe the ending to the seat, and its mail waits; leave the run its slot; count the kept box
// twice in the node's budget, by its record and as one the run still holds; have a holder that
// takes the seat over count it in one, or start its conversation's next turn.
func TestALogThatTakesNoEndCostsNoSlot(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		provider.live = boxUnit
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		owesEnd(t, rig, "t2")
		first := rig.coordinator
		first.seatCap = func(string) int { return 2 }
		log := first.sessions
		first.kept.heads, first.sessions = headsSpy{err: errors.New("no answer")}, failingEnds{log}
		endUnanswered(t, rig, run)
		rig.fireRetries()
		rig.now = rig.now.Add(keepUnlookedFor)
		rig.fireRetries()
		alone := func(who string) {
			t.Helper()
			slots, conversation, seat := keepHolds(rig, run)
			if rig.gone("t2") || slots != 0 || !conversation || seat {
				t.Fatalf("with the end untaken %s has the ending finished %v, %d slots, the conversation %v and the "+
					"seat %v held; want its conversation alone waiting", who, rig.gone("t2"), slots, conversation, seat)
			}
		}
		if _, kept := records.record(run.SandboxID); !kept {
			t.Fatal("the premise: the box was not kept without the log")
		}
		if held, err := first.parkedBytes(t.Context(), nil); err != nil || held != 0 {
			t.Errorf("its kept box counts %d bytes beside its record (%v), want none", held, err)
		}
		alone("the node")
		rig.now = rig.now.Add(24 * time.Hour)
		rig.fireRetries()
		alone("the node a day later")
		first.Stop()

		opts, lease := rig.opts, Fence{Owner: "node-a:2", Epoch: rigLease.Epoch + 1}
		opts.Lease = leased(lease)
		next, err := NewCoordinator(opts)
		if err != nil {
			t.Fatalf("NewCoordinator: %v", err)
		}
		t.Cleanup(next.Stop)
		next.SetManager(m)
		next.node, next.keep, next.sessions, next.restore = first.node, first.keep, first.sessions, first.restore
		next.kept.heads, next.kept.meter, next.seatCap = first.kept.heads, first.kept.meter, first.seatCap
		rig.coordinator = next
		if err := next.RecoverSeat(t.Context(), "swe", lease.Owner, lease.Epoch, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		rig.fireRetries()
		alone("the next holder")
		next.sessions = log
		rig.fireRetries()
		if _, conversation, seat := keepHolds(rig, run); !rig.gone("t2") || conversation || seat {
			t.Errorf("once the log takes the end the ending is finished %v, the conversation %v and the seat %v held; "+
				"want nothing held", rig.gone("t2"), conversation, seat)
		}
	})
}

// A STORE THAT TAKES NO WORD THAT THE BOX WENT COSTS NO BOX, however long it is silent: the run's end
// couldn't be recorded either, so its slot would stay held and the work be gone. The box is kept once
// the store answers.
//
// Mutations: let the box go before the row takes it, and it is deleted for nothing; hold the seat for
// the word that did not land, and its mail waits.
func TestAStoreSilentAltogetherCostsNoBox(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"RunsNow", "JoinHanded", "ListActive"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				rig.coordinator.seatCap = func(string) int { return 2 }
				rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: []string{call, "MarkBoxDone"}}
				endUnanswered(t, rig, run)
				for range 3 {
					rig.now = rig.now.Add(keepUnlookedFor)
					rig.fireRetries()
				}
				_, _, seat := keepHolds(rig, run)
				if killed := slices.Contains(provider.KilledIDs(), run.SandboxID); killed || !rig.get("t2").KeepingBox() || seat {
					t.Fatalf("with the store silent the box is killed %v, still to keep %v, the whole seat held %v; want it "+
						"there and its conversation alone waiting", killed, rig.get("t2").KeepingBox(), seat)
				}
				rig.coordinator.pending = rig.pending
				rig.fireRetries()
				if _, kept := records.record(run.SandboxID); !kept || !rig.gone("t2") {
					t.Errorf("once the store answers the box is recorded %v, its ending finished %v; want it kept", kept, rig.gone("t2"))
				}
			})
		})
	}
}

// A LOG THAT HANGS LEAVES THE KEEP ITS TIME: the head's read takes all that the steps before the scan
// have, and past the wait for it the box is still readied and kept. Mutation: ready the box on what the
// read left, and it is taken for one that can't be kept.
func TestAHeadThatHangsLeavesTheKeepItsTime(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		rig.coordinator.kept.heads = hungHeads{}
		rig.provider.ConnectFunc = func(ctx context.Context, _ string) error { return ctx.Err() }
		endUnanswered(t, rig, run)
		rig.now = rig.now.Add(keepUnlookedFor)
		rig.fireRetries()
		_, kept := records.record(run.SandboxID)
		if killed := slices.Contains(provider.KilledIDs(), run.SandboxID); !kept || killed || !rig.gone("t2") {
			t.Errorf("the box is recorded %v, killed %v, its ending finished %v; want it kept", kept, killed, rig.gone("t2"))
		}
	})
}

// hungHeads answers no head until its asker gives up.
type hungHeads struct{}

func (hungHeads) ReadAfter(ctx context.Context, _, _ string, _ int64) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// A NODE STOPPED WHILE A STORE IS SILENT KEEPS THE BOX ONCE IT IS BACK: the job's result is kept and
// its box holds the turn's files alone, so nothing waits for it to go ([Waiter.Hosted]); the row
// still says the box is to keep, and the next process keeps it.
//
// Mutations: let the box go on the clock's silence, and the turn's files are deleted; leave a
// recovered ending's keep to nobody, and the box and its conversation wait for good.
func TestANodeBackFromAStopKeepsTheBoxAStoresSilenceLeft(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		if ok, err := rig.pending.KeepOutcome(t.Context(), run, KeptOutcome{Launch: run.LaunchID}); err != nil || !ok {
			t.Fatalf("KeepOutcome = %v, %v", ok, err)
		}
		first := rig.coordinator
		first.pending = &refusingStore{inner: rig.pending, refuse: []string{"RunsNow"}}
		endUnanswered(t, rig, run)
		first.Stop()
		if row := rig.get("t2"); !row.KeepingBox() || row.needsBox() {
			t.Fatalf("the stopped node's row says its box is still to keep %v and needed %v; want it to keep, "+
				"holding no stop", row.KeepingBox(), row.needsBox())
		}

		opts, lease := rig.opts, Fence{Owner: "node-a:2", Epoch: rigLease.Epoch + 1}
		opts.Lease = leased(lease)
		next, err := NewCoordinator(opts)
		if err != nil {
			t.Fatalf("NewCoordinator: %v", err)
		}
		t.Cleanup(next.Stop)
		next.SetManager(m)
		next.node, next.keep, next.sessions, next.restore = first.node, first.keep, first.sessions, first.restore
		next.kept.heads, next.kept.meter = first.kept.heads, first.kept.meter
		if err := next.RecoverSeat(t.Context(), "swe", lease.Owner, lease.Epoch, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		rig.fireRetries()
		_, kept := records.record(run.SandboxID)
		if killed := slices.Contains(provider.KilledIDs(), run.SandboxID); !kept || killed || !rig.gone("t2") {
			t.Errorf("the next process recorded the box %v, killed it %v and finished its ending %v; want it kept",
				kept, killed, rig.gone("t2"))
		}
	})
}

// A STORE'S SILENCE HOLDS A BOX NO LONGER THAN ITS AGE, nor one nothing would keep. Mutation: ask
// for the head, or the clock, before the box's own refusals, and it waits for no use.
func TestABoxNobodyWouldKeepWaitsForNoStore(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*PendingRun)
		refuse []string
		heads  headsSpy
	}{
		"past its age, the head unread": {heads: headsSpy{err: errRefusedCall},
			change: func(run *PendingRun) { run.BoxSince = olderBy(run.BoxSince, KeptBoxMaxAge) }},
		"its capture refused, the clock unread": {refuse: []string{"RunsNow"},
			change: func(run *PendingRun) { run.Capture.State = CaptureRefused }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				tc.change(&run)
				rig.coordinator.kept.heads = tc.heads
				rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: tc.refuse}
				if keeps(t, rig.coordinator, run) {
					t.Error("the box was kept, want it let go")
				}
			})
		})
	}
}

// ONE BOX'S UNREADABLE RECORD COSTS NO OTHER BOX: a file that stays bad on the node's disk would
// else delete the work of every turn that ends there. Its own box waits for it.
//
// Mutations: take the short list for none, in the keep or in its count of the room, and the box
// waits and goes; take its own missing record for none, and it is kept over it.
func TestAnotherBoxsUnreadableRecordCostsNoBox(t *testing.T) {
	t.Parallel()
	for name, own := range map[string]bool{"another box's": false, "its own": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, records, _, m := keepingNode(t, 32<<30)
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				run := decideSettled(t, rig, "t2", CaptureLanded)
				if records.unread = "box-of-another"; own {
					records.unread = run.SandboxID
				}
				kept, err := rig.coordinator.keepBox(t.Context(), run)
				if kept == own || errors.Is(err, errKeepUnlooked) != own {
					t.Errorf("the box is kept %v, %v; want it to wait for its record: %v", kept, err, own)
				}
			})
		})
	}
}

// A BOX WHOSE RECORD DOES NOT READ IS STILL ON THE DISK: it counts in the node's budget, measured
// once, and is never evicted for another, which is not kept past the budget.
//
// Mutations: count it nothing, and a keep that does not fit is made; measure it at each count,
// and every keep walks its home.
func TestABoxWithAnUnreadableRecordCountsInTheRoom(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, _, provider, records, _, m := keepingNode(t, 4*boxUnit)
		provider.live = 3 * boxUnit
		box, err := rig.provider.Create(t.Context(), Spec{Placement: Direct})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		records.unread = box.ID()
		c := rig.coordinator
		for need, want := range map[int64]bool{boxUnit: true, 2 * boxUnit: false} {
			if got := fits(t, c, m, c.diskKeeperOf(Direct), need); got != want {
				t.Errorf("beside a box of 3 units whose record does not read, one of %d units fits 4: %v, want %v",
					need/boxUnit, got, want)
			}
		}
		if got := provider.measures(); !slices.Equal(got, []string{box.ID()}) {
			t.Errorf("the box was measured %v, want once", got)
		}
		if slices.Contains(provider.KilledIDs(), box.ID()) {
			t.Error("the box was evicted on a record nobody could read")
		}
	})
}

// ONE UNREADABLE RECORD STOPS NO WATCH: the node's other kept boxes still go at their age, or a
// file that stays bad would keep every one of them on the disk. Mutation: end the pass on the
// short list, and the aged box stays.
func TestAnUnreadableRecordStopsNoWatchOfTheOthers(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !keeps(t, rig.coordinator, run) {
			t.Fatal("the premise: the box was not kept")
		}
		finish(t, rig, "t2")
		r, _ := records.record(run.SandboxID)
		r.BoxSince = olderBy(r.BoxSince, KeptBoxMaxAge)
		if err := records.Keep(t.Context(), r); err != nil {
			t.Fatalf("Keep: %v", err)
		}
		records.unread = "box-of-another"
		rig.coordinator.WatchKept(t.Context())
		if !slices.Contains(provider.KilledIDs(), run.SandboxID) {
			t.Error("a box past its age stays while another box's record does not read")
		}
	})
}

// AN ENDING OWED BEFORE ITS KEEP HOLDS THE SEAT NO LONGER THAN UNTIL THE KEEP: its row did not
// answer, which holds all the seat's mail, and once it does the scan's minutes hold the run's
// slot and its conversation alone. A step after the keep that fails owes it again.
//
// Mutations: leave the seat owing it, and its mail waits for the scan; lift it for good, and a
// failed end holds nothing.
func TestAnEndingOwedBeforeItsKeepFreesTheSeatForTheKeep(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, records, _, m := keepingNode(t, 32<<30)
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := decideSettled(t, rig, "t2", CaptureLanded)
		c := rig.coordinator
		c.seatCap = func(string) int { return 2 }
		c.pending = &refusingStore{inner: rig.pending, refuse: []string{"Get"}}
		again := ending{fence: rigLease, whileIn: Active, launch: EveryLaunch}
		if _, err := c.endRecord(t.Context(), run, again); !errors.Is(err, errEndingOwed) {
			t.Fatalf("the premise: an ending whose row does not answer = %v, want it owed", err)
		}
		if _, _, seat := keepHolds(rig, run); !seat {
			t.Fatal("the premise: the seat does not wait for the ending it owes")
		}

		c.pending = &refusingStore{inner: rig.pending, refuse: []string{"MarkBoxDone"}}
		provider.onKeep = func(context.Context) error { time.Sleep(keepScanTimeout); return nil }
		tried := make(chan int, 1)
		go func() { tried <- rig.fireRetries() }()
		time.Sleep(time.Second)
		synctest.Wait()
		if slots, conversation, seat := keepHolds(rig, run); slots != 1 || !conversation || seat {
			t.Errorf("while its box is scanned the run holds %d slots, its conversation %v and the whole seat %v, want its "+
				"slot and its conversation alone", slots, conversation, seat)
		}
		if <-tried == 0 {
			t.Fatal("nothing tries the ending again")
		}
		synctest.Wait()
		if _, _, seat := keepHolds(rig, run); !seat {
			t.Error("the ending whose row could not be marked holds nothing of the seat")
		}

		c.pending = rig.pending
		rig.fireRetries()
		synctest.Wait()
		_, recorded := records.record(run.SandboxID)
		if slots, conversation, seat := keepHolds(rig, run); !recorded || !rig.gone("t2") || slots != 0 || conversation || seat {
			t.Errorf("at the end the box is recorded %v, the row gone %v, %d slots held, the conversation %v and the seat %v "+
				"waiting; want it kept and nothing held", recorded, rig.gone("t2"), slots, conversation, seat)
		}
	})
}
