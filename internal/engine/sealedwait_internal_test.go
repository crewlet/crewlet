package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// sealedTries is the turns of a [newSealedWaitRig]: when each began, since the rig was made,
// and what it was on.
type sealedTries struct {
	mu    sync.Mutex
	tried []sealedTry
}

type sealedTry struct {
	at    time.Duration
	wakes []string
}

func (s *sealedTries) all() []sealedTry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tried)
}

// newSealedWaitRig is an engine whose seat has room, and whose turns end as ends says of the
// one asked and how many ran before it, wired as the engine wires a seat's dispatcher.
//
//fixedwait:bubble
func newSealedWaitRig(t *testing.T, ends func(req Request, before int) error) (*roomRig, *sealedTries) {
	t.Helper()
	return newSealedWaitRigOn(t, func(*routerRig, *sandbox.CoordinatorOptions) {}, ends)
}

// newSealedWaitRigOn is [newSealedWaitRig] whose coordinator set has set further.
//
//fixedwait:bubble
func newSealedWaitRigOn(t *testing.T, set func(*routerRig, *sandbox.CoordinatorOptions),
	ends func(req Request, before int) error) (*roomRig, *sealedTries) {

	t.Helper()
	tries, began := &sealedTries{}, time.Now()
	r := newRoomRigOn(t, 3, set, func(r *routerRig, d *Dispatcher) {
		d.SealedWaits, d.SealedBehind, d.SealedOver = r.e.waitForSealed, r.e.behindSealed, r.e.sealedOver
		d.Turn = func(_ context.Context, req Request) (turn.Result, error) {
			tries.mu.Lock()
			before := len(tries.tried)
			tries.tried = append(tries.tried, sealedTry{at: time.Since(began), wakes: wakeIDsOf(req.Events)})
			tries.mu.Unlock()
			if err := ends(req, before); err != nil {
				return turn.Result{}, err
			}
			return turn.Result{Decision: phase.Done}, nil
		}
	})
	t.Cleanup(r.e.stopSealedWaits)
	runLeaves(t, r.routerRig, r.coordinator)
	return r, tries
}

// errSealedAway is a launch that could not restore its conversation's box yet.
var errSealedAway = fmt.Errorf("launch: %w", sandbox.ErrSealedWaits)

