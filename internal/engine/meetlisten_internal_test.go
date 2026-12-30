package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// waitBound is the held wait's bound as the wait tool states it.
const waitBound = 4 * time.Minute

// parkInMeet parks turn's job, of the runs rig's seat swe, in meet: the ask the
// wait tool's park records, and the collection that parks it.
func (r *runsRig) parkInMeet(t *testing.T, turn, job string, meet uuid.UUID) {
	t.Helper()
	ask := sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: meet}}
	if got, err := r.store.RecordAsk(t.Context(), turn, job, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk %s = %v, %v", turn, got, err)
	}
	if err := r.store.MarkAwaiting(t.Context(), turn, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("MarkAwaiting %s: %v", turn, err)
	}
}

// listed is seat swe's whole active listing.
func (r *runsRig) listed(t *testing.T) []sandbox.PendingRun {
	t.Helper()
	runs, err := r.store.ListActiveForSeat(t.Context(), "swe")
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

// inMeet is a message of meet id, as the delivery order is handed it.
func inMeet(id uuid.UUID) types.MeetMessage { return types.MeetMessage{MeetID: id} }

// meetMessage stamps the meet's delivery id as every run reads it.
func meetMessage(id, text string) func(sandbox.PendingRun) steer.Wake {
	return func(sandbox.PendingRun) steer.Wake { return steer.Wake{ID: id, By: "u-ana", Text: text} }
}

// watchDelivers is w's watch's every carrying on, as it delivers it.
func watchDelivers(t *testing.T, w *waitsRig) <-chan sandbox.PendingRun {
	t.Helper()
	out := make(chan sandbox.PendingRun, 8)
	w.e.runWaits.deliver = func(_ context.Context, run sandbox.PendingRun) error {
		out <- run
		return nil
	}
	t.Cleanup(w.e.stopRunWaits)
	return out
}

// A RUN PARKED IN A MEET IS CARRIED ON BY ITS MEET'S MESSAGE, DURABLY, ONCE.
// Unheard, its wait is no watch's to keep or deliver; a message of another
// meet passes it by to the next rule; its own meet's message is written on its
// row, sealed to its job, and the seat's watch delivers the carrying on; the
// same delivery offered again is heard by it again; a second message is not
// heard, and names the run whose next job it waits for.
//
// Mutation: count an unheard meet wait as waiting or deliver it, hear another
// meet's message, or leave the watch asleep after the write, and this goes
// red.
func TestARunParkedInAMeetIsCarriedOnDurablyByItsMeetsMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWaitsRig(t)
	delivered := watchDelivers(t, w)
	meet := uuid.New()
	job := w.launch(t, "run-m", "ana", "claude-code", "fix the login page", "ENG-1")
	w.parkInMeet(t, "run-m", job, meet)

	if waiting, err := w.e.answerWaits(ctx, "swe"); err != nil || waiting != 0 {
		t.Fatalf("an unheard wait in a meet is counted %d waiting (%v); want none for the watch", waiting, err)
	}
	if _, by, err := w.e.heardInMeet(ctx, "swe", w.listed(t), inMeet(uuid.New()), meetMessage("mw-1", "hi")); by ||
		err != nil {
		t.Fatalf("another meet's message is heard %v, %v; want the next rule's", by, err)
	}

	stamp := meetMessage("mw-2", "the API is ready")
	heardBy, heard, err := w.e.heardInMeet(ctx, "swe", w.listed(t), inMeet(meet), stamp)
	if err != nil || !heard || heardBy.TurnID != "run-m" {
		t.Fatalf("heardInMeet = %s, %v, %v; want heard by run-m", heardBy.TurnID, heard, err)
	}
	row, _, err := w.store.Get(ctx, "run-m")
	if err != nil || row.MeetWait == nil || row.MeetWait.Heard == nil || row.MeetWait.Heard.ID != "mw-2" {
		t.Fatalf("the row holds %+v (%v); want message mw-2 written", row.MeetWait, err)
	}
	opened, ok := w.steers.openWake("run-m", job, *row.MeetWait.Heard)
	if !ok || opened.Text != "the API is ready" {
		t.Fatalf("the row's message opens as %q, %v for its job", opened.Text, ok)
	}
	w.e.runWaits.mu.Lock()
	_, watching := w.e.runWaits.running["swe"]
	w.e.runWaits.mu.Unlock()
	if !watching {
		t.Fatal("the message is written and the seat's watch is asleep: nothing delivers the carrying on")
	}
	select {
	case got := <-delivered:
		if got.TurnID != "run-m" || got.LaunchID != job {
			t.Fatalf("the watch carried on %s/%s; want run-m's job", got.TurnID, got.LaunchID)
		}
	case <-ctx.Done():
		t.Fatal("the seat's watch never delivered the carrying on")
	}

	if by, heard, err := w.e.heardInMeet(ctx, "swe", w.listed(t), inMeet(meet), stamp); err != nil || !heard ||
		by.TurnID != "run-m" {
		t.Errorf("the same delivery again = %s, %v, %v; want heard by run-m", by.TurnID, heard, err)
	}
	if by, heard, err := w.e.heardInMeet(ctx, "swe", w.listed(t), inMeet(meet),
		meetMessage("mw-3", "and the docs")); heard || by.TurnID != "run-m" ||
		!errors.Is(err, sandbox.ErrHeardPending) {
		t.Errorf("a second message = %s, %v, %v; want it unheard, for run-m, ErrHeardPending", by.TurnID, heard, err)
	}
}

