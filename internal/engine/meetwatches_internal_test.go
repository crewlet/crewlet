package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// The two watches beneath a held wait in a meet, of its run's notes and of the meet's
// record, which end and are begun again while it holds ([Engine.holdInMeet]).

// droppingMeets is a store of meets whose watches of a record break as a case says.
type droppingMeets struct {
	coord.Meets
	*watchBreaks
}

func (s droppingMeets) WatchMeet(ctx context.Context, id uuid.UUID) (<-chan coord.MeetUpdate, error) {
	return breakingWatch(ctx, s.watchBreaks, func(ctx context.Context) (<-chan coord.MeetUpdate, error) {
		return s.Meets.WatchMeet(ctx, id)
	})
}

// holdsOver is an engine whose held waits read their runs from steers and their meets from
// meets.
func holdsOver(steers *runSteers, meets coord.Meets) *Engine {
	return &Engine{runSteers: steers, meets: meet.NewStore(meets)}
}

// brokenHoldRig is [holdRig] whose watches break: those of the run's notes as notes says,
// and those of a meet's record as records says.
func brokenHoldRig(t *testing.T, notes, records *watchBreaks) (*Engine, *runSteers, string) {
	t.Helper()
	fleet := coordmem.NewFleet()
	store := droppingWatch{sandbox.NewCoordStore(fleet, unmeasuredFleet), notes}
	steers, _ := steersOver(t, steerRing, store)
	job := workingRun(t, store, steers, "run-1")
	return holdsOver(steers, droppingMeets{fleet, records}), steers, job
}

// joinedMeet is an open meet of e's that swe is in through run-1.
func joinedMeet(t *testing.T, e *Engine) uuid.UUID {
	t.Helper()
	return (&meetRig{e: e}).openMeet(t, "lead-turn", map[string]string{"swe": "run-1"}).ID
}

// oneWatch fails the case unless b was asked for one watch so far, which has ended: the
// wait under test is in the pause before the next.
func oneWatch(t *testing.T, b *watchBreaks) {
	t.Helper()
	if n := len(b.times()); n != 1 {
		t.Fatalf("%d watches were begun as the case begins, want the one that ended", n)
	}
}

// firstPause is the longest a watch that ended is not begun again: a tenth of a second and
// its spread.
const firstPause = 120 * time.Millisecond

// What comes to a wait of job, of swe's run-1, in meet id.

// handsMessage hands it the meet's message mw-1.
func handsMessage(t *testing.T, e *Engine, _ string, id uuid.UUID) {
	t.Helper()
	runs, err := e.runSteers.store.ListActiveForSeat(t.Context(), "swe")
	if err != nil {
		t.Fatal(err)
	}
	if _, heard, err := e.heardInMeet(t.Context(), "swe", runs, inMeet(id), meetMessage("mw-1", "ready")); !heard ||
		err != nil {
		t.Fatalf("the held wait heard %v, %v", heard, err)
	}
}

// filesMail files its job other mail.
func filesMail(t *testing.T, e *Engine, job string, _ uuid.UUID) {
	t.Helper()
	if err := e.runSteers.fileWake(t.Context(), "run-1", job, wakeAbout("w-1", "also the docs")); err != nil {
		t.Fatal(err)
	}
}

// sweLeaves takes its seat out of the meet, on the record alone.
func sweLeaves(t *testing.T, e *Engine, _ string, id uuid.UUID) {
	t.Helper()
	if _, err := e.meets.Update(t.Context(), id, func(cur meet.Meet) (meet.Meet, error) {
		next, _, err := cur.Leave("swe", meet.ReasonPaused, time.Now().UTC())
		return next, err
	}); err != nil {
		t.Fatalf("swe leaves: %v", err)
	}
}

// joinGoes puts the record back to before its seat joined ([unjoined]).
func joinGoes(t *testing.T, e *Engine, _ string, id uuid.UUID) {
	t.Helper()
	if _, err := e.meets.Update(t.Context(), id, unjoined); err != nil {
		t.Fatalf("putting the record back: %v", err)
	}
}