// A MESSAGE WHOSE CONVERSATION'S BOX CANNOT BE RESTORED YET WAITS ON ITS AGENT'S INBOX for as
// long as that lasts, far past the deliveries a failed one has: tried again after thirty
// seconds, then twice as long each time, at most five minutes. Its writer is told why, once;
// it is counted waiting once; the seat's other conversations go on; and it runs once the box
// can be restored, after which nothing waits. Whoever runs the company is told past ten
// minutes, by an alarm naming the seat, how long and what failed, until it runs.
//
// Mutations, each red: send it back as any failed turn; hold the seat's inbox; tell or count
// it at each try; keep the wait at its first, or let it double without bound; forget to hand
// it back.
func TestAMessageWaitsForItsConversationsBoxAsLongAsAnOutageLasts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const outage = 12 * time.Hour
		var over bool
		var mu sync.Mutex
		r, tries := newSealedWaitRig(t, func(req Request, _ int) error {
			mu.Lock()
			defer mu.Unlock()
			if over || req.ConversationKey != "chat:C2" {
				return nil
			}
			return errSealedAway
		})
		ev := r.post(t, "lead", "chat:C2", "carry on with the build", 8)
		synctest.Wait()
		if told := toldOf(r.routerRig, ev); told != asideSealedLine {
			t.Errorf("the writer was told %q, want %q", told, asideSealedLine)
		}
		other := r.post(t, "lead", "chat:C3", "what is the build status", 9)
		synctest.Wait()
		if ran := tries.all(); len(ran) != 2 || !slices.Equal(ran[1].wakes, []string{other.ID.String()}) {
			t.Fatalf("beside a message that waits for its box turns ran on %v, want one on the other conversation", ran)
		}

		held := func() (r2 statelog.Reading) {
			r.e.sealedBoxesHeld(time.Now(), &r2)
			return r2
		}
		time.Sleep(statelog.SealedBoxAlarm)
		if raisedOn(held(), statelog.KindSealedBoxWaits) {
			t.Error("the alarm was raised within its grace")
		}
		time.Sleep(time.Second)
		if got := held(); !raisedOn(got, statelog.KindSealedBoxWaits) || got.SealedBoxWaits != 1 ||
			got.SealedBoxSeat != "swe" || got.SealedBoxFor != statelog.SealedBoxAlarm+time.Second ||
			got.SealedBoxWhy != errSealedAway.Error() {
			t.Errorf("past its grace the alarm reads %+v, want swe's conversation and why it waits", got)
		}
		time.Sleep(outage)
		synctest.Wait()
		ran := tries.all()
		ran = slices.Delete(ran, 1, 2)
		wait := 30 * time.Second
		for i := 1; i < len(ran); i++ {
			if got := ran[i].at - ran[i-1].at; got != wait {
				t.Fatalf("try %d came %v after the one before it, want %v", i+1, got, wait)
			}
			wait = min(2*wait, 5*time.Minute)
		}
		if len(ran) < 140 {
			t.Errorf("the message was tried %d times in %v, want it tried to the end", len(ran), outage)
		}
		if counted := r.routed(routeWaited, ruleSealed); counted != 1 {
			t.Errorf("the message was counted waiting %d times, want once", counted)
		}

		mu.Lock()
		over = true
		mu.Unlock()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		done := len(tries.all())
		if done != len(ran)+2 {
			t.Errorf("with the box back %d turns ran, want one more than the %d before", done-1, len(ran))
		}
		if got := held(); got.SealedBoxWaits != 0 {
			t.Errorf("with the box back the alarm reads %+v, want nothing waiting", got)
		}
		r.e.sealedWaits.mu.Lock()
		left := len(r.e.sealedWaits.waits)
		r.e.sealedWaits.mu.Unlock()
		time.Sleep(time.Hour)
		synctest.Wait()
		if again := len(tries.all()); left != 0 || again != done {
			t.Errorf("with the message worked %d waits stayed, and %d turns more ran; want neither", left, again-done)
		}
	})
}

// silentArchives is the sealed box of one turn, of which what silent names does not answer.
type silentArchives struct {
	sandbox.BoxArchives
	silent *atomic.Value // "", "sealing", "log", "store" or "hangs", a store that says nothing at all
}

var errSilent = errors.New("no answer")

func (a silentArchives) fails(what string) error {
	if a.silent.Load() == what {
		return errSilent
	}
	return nil
}

func (a silentArchives) Sealing(context.Context) (int64, string, error) {
	return 1, "", a.fails("sealing")
}

func (a silentArchives) Read(_ context.Context, handle, turn string) (executorkeep.BoxArchiveRow, error) {
	return executorkeep.BoxArchiveRow{Handle: handle, Turn: turn, BoxSince: time.Now()}, a.fails("log")
}

func (a silentArchives) Open(ctx context.Context, _ executorkeep.BoxArchiveRow) (io.ReadCloser, error) {
	if a.silent.Load() == "hangs" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := a.fails("store"); err != nil {
		return nil, fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveUnanswered, err)
	}
	return io.NopCloser(strings.NewReader("sealed")), nil
}