// A HELD WAIT IS HANDED EVERY MESSAGE FOR ITS OWN RUN'S JOB UNTIL IT RETURNS.
// The hand-off is in this process and stamped for the run that holds the wait;
// a wait of a job the listing no longer names, in another meet, or of another
// seat, is handed nothing; messages coming while the wait returns are buffered for it, and
// once it is taken out the next message goes on to the later rules.
//
// Mutation: hand a wait of a job not listed, hand a wait taken out, or match
// the meet loosely, and this goes red.
func TestAHeldWaitIsHandedTheMessagesForItsOwnRunsJobUntilItReturns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRunsRig(t)
	meet := uuid.New()
	job := r.launch(t, "run-h", "ana", "claude-code", "fix the login page", "ENG-1")
	stale, dropStale := r.e.meetListens.listen("swe", meet, "run-h", "an-earlier-job")
	defer dropStale()
	elsewhere, dropElsewhere := r.e.meetListens.listen("swe", uuid.New(), "run-h", job)
	defer dropElsewhere()
	_, take := r.e.meetListens.listen("swe", meet, "run-h", job)

	// ANOTHER SEAT'S DELIVERY hands this seat's wait nothing.
	if _, heard, err := r.e.heardInMeet(ctx, "qa", r.listed(t), inMeet(meet), meetMessage("mw-0", "hi")); heard ||
		err != nil {
		t.Fatalf("another seat's message = %v, %v; want the later rules'", heard, err)
	}
	for _, id := range []string{"mw-1", "mw-2"} {
		heardBy, heard, err := r.e.heardInMeet(ctx, "swe", r.listed(t), inMeet(meet), meetMessage(id, "ready? "+id))
		if err != nil || !heard || heardBy.TurnID != "run-h" || heardBy.LaunchID != job {
			t.Fatalf("%s: heardInMeet = %s/%s, %v, %v; want run-h's job", id, heardBy.TurnID, heardBy.LaunchID,
				heard, err)
		}
	}
	got := take()
	if len(got) != 2 || got[0].wake.ID != "mw-1" || got[1].wake.ID != "mw-2" ||
		got[0].wake.Text != "ready? mw-1" || got[0].msg.MeetID != meet {
		t.Fatalf("the held wait took %+v; want mw-1 then mw-2", got)
	}
	for name, in := range map[string]*meetListen{"a job no longer listed": stale, "another meet": elsewhere} {
		if len(in.heard) != 0 {
			t.Errorf("%s was handed the message", name)
		}
	}
	if _, heard, err := r.e.heardInMeet(ctx, "swe", r.listed(t), inMeet(meet), meetMessage("mw-3", "still?")); heard ||
		err != nil {
		t.Errorf("a message after the wait returned = %v, %v; want the later rules'", heard, err)
	}
}

