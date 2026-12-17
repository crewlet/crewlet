package sandbox

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// askedBox keeps turnID's box on node-a, its turn's row naming node-a as its
// box's keeper, as a settled ending on a node every log reader reads does.
func askedBox(t *testing.T, rig *coordRig, m *Manager, logbook *conversationLog, turnID, base string) KeptBox {
	t.Helper()
	kept, _ := keptFor(t, rig, m, logbook, turnID, logbook.endedTurn(t, base, "s-"+base, base+"'s"))
	logbook.mu.Lock()
	row := logbook.rows[turnID]
	row.KeptOn = "node-a"
	logbook.rows[turnID] = row
	logbook.mu.Unlock()
	return kept
}

// askOf is the next turn's ask for kept's box, from node-b holding the seat,
// waiting seven minutes; holds is the seat lease's word, nil for held.
func askOf(kept KeptBox, holds func(context.Context) error) ArchiveAsk {
	if holds == nil {
		holds = func(context.Context) error { return nil }
	}
	return ArchiveAsk{Request: BoxArchiveRequest{Version: BoxArchiveWireVersion, ID: "ask-" + kept.Turn,
		Deadline: time.Now().Add(7 * time.Minute), WaitMS: (7 * time.Minute).Milliseconds(), Node: "node-a:1",
		From: "node-b:1", Handle: "swe", BaseTurn: kept.Turn, Turn: "next-" + kept.Turn,
		ConversationKey: "chat:D1"}, AnswerBy: time.Now().Add(7*time.Minute - BoxArchiveCrossings), Holds: holds}
}

// asking runs ask on c in the background, its reply on the channel returned,
// once its seal is queued or it is answered.
func asking(ctx context.Context, t *testing.T, c *Coordinator, ask ArchiveAsk) <-chan BoxArchiveReply {
	t.Helper()
	out := make(chan BoxArchiveReply, 1)
	go func() { out <- c.SealAsked(ctx, ask) }()
	synctest.Wait()
	return out
}

// sealNext runs the sealer's next job to its end, failing t where it starts
// none or another box than want.
func sealNext(t *testing.T, c *Coordinator, want string) {
	t.Helper()
	job, sealCtx := c.nextSeal(t.Context())
	if job == nil {
		t.Fatalf("no seal was started, want %s's", want)
	}
	if job.record.Box != want {
		t.Fatalf("the sealer started %s's seal, want %s's", job.record.Box, want)
	}
	c.sealKept(t.Context(), sealCtx, job)
}

// AN ASKED BOX IS SEALED AHEAD OF THE NODE'S EVICTIONS, and answered once the
// log names it: its row's object in the reply, the box deleted and its record
// forgotten, as an evicted box sealed is.
//
// Mutation: start the longest kept box first whatever was asked, or answer
// before the name, and this goes red.
func TestAnAskedBoxIsSealedAheadOfTheEvictionsAndAnsweredOnceNamed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
		c := rig.coordinator
		evicted := askedBox(t, rig, m, logbook, "t2", "b1")
		asked := askedBox(t, rig, m, logbook, "u2", "c1")
		c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), evicted)

		replied := asking(t.Context(), t, c, askOf(asked, nil))
		select {
		case reply := <-replied:
			t.Fatalf("the ask was answered %+v before its box was sealed", reply)
		default:
		}
		sealNext(t, c, asked.Box)
		reply := <-replied
		row, named := sealed.row("u2")
		if !named || reply.Code != BoxArchiveSealed || reply.Object != row.Object.Key.String() ||
			reply.Size != row.Object.Size {
			t.Fatalf("the ask was answered %+v, want sealed naming the row's object %+v (%v)", reply, row.Object, named)
		}
		if !slices.Contains(provider.KilledIDs(), asked.Box) {
			t.Error("the asked box was left on the node's disk once sealed")
		}
		if r, ok := store.record(asked.Box); ok {
			t.Errorf("the asked box's record stayed: %+v", r)
		}
		sealNext(t, c, evicted.Box)
	})
}

// FREE SPACE NEVER WAITS BEHIND AN ASK: while the box disk is short of its
// floor the evictions are sealed first, longest kept, however many asks wait,
// so an eviction waits on an ask only for the one seal already running.
//
// Mutation: put the asks first while the disk is short, and this goes red.
func TestWhileTheDiskIsShortTheEvictionsAreSealedBeforeAnyAsk(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m, _ := sealingNode(t, 32<<30)
		c := rig.coordinator
		evicted := askedBox(t, rig, m, logbook, "t2", "b1")
		asked := askedBox(t, rig, m, logbook, "u2", "c1")
		c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), evicted)
		provider.free = keptFreeFloor - 1

		replied := asking(t.Context(), t, c, askOf(asked, nil))
		sealNext(t, c, evicted.Box)
		sealNext(t, c, asked.Box)
		if reply := <-replied; reply.Code != BoxArchiveSealed {
			t.Errorf("the ask was answered %+v, want sealed after the eviction", reply)
		}
	})
}