// AN OUTAGE COSTS A WAITING CONVERSATION ONE TURN, however long it lasts: each wait ends in a
// look at the box, and only once it can be reached does a turn try it, at most five minutes
// after the outage, on the older message and one that came meanwhile together. The alarm
// says what the last look failed for.
//
// Mutations, each red: hand the messages back at each wait's end; look without doubling the
// wait; let a newer message through while a look is due; keep the first failure's words.
func TestAnOutageCostsAWaitingConversationOneTurn(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"sealing", "log", "store"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const outage = 3 * time.Hour
				var silent atomic.Value
				silent.Store(what)
				r, tries := newSealedWaitRigOn(t, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
					opts.BoxArchives = silentArchives{silent: &silent}
				}, func(Request, int) error {
					if silent.Load() == "" {
						return nil
					}
					return &sandbox.SealedWaitError{Turn: "t1", Err: errSealedAway}
				})
				older := r.post(t, "lead", "chat:C2", "carry on with the build", 8)
				time.Sleep(outage / 2)
				synctest.Wait()
				newer := r.post(t, "lead", "chat:C2", "on main, I mean", 9)
				time.Sleep(outage / 2)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 1 {
					t.Fatalf("%d turns ran in an outage of %v, want one", len(ran), outage)
				}
				var got statelog.Reading
				r.e.sealedBoxesHeld(time.Now(), &got)
				if got.SealedBoxFor != outage || !strings.Contains(got.SealedBoxWhy, errSilent.Error()) {
					t.Errorf("the alarm reads %+v, want a wait of %v and what the last look failed for", got, outage)
				}
				silent.Store("")
				time.Sleep(sealedWaitMost)
				synctest.Wait()
				ran := tries.all()
				if both := []string{older.ID.String(), newer.ID.String()}; len(ran) != 2 || !slices.Equal(ran[1].wakes, both) {
					t.Errorf("turns ran on %v once the outage was over, want one more, on %v", ran, both)
				}
			})
		})
	}
}

// slowKeeper is node-a's coordinator, which can seal the box it is asked for once ready.
type slowKeeper struct {
	ready func() bool
	asked *atomic.Pointer[sandbox.BoxArchiveRequest]
}

func (k slowKeeper) SealAsked(_ context.Context, ask sandbox.ArchiveAsk) sandbox.BoxArchiveReply {
	k.asked.Store(&ask.Request)
	if !k.ready() {
		return sandbox.BoxArchiveReply{Request: ask.Request.ID, Code: sandbox.BoxArchiveLater, Detail: "the log is silent"}
	}
	return sandbox.BoxArchiveReply{Request: ask.Request.ID, Code: sandbox.BoxArchiveSealed, Object: "obj-1"}
}

// asNodeB has r's engine ask as node-b, beside node-a's presence, which keeper serves the
// archive's asks of, and, where starting is set, node-a's entry as one that starts for so long.
func asNodeB(t *testing.T, r *routerRig, keeper askedSealer, starting time.Duration) {
	t.Helper()
	asker := archiveAsker(t, r.q, "")
	lease, _, err := asker.backends.Coord.TryAcquire(t.Context(), coord.NodeResource("node-a"),
		coord.AcquireOptions{Owner: "node-a:2", TTL: 24 * time.Hour})
	if err != nil || lease == nil {
		t.Fatalf("claim node-a's presence: %v, %v", lease, err)
	}
	r.e.id, r.e.incarnation, r.e.archiveAsks = asker.id, asker.incarnation, asker.archiveAsks
	r.e.backends.Coord = asker.backends.Coord
	if keeper != nil {
		keeps(t, r.q, "node-a:2", keeper)
	}
	if starting > 0 {
		away := isAway("node-a", coord.AwayStarting)
		away.Until = clockHere().DeadlineIn(starting)
		writesAway(t.Context(), t, r.e.backends.Fleet, away)
	}
}