// OTHER MAIL CARRIES ON A RUN PARKED IN A MEET. Mail of the parked run's own
// conversation ends its wait (CONTRACT, other mail), the mail waiting aside
// for the job it carries on, its writer never told the run waits on another
// run; a run parked in a meet on another conversation, to which the mail does
// not relate, stays waiting.
//
// Mutation: carry every parked run on, or none, or count a meet's park in
// waitingIn, and this goes red.
func TestOtherMailCarriesOnARunParkedInAMeet(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newWaitsRig(t)
	watchDelivers(t, w)
	meet := uuid.New()
	job := w.launch(t, "run-m", "ana", "claude-code", "fix the login page", "ENG-1")
	w.parkInMeet(t, "run-m", job, meet)
	other := w.launchOn(t, "run-o", "swe", "ana", "", "chatlet:c2")
	w.parkInMeet(t, "run-o", other, meet)

	behind, carried := w.e.mailCarriesOn(ctx, "swe", w.listed(t), "chatlet:c1", nil, nil)
	if !carried || behind.TurnID != "run-m" {
		t.Fatalf("mail of run-m's conversation waits behind %q, %v; want run-m, carried on", behind.TurnID,
			carried)
	}
	if waitingIn(w.listed(t), "chatlet:c1") {
		t.Error("a run parked in a meet is told to its conversation's writers as waiting on another run")
	}
	for turn, want := range map[string]bool{"run-m": true, "run-o": false} {
		row, _, err := w.store.Get(ctx, turn)
		if err != nil || row.MeetWait == nil || row.MeetWait.Mail != want {
			t.Errorf("%s's wait is %+v (%v); want carried on by mail %v", turn, row.MeetWait, err, want)
		}
	}
}

// MAIL ABOUT ANOTHER RUN'S WORK LEAVES A RUN PARKED IN A MEET WAITING: a lead's message
// in the conversation of a run that works is about that run, though the parked
// one is the only one parked, and so the only one it could carry on. Where the
// parked run is the only one the seat has, the message is for it.
//
// Mutation: ask what the mail is about of the parked runs alone, and this goes
// red.
func TestMailAboutAnotherRunsWorkLeavesAMeetsWaitAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newChartRig(t)
	r.e.runWaits.deliver = func(context.Context, sandbox.PendingRun) error { return nil }
	t.Cleanup(r.e.stopRunWaits)
	r.startRun(t, "run-2", "chat:C2")
	ask := sandbox.Ask{Question: sandbox.MeetWaitQuestion, Meet: &sandbox.MeetWait{Meet: uuid.New()}}
	if got, err := r.store.RecordAsk(ctx, "run-2", mustRow(t, r.store, "run-2").LaunchID, ask); err != nil ||
		got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %v, %v", got, err)
	}
	if err := r.store.MarkAwaiting(ctx, "run-2", sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	mail := []*events.Event{r.post(t, "boss", "chat:C1", "stop, roll it back", 7)}
	listed, err := r.store.ListActiveForSeat(ctx, "swe")
	if err != nil || len(listed) != 2 {
		t.Fatalf("the seat lists %d runs (%v), want both", len(listed), err)
	}
	if behind, carried := r.e.mailCarriesOn(ctx, "swe", listed, "", mail, nil); carried {
		t.Errorf("mail about run-1's work carried %s on", behind.TurnID)
	}
	alone := slices.DeleteFunc(listed, func(run sandbox.PendingRun) bool { return run.TurnID != "run-2" })
	if behind, carried := r.e.mailCarriesOn(ctx, "swe", alone, "", mail, nil); !carried || behind.TurnID != "run-2" {
		t.Errorf("a lead's message to the seat's only run waits behind %q, %v, want it carried on", behind.TurnID, carried)
	}
}

// holdEnd is one held wait run in the background, and its end.
type holdEnd struct {
	heard []meetHeardMsg
	ended meetHold
	err   error
}