// unjoined is cur with swe only called: what a record put back from an older copy holds of a
// seat that joined since.
func unjoined(cur meet.Meet) (meet.Meet, error) {
	cur.Participants = slices.Clone(cur.Participants)
	i := slices.IndexFunc(cur.Participants, func(p meet.Participant) bool { return p.Key() == "swe" })
	cur.Participants[i] = meet.Participant{Seat: "swe", State: meet.StateCalled}
	return cur, nil
}

// leadCloses closes the meet, on the record alone.
func leadCloses(t *testing.T, e *Engine, _ string, id uuid.UUID) {
	t.Helper()
	(&meetRig{e: e}).closeRecord(t, id, "lead")
}

// A HELD WAIT OUTLIVES THE WATCH OF ITS RUN'S NOTES. A watch ends when its broker goes away
// or its store is put back from an older copy, which says nothing of the run: the agent
// that waits is told of no fault, and hears what comes as if the watch had lasted. The
// meet's next message reaches it in the pause, other mail for its job once it watches again,
// and with neither it holds to its bound.
//
// Mutation: end the wait with its watch, or watch the notes once, and a case goes red.
func TestAHeldWaitOutlivesTheWatchOfItsRunsNotes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		comes  func(t *testing.T, e *Engine, job string, id uuid.UUID)
		ended  meetHold
		within time.Duration
	}{
		"the meet's message": {handsMessage, meetHeard, 0},
		"other mail":         {filesMail, meetOtherMail, firstPause},
		"nothing":            {func(*testing.T, *Engine, string, uuid.UUID) {}, meetNothingYet, waitBound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				notes := &watchBreaks{drops: 1}
				e, _, job := brokenHoldRig(t, notes, &watchBreaks{})
				id, began := uuid.New(), time.Now()
				end := hold(t.Context(), e, job, id, waitBound)
				synctest.Wait()
				oneWatch(t, notes)
				tc.comes(t, e, job, id)
				got := <-end
				if took := time.Since(began); got.err != nil || got.ended != tc.ended || took > tc.within {
					t.Fatalf("the wait ended %+v after %s; want %s within %s", got, took, tc.ended, tc.within)
				}
			})
		})
	}
}

// A HELD WAIT OUTLIVES THE WATCH OF ITS MEET'S RECORD. What the record says once that watch
// has ended still ends the wait: the meet's close, heard as its closing word, the seat's own
// leave, and that the seat is not in the meet, as an older copy of the record has it.
//
// Mutation: watch the record once, and the wait holds to its bound; say of a seat only called
// that it left, or ask whether it joined before whether the meet is over, and a case goes red.
func TestAHeldWaitOutlivesTheWatchOfItsMeetsRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		write func(t *testing.T, e *Engine, job string, id uuid.UUID)
		ended meetHold
		hears []types.MeetMessageKind
	}{
		"the meet's close":      {leadCloses, meetHeard, []types.MeetMessageKind{types.MeetKindClosing}},
		"the seat's leave":      {sweLeaves, meetHoldLeft, nil},
		"a record with no join": {joinGoes, meetHoldNotIn, nil},
		"a close with no join": {func(t *testing.T, e *Engine, job string, id uuid.UUID) {
			joinGoes(t, e, job, id)
			leadCloses(t, e, job, id)
		}, meetHeard, []types.MeetMessageKind{types.MeetKindClosing}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				records := &watchBreaks{drops: 1}
				e, _, job := brokenHoldRig(t, &watchBreaks{}, records)
				id, began := joinedMeet(t, e), time.Now()
				end := hold(t.Context(), e, job, id, waitBound)
				synctest.Wait()
				oneWatch(t, records)
				tc.write(t, e, job, id)
				got := <-end
				if took := time.Since(began); got.err != nil || got.ended != tc.ended || took > firstPause {
					t.Fatalf("the wait ended %+v after %s; want %s within %s", got, took, tc.ended, firstPause)
				}
				var heard []types.MeetMessageKind
				for _, h := range got.heard {
					heard = append(heard, h.msg.Kind)
				}
				if !slices.Equal(heard, tc.hears) {
					t.Errorf("the wait heard messages of the kinds %q, want %q", heard, tc.hears)
				}
			})
		})
	}
}