// A BOX KEPT ON ANOTHER NODE COSTS ITS CONVERSATION ONE TURN AS WELL, however long that node
// starts, or cannot seal: each look asks for the box as a launch would, in the name of the
// turn that ended, and only once it is sealed does a turn try it. The alarm names the node.
//
// Mutations, each red: hand the messages back where the log names no box; ask only where the
// node is; ask for the box in nobody's name.
func TestABoxOnAnotherNodeCostsAWaitingConversationOneTurn(t *testing.T) {
	t.Parallel()
	const outage = 3 * time.Hour
	for name, starting := range map[string]time.Duration{"it starts": outage, "it cannot seal": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var silent atomic.Value
				silent.Store("")
				var asked atomic.Pointer[sandbox.BoxArchiveRequest]
				began := time.Now()
				over := func() bool { return time.Since(began) >= outage }
				r, tries := newSealedWaitRigOn(t, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
					opts.BoxArchives = unsealedYet{silentArchives{silent: &silent}}
					asNodeB(t, r, slowKeeper{ready: over, asked: &asked}, starting)
				}, func(Request, int) error {
					if over() {
						return nil
					}
					return &sandbox.SealedWaitError{Turn: "t1", KeptOn: "node-a", By: "t2", Ended: time.Now(), Err: errSealedAway}
				})
				r.post(t, "lead", "chat:C2", "carry on with the build", 8)
				time.Sleep(outage - time.Second)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 1 {
					t.Fatalf("%d turns ran in an outage of %v, want one", len(ran), outage)
				}
				var got statelog.Reading
				r.e.sealedBoxesHeld(time.Now(), &got)
				if !strings.Contains(got.SealedBoxWhy, "node-a") {
					t.Errorf("the alarm says %q, want the node that keeps the box named", got.SealedBoxWhy)
				}
				time.Sleep(time.Second + sealedWaitMost)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 2 {
					t.Errorf("%d turns ran once the box could be sealed, want one more", len(ran)-1)
				}
				if req := asked.Load(); req == nil || req.Handle != "swe" || req.BaseTurn != "t1" || req.Turn != "t2" ||
					req.ConversationKey != "chat:C2" {
					t.Errorf("the keeper was asked %+v, want t1's box, for t2 of the waiting conversation", req)
				}
			})
		})
	}
}

// NO SILENCE HOLDS A MESSAGE FOR GOOD: once the turn that left its box ended as long ago as a
// box is continued in, the message runs, whatever still does not answer for the box: whether
// boxes are sealed, the log, or the node keeping it. Where that end is not known the wait
// lasts as long from its first try.
//
// Mutations, each red: ask any of them before the box's age; wait on an end not known.
func TestAWaitEndsAtTheAgeOfItsBoxWhateverIsSilent(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"sealing", "log", "keeper", "log, its end not known"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var silent atomic.Value
				silent.Store(what)
				left := 2 * time.Hour
				ended := time.Now().Add(left - sandbox.KeptBoxMaxAge)
				if what == "log, its end not known" {
					silent.Store("log")
					left, ended = sandbox.KeptBoxMaxAge, time.Time{}
				}
				r, tries := newSealedWaitRigOn(t, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
					opts.BoxArchives = silentArchives{silent: &silent}
					if what == "keeper" {
						opts.BoxArchives = unsealedYet{silentArchives{silent: &silent}}
						asNodeB(t, r, nil, 0)
					}
				}, func(_ Request, before int) error {
					if before > 0 {
						return nil
					}
					return &sandbox.SealedWaitError{Turn: "t1", KeptOn: "node-a", By: "t2", Ended: ended, Err: errSealedAway}
				})
				r.post(t, "lead", "chat:C2", "carry on with the build", 8)
				time.Sleep(left - time.Second)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 1 {
					t.Fatalf("%d turns ran before the box's age, want one", len(ran))
				}
				time.Sleep(time.Second + sealedWaitMost)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 2 {
					t.Errorf("%d turns ran past the box's age, want one more", len(ran)-1)
				}
			})
		})
	}
}

// A LOOK AT A BOX HOLDS NOTHING UP: while a store that says nothing keeps one waiting, the
// seat's other conversations run at once, and an engine that stops does not wait for it. A
// newer message of the waiting conversation joins the wait meanwhile, and tries nothing.
//
// Mutations, each red: look on the goroutine that dispatches the seat's mail; look on a
// context the stop does not end; take the wait for over while the look is under way.
func TestALookAtABoxHoldsNothingUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var silent atomic.Value
		silent.Store("hangs")
		r, tries := newSealedWaitRigOn(t, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
			opts.BoxArchives = silentArchives{silent: &silent}
		}, func(req Request, _ int) error {
			if req.ConversationKey != "chat:C2" {
				return nil
			}
			return &sandbox.SealedWaitError{Turn: "t1", Err: errSealedAway}
		})
		r.post(t, "lead", "chat:C2", "carry on with the build", 8)
		time.Sleep(sealedWaitFirst + time.Second)
		synctest.Wait()
		other := r.post(t, "lead", "chat:C3", "what is the build status", 9)
		synctest.Wait()
		if ran := tries.all(); len(ran) != 2 || !slices.Equal(ran[1].wakes, []string{other.ID.String()}) {
			t.Errorf("while the box is looked at turns ran on %v, want one more, on the other conversation", ran)
		}
		r.post(t, "lead", "chat:C2", "and run the linter", 10)
		synctest.Wait()
		if ran := tries.all(); len(ran) != 2 {
			t.Errorf("a newer message of the waiting conversation ran during the look: %v", ran)
		}
		stopping := time.Now()
		r.e.stopSealedWaits()
		r.coordinator.Stop()
		if took := time.Since(stopping); took != 0 {
			t.Errorf("the stop waited %v for the look, want it over at once", took)
		}
	})
}

