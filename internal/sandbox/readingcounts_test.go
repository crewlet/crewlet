package sandbox

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// feedCount is feeds' count of run, failing the case on an error.
func feedCount(t *testing.T, feeds *LiveFeeds, run PendingRun) RequestCount {
	t.Helper()
	got, err := feeds.Count(t.Context(), run)
	if err != nil {
		t.Fatalf("Count %s: %v", run.TurnID, err)
	}
	return got
}

// countsOf is how many counts feeds keeps apart from a reading, demoted, and
// how many it waits to land.
func countsOf(feeds *LiveFeeds) (kept, landing int) {
	feeds.mu.Lock()
	defer feeds.mu.Unlock()
	for _, c := range feeds.counts {
		if c.kept != nil {
			kept++
		}
		if c.demoting != nil {
			landing++
		}
	}
	return kept, landing
}

// landed waits for every demotion under way in feeds to land.
func landed(t *testing.T, feeds *LiveFeeds) {
	t.Helper()
	eventually(t, func() bool {
		_, landing := countsOf(feeds)
		return landing == 0
	}, "a demotion never landed")
}

// A CAPPED RUN'S READING IS DEMOTED TO ITS COUNT, NEVER DROPPED WHOLE: three
// capped runs whose readings hold 40 bytes each against a budget of 100 are
// each counted past their cap of 3; the reading advanced least recently is
// demoted to its count, charged the 5 bytes that holds, and the pool keeps
// within the budget; each count goes on from where it stood, so none begins a
// reading of its stream again; and a count the watch no longer asks about is
// let go and uncharged.
//
// Mutations, each red: let a counted reading go whole; leave the demoted
// count uncharged; keep a count past Uncount.
func TestACappedRunsReadingIsDemotedToItsCountNeverDroppedWhole(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	meter := &dropCounter{}
	clock := &stepClock{at: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, meter, 100)
	a, b, c := rigRun(t, rig, "a"), rigRun(t, rig, "b"), rigRun(t, rig, "c")
	rig.runner.LiveHeld.Store(40)
	rig.runner.CountHeld.Store(5)
	rig.runner.Show(RequestCount{Requests: 2})
	for _, run := range []PendingRun{a, b, c} {
		clock.advance(time.Second)
		if got := feedCount(t, feeds, run); got.Requests != 2 {
			t.Fatalf("%s counts %+v; want the 2 requests its stream shows", run.TurnID, got)
		}
	}
	landed(t, feeds)
	if got := keptReadings(feeds); !slices.Equal(got, []string{"b", "c"}) {
		t.Fatalf("the node keeps the readings of %v; want a's demoted, b's and c's kept", got)
	}
	if kept, sum, _ := poolOf(feeds); kept != 85 || sum != 85 {
		t.Fatalf("the pool is charged %d (its sum %d); want b and c at 40 and a's count at 5", kept, sum)
	}

	rig.runner.Show(RequestCount{Requests: 4})
	for _, run := range []PendingRun{a, b, c} {
		clock.advance(time.Second)
		if got := feedCount(t, feeds, run); !got.PastCap(3) {
			t.Fatalf("%s counts %+v under a cap of 3; want it past the cap", run.TurnID, got)
		}
		if _, sum, _ := poolOf(feeds); sum > 100 {
			t.Fatalf("the pool stands at %d bytes, over its budget of 100", sum)
		}
	}
	landed(t, feeds)
	if follows := rig.runner.Follows(); follows != 3 {
		t.Fatalf("the three counts began %d readings; want one each, none begun again", follows)
	}
	if _, demotions, keptReads := rig.runner.CountReads(); demotions == 0 || keptReads == 0 {
		t.Fatalf("%d demotions, %d reads of a demoted count; want a's count read on once demoted", demotions,
			keptReads)
	}

	feeds.Uncount(a.TurnID, a.LaunchID)
	kept, landing := countsOf(feeds)
	if each, sum, _ := poolOf(feeds); kept != 0 || landing != 0 || each != 80 || sum != 80 {
		t.Fatalf("after Uncount the node keeps %d demoted counts charged %d (its sum %d); want none, b and c "+
			"at 40", kept, each, sum)
	}
}