// hold starts a held wait of job of run-1 in meet on e, for bound, and
// answers where its end comes.
func hold(ctx context.Context, e *Engine, job string, meet uuid.UUID, bound time.Duration) <-chan holdEnd {
	out := make(chan holdEnd, 1)
	go func() {
		heard, ended, err := e.holdInMeet(ctx, "swe", "swe", "run-1", job, meet, bound, nil)
		out <- holdEnd{heard, ended, err}
	}()
	return out
}

// holdRig is an engine of seat swe's run-1 working, inside a bubble.
func holdRig(t *testing.T) (*Engine, *runSteers, string) {
	t.Helper()
	store := sandbox.NewCoordStore(coordmem.NewFleet(), unmeasuredFleet)
	steers, _ := steersOver(t, steerRing, store)
	job := workingRun(t, store, steers, "run-1")
	return &Engine{runSteers: steers}, steers, job
}

// A HELD WAIT RETURNS ITS MEET'S MESSAGE, OR OTHER MAIL, OR NOTHING AT ITS
// BOUND. Registered before its first view, it is handed the meet's next
// message at once; a note for its job ends it early, the note left for the
// run's next step; mail waiting already ends it before it holds; at the bound
// it says nothing came, and is out of the registry.
//
// Mutation: watch no notes (mail never ends it), count a late call's result
// as mail, or stay registered past the bound, and this goes red.
func TestAHeldWaitReturnsItsMessageOrOtherMailOrNothingAtItsBound(t *testing.T) {
	t.Parallel()
	meet := uuid.New()
	listed := func(t *testing.T, s *runSteers) []sandbox.PendingRun {
		runs, err := s.store.ListActiveForSeat(t.Context(), "swe")
		if err != nil {
			t.Fatal(err)
		}
		return runs
	}
	t.Run("a message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, steers, job := holdRig(t)
			end := hold(t.Context(), e, job, meet, waitBound)
			synctest.Wait()
			if _, heard, err := e.heardInMeet(t.Context(), "swe", listed(t, steers), inMeet(meet),
				meetMessage("mw-1", "ready")); !heard || err != nil {
				t.Fatalf("the held wait heard %v, %v", heard, err)
			}
			if got := <-end; got.err != nil || got.ended != meetHeard || len(got.heard) != 1 ||
				got.heard[0].wake.ID != "mw-1" {
				t.Fatalf("the hold ended %+v; want message mw-1", got)
			}
		})
	})
	t.Run("other mail", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, steers, job := holdRig(t)
			end := hold(t.Context(), e, job, meet, waitBound)
			synctest.Wait()
			if err := steers.fileWake(t.Context(), "run-1", job, steer.Wake{ID: "chat-1", By: "u-ana",
				Text: "also the docs"}); err != nil {
				t.Fatal(err)
			}
			if got := <-end; got.err != nil || got.ended != meetOtherMail || len(got.heard) != 0 {
				t.Fatalf("the hold ended %+v; want other mail", got)
			}
			if again := <-hold(t.Context(), e, job, meet, waitBound); again.ended != meetOtherMail {
				t.Fatalf("a hold with mail waiting ended %+v; want other mail at once", again)
			}
		})
	})
	t.Run("the bound", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e, steers, job := holdRig(t)
			end := hold(t.Context(), e, job, meet, waitBound)
			time.Sleep(waitBound)
			synctest.Wait()
			if got := <-end; got.err != nil || got.ended != meetNothingYet {
				t.Fatalf("the hold ended %+v; want nothing yet at its bound", got)
			}
			if _, heard, _ := e.heardInMeet(t.Context(), "swe", listed(t, steers), inMeet(meet),
				meetMessage("mw-2", "late")); heard {
				t.Fatal("a hold past its bound was handed a message")
			}
		})
	})
}

