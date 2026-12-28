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
		c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), evicted, false)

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
		c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), evicted, false)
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
		if boxes := c.sealing(); boxes[second.Box] {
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
				return ErrAskerNotHolder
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
		if boxes := c.sealing(); boxes[left.Box] {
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
		if boxes := c.sealing(); boxes[kept.Box] {
			t.Error("the withdrawn ask's seal stayed queued")
		}
	})
}

// AN ASK SEALS ONLY UNDER ITS LICENCE: the base turn's row names a session of
// the asked conversation and this node as its box's keeper, the box is kept
// here for the asked seat, and the asker holds the seat. Every other ask is
// refused, nothing queued; one for a box this node no longer keeps is answered
// from the log, sealed where an eviction named it and gone where nothing did.
// WHERE A CHECK CANNOT BE READ the ask is neither: its asker is told to wait.
//
// Mutations, each red: drop any one check of the licence; read one that did not
// answer as a no.
func TestAnAskSealsOnlyUnderItsLicence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ask  func(ArchiveAsk) ArchiveAsk
		row  func(*logRow)
		want BoxArchiveCode
		loss executorkeep.BoxLoss
		// silent is the log's rows unread, and unread its sealed boxes.
		silent bool
		unread error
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
			a.Holds = func(context.Context) error { return ErrAskerNotHolder }
			return a
		}},
		{name: "the seat's lease unread", want: BoxArchiveLater, ask: func(a ArchiveAsk) ArchiveAsk {
			a.Holds = func(context.Context) error { return errors.New("no answer") }
			return a
		}},
		{name: "the turn's row unread", want: BoxArchiveLater, silent: true},
		{name: "no box kept here, the log silent", want: BoxArchiveLater, unread: errors.New("no answer"),
			ask: func(a ArchiveAsk) ArchiveAsk {
				a.Request.BaseTurn = "t9"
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
				rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
				c := rig.coordinator
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				sealed.set(func(l *sealedLog) { l.readErr = tc.unread })
				logbook.mu.Lock()
				logbook.unread = tc.silent
				logbook.mu.Unlock()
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
				if boxes := c.sealing(); len(boxes) > 0 {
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

// stillTaken asks c for box, which a turn has taken, and wants it left where it is.
func stillTaken(t *testing.T, c *Coordinator, ask ArchiveAsk, box string, provider *sealingProvider,
	sealed *sealedLog) {

	t.Helper()
	reply := asking(t.Context(), t, c, ask)
	if boxes := c.sealing(); len(boxes) > 0 {
		t.Fatalf("a seal was queued: %v", boxes)
	}
	if got := <-reply; got.Code != BoxArchiveUnsealed || got.Loss != executorkeep.BoxTaken {
		t.Errorf("answered %+v, want %s %s", got, BoxArchiveUnsealed, executorkeep.BoxTaken)
	}
	if _, named := sealed.row(ask.Request.BaseTurn); named {
		t.Error("the log names the box's archive")
	}
	if slices.Contains(provider.KilledIDs(), box) {
		t.Error("the box was deleted")
	}
}

// A BOX A TURN RUNS IN IS SEALED FOR NOBODY, the turn that took it included:
// the ask is answered taken, nothing is named, and the box is left alone.
//
// Mutation: seal the box for the turn that took it.
func TestATakenBoxIsSealedForNobody(t *testing.T) {
	t.Parallel()
	for name, taker := range map[string]string{"another turn took it": "t9", "the asking turn took it": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				ask := askOf(kept, nil)
				if lost, err := store.Take(t.Context(), KeptBox{Box: kept.Box, Turn: "t2"}, cmp.Or(taker, ask.Request.Turn), ""); err != nil ||
					lost != "" {
					t.Fatalf("Take = %q, %v", lost, err)
				}
				taken, _ := store.record(kept.Box)
				if err := store.Change(t.Context(), taken, func(r *KeptBox) { r.Cut = 0 }); err != nil { // its job started
					t.Fatal(err)
				}
				stillTaken(t, rig.coordinator, ask, kept.Box, provider, sealed)
			})
		})
	}
}

// A TURN THAT GOES ON ELSEWHERE does not get back the box it took before: its
// seat moved to another node, whose launch of the turn asks the first for it.
//
// Mutation: seal the box for the turn that took it, once its row names another.
func TestATurnThatWentOnElsewhereLeavesTheBoxItTook(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
		_, _, elsewhere, _, _, there, _ := sealingNode(t, 32<<30)
		elsewhere.next = 100 // ids of its own, as two nodes' boxes have
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		logbook.mu.Lock()
		base := logbook.rows["t2"].TurnRow
		logbook.mu.Unlock()
		ask := askOf(kept, nil)
		launchBase(t, rig, m, logbook, ask.Request.Turn, base, nil)
		if ran := rig.get(ask.Request.Turn); ran.SandboxID != kept.Box {
			t.Fatalf("the premise: the turn runs in %q, not in the kept box %q", ran.SandboxID, kept.Box)
		}
		rig.suspend(ask.Request.Turn)

		first, opts := rig.coordinator, rig.opts
		lease := Fence{Owner: "node-b:2", Epoch: rigLease.Epoch + 1}
		opts.Lease = leased(lease)
		next, err := NewCoordinator(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(next.Stop)
		next.SetManager(there)
		next.node, next.keep, next.sessions, next.restore = "node-b", first.keep, first.sessions, first.restore
		next.beginBudget, next.endWait, next.endPoll = first.beginBudget, first.endWait, first.endPoll
		next.kept.heads, next.kept.meter, next.kept.archives = first.kept.heads, first.kept.meter, first.kept.archives
		if err := next.RecoverSeat(t.Context(), "swe", lease.Owner, lease.Epoch, rigInbox, nil); err != nil {
			t.Fatalf("RecoverSeat: %v", err)
		}
		if _, err := next.Launch(t.Context(), there, launchReq(ask.Request.Turn)); err != nil {
			t.Fatalf("the turn's launch on the other node: %v", err)
		}
		if now := rig.get(ask.Request.Turn); now.SandboxID == kept.Box || now.LaunchNode != "node-b" {
			t.Fatalf("the premise: the turn runs in %q on %q, want another box on node-b", now.SandboxID, now.LaunchNode)
		}
		stillTaken(t, first, ask, kept.Box, provider, sealed)
	})
}
