package sandbox

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
)

// rigRun is the tail rig's run under another turn and launch, in the same box.
func rigRun(t *testing.T, rig *tailRig, turn string) PendingRun {
	t.Helper()
	run, _, err := rig.pending.Get(t.Context(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	run.TurnID, run.LaunchID = turn, "launch-"+turn
	return run
}

// advanceAndWait has feeds advance run, charged held, and waits for the read
// it starts to end: its charge made, or the reading let go.
func advanceAndWait(t *testing.T, feeds *LiveFeeds, rig *tailRig, run PendingRun, held int64) {
	t.Helper()
	rig.runner.LiveHeld.Store(held)
	before := rig.runner.Advances()
	feeds.Advance(run)
	eventually(t, func() bool {
		feeds.mu.Lock()
		feed := feeds.feeds[feedKey{run.TurnID, run.LaunchID}]
		feeds.mu.Unlock()
		if rig.runner.Advances() == before {
			return false
		}
		if feed == nil {
			return true
		}
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return feed.inflight == nil
	}, "the reading's advance never ended")
}

// keptReadings is the turns of the readings feeds keeps, sorted.
func keptReadings(feeds *LiveFeeds) []string {
	feeds.mu.Lock()
	defer feeds.mu.Unlock()
	var turns []string
	for key := range feeds.feeds {
		turns = append(turns, key.turn)
	}
	slices.Sort(turns)
	return turns
}

// poolOf is what feeds' readings and counts are charged, summed as kept and
// as the pool keeps the sum, and how many readings it dropped.
func poolOf(feeds *LiveFeeds) (kept, sum int64, dropped int) {
	feeds.mu.Lock()
	defer feeds.mu.Unlock()
	for _, feed := range feeds.feeds {
		kept += feed.charged
	}
	for _, c := range feeds.counts {
		kept += c.charged
	}
	return kept, feeds.charged, feeds.dropped
}

// nodeReadings is a node's readings of its runs off manager, for a waiter
// under test, against no budget: a capped run is counted off them
// ([LiveFeeds.Count]).
func nodeReadings(t *testing.T, manager func() *Manager) *LiveFeeds {
	t.Helper()
	feeds := NewLiveFeeds(t.Context(), LiveFeedsOptions{Sets: oneSet(), Manager: manager})
	t.Cleanup(feeds.Stop)
	return feeds
}

// byteFeeds is a node's readings against a budget of budget bytes, on clock,
// telling meter of each it drops.
func byteFeeds(t *testing.T, rig *tailRig, clock *stepClock, meter ReadingMeter, budget int64) *LiveFeeds {
	t.Helper()
	feeds := startLiveFeeds(t.Context(), LiveFeedsOptions{
		Sets:    oneSet(),
		Manager: func() *Manager { return rig.manager }, Now: clock.now,
		Budget: func() int64 { return budget }, Meter: meter,
	}, make(chan time.Time))
	t.Cleanup(feeds.Stop)
	return feeds
}

// THE READINGS ARE CHARGED WHAT THEY HOLD, AND THE LEAST RECENTLY ADVANCED GO
// FIRST, ONLY UNTIL THE POOL FITS: after each read a reading is charged what
// it then holds, in place of its last charge; past the budget, the readings
// advanced longest ago are let go, by their bytes, not their count, and none
// once the rest fit; the pool never stands over its budget, and each reading
// let go is counted and told to the meter.
//
// Mutations, each red: charge a reading by count, or add each read's charge
// to its last; drop the reading made first, the newest or a random one; drop
// down to a count, or one too many; leave the pool over its budget; count or
// tell the meter of none.
func TestTheReadingsAreChargedWhatTheyHoldLeastRecentlyAdvancedGoingFirst(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	meter := &dropCounter{}
	clock := &stepClock{at: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, meter, 100)
	a, b, c, d := rigRun(t, rig, "a"), rigRun(t, rig, "b"), rigRun(t, rig, "c"), rigRun(t, rig, "d")
	step := func(run PendingRun, held int64, kept []string, sum int64, dropped int) {
		t.Helper()
		clock.advance(LiveReuse + time.Second)
		advanceAndWait(t, feeds, rig, run, held)
		got := keptReadings(feeds)
		each, total, n := poolOf(feeds)
		if !slices.Equal(got, kept) || each != sum || total != sum || n != dropped ||
			meter.dropped.Load() != int64(dropped) {
			t.Fatalf("after %s was charged %d of a budget of 100, the node keeps %v charged %d (the pool's sum "+
				"%d) with %d dropped and %d told; want %v charged %d with %d dropped", run.TurnID, held, got, each,
				total, n, meter.dropped.Load(), kept, sum, dropped)
		}
		if total > 100 {
			t.Fatalf("the pool stands at %d bytes, over its budget of 100", total)
		}
	}

	step(a, 40, []string{"a"}, 40, 0)
	step(b, 40, []string{"a", "b"}, 80, 0)
	step(a, 40, []string{"a", "b"}, 80, 0) // charged anew, not added
	step(c, 30, []string{"a", "c"}, 70, 1) // b, advanced longest ago, goes
	step(d, 10, []string{"a", "c", "d"}, 80, 1)
	step(a, 90, []string{"a", "d"}, 100, 2) // c goes; with it gone the rest fit
}

// A READING THAT ALONE HOLDS PAST THE BUDGET IS LET GO ITSELF: no others are
// dropped to make room for what could never fit, and it is counted.
//
// Mutations, each red: keep it and drop the others; keep it over the budget;
// count none.
func TestAReadingThatAloneHoldsPastTheBudgetIsLetGoItself(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	meter := &dropCounter{}
	clock := &stepClock{at: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}
	feeds := byteFeeds(t, rig, clock, meter, 100)
	a, b := rigRun(t, rig, "a"), rigRun(t, rig, "b")

	advanceAndWait(t, feeds, rig, a, 30)
	clock.advance(LiveReuse + time.Second)
	advanceAndWait(t, feeds, rig, b, 120)

	got := keptReadings(feeds)
	_, sum, dropped := poolOf(feeds)
	if !slices.Equal(got, []string{"a"}) || sum != 30 || dropped != 1 || meter.dropped.Load() != 1 {
		t.Errorf("a reading charged 120 of a budget of 100 left the node keeping %v charged %d, %d dropped and "+
			"%d told; want it let go itself, a kept at 30, one dropped", got, sum, dropped, meter.dropped.Load())
	}
}

// dropCounter is a [ReadingMeter] counting the readings it is told of, and
// the times the counts alone passed the budget.
type dropCounter struct{ dropped, over atomic.Int64 }

func (d *dropCounter) ReadingDropped() { d.dropped.Add(1) }

func (d *dropCounter) CountsOverBudget() { d.over.Add(1) }

// A COLLECTION TAKES ITS RUN'S READING, MOVED: the reading its waiter's polls
// advanced is handed over once the read in flight has ended, the node keeps
// it no longer, and a second take finds none, so no read of the node's and
// the collection's ever touch one reading at once.
//
// Mutations, each red: hand the reading over while a read is still in it;
// keep it among the node's readings after the take.
func TestACollectionTakesItsRunsReadingMoved(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	feeds := NewLiveFeeds(t.Context(), LiveFeedsOptions{Manager: func() *Manager { return rig.manager }, Sets: oneSet()})
	t.Cleanup(feeds.Stop)
	run := rigRun(t, rig, "t9")
	advanceAndWait(t, feeds, rig, run, 0)

	gate := make(chan struct{})
	rig.runner.mu.Lock()
	rig.runner.LiveGate = gate
	rig.runner.mu.Unlock()
	// Past LiveReuse by the node's own clock, so the poll starts a read.
	feeds.mu.Lock()
	feed := feeds.feeds[feedKey{run.TurnID, run.LaunchID}]
	feeds.mu.Unlock()
	feed.mu.Lock()
	feed.readAt = feed.readAt.Add(-2 * LiveReuse)
	feed.mu.Unlock()
	feeds.Advance(run)
	eventually(t, func() bool { return rig.runner.Waiting() == 1 }, "the second advance never began its read")

	reading := feeds.Take(run)
	if waiting := rig.runner.Waiting(); waiting != 0 {
		t.Errorf("the reading was handed over with %d reads still in it", waiting)
	}
	if reading == nil {
		t.Fatal("the collection took no reading of a run the node advanced")
	}
	if got := keptReadings(feeds); len(got) != 0 {
		t.Errorf("after the take the node still keeps the readings of %v", got)
	}
	if again := feeds.Take(run); again != nil {
		t.Error("a second take found the reading the first one moved")
	}
	close(gate)
}

// readingsSpy records what a waiter asks of the node's readings.
type readingsSpy struct {
	mu    sync.Mutex
	calls []string
}

func (s *readingsSpy) Advance(run PendingRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "advance "+run.TurnID)
}

func (s *readingsSpy) Forget(turnID, _ string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "forget "+turnID)
}