// mailRig is [holdRig] for a run of harness, with the inbox its harness takes
// its mail from.
func mailRig(t *testing.T, harness string) (*Engine, *runSteers, *runInbox, string) {
	t.Helper()
	store := sandbox.NewCoordStore(coordmem.NewFleet(), unmeasuredFleet)
	steers, _ := steersOver(t, steerRing, store)
	job := workingRunOn(t, store, steers, "run-1", harness)
	return &Engine{runSteers: steers}, steers, boundInbox(t, steers, store, "run-1", job), job
}

// mailKinds files a run's other mail, by what it is.
var mailKinds = map[string]func(t *testing.T, s *runSteers, job string){
	"a message about the work": func(t *testing.T, s *runSteers, job string) {
		t.Helper()
		if err := s.fileWake(t.Context(), "run-1", job, wakeAbout("w-1", "also the docs")); err != nil {
			t.Fatal(err)
		}
	},
	"a person's note": func(t *testing.T, s *runSteers, _ string) {
		t.Helper()
		fileSealed(t, s, "run-1", steer.Note{ID: "n-1", Text: "also the docs", By: "founder"})
	},
}

// waitEnds fails the case unless a held wait of job in a meet ends as want.
func waitEnds(t *testing.T, e *Engine, job, which string, want meetHold) {
	t.Helper()
	if got := <-hold(t.Context(), e, job, uuid.New(), waitBound); got.err != nil || got.ended != want {
		t.Fatalf("%s ended %+v; want %s", which, got, want)
	}
}

// endsAsMailComes files mail while a wait of job holds, and fails the case
// unless the wait ends for it.
func endsAsMailComes(t *testing.T, e *Engine, job string, file func()) {
	t.Helper()
	end := hold(t.Context(), e, job, uuid.New(), waitBound)
	synctest.Wait()
	file()
	if got := <-end; got.err != nil || got.ended != meetOtherMail {
		t.Fatalf("the wait the mail came in ended %+v; want %s", got, meetOtherMail)
	}
	synctest.Wait()
}

// MAIL A HOOK HANDED THE RUN ENDS NO WAIT. The record calls such mail unread
// until the job's session shows it taken, maybe not before the job is over, so
// a wait that ended for every unread note ended at once each time it was called
// again, and heard nobody. The wait the mail comes in ends for it, the hook
// hands it over, and the next wait holds.
//
// Mutation: end a wait for mail a hook's live serve handed over
// (served-mail-ends-each), and the second wait ends at once.
func TestMailAHookHandedTheRunEndsNoWait(t *testing.T) {
	t.Parallel()
	for name, file := range mailKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, steers, box, job := mailRig(t, executor.ClaudeCodeName)
				endsAsMailComes(t, e, job, func() { file(t, steers, job) })
				said := readHook(t, box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())).Output.Context
				if !strings.Contains(said, "also the docs") {
					t.Fatalf("the step the wait ended is not handed the mail:\n%s", said)
				}
				waitEnds(t, e, job, "the wait after the run was handed its mail", meetNothingYet)
			})
		})
	}
}

// MAIL WHOSE SERVE ITS HARNESS LOST ENDS A WAIT ONLY WHERE A STEP SERVES IT
// AGAIN: a person's note, which its next step is handed, however many waits it
// did not end while the run was thought to have it. A message about the work is
// served to a job once, so one lost waits for a turn of its own.
//
// Mutation: end no wait for a lost serve (lost-mail-forgotten), hold a message to
// a note's three serves (lost-wake-ends-one), or count a wait that mail did not
// end as the one it ends (held-is-ended).
func TestLostMailEndsAWaitOnlyWhereAStepServesItAgain(t *testing.T) {
	t.Parallel()
	for name, file := range mailKinds {
		want := meetOtherMail
		if name == "a message about the work" {
			want = meetNothingYet
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, steers, box, job := mailRig(t, executor.ClaudeCodeName)
				file(t, steers, job)
				synctest.Wait()
				call := hookCall()
				if box.Take(t.Context(), mcpbridge.SteerEventToolBatch, call) == "" {
					t.Fatal("the hook was handed nothing")
				}
				synctest.Wait()
				waitEnds(t, e, job, "the wait after the hook handed it over", meetNothingYet)
				box.Cancelled(t.Context(), *call)
				synctest.Wait()
				waitEnds(t, e, job, "the wait after the hook's answer was lost", want)
			})
		})
	}
}

