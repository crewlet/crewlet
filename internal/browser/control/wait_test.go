package control

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// waiting is a wait of a job's, begun in a case's bubble, and its answer once
// it lands.
type waiting struct {
	done chan struct{}
	got  Ends
	err  error
}

// waitOn begins j's wait for bound in t's bubble.
func waitOn(t *testing.T, j *Job, bound time.Duration) *waiting {
	t.Helper()
	w := &waiting{done: make(chan struct{})}
	go func() {
		defer close(w.done)
		w.got, w.err = j.Wait(t.Context(), bound)
	}()
	return w
}

// answered reports whether the wait has answered, once the bubble settles.
func (w *waiting) answered() bool {
	synctest.Wait()
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// answer is the wait's answer, failing t unless it has landed, without error.
func (w *waiting) answer(t *testing.T, what string) Ends {
	t.Helper()
	if !w.answered() {
		t.Fatalf("%s: the wait has not answered", what)
	}
	if w.err != nil {
		t.Fatalf("%s: the wait answered %v", what, w.err)
	}
	return w.got
}

// tabbed is a hold report for epoch under the id n names, the tabs a person
// opened and closed while it held each named by a title and origin no page of
// a case's writes.
func tabbed(epoch int64, n int) browser.HoldReport {
	r := reportOf(epoch, 0, n)
	r.TabsOpened = []browser.ReportedTab{{ID: "t1", Title: "Opened by jane", Origin: "https://opened.example"}}
	r.TabsClosed = []browser.ReportedTab{{ID: "t2", Title: "Closed by jane", Origin: "https://closed.example"}}
	r.More = 3
	return r
}

// A WAIT ANSWERS THE END OF THE HOLD IT FINDS, OR HOW IT STANDS AT ITS BOUND:
// nobody holding the browser, not_taken at the bound and not a nanosecond
// before, telling the model to call again; a person holding it, still_held at
// the bound in the refusal's words; a hold that starts and ends within a wait,
// or ends under it, its end, once; a hand-back, what the person said and their
// note; an end followed by a live hold, the end and that hold; a job closed
// under a wait, unavailable; a job its node follows no control for, at once,
// that nobody can take the browser.
//
// Mutations, each red: answer not_taken at once, or still_held as not_taken;
// answer an end twice; leave a hand-back's note out of its end; leave a closed
// job's wait waiting; hold a nil job's wait to its bound.
func TestAWaitAnswersTheEndOfTheHoldItFindsOrHowItStandsAtItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()

		w := waitOn(t, j.Job, time.Minute)
		time.Sleep(time.Minute - time.Nanosecond)
		if w.answered() {
			t.Fatalf("a wait with nobody holding the browser answered %+v before its bound", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "nobody holding the browser"); got.Outcome != OutcomeNotTaken ||
			got.Ends == nil || len(got.Ends) != 0 || got.Next != notTakenWords {
			t.Errorf("a wait with nobody holding the browser answered %+v, want not_taken, no ends, in %q", got,
				notTakenWords)
		}

		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		held := tenureOf(t, s, launch, epoch)
		w = waitOn(t, j.Job, time.Minute)
		renewEvery(t, s, launch, owner, epoch, time.Minute)
		if got, want := w.answer(t, "a person holding the browser"), refusalWords(j.boundary, "jane",
			held.TakenAt); got.Outcome != OutcomeStillHeld || len(got.Ends) != 0 || got.Next != want {
			t.Errorf("a wait while jane holds the browser answered %+v, want still_held in %q", got, want)
		}

		w = waitOn(t, j.Job, time.Minute)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		j.Report(reportOf(epoch, 1, 1))
		ended := tenureOf(t, s, launch, epoch)
		if got := w.answer(t, "the hold ending under it"); got.Outcome != OutcomeEnded || len(got.Ends) != 1 ||
			got.Ends[0].By != "jane" || !got.Ends[0].From.Equal(ended.TakenAt) ||
			!got.Ends[0].To.Equal(ended.EndedAt) || got.Ends[0].EndedBy != coord.ControlReleased ||
			got.Next != browser.SnapshotWords {
			t.Errorf("a wait under jane's hold, released, answered %+v, want her end and %q", got,
				browser.SnapshotWords)
		}

		w = waitOn(t, j.Job, time.Minute)
		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		said := HandBack{Result: browser.HandBackCouldnt, Note: handedNote}
		if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputDelivered {
			t.Fatalf("kim's hand-back was answered %s (%s), want %s", result, why, InputDelivered)
		}
		j.Report(reportOf(epoch, 0, 2))
		if got := w.answer(t, "a hold taken and handed back within it"); got.Outcome != OutcomeEnded ||
			len(got.Ends) != 1 || got.Ends[0].By != "kim" || got.Ends[0].EndedBy != coord.ControlHandedBack ||
			got.Ends[0].Result != browser.HandBackCouldnt || got.Ends[0].Note != handedNote {
			t.Errorf("a wait over kim's take and hand-back answered %+v, want her end, what she said and her note",
				got)
		}

		owner, epoch = take(t, s, launch, "lee")
		synctest.Wait()
		end(t, s, launch, owner, epoch, coord.ControlRevoked)
		j.Report(reportOf(epoch, 0, 3))
		owner, epoch = take(t, s, launch, "max")
		synctest.Wait()
		later := tenureOf(t, s, launch, epoch)
		w = waitOn(t, j.Job, time.Minute)
		if got, want := w.answer(t, "an end answered while a later hold lives"), refusalWords(j.boundary, "max",
			later.TakenAt); got.Outcome != OutcomeEnded || len(got.Ends) != 1 || got.Ends[0].By != "lee" ||
			got.Next != want {
			t.Errorf("a wait after lee's end, max holding the browser since, answered %+v, want lee's end at "+
				"once and %q", got, want)
		}
		w = waitOn(t, j.Job, time.Minute)
		renewEvery(t, s, launch, owner, epoch, time.Minute)
		if got := w.answer(t, "after every end was answered"); got.Outcome != OutcomeStillHeld ||
			len(got.Ends) != 0 {
			t.Errorf("a wait once every end was answered answered %+v, want still_held and none again", got)
		}

		w = waitOn(t, j.Job, time.Minute)
		j.Close(false)
		if got := w.answer(t, "the job closed under it"); got.Outcome != OutcomeUnavailable ||
			got.Next != unknownWords {
			t.Errorf("a wait whose job closed under it answered %+v, want unavailable in %q", got, unknownWords)
		}

		var none *Job
		w = waitOn(t, none, time.Minute)
		if got := w.answer(t, "a job its node follows no control for"); got.Outcome != OutcomeNotTaken ||
			got.Ends == nil || got.Next != untakableWords {
			t.Errorf("a wait where no control is followed answered %+v, want not_taken at once in %q", got,
				untakableWords)
		}
	})
}