// ONE ASKED SEAL WAITS AT A TIME: a second ask for another box while one waits
// is told busy at once, nothing queued for it, while a second ask for the box
// already asked for joins its seal.
//
// Mutation: queue every ask, or refuse a second ask for the same box, and
// this goes red.
func TestASecondAskWaitingIsToldBusyAtOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, _ := sealingNode(t, 32<<30)
		c := rig.coordinator
		first := askedBox(t, rig, m, logbook, "t2", "b1")
		second := askedBox(t, rig, m, logbook, "u2", "c1")

		one := asking(t.Context(), t, c, askOf(first, nil))
		again := askOf(first, nil)
		again.Request.ID = "ask-again"
		joined := asking(t.Context(), t, c, again)
		start := time.Now()
		if reply := c.SealAsked(t.Context(), askOf(second, nil)); reply.Code != BoxArchiveBusy ||
			time.Since(start) != 0 {
			t.Fatalf("a second box's ask was answered %+v after %v while one waited, want busy at once",
				reply, time.Since(start))
		}
		if boxes, _ := c.sealing(); boxes[second.Box] {
			t.Error("the busy ask's box was queued to seal")
		}
		sealNext(t, c, first.Box)
		for _, replied := range []<-chan BoxArchiveReply{one, joined} {
			if reply := <-replied; reply.Code != BoxArchiveSealed {
				t.Errorf("an ask for the box sealed was answered %+v, want sealed", reply)
			}
		}
	})
}

// AN ASK NOBODY WAITS FOR NAMES NOTHING AND KEEPS THE BOX: an asker that no
// longer holds the seat when its seal is uploaded leaves the box kept as it
// was and nothing named on the log (the object is the collector's), and one
// whose wait runs out before its seal starts takes the seal off the queue.
//
// Mutation: name a seal its asker left, or leave an abandoned ask queued, and
// this goes red.
func TestAnAskNobodyWaitsForNamesNothingAndKeepsTheBox(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
		c := rig.coordinator
		left := askedBox(t, rig, m, logbook, "t2", "b1")
		var reads atomic.Int32
		moved := func(context.Context) error {
			if reads.Add(1) > 1 {
				return errors.New("the seat moved to another node")
			}
			return nil
		}
		replied := asking(t.Context(), t, c, askOf(left, moved))
		sealNext(t, c, left.Box)
		if reply := <-replied; reply.Code != BoxArchiveRefused {
			t.Errorf("an ask whose asker lost the seat was answered %+v, want refused", reply)
		}
		if _, named := sealed.row("t2"); named {
			t.Error("a seal nobody waited for was named on the log")
		}
		if slices.Contains(provider.KilledIDs(), left.Box) {
			t.Error("a seal nobody waited for deleted its box")
		}
		if r, ok := store.record(left.Box); !ok || !r.waiting() {
			t.Errorf("the box is no longer kept: %+v (%v)", r, ok)
		}

		short := askOf(left, nil)
		short.AnswerBy = time.Now().Add(time.Minute)
		if reply := c.SealAsked(t.Context(), short); reply.Code != BoxArchiveBusy {
			t.Errorf("an ask whose wait ran out was answered %+v, want busy", reply)
		}
		if boxes, _ := c.sealing(); boxes[left.Box] {
			t.Error("an ask whose wait ran out left its seal queued")
		}
	})
}

// AN ASK WHOSE WAIT RUNS OUT WHILE ITS BOX IS SEALED NAMES NOTHING: the wait
// is counted on the keeper's own clock from the ask's arrival, and a seal
// still uploading when it runs out is not named, its box kept as it was and
// still taken by a turn on the node.
//
// Mutation: name a seal past its asker's wait, and this goes red.
func TestAnAskWhoseWaitRunsOutWhileItsBoxIsSealedNamesNothing(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
		c := rig.coordinator
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		provider.gate = make(chan struct{})
		replied := asking(t.Context(), t, c, askOf(kept, nil))
		job, sealCtx := c.nextSeal(t.Context())
		done := make(chan struct{})
		go func() {
			c.sealKept(t.Context(), sealCtx, job)
			close(done)
		}()
		<-provider.began
		if reply := <-replied; reply.Code != BoxArchiveBusy {
			t.Errorf("an ask whose wait ran out mid-seal was answered %+v, want busy", reply)
		}
		close(provider.gate)
		<-done
		if _, named := sealed.row("t2"); named {
			t.Error("a seal past its asker's wait was named on the log")
		}
		if slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Error("a seal past its asker's wait deleted its box")
		}
		if r, ok := store.record(kept.Box); !ok || !r.waiting() {
			t.Fatalf("the box is no longer kept: %+v (%v)", r, ok)
		}
		ended, _ := logbook.row("t2")
		restoringTurn(t, rig, m, logbook, "t3", ended, nil, nil)
		if got := rig.get("t3").SandboxID; got != kept.Box {
			t.Errorf("the next turn on the node ran in %s, want the box the seal left, %s", got, kept.Box)
		}
	})
}