// A MESSAGE ENDS ONE WAIT THAT BEGINS WITH IT. Nothing says when a model took
// what a poll queued in its box, that a harness asks for no mail, or that the
// steps of a subagent that waits are handed none: such a message may still be on
// its way when the next wait begins, so it ends that one too, and the step that
// wait's answer ends hands it over if any does. A second message ends a wait as
// the first did, joined to the first's item or not, and once the job's session
// is over nothing is kept of either.
//
// Mutation: take a poll's serve for the model's having it (queued-is-taken), end
// every wait for a message (ends-each), tell messages apart by their note
// (mail-by-note), or keep what a wait began with past the job's session
// (waits-kept, answered-after-kept).
func TestAMessageEndsOneWaitThatBeginsWithIt(t *testing.T) {
	t.Parallel()
	poll := func(t *testing.T, box *runInbox) {
		t.Helper()
		if queued, _ := box.Wait(t.Context(), 0); len(queued) == 0 {
			t.Fatal("the poll was handed nothing")
		}
	}
	for name, tc := range map[string]struct {
		harness string
		asked   bool
		takes   func(t *testing.T, box *runInbox)
	}{
		"queued by a poll":             {harness: executor.CodexName, takes: poll},
		"a poll its plugin settles in": {harness: executor.OpenCodeName, takes: poll},
		"a harness that never asks":    {harness: executor.ClaudeCodeName},
		"a subagent that waits":        {harness: executor.ClaudeCodeName, asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, steers, box, job := mailRig(t, tc.harness)
				if tc.asked {
					box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())
				}
				for _, id := range []string{"w-1", "w-2"} {
					endsAsMailComes(t, e, job, func() {
						if err := steers.fileWake(t.Context(), "run-1", job, wakeAbout(id, "also the docs")); err != nil {
							t.Fatal(err)
						}
					})
					if tc.takes != nil {
						tc.takes(t, box)
						synctest.Wait()
					}
					waitEnds(t, e, job, "the first wait to begin with "+id, meetOtherMail)
					waitEnds(t, e, job, "the second wait to begin with "+id, meetNothingYet)
				}
				box.Close()
				waitEnds(t, e, job, "a wait answered once the session is over", meetOtherMail)
				steers.waited.Range(func(job, _ any) bool {
					t.Errorf("the session of %v is over, and what its last wait began with is kept", job)
					return true
				})
			})
		})
	}
}

// A JOB OPENED AGAIN ON ITS NODE STILL REMEMBERS ITS WAITS: its new inbox is bound
// before the bridge closes the one it had, which forgets its own alone.
//
// Mutation: have a closing inbox forget the job's, whichever inbox holds it
// (closes-anothers), and every wait after ends for the same message.
func TestAMessageEndsOneWaitOfAJobOpenedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, steers, box, job := mailRig(t, executor.ClaudeCodeName)
		boundInbox(t, steers, steers.store, "run-1", job)
		box.Close()
		if err := steers.fileWake(t.Context(), "run-1", job, wakeAbout("w-1", "also the docs")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		waitEnds(t, e, job, "the first wait to begin with it", meetOtherMail)
		waitEnds(t, e, job, "the second wait to begin with it", meetNothingYet)
	})
}