// NEITHER WATCH OF A HELD WAIT SPINS where it ends again and again, though each brings a
// state first ([pausesDouble]), and the wait holds to its bound over all of them.
//
// Mutation: start the pace over at each state, or end the wait with its watch.
func TestAHeldWaitWatchesAgainEverLater(t *testing.T) {
	t.Parallel()
	for name, breaksRecord := range map[string]bool{"its run's notes": false, "its meet's record": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broken, whole := &watchBreaks{drops: everyWatch}, &watchBreaks{}
				notes, records := broken, whole
				if breaksRecord {
					notes, records = whole, broken
				}
				e, _, job := brokenHoldRig(t, notes, records)
				id, began := joinedMeet(t, e), time.Now()
				got := <-hold(t.Context(), e, job, id, waitBound)
				if took := time.Since(began); got.err != nil || got.ended != meetNothingYet || took != waitBound {
					t.Fatalf("the wait ended %+v after %s; want %s at its bound", got, took, meetNothingYet)
				}
				pausesDouble(t, broken.times())
				if n := len(whole.times()); n != 1 {
					t.Errorf("the watch that lasted was begun %d times, want once", n)
				}
			})
		})
	}
}

// A WAIT'S WATCH THAT CAN'T BEGIN IS TRIED AGAIN, whatever it is answered: `context canceled`
// is no word of the wait's own call, which lives on. The meet's messages reach the wait in
// this process meanwhile, so a store that is away for a moment ends none; what was there
// before it answered ends the wait then.
//
// Mutation: end the wait, or do without the watch, once it could not begin, or once it was
// answered a cancellation.
func TestAWaitsWatchThatCantBeginIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		notes, records int
		there          func(t *testing.T, e *Engine, job string, id uuid.UUID)
		ended          meetHold
	}{
		"its run's notes":   {3, 0, filesMail, meetOtherMail},
		"its meet's record": {0, 3, leadCloses, meetHeard},
	} {
		for answered, why := range map[string]error{"unavailable": coord.ErrUnavailable,
			"cancelled": fmt.Errorf("the watch ended as it was begun: %w", context.Canceled)} {
			t.Run(name+" "+answered, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					notes := &watchBreaks{refuses: tc.notes, why: why}
					records := &watchBreaks{refuses: tc.records, why: why}
					e, _, job := brokenHoldRig(t, notes, records)
					id := joinedMeet(t, e)
					tc.there(t, e, job, id)
					if got := <-hold(t.Context(), e, job, id, waitBound); got.err != nil || got.ended != tc.ended {
						t.Fatalf("the wait ended %+v; want %s", got, tc.ended)
					}
					if n := len(notes.times()) + len(records.times()); n != 5 {
						t.Errorf("%d watches were begun, want one that heard at once and one that did at its fourth", n)
					}
				})
			})
		}
	}
}

// A WAIT THAT IS OVER LEAVES NO WATCH BEHIND, whether its watches heard as it ended or were in
// the pause before the next. Its call lives on: the bridge runs a tool's call under a context
// that never ends, so a watch left to that would be begun again for good.
//
// Mutation: leave the wait's watches to its call's end, and both rows go red.
func TestAWaitThatIsOverLeavesNoWatchBehind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ drops, open int }{
		"while they hear": {0, 1},
		"in their pause":  {everyWatch, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				notes, records := &watchBreaks{drops: tc.drops}, &watchBreaks{drops: tc.drops}
				want := func(when string, open int) {
					t.Helper()
					for of, b := range map[string]*watchBreaks{"run's notes": notes, "meet's record": records} {
						if begun, now := len(b.times()), b.openNow(); begun != 1 || now != open {
							t.Errorf("%s, %d watches of its %s were begun and %d are open; want one begun, %d open", when,
								begun, of, now, open)
						}
					}
				}
				e, _, job := brokenHoldRig(t, notes, records)
				id := joinedMeet(t, e)
				end := hold(t.Context(), e, job, id, waitBound)
				synctest.Wait()
				want("while the wait holds", tc.open)
				handsMessage(t, e, job, id)
				if got := <-end; got.err != nil || got.ended != meetHeard {
					t.Fatalf("the wait ended %+v; want %s", got, meetHeard)
				}
				// PAST EVERY PAUSE, so a watch still to be begun has been.
				time.Sleep(time.Minute)
				synctest.Wait()
				want("once the wait is over", 0)
			})
		})
	}
}