func (*readingsSpy) Count(context.Context, PendingRun) (RequestCount, error) {
	return RequestCount{}, nil
}

func (*readingsSpy) Uncount(string, string) {}

func (s *readingsSpy) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// A RUN'S READING IS ADVANCED FROM ITS FIRST POLL UNTIL ITS COLLECTION, AND
// FORGOTTEN WHERE NONE WILL COME: every poll that finds the job working, and
// every one that finds it done, or answered and in its harness's passes, advances
// it; a poll that finds the job lost with its engine forgets it.
//
// Mutations, each red: advance only a working job, or only once it is done;
// advance none answered; leave a lost job's reading to the sweep.
func TestARunsReadingIsAdvancedUntilItsCollection(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	spy := &readingsSpy{}
	rig.waiter.readings = spy
	rig.launch("t1")
	rig.tick()
	rig.runner.Finish(Result{Success: true})
	rig.tick()
	if got := spy.seen(); !slices.Equal(got, []string{"advance t1", "advance t1"}) {
		t.Errorf("polls of a working job, then of it done, asked %v; want it advanced at both", got)
	}

	answered := newWaiterRig(t)
	answeredSpy := &readingsSpy{}
	answered.waiter.readings = answeredSpy
	answered.launch("t3")
	state := JobFinishing
	answered.polls(&state)
	answered.finishesWithin(time.Hour)
	if fired := answered.tick(); fired != 1 {
		t.Fatalf("the premise: the poll fired %d, want the answer announced", fired)
	}
	if got := answeredSpy.seen(); !slices.Equal(got, []string{"advance t3"}) {
		t.Errorf("a poll of a job answered and in its passes asked %v; want its reading advanced", got)
	}

	lost := newWaiterRig(t)
	lostSpy := &readingsSpy{}
	lost.waiter.readings = lostSpy
	lost.launch("t2")
	lost.runner.Lose(Result{})
	lost.tick()
	if got := lostSpy.seen(); !slices.Equal(got, []string{"forget t2"}) {
		t.Errorf("a poll of a job lost with its engine asked %v; want its reading forgotten", got)
	}
}