// MAIL A HOOK LEFT OVER ENDS EACH WAIT UNTIL IT IS HANDED OVER. One answer to a
// hook carries so much, so of as many of the longest notes as may wait some are
// left for the step after: no wait keeps them from a run for its whole bound.
//
// Mutation: hold a message to one wait whatever the run was handed since
// (left-over-ends-once), and a wait holds with a note the run never had.
func TestMailAHookLeftOverEndsEachWaitUntilItIsHandedOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, steers, box, job := mailRig(t, executor.ClaudeCodeName)
		for i := range steer.MaxPendingNotes {
			fileSealed(t, steers, "run-1", steer.Note{ID: fmt.Sprintf("n-%d", i), By: "founder",
				Text: strings.Repeat("x", steer.MaxNoteRunes)})
		}
		synctest.Wait()
		unserved := func() bool {
			return slices.ContainsFunc(mustRow(t, steers.store, "run-1").Steer.Notes, func(n sandbox.RunNote) bool {
				return n.Served == ""
			})
		}
		steps := 0
		for ; unserved(); steps++ {
			waitEnds(t, e, job, "a wait with mail left over", meetOtherMail)
			if box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall()) == "" {
				t.Fatal("the hook was handed nothing")
			}
			synctest.Wait()
		}
		if steps < 2 {
			t.Fatalf("the mail took %d steps to hand over, want more than one", steps)
		}
		waitEnds(t, e, job, "the wait once all of it is handed over", meetNothingYet)
	})
}

// MAIL THIS NODE CANNOT OPEN ENDS NO WAIT: no step here is handed it, whether it
// is sealed under a key this node does not hold or not this run's at all.
//
// Mutation: judge the record's notes unopened (unopened-is-mail).
func TestMailThisNodeCannotOpenEndsNoWait(t *testing.T) {
	t.Parallel()
	for name, file := range mailKinds {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, steers, _, job := mailRig(t, executor.ClaudeCodeName)
				elsewhere, _ := steersOver(t, recordseal.OneKey("k2", "another fleet's key material"), steers.store)
				end := hold(t.Context(), e, job, uuid.New(), waitBound)
				synctest.Wait()
				file(t, elsewhere, job)
				if got := <-end; got.err != nil || got.ended != meetNothingYet {
					t.Fatalf("the wait the mail came in ended %+v; want %s", got, meetNothingYet)
				}
				waitEnds(t, e, job, "the wait that began with it", meetNothingYet)
			})
		})
	}
}

// MAIL THAT COMES WHILE A WAIT HOLDS ENDS IT HOWEVER IT IS FIRST SEEN. A view
// follows the record's newest state, so mail a hook of a call beside the wait
// was served as it came is seen served first; the model reads neither answer
// until the held call returns. A late call's result, an earlier job's message
// and mail read already end nothing.
//
// Mutation: judge mail that comes by its serves alone (came-served-ignored),
// count a late call's result (late-call-is-mail) or another job's message
// (another-jobs-mail).
func TestMailThatComesServedEndsTheWaitItCameIn(t *testing.T) {
	t.Parallel()
	_, steers, job := holdRig(t)
	sealed := func(id, job string) sandbox.RunNote {
		wake, err := steers.sealWake("run-1", job, wakeAbout(id, "also the docs"))
		if err != nil {
			t.Fatal(err)
		}
		return sandbox.RunNote{ID: "wake:" + id, For: job, Wake: &sandbox.WakeItem{Wakes: []sandbox.SealedWake{wake}}}
	}
	wake := sealed("w-1", job)
	served := wake
	served.Served = job
	served.Serves = []sandbox.HookServed{{Take: "take-1", Launch: job, Boundary: string(types.SteerBoundaryToolBatch)}}
	read := served
	read.Read = &sandbox.NoteRead{Launch: job}
	for name, tc := range map[string]struct {
		note sandbox.RunNote
		want bool
	}{
		"unserved":             {wake, true},
		"served as it came":    {served, true},
		"read as it came":      {read, false},
		"an earlier job's":     {sealed("w-0", "job-0"), false},
		"a late call's result": {sandbox.RunNote{ID: "call:1", For: job, LateCall: &sandbox.LateCall{}}, false},
	} {
		mail := steers.mailFor("run-1", job)
		if mail.ends(sandbox.NotesView{Found: true, LaunchID: job}) {
			t.Fatalf("%s: the wait ended with no mail", name)
		}
		if got := mail.ends(sandbox.NotesView{Found: true, LaunchID: job,
			Steer: sandbox.RunSteer{Notes: []sandbox.RunNote{tc.note}}}); got != tc.want {
			t.Errorf("%s: the wait ends: %v, want %v", name, got, tc.want)
		}
	}
}