// A WAIT TELLS THE BOX BEFORE IT ANSWERS THE MODEL: a wait that answers an end
// has queued told for its epoch, after the end's ended, and woken the hub, by
// the time the answer is back, so the box drops that end rather than tell it
// again at the model's next call; and the hub's next poll carries both.
//
// Mutations, each red: queue no told; queue it without waking the hub.
func TestAWaitTellsTheBoxBeforeItAnswersTheModel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		w := waitOn(t, j.Job, time.Minute)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		words := endWords(j.boundary, tenureOf(t, s, launch, epoch))
		time.Sleep(HoldReportWait - time.Nanosecond)
		synctest.Wait()
		wakes := j.wakes.Load()
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "jane's end"); got.Outcome != OutcomeEnded || len(got.Ends) != 1 {
			t.Fatalf("the wait answered %+v, want jane's end", got)
		}
		if p := pollOf(t, j); !sameCommands(p.Commands, []browser.Command{endedOf(1, epoch, words),
			toldOf(2, epoch)}) || j.wakes.Load() != wakes+1 {
			t.Errorf("as the wait answered the job held %+v, its hub woken %d times since, want epoch %d's ended "+
				"then its told, woken once", p.Commands, j.wakes.Load()-wakes, epoch)
		}
	})
}

// A WAIT CARRIES THE TABS THE BOX REPORTED OF THE END: an end is answered
// once its box's report is in, with the tabs it names opened and closed and
// the count of the rest, its told queued after the report and before the
// answer; with no report it is answered at HoldReportWait past the end and not
// a nanosecond before, its tabs null; and a report that came before the end
// was read is answered with it at the end.
//
// Mutations, each red: answer at the end without waiting for the report;
// carry no tabs; queue the told at the end.
func TestAWaitCarriesTheTabsTheBoxReportedOfTheEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		want := &Tabs{Opened: []Tab{{Title: "Opened by jane", Origin: "https://opened.example"}},
			Closed: []Tab{{Title: "Closed by jane", Origin: "https://closed.example"}}, More: 3}

		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		w := waitOn(t, j.Job, time.Minute)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		time.Sleep(HoldReportWait / 2)
		if w.answered() {
			t.Fatalf("an end whose report had not come was answered at once: %+v", w.got)
		}
		if told := slices.ContainsFunc(pollOf(t, j).Commands, func(c browser.Command) bool {
			return c.Kind == browser.CommandTold
		}); told {
			t.Errorf("a told was queued for an end no wait had answered yet")
		}
		j.Report(tabbed(epoch, 1))
		if got := w.answer(t, "jane's end, reported"); len(got.Ends) != 1 || got.Ends[0].Tabs == nil ||
			!sameTabs(*got.Ends[0].Tabs, *want) {
			t.Errorf("jane's reported end was answered %+v, want its tabs %+v", got, want)
		}

		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		w = waitOn(t, j.Job, time.Minute)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		time.Sleep(HoldReportWait - time.Nanosecond)
		if w.answered() {
			t.Fatalf("an end never reported was answered before HoldReportWait: %+v", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "kim's end, never reported"); len(got.Ends) != 1 || got.Ends[0].Tabs != nil {
			t.Errorf("kim's unreported end was answered %+v, want it at HoldReportWait with no tabs", got)
		}

		owner, epoch = take(t, s, launch, "lee")
		synctest.Wait()
		j.Report(tabbed(epoch, 2))
		w = waitOn(t, j.Job, time.Minute)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		if got := w.answer(t, "lee's end, reported before it was read"); len(got.Ends) != 1 ||
			got.Ends[0].Tabs == nil || !sameTabs(*got.Ends[0].Tabs, *want) {
			t.Errorf("lee's end, reported before it was read, was answered %+v, want its tabs at once", got)
		}
	})
}