// A KEEPER WITHDRAWING ANSWERS ITS WAITING ASKS WITHDRAWN, their seals off the
// queue and their boxes kept: a draining node seals nothing nobody waits for.
//
// Mutation: answer the withdrawal busy, or leave its seal queued, and this
// goes red.
func TestAKeeperWithdrawingAnswersItsWaitingAsksWithdrawn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, _ := sealingNode(t, 32<<30)
		c := rig.coordinator
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		ctx, withdraw := context.WithCancel(t.Context())
		replied := asking(ctx, t, c, askOf(kept, nil))
		withdraw()
		if reply := <-replied; reply.Code != BoxArchiveWithdrawn {
			t.Errorf("an ask cut by the withdrawal was answered %+v, want withdrawn", reply)
		}
		if boxes, _ := c.sealing(); boxes[kept.Box] {
			t.Error("the withdrawn ask's seal stayed queued")
		}
	})
}

// AN ASK SEALS ONLY UNDER ITS LICENCE: the base turn's row names a session of
// the asked conversation and this node as its box's keeper, the box is kept
// here for the asked seat, and the asker holds the seat. Every other ask is
// refused, nothing queued; one for a box this node no longer keeps is answered
// from the log, sealed where an eviction named it and gone where nothing did.
//
// Mutation: drop any one check of the licence, and this goes red.
func TestAnAskSealsOnlyUnderItsLicence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ask  func(ArchiveAsk) ArchiveAsk
		row  func(*logRow)
		want BoxArchiveCode
		loss executorkeep.BoxLoss
	}{
		{name: "another conversation", want: BoxArchiveRefused, ask: func(a ArchiveAsk) ArchiveAsk {
			a.Request.ConversationKey = "chat:D2"
			return a
		}},
		{name: "another seat", want: BoxArchiveRefused, ask: func(a ArchiveAsk) ArchiveAsk {
			a.Request.Handle = "pm"
			return a
		}},
		{name: "an asker not holding the seat", want: BoxArchiveRefused, ask: func(a ArchiveAsk) ArchiveAsk {
			a.Holds = func(context.Context) error { return errors.New("node-c:1 holds it") }
			return a
		}},
		{name: "a row naming another keeper", want: BoxArchiveRefused, row: func(r *logRow) { r.KeptOn = "node-c" }},
		{name: "a row naming no session", want: BoxArchiveRefused, row: func(r *logRow) {
			r.Object = objstore.Object{}
		}},
		{name: "no box kept here", want: BoxArchiveUnsealed, loss: executorkeep.BoxGone,
			ask: func(a ArchiveAsk) ArchiveAsk {
				a.Request.BaseTurn = "t9"
				return a
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m, _ := sealingNode(t, 32<<30)
				c := rig.coordinator
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				if tc.row != nil {
					logbook.mu.Lock()
					row := logbook.rows["t2"]
					tc.row(&row)
					logbook.rows["t2"] = row
					logbook.mu.Unlock()
				}
				ask := askOf(kept, nil)
				if tc.ask != nil {
					ask = tc.ask(ask)
				}
				reply := c.SealAsked(t.Context(), ask)
				if reply.Code != tc.want || reply.Loss != tc.loss {
					t.Errorf("answered %+v, want %s %s", reply, tc.want, tc.loss)
				}
				if boxes, _ := c.sealing(); len(boxes) > 0 {
					t.Errorf("a seal was queued: %v", boxes)
				}
			})
		})
	}
	t.Run("sealed by an eviction first", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
			kept := askedBox(t, rig, m, logbook, "t2", "b1")
			evict(t, rig)
			row, named := sealed.row("t2")
			reply := rig.coordinator.SealAsked(t.Context(), askOf(kept, nil))
			if !named || reply.Code != BoxArchiveSealed || reply.Object != row.Object.Key.String() {
				t.Errorf("answered %+v, want sealed naming the evicted box's object %+v (%v)", reply, row.Object, named)
			}
		})
	})
}