// A WAIT ENDS WITH ITS SEAT'S STAY ON THIS NODE: a seat that moved, or left the company, took
// its messages along, so its box is asked after no more and the alarm falls. A seat this node
// takes again waits anew, from its message's redelivery.
//
// Mutation: look at the box, or hand its messages back, whoever holds the seat, and the wait
// goes on for ever.
func TestAWaitEndsWhereItsSeatIsNoLongerHeld(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var silent atomic.Value
		silent.Store("log")
		var gone atomic.Bool
		var refuses atomic.Int32
		refuses.Store(1 << 20)
		r, tries := newSealedWaitRigOn(t, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
			opts.BoxArchives = silentArchives{silent: &silent}
			opts.Hold = refusingReadmits{SeatHold: opts.Hold, refuses: &refuses}
			opts.Lease = func(string) (sandbox.Fence, bool) { return sandbox.Fence{}, !gone.Load() }
		}, func(Request, int) error { return &sandbox.SealedWaitError{Turn: "t1", Err: errSealedAway} })
		r.post(t, "lead", "chat:C2", "carry on with the build", 8)
		time.Sleep(time.Hour)
		synctest.Wait()
		var got statelog.Reading
		r.e.sealedBoxesHeld(time.Now(), &got)
		if got.SealedBoxWaits != 1 {
			t.Fatalf("the premise: %d conversations wait, want one", got.SealedBoxWaits)
		}
		gone.Store(true)
		time.Sleep(sealedWaitMost)
		synctest.Wait()
		got = statelog.Reading{}
		r.e.sealedBoxesHeld(time.Now(), &got)
		if ran := tries.all(); got.SealedBoxWaits != 0 || len(ran) != 1 {
			t.Errorf("with the seat gone %d conversations wait and %d turns ran, want none and the first", got.SealedBoxWaits, len(ran))
		}
		gone.Store(false)
		// What the queue does with mail set aside as its seat is attached again.
		if n, err := r.q.Readmit(t.Context(), r.subject, r.group, sandbox.SealedKey("chat:C2")); err != nil || n != 1 {
			t.Fatalf("the premise: %d messages were delivered again (%v), want one", n, err)
		}
		synctest.Wait()
		r.e.sealedBoxesHeld(time.Now(), &got)
		if ran := tries.all(); got.SealedBoxWaits != 1 || len(ran) != 2 {
			t.Errorf("with the seat back %d conversations wait and %d turns ran, want one waiting after a second", got.SealedBoxWaits, len(ran))
		}
	})
}