// A WAIT ANSWERS WITHIN A REPORT WAIT OF ITS BOUND: holds that end under a
// wait keep it waiting past its bound only for the first end not yet ready,
// which is ready HoldReportWait after it ended; it then answers the ends ready
// before the first that is not, oldest first, and leaves the rest untold for
// the next wait, which answers them once they are ready.
//
// Mutations, each red: answer every untold end at the bound, ready or not;
// wait past the bound until every end is ready.
func TestAWaitAnswersWithinAReportWaitOfItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		const bound = 30 * time.Second
		w := waitOn(t, j.Job, bound)
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		time.Sleep(bound - HoldReportWait)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		time.Sleep(HoldReportWait / 2)
		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		time.Sleep(HoldReportWait/2 - time.Nanosecond)
		if w.answered() {
			t.Fatalf("a wait answered %+v before its bound, with an end not yet ready", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "at the bound, jane's end ready and kim's not"); got.Outcome != OutcomeEnded ||
			len(got.Ends) != 1 || got.Ends[0].By != "jane" {
			t.Errorf("at its bound, jane's end ready and kim's not, a wait answered %+v, want jane's end alone", got)
		}
		w = waitOn(t, j.Job, bound)
		time.Sleep(HoldReportWait/2 - time.Nanosecond)
		if w.answered() {
			t.Fatalf("the next wait answered %+v before kim's end was ready", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "kim's end, once ready"); got.Outcome != OutcomeEnded || len(got.Ends) != 1 ||
			got.Ends[0].By != "kim" {
			t.Errorf("the next wait answered %+v, want kim's end once it was ready", got)
		}
	})
}