// A MEET THAT IS GONE IS ASKED FOR ONCE. Nothing writes it again, and the wait goes on: its
// run's notes and its bound still end it.
//
// Mutation: ask again whatever the store answered, or end the wait.
func TestAWaitAsksOnceForAMeetThatIsGone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		records := &watchBreaks{}
		e, _, job := brokenHoldRig(t, &watchBreaks{}, records)
		waitEnds(t, e, job, "a wait in a meet that is gone", meetNothingYet)
		if n := len(records.times()); n != 1 {
			t.Errorf("the record was asked for %d times, want once", n)
		}
	})
}

// WHAT A WAIT BEGAN WITH STAYS KNOWN OVER EVERY WATCH OF THE NOTES. Mail that came while none
// heard, and that a hook of a call beside the wait was handed meanwhile, is new to the wait
// and ends it, though the next watch sees it served first.
//
// Mutation: take the first state of each watch for what the wait began with, and it holds to
// its bound.
func TestMailServedWhileNoWatchHeardEndsTheWaitItCameIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, steers, box, job := mailRig(t, executor.ClaudeCodeName)
		synctest.Wait()
		// THE INBOX'S OWN VIEW, begun before, keeps hearing: a hook is answered from it.
		notes := &watchBreaks{drops: 1}
		steers.store = droppingWatch{steers.store, notes}
		end := hold(t.Context(), e, job, uuid.New(), waitBound)
		synctest.Wait()
		filesMail(t, e, job, uuid.Nil)
		synctest.Wait()
		if box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall()) == "" {
			t.Fatal("the hook was handed nothing")
		}
		oneWatch(t, notes)
		if got := <-end; got.err != nil || got.ended != meetOtherMail {
			t.Fatalf("the wait the mail came in ended %+v; want %s", got, meetOtherMail)
		}
	})
}

// A CALL'S OWN END CUTS ITS WAIT AT ONCE, with no watch left to end with it: it is read off
// the call, in a pause of five seconds too, and is the error the wait gives.
//
// Mutation: read the call's end off the watches alone.
func TestACallsEndCutsAWaitThatHasNoWatch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, _, job := brokenHoldRig(t, &watchBreaks{refuses: everyWatch}, &watchBreaks{refuses: everyWatch})
		ctx, cut := context.WithCancel(t.Context())
		end := hold(ctx, e, job, uuid.New(), waitBound)
		time.Sleep(time.Minute)
		synctest.Wait()
		at := time.Now()
		cut()
		got := <-end
		if took := time.Since(at); !errors.Is(got.err, context.Canceled) || len(got.heard) != 0 || took != 0 {
			t.Fatalf("the cut wait ended %+v after %s; want cut at once by its call's end", got, took)
		}
	})
}

// cutCall is a call that was cut though its wait has not heard so yet: what is so where the
// wait has already chosen what ends it, a moment no case can time.
type cutCall struct{ context.Context }

func (cutCall) Err() error { return context.Canceled }