// A NEWER MESSAGE OF THE CONVERSATION WAITS WITH THE OLDER ONE: told as it was, it starts no
// turn of its own while the box is out of reach, so none that would pass it by, and both run
// as one turn, in their order, once the box can be restored. Another turn of the conversation
// that gets further, such as an answer's, has both run at once.
//
// Mutations, each red: start a turn on the newer message at once; tell only the first; leave
// both to their alarm where another turn got further.
func TestANewerMessageWaitsWithTheOlderOneForTheConversationsBox(t *testing.T) {
	t.Parallel()
	for name, further := range map[string]bool{"the outage ends": false, "another turn gets further": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var over bool
				var mu sync.Mutex
				r, tries := newSealedWaitRig(t, func(Request, int) error {
					mu.Lock()
					defer mu.Unlock()
					if over {
						return nil
					}
					return errSealedAway
				})
				older := r.post(t, "lead", "chat:C2", "carry on with the build", 8)
				synctest.Wait()
				time.Sleep(10 * time.Second)
				newer := r.post(t, "lead", "chat:C2", "on main, I mean", 9)
				synctest.Wait()
				if ran := tries.all(); len(ran) != 1 {
					t.Fatalf("turns ran on %v, want one, on the older message alone", ran)
				}
				if told := toldOf(r.routerRig, newer); told != asideSealedLine {
					t.Errorf("the newer message's writer was told %q, want %q", told, asideSealedLine)
				}
				both := []string{older.ID.String(), newer.ID.String()}
				want := sealedWaitFirst + 2*sealedWaitFirst // tried once more, then not till here
				if further {
					want = 10 * time.Second
				} else {
					time.Sleep(sealedWaitFirst)
					synctest.Wait()
				}
				mu.Lock()
				over = true
				mu.Unlock()
				if further {
					r.e.sealedOver("swe", "chat:C2")
				} else {
					time.Sleep(2 * sealedWaitFirst)
				}
				synctest.Wait()
				ran := tries.all()
				last := ran[len(ran)-1]
				if !slices.Equal(last.wakes, both) || last.at-ran[0].at != want {
					t.Errorf("turns ran on %v; want the last on %v, %v after the first", ran, both, want)
				}
				if counted := r.routed(routeWaited, ruleSealed); counted != 2 {
					t.Errorf("the messages were counted waiting %d times, want each once", counted)
				}
			})
		})
	}
}

// AN INBOX THAT KEEPS NO MORE ASIDE IS HELD FOR A MESSAGE THAT WAITS FOR ITS BOX, though the
// seat has no run whose leaving would lift the hold: the one past the bound spends no
// delivery at each renewal of the seat's lease, and all of them run once the outage is over.
//
// Mutation: hold the inbox only for a run or for room, and the message past the bound is
// deferred again at each renewal until its deliveries are spent, so this goes red.
func TestAnInboxFullOfMessagesWaitingForTheirBoxesIsHeld(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var over atomic.Bool
		r, tries := newSealedWaitRig(t, func(Request, int) error {
			if over.Load() {
				return nil
			}
			return errSealedAway
		})
		posted := make([]*events.Event, 0, queue.MaxAside+1)
		for i := range queue.MaxAside + 1 {
			posted = append(posted, r.post(t, "lead", fmt.Sprintf("chat:D%d", i), "carry on", uint64(8+i)))
			synctest.Wait()
		}
		// renewed is what a seat's host does as it renews its lease: a deferral stopped the inbox.
		renewed := func() {
			if _, err := r.q.Unquiesce(t.Context(), r.subject, r.group); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		for range 29 { // more than a message has deliveries, before the first wait is over
			time.Sleep(time.Second)
			renewed()
		}
		first := len(tries.all())
		if first != len(posted) {
			t.Fatalf("%d messages were tried %d times before any wait was over, want each once", len(posted), first)
		}
		over.Store(true)
		for range 10 {
			time.Sleep(sealedWaitFirst)
			renewed()
		}
		var ran []string
		for _, try := range tries.all()[first:] {
			ran = append(ran, try.wakes...)
		}
		for i, ev := range posted {
			if !slices.Contains(ran, ev.ID.String()) {
				t.Errorf("message %d never ran", i)
			}
		}
	})
}

// refusingReadmits is a seat's hold whose next refuses hand-backs of a sealed wait fail.
type refusingReadmits struct {
	sandbox.SeatHold
	refuses *atomic.Int32
}

func (h refusingReadmits) Readmit(ctx context.Context, handle, key, turn string, except ...uuid.UUID) (int, error) {
	if strings.HasPrefix(key, sandbox.SealedKey("")) && h.refuses.Add(-1) >= 0 {
		return 0, errors.New("the broker did not answer")
	}
	return h.SeatHold.Readmit(ctx, handle, key, turn, except...)
}