// A JOB CLOSED UNDER A WAIT ANSWERS ITS UNTOLD ENDS: kim's hand-back, which
// no report of the box's has readied nor HoldReportWait passed, keeps a wait
// waiting; the job's close answers it with her end and note, its tabs null,
// never unavailable, which would leave her note told to nobody.
//
// Mutation: answer a closed job unavailable first, its untold ends dropped.
func TestAJobClosedUnderAWaitAnswersItsUntoldEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "kim")
		synctest.Wait()
		said := HandBack{Result: browser.HandBackDone, Note: handedNote}
		if result, why := j.HandBack(t.Context(), owner, epoch, said); result != InputDelivered {
			t.Fatalf("kim's hand-back was answered %s (%s), want %s", result, why, InputDelivered)
		}
		w := waitOn(t, j.Job, time.Minute)
		if w.answered() {
			t.Fatalf("a wait answered %+v over kim's end, neither reported nor a report's wait old", w.got)
		}
		j.Close(false)
		if got := w.answer(t, "the job closed under it"); got.Outcome != OutcomeEnded || len(got.Ends) != 1 ||
			got.Ends[0].By != "kim" || got.Ends[0].Note != handedNote || got.Ends[0].Tabs != nil {
			t.Errorf("a wait whose job closed over kim's untold end answered %+v, want her end and note, no tabs",
				got)
		}
	})
}

// ENDS A WAIT ANSWERS WHILE THE LEASE IS UNREAD NAME NO HOLDER: kim's reported
// end, answered once jane's take, read live, has turned unread, says to take a
// fresh snapshot, never that jane still has the browser: the read that found
// her is a TTL old, and its word spent.
//
// Mutation: tell the last read's holder's refusal while the lease is unread.
func TestEndsAWaitAnswersWhileTheLeaseIsUnreadNameNoHolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "kim")
		synctest.Wait()
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		j.Report(reportOf(epoch, 0, 1))
		take(t, s, launch, "jane")
		synctest.Wait()
		s.fail(true)
		time.Sleep(coord.BrowserControlTTL)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil {
			t.Fatalf("a TTL past the read that found jane's take live the job states %+v, want no hold", hold)
		}
		got := waitOn(t, j.Job, time.Minute).answer(t, "kim's end, the lease unread")
		if got.Outcome != OutcomeEnded || len(got.Ends) != 1 || got.Ends[0].By != "kim" ||
			got.Next != browser.SnapshotWords {
			t.Errorf("a wait over kim's end while the lease is unread answered %+v, want her end and %q", got,
				browser.SnapshotWords)
		}
	})
}

// sameTabs reports whether a and b tell the same tabs.
func sameTabs(a, b Tabs) bool {
	return slices.Equal(a.Opened, b.Opened) && slices.Equal(a.Closed, b.Closed) && a.More == b.More
}

// A WAIT WHILE THE LEASE IS UNREAD ANSWERS UNAVAILABLE AT ITS BOUND: with the
// job's reads failing past a TTL from the last that found the hold live, the
// lease unread, a wait begun before is not answered as it turns, nor at all
// until its bound, and then answers unavailable, never still_held nor
// not_taken, since unknown is no end; and once a read lands finding the hold
// ended, a wait answers that end, its ended queued in the engine's words.
//
// Mutations, each red: answer still_held on an unread lease; answer
// not_taken on one; answer at the unread turn.
func TestAWaitWhileTheLeaseIsUnreadAnswersUnavailableAtItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		bound := coord.BrowserControlTTL + coord.BrowserControlTTL/2
		w := waitOn(t, j.Job, bound)
		s.fail(true)
		renewEvery(t, s, launch, owner, epoch, coord.BrowserControlTTL)
		synctest.Wait()
		if hold := holdOf(t, j); hold != nil || w.answered() {
			t.Fatalf("a TTL past the last good read the job states %+v, the wait answered %v %+v; want no "+
				"hold and the wait waiting", hold, w.answered(), w.got)
		}
		time.Sleep(bound - coord.BrowserControlTTL - time.Nanosecond)
		if w.answered() {
			t.Fatalf("a wait over an unread lease answered %+v before its bound", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "the lease unread at the bound"); got.Outcome != OutcomeUnavailable ||
			len(got.Ends) != 0 || got.Next != unknownWords {
			t.Errorf("a wait over an unread lease answered %+v at its bound, want unavailable in %q", got,
				unknownWords)
		}

		w = waitOn(t, j.Job, bound)
		s.fail(false)
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		j.Report(reportOf(epoch, 0, 1))
		got := w.answer(t, "a read landing on the end")
		words := endWords(j.boundary, tenureOf(t, s, launch, epoch))
		if got.Outcome != OutcomeEnded || len(got.Ends) != 1 || got.Ends[0].By != "jane" ||
			got.Ends[0].EndedBy != coord.ControlReleased {
			t.Errorf("a wait once a read landed on jane's end answered %+v, want her end", got)
		}
		if p := pollOf(t, j); !slices.ContainsFunc(p.Commands, func(c browser.Command) bool {
			return c.Kind == browser.CommandEnded && c.Epoch == epoch && c.Words == words
		}) {
			t.Errorf("the job queued %+v, want epoch %d's ended in the engine's words %q", p.Commands, epoch, words)
		}
	})
}