// A MESSAGE HANDED TO A CUT WAIT IS FILED FOR ITS JOB, ONCE, in its meets' room
// ([sandbox.MaxMeetWakes]), which no other mail fills. The delivery that handed it
// is acknowledged as heard, so a call cut as it was handed (its context ended)
// leaves the message as a note on its job, never lost; filed again by the same
// id, it is still one. Handed under the registry's lock as the call is cut, so the
// hold meets both in either order.
//
// Mutation: drop what a cut hold was handed, return it to the cut call, or file it
// in the others' room, and this goes red.
func TestAMessageHandedToACutWaitIsFiledForItsJobOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		meet := uuid.New()
		e, steers, job := holdRig(t)
		ctx, cut := context.WithCancel(t.Context())
		end := hold(ctx, e, job, meet, waitBound)
		synctest.Wait()
		said := meetMessage("mw-1", "ready")(sandbox.PendingRun{})
		said.Meet = meet.String()
		e.meetListens.mu.Lock()
		cut()
		e.meetListens.held["swe"][meet][0].heard <- meetHeardMsg{wake: said}
		e.meetListens.mu.Unlock()
		if got := <-end; got.err == nil || len(got.heard) != 0 {
			t.Fatalf("the cut hold ended %+v; want cut, returning nothing", got)
		}
		filed := func() int {
			row, _, err := steers.store.Get(t.Context(), "run-1")
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, note := range row.Steer.Notes {
				if note.Wake == nil || !note.Wake.Meet {
					continue
				}
				for _, w := range note.Wake.Wakes {
					if w.ID == "mw-1" {
						n++
					}
				}
			}
			return n
		}
		if got := filed(); got != 1 {
			t.Fatalf("the cut wait's message is filed %d times in its meets' room; want once", got)
		}
		if err := steers.fileWake(t.Context(), "run-1", job, said); err != nil {
			t.Fatal(err)
		}
		if got := filed(); got != 1 {
			t.Fatalf("filed again by its id, the message is on the record %d times; want once", got)
		}
	})
}

// A RESUME IS TOLD WHICH QUESTION STANDS, AND THAT ITS MEET LEFT IT MESSAGES TO READ:
// its agent goes by both, and its session's own record has neither.
//
// Mutations, each red: put the coordinator's account in the runner's terms without either.
func TestAResumeIsToldWhatStandsAndWhatItsMeetLeftUnread(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	told := runnerAsked(&sandbox.AskedRun{Question: besideAsked, Stands: "run-1",
		Meet: &sandbox.MeetHeard{Meet: id, Mail: true, Unread: true}}, nil)
	if told.Question != besideAsked || told.Stands != "run-1" || told.Meet == nil ||
		*told.Meet != (runner.MeetHeard{Meet: id, Mail: true, Unread: true}) {
		t.Errorf("told %+v (meet %+v); want the question said to stand and the meet's messages unread", told, told.Meet)
	}
}

// THE RESUME OPENS THE MESSAGE A MEET CARRIED A RUN ON WITH. Sealed to the job
// that waited, it opens into the runner's account at the resume; sealed to
// another job, it stays unopened, and the run is told a message came that it
// must read in the meet.
//
// Mutation: leave the message unopened, or open it for any job, and this goes
// red.
func TestTheResumeOpensTheMessageAMeetCarriedARunOnWith(t *testing.T) {
	t.Parallel()
	r := newRunsRig(t)
	meet := uuid.New()
	sealed, err := r.steers.sealWake("run-1", "job-1", steer.Wake{ID: "mw-1", By: "u-ana", Text: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string]bool{"job-1": true, "job-2": false} {
		asked := &sandbox.AskedRun{Meet: &sandbox.MeetHeard{Meet: meet, Job: job, Heard: &sealed}}
		told := runnerAsked(asked, nil)
		r.steers.openHeard("run-1", asked, told)
		if opened := told.Meet.Heard != nil && told.Meet.Heard.Text == "ready"; opened != want ||
			told.Meet.Unopened == want {
			t.Errorf("sealed to job-1, resumed as %s: told %+v; want opened %v", job, told.Meet, want)
		}
	}
}