// A WAIT WHOSE MESSAGES COULD NOT BE HANDED BACK IS TRIED AGAIN, after as long, and an engine
// that stops arms none: its messages go back as failed ones do, to whichever node holds the
// seat next.
//
// Mutations, each red: forget a wait whose hand-back failed; arm one while stopping.
func TestAWaitThatCannotBeHandedBackIsTriedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var refuses atomic.Int32
		refuses.Store(3)
		r, tries := newSealedWaitRigOn(t, func(_ *routerRig, opts *sandbox.CoordinatorOptions) {
			opts.Hold = refusingReadmits{SeatHold: opts.Hold, refuses: &refuses}
		}, func(_ Request, before int) error {
			if before == 0 {
				return errSealedAway
			}
			return nil
		})
		r.post(t, "lead", "chat:C2", "carry on with the build", 8)
		time.Sleep(time.Hour)
		synctest.Wait()
		if ran := tries.all(); len(ran) != 2 || ran[1].at-ran[0].at != 4*sealedWaitFirst {
			t.Errorf("turns ran on %v; want a second %v after the first, three hand-backs refused", ran, 4*sealedWaitFirst)
		}
		r.e.stopSealedWaits()
		if at := r.e.waitForSealed("swe", "chat:C2", nil, errSealedAway); at.Key != "" {
			t.Errorf("a stopping engine set a message aside under %q", at.Key)
		}
	})
}

// A CONVERSATION WHOSE BOX ITS NODE HAS YET TO KEEP WAITS AS ONE WHOSE BOX CANNOT BE HAD BACK, and the
// alarm counts both: whichever waits longest names its agent, for how long, and what for.
//
// Mutation: leave the hosts' waits out, or name them, or the others, whoever waits longer.
func TestTheAlarmCountsTheBoxesTheirNodesHaveYetToKeep(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	hosts := func(ago time.Duration) sandbox.HostWaits {
		return sandbox.HostWaits{Boxes: 2, Seat: "ops", Why: "node node-a is starting again", Since: now.Add(-ago)}
	}
	restore := map[sealedWaitKey]*sealedWait{{"swe", "chat:C2"}: {since: now.Add(-20 * time.Minute), why: "no answer"}}
	for name, tc := range map[string]struct {
		hosts sandbox.HostWaits
		waits map[sealedWaitKey]*sealedWait
		want  statelog.Reading
	}{
		"none waits": {},
		"hosts alone": {hosts: hosts(15 * time.Minute), want: statelog.Reading{SealedBoxWaits: 2, SealedBoxSeat: "ops",
			SealedBoxFor: 15 * time.Minute, SealedBoxWhy: "node node-a is starting again"}},
		"a host for longest": {hosts: hosts(30 * time.Minute), waits: restore, want: statelog.Reading{SealedBoxWaits: 3,
			SealedBoxSeat: "ops", SealedBoxFor: 30 * time.Minute, SealedBoxWhy: "node node-a is starting again"}},
		"a restore for longest": {hosts: hosts(15 * time.Minute), waits: restore, want: statelog.Reading{SealedBoxWaits: 3,
			SealedBoxSeat: "swe", SealedBoxFor: 20 * time.Minute, SealedBoxWhy: "no answer"}},
	} {
		var got statelog.Reading
		(&sealedWaits{waits: tc.waits}).reading(tc.hosts, now, &got)
		if got.SealedBoxWaits != tc.want.SealedBoxWaits || got.SealedBoxSeat != tc.want.SealedBoxSeat ||
			got.SealedBoxFor != tc.want.SealedBoxFor || got.SealedBoxWhy != tc.want.SealedBoxWhy {
			t.Errorf("%s: %d wait, %s's for %v (%q), want %d, %s's for %v (%q)", name, got.SealedBoxWaits,
				got.SealedBoxSeat, got.SealedBoxFor, got.SealedBoxWhy, tc.want.SealedBoxWaits, tc.want.SealedBoxSeat,
				tc.want.SealedBoxFor, tc.want.SealedBoxWhy)
		}
	}
}