// attachHook is a [PendingStore] that calls at once a launch attaches its box,
// before its row names it.
type attachHook struct {
	PendingStore
	at func()
}

func (s attachHook) AttachSandbox(ctx context.Context, turnID string, box BoxRef, fence Fence) error {
	s.at()
	return s.PendingStore.AttachSandbox(ctx, turnID, box, fence)
}

// A BOX THE ASKING TURN ITSELF TOOK AND NEVER RAN IN MOVES WITH IT: its launch
// was cut here after the take and is made again on another node, which asks for
// the box. It stays where the turn's row names it, or a launch of the turn is
// still readying it here, and where the row cannot be read nothing is sealed.
//
// Mutations: refuse any taken box, and the first asker starts fresh while the
// watch deletes the box; seal whatever the turn does here, and a box in use is.
func TestABoxTheAskingTurnTookAndNeverRanInIsSealedForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		taker  string
		row    func(box string) (PendingRun, bool, error)
		launch bool
		want   BoxArchiveCode
		loss   executorkeep.BoxLoss
	}{
		"its row elsewhere": {want: BoxArchiveSealed, row: func(string) (PendingRun, bool, error) {
			return PendingRun{TurnID: "next-t2", Status: StatusLaunching, LaunchNode: "node-b"}, true, nil
		}},
		"no row yet": {want: BoxArchiveSealed, row: func(string) (PendingRun, bool, error) {
			return PendingRun{}, false, nil
		}},
		"its row naming the box": {want: BoxArchiveUnsealed, loss: executorkeep.BoxTaken,
			row: func(box string) (PendingRun, bool, error) {
				return PendingRun{TurnID: "next-t2", Status: StatusRunning, SandboxID: box}, true, nil
			}},
		"its row unread": {want: BoxArchiveUnsealed, loss: executorkeep.BoxFailed,
			row: func(string) (PendingRun, bool, error) { return PendingRun{}, false, errRefusedCall }},
		"taken by another turn": {taker: "t9", want: BoxArchiveUnsealed, loss: executorkeep.BoxTaken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				c := rig.coordinator
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				ask := askOf(kept, nil)
				if lost, err := store.Take(t.Context(), kept.Box, "t2", cmp.Or(tc.taker, ask.Request.Turn)); err != nil ||
					lost != "" {
					t.Fatalf("Take = %q, %v", lost, err)
				}
				c.pending = &watchedStore{PendingStore: rig.pending, row: func(string) (PendingRun, bool, error) {
					return tc.row(kept.Box)
				}}
				reply := asking(t.Context(), t, c, ask)
				if tc.want == BoxArchiveSealed {
					sealNext(t, c, kept.Box)
				}
				got := <-reply
				if got.Code != tc.want || got.Loss != tc.loss {
					t.Errorf("answered %+v, want %s %s", got, tc.want, tc.loss)
				}
				if _, named := sealed.row("t2"); named != (tc.want == BoxArchiveSealed) {
					t.Errorf("the log names the box's archive: %v", named)
				}
				if gone := slices.Contains(provider.KilledIDs(), kept.Box); gone != (tc.want == BoxArchiveSealed) {
					t.Errorf("the box was deleted: %v", gone)
				}
			})
		})
	}
	t.Run("a launch of it readying the box here", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, _, _, _, m, _ := sealingNode(t, 32<<30)
			c := rig.coordinator
			kept := askedBox(t, rig, m, logbook, "t2", "b1")
			logbook.mu.Lock()
			base := logbook.rows["t2"].TurnRow
			logbook.mu.Unlock()
			ask := askOf(kept, nil)
			asked := false
			c.pending = attachHook{PendingStore: rig.pending, at: func() {
				asked = true
				if reply := c.SealAsked(t.Context(), ask); reply.Code != BoxArchiveUnsealed ||
					reply.Loss != executorkeep.BoxTaken {
					t.Errorf("an ask for a box its turn is readying here = %+v, want taken", reply)
				}
				if boxes, _ := c.sealing(); len(boxes) > 0 {
					t.Errorf("a seal was queued: %v", boxes)
				}
			}}
			launchBase(t, rig, m, logbook, ask.Request.Turn, base, nil)
			if !asked || rig.get(ask.Request.Turn).SandboxID != kept.Box {
				t.Fatalf("the launch did not take the kept box (asked %v)", asked)
			}
			if len(c.kept.taking) != 0 {
				t.Errorf("launches still counted under way: %v", c.kept.taking)
			}
		})
	})
}
