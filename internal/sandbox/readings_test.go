package sandbox

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

// advanceAndWait has feeds advance run and waits for the read it starts to end.
func advanceAndWait(t *testing.T, feeds *LiveFeeds, rig *tailRig, run PendingRun) {
	t.Helper()
	before := rig.runner.Advances()
	feeds.Advance(run)
	eventually(t, func() bool {
		feeds.mu.Lock()
		feed := feeds.feeds[feedKey{run.TurnID, run.LaunchID}]
		feeds.mu.Unlock()
		if feed == nil {
			return false
		}
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return feed.inflight == nil && rig.runner.Advances() > before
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

// THE READINGS KEPT ARE BOUNDED, THE LEAST RECENTLY ADVANCED DROPPED FIRST: a
// node keeps no more readings of its runs at once than its memory line sizes,
// and a new one past them lets go of the reading its waiter advanced longest
// ago, not the one made first, counting each it drops.
//
// Mutations, each red: keep a reading past the bound; drop the one made first
// or a random one; count none; tell the meter of none.
func TestTheReadingsKeptAreBoundedLeastRecentlyAdvancedFirst(t *testing.T) {
	t.Parallel()
	rig := newTailRig(t)
	meter := &dropCounter{}
	clock := &stepClock{at: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}
	feeds := startLiveFeeds(t.Context(), LiveFeedsOptions{
		Manager: func() *Manager { return rig.manager }, Now: clock.now, Readings: func() int { return 2 },
		Meter: meter,
	}, make(chan time.Time))
	t.Cleanup(feeds.Stop)
	a, b, c := rigRun(t, rig, "a"), rigRun(t, rig, "b"), rigRun(t, rig, "c")

	advanceAndWait(t, feeds, rig, a)
	clock.advance(LiveReuse + time.Second)
	advanceAndWait(t, feeds, rig, b)
	clock.advance(LiveReuse + time.Second)
	advanceAndWait(t, feeds, rig, a)
	clock.advance(LiveReuse + time.Second)
	advanceAndWait(t, feeds, rig, c)

	if got := keptReadings(feeds); !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("past a bound of two the node keeps the readings of %v; want a, advanced last but one, "+
			"and c, with b, advanced longest ago, dropped", got)
	}
	feeds.mu.Lock()
	dropped := feeds.dropped
	feeds.mu.Unlock()
	if dropped != 1 || meter.dropped.Load() != 1 {
		t.Errorf("the node counted %d readings dropped and told its meter of %d, want 1 each", dropped,
			meter.dropped.Load())
	}
}

// dropCounter is a [ReadingMeter] counting the readings it is told of.
type dropCounter struct{ dropped atomic.Int64 }

func (d *dropCounter) ReadingDropped() { d.dropped.Add(1) }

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
	feeds := NewLiveFeeds(t.Context(), LiveFeedsOptions{Manager: func() *Manager { return rig.manager }})
	t.Cleanup(feeds.Stop)
	run := rigRun(t, rig, "t9")
	advanceAndWait(t, feeds, rig, run)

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

func (s *readingsSpy) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// A RUN'S READING IS ADVANCED FROM ITS FIRST POLL UNTIL ITS COLLECTION, AND
// FORGOTTEN WHERE NONE WILL COME: every poll that finds the job working, and
// every one that finds it done, advances it; a poll that finds the job lost
// with its engine forgets it.
//
// Mutations, each red: advance only a working job, or only once it is done;
// leave a lost job's reading to the sweep.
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
	spy := &takerSpy{reading: rig.runner.Follow(RunHandle{})}
	host, err := NewCoordinator(CoordinatorOptions{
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
