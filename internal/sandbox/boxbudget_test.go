package sandbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// memoryRoom is room of n bytes and no processors.
func memoryRoom(n int64) sandbox.BoxRoom { return sandbox.BoxRoom{Memory: n} }

// admitting starts an admission of needs that has to wait, returning the
// channel its admission lands on once it is in the queue.
func admitting(ctx context.Context, t *testing.T, b *sandbox.BoxBudget, needs sandbox.BoxRoom) <-chan *sandbox.BoxAdmission {
	t.Helper()
	queued, done := make(chan struct{}), make(chan *sandbox.BoxAdmission, 1)
	go func() {
		a, err := b.Admit(ctx, needs, nil, func() { close(queued) })
		if err != nil {
			done <- nil
			return
		}
		done <- a
	}()
	select {
	case <-queued:
	case a := <-done:
		t.Fatalf("an admission of %+v was let in at once (%v), want it to wait", needs, a)
	}
	return done
}

// A RUN THAT DOES NOT FIT WAITS IN ARRIVAL ORDER, AND A HEAVY ONE IS NEVER
// PASSED: a light launch arriving behind a heavy one waits behind it
// even where it would fit beside what is held, or in room given back too small
// for the heavy one, and both go in, in order, once there is room for it.
//
// Mutations, each red: admit an arrival that fits past a waiter; grant a
// waiter behind a head that does not fit; let a launch in past the room.
func TestARunThatDoesNotFitWaitsInOrderAndAHeavyOneIsNeverPassed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	first, err := b.Admit(ctx, memoryRoom(6), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Bind("box-1", "job-1")
	small, err := b.Admit(ctx, memoryRoom(2), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	small.Bind("box-2", "job-2")
	heavy := admitting(ctx, t, b, memoryRoom(8))
	light := admitting(ctx, t, b, memoryRoom(2))
	b.Release("box-2")
	if short := b.Short(); short != memoryRoom(4) || b.Held() != memoryRoom(6) {
		t.Errorf("with room for the light launch alone the head is %+v short and %+v held, want 4 and 6",
			short, b.Held())
	}
	b.Release("box-1")
	if a := <-heavy; a == nil || a.Holds() != memoryRoom(8) {
		t.Fatalf("the heavy launch was handed %v, want its 8", a)
	}
	if a := <-light; a == nil || a.Holds() != memoryRoom(2) {
		t.Fatalf("the light launch was handed %v, want its 2", a)
	}
	if b.Held() != memoryRoom(10) {
		t.Errorf("the budget holds %+v, want the room's 10", b.Held())
	}
	if _, err := b.Admit(ctx, memoryRoom(11), nil, nil); !errors.Is(err, sandbox.ErrBoxTooHeavy) {
		t.Errorf("a launch heavier than the room answered %v, want ErrBoxTooHeavy", err)
	}
}

// A WAITER THAT GIVES UP LETS THOSE BEHIND IT IN, and an admission given back
// unbound holds nothing.
//
// Mutation: keep a waiter that gave up in the queue, and it goes red.
func TestAWaiterThatGivesUpLetsThoseBehindItIn(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	held, err := b.Admit(t.Context(), memoryRoom(6), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gaveUp, cancel := context.WithCancel(t.Context())
	heavy := admitting(gaveUp, t, b, memoryRoom(8))
	light := admitting(t.Context(), t, b, memoryRoom(4))
	cancel()
	if a := <-heavy; a != nil {
		t.Fatalf("a cancelled admission was handed %v", a)
	}
	if a := <-light; a == nil || a.Holds() != memoryRoom(4) {
		t.Fatalf("the launch behind one that gave up was handed %v, want its 4", a)
	}
	held.Release()
	if b.Held() != memoryRoom(4) {
		t.Errorf("the budget holds %+v after an unbound admission was given back, want 4", b.Held())
	}
}

// WHAT RUNS HOLD IS DERIVED FROM THE NODE'S RUNS: a run whose box went
// without a release is healed by the next recount, the correction counted, and
// the launch waiting on it let in; a recount that agrees corrects nothing.
//
// Mutations, each red: keep a run the recount no longer lists; correct nothing
// for one.
func TestARecountHealsARunWhoseBoxWentWithoutARelease(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	a, err := b.Admit(t.Context(), memoryRoom(7), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box-lost", "job")
	waiting := admitting(t.Context(), t, b, memoryRoom(5))
	if got := b.Recount(b.Mark(), says("box-lost", "job", 7)); got != 0 {
		t.Errorf("a recount that agrees corrected %d", got)
	}
	if got := b.Recount(b.Mark(), nil); got != 7 {
		t.Errorf("a recount finding the run gone corrected %d, want its 7", got)
	}
	next := <-waiting
	if next == nil || next.Holds() != memoryRoom(5) {
		t.Fatalf("the launch waiting on the healed run was handed %v", next)
	}
	next.Bind("box-next", "job-next")
	if b.Held() != memoryRoom(5) {
		t.Errorf("the budget holds %+v, want the next run's 5", b.Held())
	}
}

// A RECOUNT LEAVES ALONE A BOX THAT MOVED AFTER ITS LISTING WAS ASKED FOR: a
// box bound since is not dropped for the listing missing it, and one released
// since is not put back for the listing still naming it.
//
// Mutation: apply the listing to a box moved after the mark, and it goes red.
func TestARecountLeavesAloneABoxThatMovedAfterItsListing(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	gone, err := b.Admit(t.Context(), memoryRoom(3), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	gone.Bind("box-gone", "job-gone")
	mark := b.Mark()
	fresh, err := b.Admit(t.Context(), memoryRoom(4), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Bind("box-fresh", "job-fresh")
	b.Release("box-gone")
	if got := b.Recount(mark, says("box-gone", "job-gone", 3)); got != 0 {
		t.Errorf("a recount from a listing older than two moves corrected %d", got)
	}
	if b.Held() != memoryRoom(4) {
		t.Errorf("the budget holds %+v, want the fresh box's 4", b.Held())
	}
	if got := b.Recount(b.Mark(), says("box-fresh", "job-fresh", 4)); got != 0 {
		t.Errorf("a recount from a listing that caught up corrected %d", got)
	}
}

// at is memory held in box for job, as a launch's attach binds it.
func at(t *testing.T, b *sandbox.BoxBudget, box, job string, memory int64) {
	t.Helper()
	a, err := b.Admit(t.Context(), memoryRoom(memory), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind(box, job)
}

// says is a listing whose one row has job in box, holding memory.
func says(box, job string, memory int64) map[string]sandbox.BoxHold {
	return map[string]sandbox.BoxHold{box: {Launch: job, Room: memoryRoom(memory)}}
}

// TWO RUNS TOO BIG FOR THE NODE TOGETHER TAKE TURNS: a run's next launch waits
// behind the one waiting for its memory, so that one must be let in by the end
// of its job alone, its box still kept for the run. Waiting for the box to go,
// each would wait for the other for good.
//
// Mutation: give nothing back when a job is over, and it goes red.
func TestTwoRunsTooBigForTheNodeTogetherTakeTurns(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	at(t, b, "box-1", "job-1", 7)
	second := admitting(t.Context(), t, b, memoryRoom(7))
	b.JobOver("box-1", "job-1")
	if b.Held() != memoryRoom(7) || b.Holds("box-1") != memoryRoom(0) {
		t.Fatalf("once the first job is over %+v is held, %+v of it by its box; want the waiting launch's 7 alone",
			b.Held(), b.Holds("box-1"))
	}
	(<-second).Bind("box-2", "job-2")
	next := admitting(t.Context(), t, b, memoryRoom(7))
	b.JobOver("box-2", "job-2")
	(<-next).Bind("box-1", "job-3")
	if b.Held() != memoryRoom(7) || b.Holds("box-1") != memoryRoom(7) {
		t.Errorf("the first run's next job holds %+v of the %+v held, want its 7 alone", b.Holds("box-1"), b.Held())
	}
}

// A JOB KNOWN OVER HOLDS NOTHING HOWEVER LONG ITS ROW READS AS RUNNING, nor does
// one whose box is gone: the row says so once its completion is claimed, which
// may be many passes later, and no recount before then gives its room back.
// The box's next job holds its own.
//
// Mutations, each red: forget a job's end at the recount after it; take the
// row's word over the budget's; remember no job for a box gone.
func TestAJobKnownOverHoldsNothingHoweverLongItsRowReadsAsRunning(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]func(*sandbox.BoxBudget){
		"over":         func(b *sandbox.BoxBudget) { b.JobOver("box", "job-1") },
		"its box gone": func(b *sandbox.BoxBudget) { b.Release("box") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := sandbox.NewBoxBudget(memoryRoom(10), nil)
			at(t, b, "box", "job-1", 7)
			over(b)
			for pass := range 3 {
				if got := b.Recount(b.Mark(), says("box", "job-1", 7)); got != 0 || b.Held() != memoryRoom(0) {
					t.Fatalf("pass %d corrected %d and holds %+v for a job already over, want nothing",
						pass, got, b.Held())
				}
			}
			if got := b.Recount(b.Mark(), says("box", "job-2", 4)); got != 4 || b.Held() != memoryRoom(4) {
				t.Errorf("the box's next job corrected %d and holds %+v, want its 4", got, b.Held())
			}
		})
	}
}

// A JOB'S END LEARNED BEFORE THE LISTING CAUGHT UP IS REMEMBERED: a recount from
// a listing older than the job knows nothing of it, and forgetting the job there
// would hold its memory again at the next.
//
// Mutation: forget a job no listing names whatever the listing's age, and it
// goes red.
func TestAJobsEndIsRememberedPastAListingOlderThanTheJob(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	b.Recount(b.Mark(), nil)
	mark := b.Mark()
	b.JobOver("box", "job")
	b.Recount(mark, nil)
	if got := b.Recount(b.Mark(), says("box", "job", 7)); got != 0 || b.Held() != memoryRoom(0) {
		t.Errorf("a recount corrected %d and holds %+v for a job already over, want nothing", got, b.Held())
	}
}

// A JOB SEEN AT WORK HOLDS ITS ROOM AGAIN, whatever was let in since it was said to
// be over, unless it was said so once more after the poll that saw it began: that
// poll's word is the older one. A listing asked for while the job read as over does
// not take the room back, and nothing is let in beside it until all of it fits.
//
// Mutations, each red: hold the room only where it fits, take the word of a poll
// older than the job's end, not count an end said again as one, or not count the
// job's return as a move of its box.
func TestAJobSeenAtWorkHoldsItsRoomAgain(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	job := sandbox.BoxHold{Launch: "job-1", Room: memoryRoom(7)}
	at(t, b, "box-1", "job-1", 7)
	b.JobOver("box-1", "job-1")
	at(t, b, "box-2", "job-2", 6)
	before := b.Mark()
	b.JobOver("box-1", "job-1")
	b.JobAtWork(before, "box-1", job)
	if held := b.Held(); held != memoryRoom(6) {
		t.Fatalf("a poll begun before the job was said over has %+v held, want the other job's 6", held)
	}

	listing := b.Mark()
	b.JobAtWork(listing, "box-1", job)
	if held := b.Held(); held != memoryRoom(13) {
		t.Fatalf("%+v is held with the job seen at work beside the other, want 13", held)
	}
	got := b.Recount(listing, says("box-2", "job-2", 6))
	if held := b.Held(); got != 0 || held != memoryRoom(13) {
		t.Fatalf("a listing older than the job's return corrected %d and has %+v held, want the 13 kept", got, held)
	}
	next := admitting(t.Context(), t, b, memoryRoom(4))
	b.Recount(b.Mark(), map[string]sandbox.BoxHold{"box-1": job, "box-2": {Launch: "job-2", Room: memoryRoom(6)}})
	if held := b.Held(); held != memoryRoom(13) {
		t.Fatalf("a recount has %+v held of the two jobs at work, want 13 and nothing let in", held)
	}
	b.JobOver("box-2", "job-2")
	b.JobOver("box-1", "job-1")
	if a := <-next; a == nil || a.Holds() != memoryRoom(4) {
		t.Fatalf("the waiting launch was handed %v once both jobs are over, want its 4", a)
	}
}

// A LATE WORD OF AN EARLIER JOB FREES NOTHING OF THE ONE AT WORK in the same
// box: a poll started before the box's next launch may answer after it.
//
// Mutations, each red: free what the box holds whichever job is said to be over,
// or hold a job's room again whichever one was.
func TestALateWordOfAnEarlierJobFreesNothingOfTheOneAtWork(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	at(t, b, "box", "job-2", 7)
	b.JobOver("box", "job-1")
	if b.Holds("box") != memoryRoom(7) {
		t.Errorf("the box holds %+v after a late word of its earlier job, want the 7 of the one at work", b.Holds("box"))
	}
	b.JobAtWork(b.Mark(), "box", sandbox.BoxHold{Launch: "job-1", Room: memoryRoom(9)})
	if held := b.Holds("box"); held != memoryRoom(7) {
		t.Errorf("an earlier job found at work late has the box hold %+v, want the later job's 7", held)
	}
	b.JobOver("box", "job-2")
	if b.Held() != memoryRoom(0) {
		t.Errorf("%+v is held once the job at work is over, want nothing", b.Held())
	}
}

// boxTold keeps what the budget last told its meter it holds, and all it corrected.
type boxTold struct {
	held      sandbox.BoxRoom
	corrected int64
}

func (m *boxTold) BoxWaited(bool, time.Duration) {}
func (m *boxTold) PodWaited(time.Duration)       {}
func (m *boxTold) BoxHeld(held sandbox.BoxRoom)  { m.held = held }
func (m *boxTold) BoxCorrected(bytes int64)      { m.corrected += bytes }

// A CORRECTION IS A MISS, never news: the runs at work from before the node
// started, found by its first count, are none, nor is a row saying the job it
// names is over, whose room goes on at once all the same. A job at work the budget
// did not hold is one.
//
// Mutations, each red: count the first count's finds, count a row's word that
// its job is over, count nothing found later, or let nobody in on a row's word.
func TestARecountCorrectsOnlyWhatTheBudgetMissed(t *testing.T) {
	t.Parallel()
	told := &boxTold{}
	b := sandbox.NewBoxBudget(memoryRoom(10), told)
	if b.Counted() {
		t.Fatal("the premise: a new budget reads as counted")
	}
	if got := b.Recount(b.Mark(), says("box-1", "job-1", 3)); got != 0 || b.Holds("box-1") != memoryRoom(3) || !b.Counted() {
		t.Fatalf("the first count corrected %d and holds %+v (counted %v), want the run's 3 held and nothing corrected",
			got, b.Holds("box-1"), b.Counted())
	}
	next := admitting(t.Context(), t, b, memoryRoom(8))
	if got := b.Recount(b.Mark(), says("box-1", "job-1", 0)); got != 0 || b.Held() != memoryRoom(8) {
		t.Fatalf("a row saying its job is over corrected %d and left %+v held, want nothing corrected and the "+
			"waiting launch's 8 alone", got, b.Held())
	}
	(<-next).Release()
	if got := b.Recount(b.Mark(), says("box-2", "job-2", 4)); got != 4 || b.Holds("box-2") != memoryRoom(4) {
		t.Errorf("a job at work the budget missed corrected %d and holds %+v, want its 4", got, b.Holds("box-2"))
	}
	if told.corrected != 4 || told.held != memoryRoom(4) {
		t.Errorf("the meter was told of %d corrected and %+v held, want 4 and 4", told.corrected, told.held)
	}
}

// A LAUNCH'S HOLD IS COUNTED ONCE between its row naming its box and the hold
// moving onto that box, in a box of its own and in one whose last job's end the
// budget missed: that one's room goes, as the miss it is.
//
// Mutation: hold the box the row names beside the admission, and the launch
// counts twice.
func TestARecountCountsALaunchOnceBeforeItsHoldIsBound(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ missed, corrected int64 }{
		"in a box of its own":           {},
		"in one whose release was lost": {missed: 3, corrected: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := sandbox.NewBoxBudget(memoryRoom(10), nil)
			b.Recount(b.Mark(), nil)
			if tc.missed > 0 {
				before, err := b.Admit(t.Context(), memoryRoom(tc.missed), nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				before.Bind("box", "job-1")
			}
			a, err := b.Admit(t.Context(), memoryRoom(6), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			a.OpenedAs("job-2")
			if got := b.Recount(b.Mark(), says("box", "job-2", 6)); got != tc.corrected || b.Held() != memoryRoom(6) {
				t.Errorf("before the bind a recount corrected %d and holds %+v, want %d and 6", got, b.Held(), tc.corrected)
			}
			a.Bind("box", "job-2")
			if got := b.Recount(b.Mark(), says("box", "job-2", 6)); got != 0 || b.Holds("box") != memoryRoom(6) || b.Held() != memoryRoom(6) {
				t.Errorf("once bound a recount corrected %d and holds %+v, want 0 and 6", got, b.Held())
			}
		})
	}
}

// AN ADMISSION GIVEN BACK SPEAKS FOR ITS LAUNCH NO MORE: where the row still
// names that launch at work, the recount counts by the row again.
//
// Mutation: leave a given-back admission among the granted ones, and the job's
// room is counted by nobody.
func TestARecountCountsByTheRowOnceAnAdmissionIsGivenBack(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	b.Recount(b.Mark(), nil)
	a, err := b.Admit(t.Context(), memoryRoom(6), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.OpenedAs("job")
	a.Release()
	if got := b.Recount(b.Mark(), says("box", "job", 6)); got != 6 || b.Holds("box") != memoryRoom(6) || b.Held() != memoryRoom(6) {
		t.Errorf("a recount corrected %d and holds %+v, want the row's 6 counted again", got, b.Held())
	}
}

// A NODE KEEPING NO MEMORY FOR ITS BOXES ADMITS EVERY LAUNCH AT ONCE and holds
// nothing.
func TestANodeKeepingNoRoomAdmitsEveryLaunch(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(sandbox.BoxRoom{}, nil)
	a, err := b.Admit(t.Context(), memoryRoom(1<<40), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Bind("box", "job")
	if b.Held() != memoryRoom(0) {
		t.Errorf("a budget with no room holds %+v", b.Held())
	}
}

// A RUN THAT WAITS FOR NOTHING IS LET IN ONLY WHERE THERE IS ROOM NOW, never past one that
// waits, and never by a budget that keeps no room and so can answer for none.
//
// Mutations, each red: let it past a waiter; admit it where no room is kept.
func TestARunThatWaitsForNothingIsLetInOnlyWhereThereIsRoom(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	first := b.AdmitNow(memoryRoom(6))
	if first == nil || b.Held() != memoryRoom(6) {
		t.Fatalf("an empty node let in %v and holds %+v, want 6", first, b.Held())
	}
	if a := b.AdmitNow(memoryRoom(5)); a != nil {
		t.Fatalf("5 more were let in beside 6 of 10: %v", a)
	}
	heavy := admitting(t.Context(), t, b, memoryRoom(8))
	if a := b.AdmitNow(memoryRoom(2)); a != nil {
		t.Fatalf("a run went past the one that waits: %v", a)
	}
	first.Release()
	if a := <-heavy; a == nil || b.Held() != memoryRoom(8) {
		t.Fatalf("given back, the room is %v and %+v is held; want the waiting run's 8", a, b.Held())
	}
	for name, none := range map[string]*sandbox.BoxBudget{"no room kept": sandbox.NewBoxBudget(sandbox.BoxRoom{}, nil), "no budget": nil} {
		if a := none.AdmitNow(memoryRoom(1)); a != nil {
			t.Errorf("%s: %v was let in", name, a)
		}
	}
}

// A RUN WAITS FOR WHICHEVER OF THE TWO IS SHORT: one whose memory fits waits for
// processors, one whose processors fit waits for memory, and what the head is short
// of names the one it lacks.
//
// Mutations, each red: judge a run by its memory alone; by its processors alone.
func TestARunWaitsForWhicheverRoomIsShort(t *testing.T) {
	t.Parallel()
	room := sandbox.BoxRoom{Memory: 10, CPU: 4000}
	for name, tc := range map[string]struct{ first, needs, short sandbox.BoxRoom }{
		"processors": {sandbox.BoxRoom{Memory: 2, CPU: 3500}, sandbox.BoxRoom{Memory: 2, CPU: 1000},
			sandbox.BoxRoom{CPU: 500}},
		"memory": {sandbox.BoxRoom{Memory: 9, CPU: 500}, sandbox.BoxRoom{Memory: 3, CPU: 500},
			sandbox.BoxRoom{Memory: 2}},
	} {
		b := sandbox.NewBoxBudget(room, nil)
		first, err := b.Admit(t.Context(), tc.first, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		first.Bind("box-1", "job-1")
		waiting := admitting(t.Context(), t, b, tc.needs)
		if short := b.Short(); short != tc.short {
			t.Errorf("%s: the waiting run is short of %+v, want %+v", name, short, tc.short)
		}
		b.Release("box-1")
		if a := <-waiting; a == nil || a.Holds() != tc.needs || b.Held() != tc.needs {
			t.Errorf("%s: the run was handed %v once the box went and %+v is held, want its %+v", name, a, b.Held(),
				tc.needs)
		}
	}
}

// PROCESSORS NOBODY COULD COUNT HOLD NOTHING BACK: on a machine whose cores were
// not read, runs are admitted by their memory alone, whatever they use.
//
// Mutation: take a room of no processors as none to give.
func TestUnreadCoresHoldNoRunBack(t *testing.T) {
	t.Parallel()
	b := sandbox.NewBoxBudget(memoryRoom(10), nil)
	for _, box := range []string{"box-1", "box-2"} {
		a, err := b.Admit(t.Context(), sandbox.BoxRoom{Memory: 5, CPU: 64000}, nil, func() {
			t.Errorf("%s waited for processors nobody counted", box)
		})
		if err != nil {
			t.Fatal(err)
		}
		a.Bind(box, "job of "+box)
	}
}

// A RUN THAT MAY NEED MORE THAN THE WHOLE ROOM IS GIVEN THE WHOLE OF IT, in the one
// it is past, so it runs alone rather than never.
//
// Mutations, each red: hold it to the room's memory alone; to a room of no
// processors.
func TestARunIsHeldToTheWholeRoom(t *testing.T) {
	t.Parallel()
	needs, room := sandbox.BoxRoom{Memory: 12, CPU: 9000}, sandbox.BoxRoom{Memory: 10, CPU: 4000}
	for _, tc := range []struct{ needs, room, want sandbox.BoxRoom }{
		{needs, room, room},
		{sandbox.BoxRoom{Memory: 3, CPU: 9000}, room, sandbox.BoxRoom{Memory: 3, CPU: 4000}},
		{sandbox.BoxRoom{Memory: 3, CPU: 500}, room, sandbox.BoxRoom{Memory: 3, CPU: 500}},
		{needs, memoryRoom(10), sandbox.BoxRoom{Memory: 10, CPU: 9000}},
	} {
		if got := tc.needs.Within(tc.room); got != tc.want {
			t.Errorf("%+v within %+v is %+v, want %+v", tc.needs, tc.room, got, tc.want)
		}
	}
}