// COUNTS COME FIRST, AND ARE NEVER LET GO: past the budget the readings of
// runs nobody counts go first, the least recently advanced of them first,
// before any counted run's is demoted; and counts that alone hold past it are
// all kept, each still counted, the crossing said once.
//
// Mutations, each red: demote a counted reading while an uncounted one is
// kept; let a count go over budget; say the crossing at every fit, or never.
func TestCountsComeFirstAndAreNeverLetGo(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	meter := &dropCounter{}
	clock := &stepClock{at: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, meter, 100)
	a, b, c, u := rigRun(t, rig, "a"), rigRun(t, rig, "b"), rigRun(t, rig, "c"), rigRun(t, rig, "u")
	rig.runner.LiveHeld.Store(40)
	rig.runner.CountHeld.Store(60)
	rig.runner.Show(RequestCount{Requests: 4})
	count := func(runs ...PendingRun) {
		t.Helper()
		for _, run := range runs {
			clock.advance(time.Second)
			if got := feedCount(t, feeds, run); !got.PastCap(3) {
				t.Fatalf("%s counts %+v; want it counted past its cap of 3", run.TurnID, got)
			}
			landed(t, feeds)
		}
	}

	count(a)
	clock.advance(time.Second)
	advanceAndWait(t, feeds, rig, u, 40)
	count(b)
	// u, advanced after a, is the one nobody counts: it goes first.
	if got := keptReadings(feeds); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("the node keeps the readings of %v; want u's let go before any counted run's", got)
	}

	count(c, a, b, c)
	n, held, budget := feeds.CountsHeld()
	if n != 3 || held != 180 || budget != 100 {
		t.Fatalf("the node keeps %d counts holding %d of a budget of %d; want all three at 60", n, held, budget)
	}
	if got := keptReadings(feeds); len(got) != 0 {
		t.Fatalf("the node keeps the readings of %v with its counts over budget; want every one demoted", got)
	}
	if over := meter.over.Load(); over != 1 {
		t.Fatalf("the counts' crossing of the budget was said %d times; want once", over)
	}

	// BACK WITHIN THE BUDGET, then over it again: a second crossing.
	feeds.Uncount(a.TurnID, a.LaunchID)
	feeds.Uncount(b.TurnID, b.LaunchID)
	count(c)
	if over := meter.over.Load(); over != 1 {
		t.Fatalf("the crossing was said %d times with the counts back within the budget; want once", over)
	}
	count(a, b)
	if over := meter.over.Load(); over != 2 {
		t.Fatalf("two crossings of the budget were said %d times; want once each", over)
	}
}

// A DEMOTED COUNT IS THE COUNT UNTIL A READING MADE SINCE HAS COUNTED AS FAR:
// a's reading, demoted to its count, is begun again by its poll; once that
// reading stands where the count does, the count is its reading's again, the
// demoted one let go and uncharged.
//
// Mutation: keep reading the demoted count once its reading has caught up,
// and it is still kept and charged.
func TestADemotedCountIsTheCountUntilAReadingMadeSinceHasCountedAsFar(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	clock := &stepClock{at: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, &dropCounter{}, 50)
	a, b := rigRun(t, rig, "a"), rigRun(t, rig, "b")
	rig.runner.LiveHeld.Store(40)
	rig.runner.CountHeld.Store(5)
	rig.runner.Show(RequestCount{Requests: 2})
	clock.advance(time.Second)
	feedCount(t, feeds, a)
	clock.advance(time.Second)
	feedCount(t, feeds, b)
	landed(t, feeds)
	if kept, _ := countsOf(feeds); kept != 1 || !slices.Equal(keptReadings(feeds), []string{"b"}) {
		t.Fatalf("the premise: %d demoted counts, readings %v; want a's demoted", kept, keptReadings(feeds))
	}
	clock.advance(LiveReuse + time.Second)
	advanceAndWait(t, feeds, rig, a, 40)
	landed(t, feeds)
	_, _, readsBefore := rig.runner.CountReads()
	clock.advance(time.Second)
	feedCount(t, feeds, a)
	landed(t, feeds)
	feeds.mu.Lock()
	count := feeds.counts[feedKey{a.TurnID, a.LaunchID}]
	stillKept, charged := count.kept != nil, count.charged
	feeds.mu.Unlock()
	if _, _, readsAfter := rig.runner.CountReads(); stillKept || charged != 0 || readsAfter != readsBefore {
		t.Fatalf("with a's reading caught up, its demoted count is kept %v, charged %d, read %d more times; "+
			"want it let go for the reading", stillKept, charged, readsAfter-readsBefore)
	}
}

// A COUNT WHOSE RUN WAS TAKEN MEANWHILE BEGINS NO READING: a count waiting on
// its read when the run's collection takes the reading answers that the run
// is no longer counted, rather than reading its stream again from the first
// byte for nobody.
//
// Mutation: drop Count's check that the run is still counted, and a second
// reading is begun.
func TestACountWhoseRunWasTakenMeanwhileBeginsNoReading(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	clock := &stepClock{at: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, &dropCounter{}, 1<<20)
	a := rigRun(t, rig, "a")
	rig.runner.Show(RequestCount{Requests: 2})
	gate := make(chan struct{})
	rig.runner.LiveGate = gate
	counted := make(chan error, 1)
	go func() {
		_, err := feeds.Count(t.Context(), a)
		counted <- err
	}()
	eventually(t, func() bool { return rig.runner.Waiting() == 1 }, "the count never began its read")
	taken := make(chan LiveReading, 1)
	go func() { taken <- feeds.Take(a) }()
	eventually(t, func() bool {
		feeds.mu.Lock()
		defer feeds.mu.Unlock()
		_, ok := feeds.counts[feedKey{a.TurnID, a.LaunchID}]
		return !ok
	}, "the take never let the count go")
	close(gate)
	if err := <-counted; !errors.Is(err, errUncounted) {
		t.Fatalf("the count of a run taken meanwhile answered %v; want it no longer counted", err)
	}
	if reading := <-taken; reading == nil {
		t.Fatal("the collection took no reading")
	}
	if follows := rig.runner.Follows(); follows != 1 {
		t.Fatalf("%d readings were begun; want the one the collection took, none after", follows)
	}
}