// A CALL CUT AS ITS WAIT ENDS IS ANSWERED NOTHING, whatever ends the wait: nobody reads that
// answer. So what the wait would have said is there for the next: a message it was handed, as
// a note; the mail it began with, which it did not use up; the seat's leave; and the close,
// with the meet still on the run's row for its word to find.
//
// Mutation: answer a call by how its wait ended without asking whether it was cut, in any of
// the ends, or count a cut wait as answered, and a case goes red.
func TestACallCutAsItsWaitEndsIsAnsweredNothing(t *testing.T) {
	t.Parallel()
	nothing := func(*testing.T, *Engine, string, uuid.UUID) {}
	for name, tc := range map[string]struct {
		before, during func(t *testing.T, e *Engine, job string, id uuid.UUID)
		next           meetHold
	}{
		"a message":        {nothing, handsMessage, meetOtherMail},
		"other mail":       {filesMail, nothing, meetOtherMail},
		"the seat's leave": {sweLeaves, nothing, meetHoldLeft},
		"no join of it":    {joinGoes, nothing, meetHoldNotIn},
		"the meet's close": {leadCloses, nothing, meetHeard},
		"its bound":        {nothing, nothing, meetNothingYet},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// THE JOB'S INBOX IS BOUND: what a wait used up is kept with it.
				e, steers, _, job := mailRig(t, executor.ClaudeCodeName)
				synctest.Wait()
				id, left := joinedMeet(t, e), false
				steers.store = leavingRuns{PendingStore: steers.store, leaving: func() { left = true }}
				tc.before(t, e, job, id)
				end := hold(cutCall{t.Context()}, e, job, id, waitBound)
				synctest.Wait()
				tc.during(t, e, job, id)
				if got := <-end; !errors.Is(got.err, context.Canceled) || len(got.heard) != 0 || left {
					t.Fatalf("the cut wait ended %+v, the meet off the run's row %v; want it cut, answering nothing",
						got, left)
				}
				if got := <-hold(t.Context(), e, job, id, waitBound); got.err != nil || got.ended != tc.next {
					t.Errorf("the next wait ended %+v; want %s", got, tc.next)
				}
			})
		})
	}
}

// A CALL CUT WHILE THE CLOSE IT HEARS IS WRITTEN IS ANSWERED NOTHING either: the close is
// written on the run's row before the wait stops listening, so the call can end, and a
// message come, in between. The message is filed for the run's job.
//
// Mutation: answer the close whatever became of its call meanwhile, and the message is lost.
func TestACallCutWhileTheCloseIsWrittenLosesNoMessage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, steers, job := holdRig(t)
		id := joinedMeet(t, e)
		ctx, cut := context.WithCancel(t.Context())
		steers.store = leavingRuns{PendingStore: steers.store, leaving: func() {
			handsMessage(t, e, job, id)
			cut()
		}}
		end := hold(ctx, e, job, id, waitBound)
		synctest.Wait()
		leadCloses(t, e, job, id)
		if got := <-end; !errors.Is(got.err, context.Canceled) || len(got.heard) != 0 {
			t.Fatalf("the cut wait ended %+v; want cut by its call's end, answering nothing", got)
		}
		if notes := mustRow(t, steers.store, "run-1").Steer.Notes; len(notes) != 1 || notes[0].Wake == nil ||
			len(notes[0].Wake.Wakes) != 1 || notes[0].Wake.Wakes[0].ID != "mw-1" {
			t.Errorf("the run's notes are %+v, want the one message its wait was handed", notes)
		}
	})
}

// askedCall is a call that says when its wait asks whether it still lives.
type askedCall struct {
	context.Context
	asked func()
}

func (c askedCall) Err() error {
	c.asked()
	return c.Context.Err()
}

// A WAIT THAT ENDS STOPS LISTENING BEFORE IT ASKS AFTER ITS CALL. A message handed to it
// once it had asked would be in an answer that a call cut since never reads; this one is
// nobody's yet, and goes on to the later rules.
//
// Mutation: ask before the wait stops listening, and the message is handed to it.
func TestAWaitStopsListeningBeforeItAsksAfterItsCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, steers, job := holdRig(t)
		id, asked := uuid.New(), 0
		row := mustRow(t, steers.store, "run-1")
		got := <-hold(askedCall{t.Context(), func() {
			asked++
			if _, heard, err := e.heardInMeet(t.Context(), "swe", []sandbox.PendingRun{row}, inMeet(id),
				meetMessage("mw-1", "ready")); heard || err != nil {
				t.Errorf("a message that came as the wait asked after its call is heard %v (%v), want it left", heard, err)
			}
		}}, e, job, id, waitBound)
		if got.err != nil || got.ended != meetNothingYet || asked == 0 {
			t.Fatalf("the wait ended %+v and asked after its call %d times; want %s once it had asked", got, asked,
				meetNothingYet)
		}
	})
}