// takerSpy hands each collection the one reading it holds, recording whose.
type takerSpy struct {
	reading LiveReading
	mu      sync.Mutex
	taken   []string
}

func (s *takerSpy) Take(run PendingRun) LiveReading {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taken = append(s.taken, run.TurnID)
	return s.reading
}

// A HOST'S COLLECTION GOES ON FROM THE RUN'S READING: the collection of a box
// on this node hands its runner the reading the node kept of the run, taken
// from the node's readings.
//
// Mutation: collect with no reading, and the runner reads the stream anew.
func TestAHostsCollectionGoesOnFromTheRunsReading(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	spy := &takerSpy{reading: rig.runner.Follow(RunHandle{}, redact.NewStageBuffers(1))}
	host, err := NewCoordinator(CoordinatorOptions{
		Fleet:   fleetOf(nil),
		Answers: rigAnswers(), Queue: rig.queue, Pending: rig.pending, Manager: rig.manager, Pushes: rig.pushes,
		Resume: &resumeSpy{}, Audience: &audienceSpy{}, Node: "node-a", Readings: spy,
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	t.Cleanup(host.Stop)
	host.endWait, host.endPoll = time.Second, 10*time.Millisecond
	run := rig.launchedBy("t1", "node-a")
	if _, won, err := rig.pending.ClaimForResume(t.Context(), "t1", CompletionTail(run.LaunchID),
		rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	AnswerBoxRead(ctx, host, BoxReadRequest{Version: BoxReadWireVersion, ID: "read-t1", Node: "node-a",
		TurnID: "t1", LaunchID: run.LaunchID, SandboxID: run.SandboxID, Read: BoxReadCollect})
	handles := rig.runner.Collected()
	if len(handles) != 1 {
		t.Fatalf("the host's read collected %d times; the case needs one collection", len(handles))
	}
	if handles[0].Reading != spy.reading {
		t.Errorf("the host's collection handed its runner the reading %v; want the run's, %v",
			handles[0].Reading, spy.reading)
	}
	if !slices.Equal(spy.taken, []string{"t1"}) {
		t.Errorf("the node's readings were taken for %v, want t1's once", spy.taken)
	}
}