// A WAIT WHERE THE BOX CANNOT HOLD ANSWERS AT ONCE THAT NOBODY CAN TAKE IT, as
// a take is refused there: the newest check-in says the box's supervisor
// answers and none named the hold, as a helper of an older build says. A box
// not yet known waits: no check-in, the relay's own, its supervisor absent, or
// the newest absent again; so does one naming the hold. A wait in hand as the
// box first says it cannot hold is answered then; an end untold is answered
// first, once ready.
//
// Mutations, each red: drop the rule; read any check-in naming no hold as the
// rule, or any answering one; keep an answering check-in past an absent one;
// wake no wait at the check-in; answer the rule over an untold end.
func TestAWaitWhereTheBoxCannotHoldAnswersAtOnceThatNobodyCanTakeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c := controlsOn(t, s)
		j := open(t, c, uuid.New())
		synctest.Wait()
		absent := browser.Checkin{Supervisor: browser.SupervisorAbsent}
		answering := browser.Checkin{Supervisor: browser.SupervisorAnswering}
		untakable := func(got Ends) bool {
			return got.Outcome == OutcomeNotTaken && got.Ends != nil && len(got.Ends) == 0 && got.Next == untakableWords
		}

		w := waitOn(t, j.Job, time.Minute)
		j.Checkin(absent)
		if w.answered() {
			t.Fatalf("a wait answered %+v on the relay's own check-in, its supervisor absent", w.got)
		}
		j.Checkin(answering)
		if got := w.answer(t, "the box saying it cannot hold"); !untakable(got) {
			t.Errorf("a wait in hand as the box said it cannot hold answered %+v, want not_taken in %q", got,
				untakableWords)
		}
		if got := waitOn(t, j.Job, time.Minute).answer(t, "a box that cannot hold"); !untakable(got) {
			t.Errorf("a wait on a box that cannot hold answered %+v, want not_taken at once in %q", got,
				untakableWords)
		}
		j.Checkin(absent)
		w = waitOn(t, j.Job, time.Minute)
		time.Sleep(time.Minute - time.Nanosecond)
		if w.answered() {
			t.Fatalf("a wait answered %+v before its bound, the newest check-in's supervisor absent", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "the supervisor absent again"); got.Next != notTakenWords {
			t.Errorf("a wait, the newest check-in's supervisor absent, answered %+v, want not_taken in %q at "+
				"its bound", got, notTakenWords)
		}

		holds := open(t, c, uuid.New())
		synctest.Wait()
		holds.Checkin(browser.Checkin{Supervisor: browser.SupervisorAnswering, Plays: []browser.Play{browser.PlayHold}})
		holds.Checkin(answering)
		w = waitOn(t, holds.Job, time.Minute)
		time.Sleep(time.Minute - time.Nanosecond)
		if w.answered() {
			t.Fatalf("a wait on a box that named the hold answered %+v before its bound", w.got)
		}
		time.Sleep(time.Nanosecond)
		if got := w.answer(t, "a box that named the hold"); got.Next != notTakenWords {
			t.Errorf("a wait on a box that named the hold answered %+v, want not_taken in %q at its bound", got,
				notTakenWords)
		}

		launch := uuid.New()
		ended := open(t, c, launch)
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		ended.Checkin(answering)
		w = waitOn(t, ended.Job, time.Minute)
		if w.answered() {
			t.Fatalf("a wait answered %+v over jane's untold end, not yet ready", w.got)
		}
		time.Sleep(HoldReportWait)
		if got := w.answer(t, "jane's end, where the box cannot hold"); got.Outcome != OutcomeEnded ||
			len(got.Ends) != 1 || got.Ends[0].By != "jane" {
			t.Errorf("a wait over jane's untold end, the box unable to hold, answered %+v, want her end", got)
		}
		if got := waitOn(t, ended.Job, time.Minute).answer(t, "once told"); !untakable(got) {
			t.Errorf("a wait once jane's end was told answered %+v, want not_taken at once in %q", got,
				untakableWords)
		}
	})
}
