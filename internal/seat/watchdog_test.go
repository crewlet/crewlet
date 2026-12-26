package seat

import (
	"context"
	"errors"
	"io"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// fakePulse is a duty whose beat and liveness the test sets directly.
type fakePulse struct {
	mu   sync.Mutex
	last time.Time
	live bool
}

func (p *fakePulse) Beat() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last, p.live
}

func (p *fakePulse) set(last time.Time, live bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last, p.live = last, live
}

func caught() (chan Stall, func(Stall)) {
	fired := make(chan Stall, 4)
	return fired, func(s Stall) { fired <- s }
}

// --- the threshold is not a knob -------------------------------------------

func TestTheThresholdIsTheSeatLeaseTTL(t *testing.T) {
	t.Parallel()
	// Not a config knob of its own. Past it the node is provably not the
	// owner, and letting the two drift is how a process gets to be
	// simultaneously "not the owner" and "still holding the mail".
	//
	// SO IT FOLLOWS THE LEASE THIS DEPLOYMENT IS RUNNING. Built from the
	// shipped constant it WAS the drift the rule forbids, on every
	// deployment that set coordination.lease_ttl_seconds or adopted a
	// peer's: a node leasing its seats for twenty seconds went on holding
	// their mail for forty-five, and one leasing them for two minutes was
	// killed while it still provably owned them.
	for _, ttl := range []time.Duration{20 * time.Second, 2 * time.Minute} {
		if got := NewWatchdog(ttl).Threshold(); got != ttl {
			t.Errorf("a host leasing its seats for %s watches to %s, so it is "+
				"either holding mail it does not own or being killed while it "+
				"does", ttl, got)
		}
	}
	// AND A CALLER WITH NO HOST TO ASK gets the shipped lease, which is
	// what such a host would have resolved to itself.
	if got := NewWatchdog(0).Threshold(); got != SeatLeaseTTL {
		t.Fatalf("threshold = %s, want the seat lease TTL (%s)", got, SeatLeaseTTL)
	}
}

func TestPollIsACeilingScaledToTheThreshold(t *testing.T) {
	t.Parallel()
	// A poll slower than the threshold turns the deadline into a suggestion.
	// At production scale the ceiling applies instead — no point polling
	// nine times a second because the TTL is generous.
	cases := []struct {
		threshold time.Duration
		want      time.Duration
	}{
		{SeatLeaseTTL, WatchdogPollInterval},
		{45 * time.Second, time.Second},
		{500 * time.Millisecond, 100 * time.Millisecond},
		{50 * time.Millisecond, 10 * time.Millisecond},
	}
	for _, tc := range cases {
		w := newWatchdog(tc.threshold, nil, func(Stall) {})
		if w.poll != tc.want {
			t.Errorf("threshold %s: poll = %s, want %s", tc.threshold, w.poll, tc.want)
		}
		if w.poll > tc.threshold/WatchdogBeatsPerThreshold {
			t.Errorf("threshold %s: poll %s does not fit %d times inside it",
				tc.threshold, w.poll, WatchdogBeatsPerThreshold)
		}
	}
}

func TestTheHostBeatFitsFiveTimesInTheThreshold(t *testing.T) {
	t.Parallel()
	// The invariant a healthy node's life depends on. A beat slow relative
	// to the threshold makes a perfectly healthy process report itself
	// stalled — invisible at the shipped values (45 s vs 1 s) and lethal to
	// anyone who lowers the lease TTL, so it is enforced by construction
	// rather than documented.
	f := newFleet(t)
	cases := []struct {
		ttl       time.Duration
		heartbeat time.Duration
	}{
		{SeatLeaseTTL, HeartbeatInterval},
		{45 * time.Second, 15 * time.Second},
		{3 * time.Second, time.Second},
		{500 * time.Millisecond, 200 * time.Millisecond},
		{50 * time.Millisecond, 10 * time.Millisecond},
	}
	for _, tc := range cases {
		h := f.newHost("node-a", Config{TTL: tc.ttl, HeartbeatInterval: tc.heartbeat})
		beat := h.beatInterval()
		if beat > tc.ttl/WatchdogBeatsPerThreshold {
			t.Errorf("ttl %s: beat %s does not fit %d times inside the threshold",
				tc.ttl, beat, WatchdogBeatsPerThreshold)
		}
		// HALF THE HEARTBEAT at most, which is also never slower than
		// the pass it proves: the pass runs a beat inside the heartbeat
		// ([Host.renewPeriod]), and a beat over half of it would leave
		// the pass less than a beat after the one before.
		if 2*beat > tc.heartbeat {
			t.Errorf("ttl %s: beat %s is more than half the heartbeat (%s)",
				tc.ttl, beat, tc.heartbeat)
		}
		if beat <= 0 {
			t.Errorf("ttl %s: beat %s must be positive", tc.ttl, beat)
		}
	}
}

func TestTheExitCodeIsDistinct(t *testing.T) {
	t.Parallel()
	// So an orchestrator's restart log says what happened rather than
	// blending into every other non-zero exit.
	switch WatchdogExitCode {
	case 0, 1, 2:
		t.Fatalf("exit code %d is indistinguishable from an ordinary failure", WatchdogExitCode)
	}
}

// --- what fires and what does not ------------------------------------------

func TestAHealthyDutyIsNeverKilled(t *testing.T) {
	t.Parallel()
	// The failure that would matter most: a watchdog that fires on a
	// perfectly healthy process.
	clock := newClock()
	fired, onStall := caught()
	w := newWatchdog(time.Minute, clock.Now, onStall)
	pulse := &fakePulse{}
	w.Watch("seat-heartbeat", pulse)

	for range 20 {
		pulse.set(clock.Now(), true)
		clock.Advance(WatchdogBeatInterval)
		if !w.check() {
			t.Fatal("the watchdog stopped watching a healthy duty")
		}
	}
	if len(fired) != 0 {
		t.Fatalf("fired %d times on a healthy duty", len(fired))
	}
}

func TestAStalledDutyEndsTheProcess(t *testing.T) {
	t.Parallel()
	// The whole remedy: a wedged-but-alive node cannot be signalled out of
	// the stall, because the code that would handle the signal is the code
	// that is stuck. Exiting is the one move available, and it removes an
	// actor that would otherwise wake up holding seats a peer now owns.
	clock := newClock()
	fired, onStall := caught()
	w := newWatchdog(time.Minute, clock.Now, onStall)
	pulse := &fakePulse{}
	pulse.set(clock.Now(), true)
	w.Watch("seat-heartbeat", pulse)

	clock.Advance(time.Minute + time.Second)
	if w.check() {
		t.Fatal("the watchdog kept watching after firing")
	}
	stall := <-fired
	if stall.Duty != "seat-heartbeat" || stall.Lag != time.Minute+time.Second || stall.Threshold != time.Minute {
		t.Fatalf("stall = %+v, want the seat heartbeat 61s past a 60s threshold", stall)
	}
}

func TestTheWatchdogFiresOnlyOnce(t *testing.T) {
	t.Parallel()
	// It ends the process, so "again" is meaningless — but the loop must
	// not spin re-firing while a test seam keeps the process alive.
	clock := newClock()
	fired, onStall := caught()
	w := newWatchdog(time.Minute, clock.Now, onStall)
	pulse := &fakePulse{}
	pulse.set(clock.Now(), true)
	w.Watch("seat-heartbeat", pulse)

	clock.Advance(2 * time.Minute)
	for range 4 {
		w.check()
	}
	if len(fired) != 1 {
		t.Fatalf("fired %d times, want once", len(fired))
	}
}

func TestALiveDutyThatHasNeverBeatenIsNotShot(t *testing.T) {
	t.Parallel()
	// Registered but not yet running is not wedged. Reading an unset beat
	// as "stalled since the epoch" would kill a process for starting up.
	clock := newClock()
	fired, onStall := caught()
	w := newWatchdog(time.Minute, clock.Now, onStall)
	w.Watch("seat-heartbeat", &fakePulse{live: true})

	clock.Advance(time.Hour)
	if !w.check() {
		t.Fatal("the watchdog gave up on a duty that had simply not started yet")
	}
	if len(fired) != 0 {
		t.Fatal("a duty that never beat was shot for it")
	}
}

func TestAWatchdogWithNothingToWatchStandsDown(t *testing.T) {
	t.Parallel()
	// There is nothing whose stall could hold a peer's mail, so there is
	// nothing to exit for. The safe direction is never an unprovoked exit.
	fired, onStall := caught()
	w := newWatchdog(time.Minute, newClock().Now, onStall)
	if w.check() {
		t.Fatal("a watchdog with no duties kept watching")
	}
	if len(fired) != 0 {
		t.Fatal("a watchdog with no duties fired")
	}
}

// --- a GONE duty is not a WEDGED one ---------------------------------------

func TestAStoppedHostStandsTheWatchdogDown(t *testing.T) {
	t.Parallel()
	// The distinction the whole mechanism turns on. From the watcher, "the
	// duty is wedged" and "the duty is gone" look identical — the beat
	// simply stops refreshing — and they are opposite situations. A wedged
	// duty is still alive inside a live process holding a peer's mail,
	// which is the entire justification for exiting; a duty that was shut
	// down took its work with it.
	//
	// Getting this wrong is not a subtle bug: every engine that is
	// abandoned rather than stopped arms a suicide timer that fires one
	// lease TTL later on a perfectly healthy process. It once killed this
	// repo's own test suite at 63%, exit code 75.
	f := newFleet(t)
	clock := newClock()
	fired, onStall := caught()
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), Clock: clock.Now,
		SweepInterval: time.Hour, HeartbeatInterval: time.Hour,
	})
	w := newWatchdog(time.Minute, clock.Now, onStall)
	w.Watch("seat-heartbeat", h)

	h.Start(f.ctx)
	if !w.check() {
		t.Fatal("the watchdog stood down on a running host")
	}

	h.Stop(f.ctx)
	clock.Advance(time.Hour) // the beat can never refresh again

	if w.check() {
		t.Fatal("a stopped host was mistaken for a wedged one")
	}
	if len(fired) != 0 {
		t.Fatal("the watchdog shot a process whose host had been shut down cleanly")
	}
}

func TestAHostThatNeverStartedIsNotWatched(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	clock := newClock()
	fired, onStall := caught()
	h := f.newHost("node-a", Config{Clock: clock.Now})
	w := newWatchdog(time.Minute, clock.Now, onStall)
	w.Watch("seat-heartbeat", h)

	clock.Advance(time.Hour)
	if w.check() {
		t.Fatal("a host that was never started kept the watchdog armed")
	}
	if len(fired) != 0 {
		t.Fatal("a host that was never started was shot for not beating")
	}
}

// --- the goroutine wiring --------------------------------------------------

func TestTheWatcherGoroutineFiresOnItsOwn(t *testing.T) {
	t.Parallel()
	// Everything above drives check() directly. This is the wiring: a real
	// ticker, on real time, with nothing prompting it.
	fired, onStall := caught()
	w := newWatchdog(50*time.Millisecond, nil, onStall)
	pulse := &fakePulse{}
	pulse.set(time.Now().Add(-time.Hour), true)
	w.Watch("seat-heartbeat", pulse)

	w.Start(context.Background())
	defer w.Stop()

	select {
	case stall := <-fired:
		if stall.Duty != "seat-heartbeat" {
			t.Fatalf("stall named %q", stall.Duty)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher slept through a duty that had not beaten in an hour")
	}
}

func TestWatchdogStartAndStopAreIdempotent(t *testing.T) {
	t.Parallel()
	_, onStall := caught()
	w := newWatchdog(time.Minute, nil, onStall)
	w.Watch("seat-heartbeat", &fakePulse{last: time.Now(), live: true})

	w.Start(context.Background())
	w.Start(context.Background()) // a second start is a no-op, not a second goroutine
	w.Stop()
	w.Stop()
}

func TestTheWatcherStopsWithItsContext(t *testing.T) {
	t.Parallel()
	_, onStall := caught()
	w := newWatchdog(time.Minute, nil, onStall)
	w.Watch("seat-heartbeat", &fakePulse{last: time.Now(), live: true})

	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)
	cancel()
	w.Stop() // returns only once the watcher goroutine has exited
}

// --- what the host's beat actually proves ----------------------------------

func TestAHealthyHostKeepsBeating(t *testing.T) {
	t.Parallel()
	// The beat ticks far faster than the pass it guards, so a healthy node
	// is never more than one tick behind.
	f := newFleet(t)
	h := f.newHost("node-a", Config{
		Seats: seatsNamed("ceo"), Clock: time.Now,
		HeartbeatInterval: 20 * time.Millisecond, SweepInterval: time.Hour, TTL: time.Minute,
	})
	h.Start(f.ctx)
	defer h.Stop(f.ctx)

	first, live := h.Beat()
	if !live {
		t.Fatal("a started host reported itself not running")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		next, _ := h.Beat()
		if next.After(first) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the heartbeat goroutine never proved it was turning")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// blockingRenew hangs the heartbeat pass the way a wedged store call, a
// deadlocked lock or a hook that never returns does.
type blockingRenew struct {
	coord.Backend
	release <-chan struct{}
}

func (b blockingRenew) Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if coord.IsSeatResource(resource) {
		select {
		case <-b.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

func TestAWedgedHeartbeatPassIsWhatTheWatchdogSees(t *testing.T) {
	t.Parallel()
	// The Go-specific half of the design. A stalled duty does not stall the
	// runtime here, so a watchdog that only proved "the scheduler still
	// runs Go code" would sleep through the one failure that matters: the
	// renewals stop, this node's seats move to a peer, and its queue client
	// — whose goroutines the stall never touched — stays attached and holds
	// their mail for as long as that session lives.
	f := newFleet(t)
	release := make(chan struct{})
	defer close(release)

	h := f.newHost("node-a", Config{
		Backend: blockingRenew{Backend: f.store, release: release},
		Seats:   seatsNamed("ceo"), Clock: time.Now,
		HeartbeatInterval: 10 * time.Millisecond, SweepInterval: time.Hour, TTL: time.Minute,
	})
	fired, onStall := caught()
	w := newWatchdog(150*time.Millisecond, nil, onStall)
	w.Watch("seat-heartbeat", h)

	h.Start(f.ctx)
	w.Start(f.ctx)
	defer func() {
		w.Stop()
		h.Stop(f.ctx) // the blocked renew returns on the loop's cancellation
	}()

	select {
	case stall := <-fired:
		if stall.Duty != "seat-heartbeat" || stall.Lag < 150*time.Millisecond {
			t.Fatalf("stall = %+v, want the seat heartbeat past its threshold", stall)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog slept through a heartbeat pass that never returned, so this " +
			"node's seats moved to a peer while it kept holding their mail")
	}
}

// watchedPass is a watchdog over h's heartbeat at threshold, on the clock of
// the bubble it is called in, with h's pulse as a started host's — live, and
// beaten now — and how many times it has fired. The loops Start spins would
// race the pass a case drives itself, so the host is marked running by hand.
func watchedPass(h *Host, threshold time.Duration) (*Watchdog, *atomic.Int32) {
	var fired atomic.Int32
	w := newWatchdog(threshold, time.Now, func(Stall) { fired.Add(1) })
	w.Watch("seat-heartbeat", h)
	h.mu.Lock()
	h.running = true
	h.mu.Unlock()
	h.stampBeat()
	return w, &fired
}

// unansweredRenews is a store that, once armed, answers no renewal: each waits
// out its read's whole bound — the case's to play, on its bubble's clock — and
// comes back unknown, as every renewal does on a node whose link to the broker
// is down, and has the case judge the watchdog as it returns.
type unansweredRenews struct {
	coord.Backend
	armed atomic.Bool
	bound func()
	judge func()
}

func (b *unansweredRenews) Renew(ctx context.Context, resource, owner string, epoch int64,
	ttl time.Duration) (bool, error) {

	if !b.armed.Load() {
		return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
	}
	b.bound()
	b.judge()
	return false, errors.Join(coord.ErrUnavailable, errors.New("the store did not answer the renew"))
}

// A PASS OF RENEWS NOBODY ANSWERS IS STILL TURNING, and the watchdog sees it
// so.
//
// An unanswered renew is held to its read's whole bound (five seconds), so a
// pass with the broker link down spends a bound per batch of [renewConcurrency]
// seats. Stamped only once the whole pass answered, bounds summing past the TTL
// read as a wedge and the watchdog ended a process doing its job. Here, on a
// bubble's clock: four batches at the floor TTL, twenty seconds against fifteen.
// Stamped as each renew is asked and answers, the beat is never older than one
// bound.
//
// Mutation: stamp the beat only once the pass is done (fires twenty seconds in).
func TestAPassOfUnansweredRenewsIsStillTurning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const ttl, bound = 15 * time.Second, 5 * time.Second
		const seats = 3*renewConcurrency + 1
		store := &unansweredRenews{Backend: memory.New(), bound: func() { time.Sleep(bound) }}
		h := holdingWith(t, Config{Backend: store, TTL: ttl}, seats)
		w, fired := watchedPass(h, ttl)
		var polling sync.Mutex // the renewals answer at once, and one goroutine at a time polls a watchdog
		store.judge = func() {
			polling.Lock()
			defer polling.Unlock()
			w.check()
		}

		store.armed.Store(true)
		start := time.Now()
		lost := h.Heartbeat(t.Context())
		if took := time.Since(start); took <= ttl || len(lost) != 1 {
			t.Fatalf("the premise: a pass of %d unanswered renewals took %v against a %v TTL "+
				"and dropped %v, want longer than the TTL and the one seat sent at it",
				seats, took, ttl, lost)
		}
		if n := fired.Load(); n != 0 {
			t.Fatalf("the watchdog fired on a pass whose every renew returned inside its %v "+
				"bound", bound)
		}
	})
}

// peerTookThem is a store that, once armed, answers every seat's renewal
// false: a peer holds every seat now.
type peerTookThem struct {
	coord.Backend
	armed atomic.Bool
}

func (b *peerTookThem) Renew(ctx context.Context, resource, owner string, epoch int64,
	ttl time.Duration) (bool, error) {

	if b.armed.Load() && coord.IsSeatResource(resource) {
		return false, nil
	}
	return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

// A PASS THAT DROPS ITS SEATS IS STILL TURNING, however long their teardowns
// take.
//
// Applying a renewal's answer can run a seat's release hook, which waits out
// the engine's own bound (five seconds on a lifecycle publish the stream will
// not acknowledge). Stamped only by the renewals, the beat stood still while
// answers were applied: twelve lost seats at the shipped TTL, sixty seconds of
// teardowns, read as a wedge at forty-five. Stamped as each answer is applied,
// the beat is never older than one teardown.
//
// Mutation: stamp the beat only as each renewal is asked and answers (fires
// fifty seconds in).
func TestAPassThatDropsItsSeatsIsStillTurning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const ttl, teardown, seats = SeatLeaseTTL, 5 * time.Second, 12
		store := &peerTookThem{Backend: memory.New()}
		var judge func()
		h := holdingWith(t, Config{Backend: store, TTL: ttl, Hooks: HookFuncs{
			Release: func(context.Context, placement.Seat, coord.Lease, ReleaseReason) error {
				time.Sleep(teardown)
				judge()
				return nil
			},
		}}, seats)
		w, fired := watchedPass(h, ttl)
		judge = func() { w.check() }

		store.armed.Store(true)
		start := time.Now()
		lost := h.Heartbeat(t.Context())
		if took := time.Since(start); took <= ttl || len(lost) != seats {
			t.Fatalf("the premise: a pass dropped %d of %d seats in %v against a %v TTL, "+
				"want every seat, in longer than the TTL", len(lost), seats, took, ttl)
		}
		if n := fired.Load(); n != 0 {
			t.Fatalf("the watchdog fired on a pass whose every teardown returned inside its %v",
				teardown)
		}
	})
}

// A HEALTHY DUTY IS NOT BEHIND, and its lag is not reported.
//
// The time since a turning duty's last beat is never zero, only shorter than
// a beat, so Lag reported it whole: every healthy node's /health carried a
// stall_lag_seconds under a second, the field documented as present only
// while the duty is behind, and a reader alerting on its presence fired on
// all of them. Behind is a missed beat: a last beat older than the beat
// interval the watchdog's own rule gives this threshold.
func TestADutyOnItsBeatReportsNoLag(t *testing.T) {
	t.Parallel()
	clock := newClock()
	_, onStall := caught()
	w := newWatchdog(SeatLeaseTTL, clock.Now, onStall)
	duty := &fakePulse{}
	w.Watch("seat-heartbeat", duty)

	beat := beatCeiling(SeatLeaseTTL)
	for _, since := range []time.Duration{0, beat / 2, beat - time.Millisecond, beat} {
		duty.set(clock.Now().Add(-since), true)
		if lag := w.Lag(); lag != 0 {
			t.Errorf("a duty that beat %s ago, inside its %s beat, reports %s behind: "+
				"a healthy node's health would carry the field", since, beat, lag)
		}
	}
	if !w.Beating() {
		t.Fatal("a live duty that has beaten is not counted as beating, so the " +
			"watchdog reads as guarding nothing")
	}
}

// A STALLED DUTY IS BEHIND, by the whole time since its last beat: the
// figure that climbs towards the threshold at which the watchdog ends the
// process, and the one a screen says before it does.
func TestAStalledDutyReportsTheTimeSinceItsLastBeat(t *testing.T) {
	t.Parallel()
	clock := newClock()
	fired, onStall := caught()
	w := newWatchdog(SeatLeaseTTL, clock.Now, onStall)
	duty := &fakePulse{}
	w.Watch("seat-heartbeat", duty)

	beat := beatCeiling(SeatLeaseTTL)
	duty.set(clock.Now(), true)
	clock.Advance(beat + time.Millisecond)
	if lag := w.Lag(); lag != beat+time.Millisecond {
		t.Fatalf("lag one beat and a millisecond after the last = %s, want %s: the "+
			"duty missed its beat", lag, beat+time.Millisecond)
	}
	clock.Advance(30 * time.Second)
	if lag, want := w.Lag(), beat+time.Millisecond+30*time.Second; lag != want {
		t.Fatalf("lag = %s, want %s, the whole time since the last beat", lag, want)
	}
	// Reporting it changes nothing about when the watchdog fires.
	if !w.check() {
		t.Fatal("the watchdog fired on a duty still inside its threshold")
	}
	select {
	case stall := <-fired:
		t.Fatalf("fired %+v inside the threshold", stall)
	default:
	}
}

// BEHIND IS MEASURED AGAINST THE BEAT THE HOST KEEPS, never a number of its
// own: the host beats at the same ceiling the watchdog reads a missed beat
// against, or faster where its pass is faster, so a host on its beat is never
// read as behind, at the shipped lease and at the tight ones somebody lowers
// it to.
func TestBehindIsMeasuredAgainstTheBeatTheHostKeeps(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	for _, tc := range []struct {
		ttl       time.Duration
		heartbeat time.Duration
	}{
		{SeatLeaseTTL, HeartbeatInterval},
		{3 * time.Second, time.Second},
		{500 * time.Millisecond, 200 * time.Millisecond},
		{50 * time.Millisecond, 10 * time.Millisecond},
	} {
		h := f.newHost("node-a", Config{TTL: tc.ttl, HeartbeatInterval: tc.heartbeat})
		w := newWatchdog(h.TTL(), nil, func(Stall) {})
		if beat := h.beatInterval(); beat > w.beat {
			t.Errorf("ttl %s: the host beats every %s and the watchdog reads a missed "+
				"beat past %s, so a host on its beat reads as behind", tc.ttl, beat, w.beat)
		}
	}
	// At the shipped lease the two are one number.
	if got := newWatchdog(SeatLeaseTTL, nil, func(Stall) {}).beat; got != WatchdogBeatInterval {
		t.Fatalf("beat at the shipped lease = %s, want %s", got, WatchdogBeatInterval)
	}
}

func TestBeatingIsALiveDutyThatHasBeaten(t *testing.T) {
	t.Parallel()
	w := newWatchdog(SeatLeaseTTL, nil, func(Stall) {})
	if w.Beating() {
		t.Fatal("a watchdog watching nothing reads as beating")
	}
	duty := &fakePulse{}
	w.Watch("seat-heartbeat", duty)
	duty.set(time.Time{}, true)
	if w.Beating() {
		t.Fatal("a duty that has not beaten yet reads as beating")
	}
	duty.set(time.Now(), false)
	if w.Beating() {
		t.Fatal("a duty that stopped reads as beating")
	}
	duty.set(time.Now(), true)
	if !w.Beating() {
		t.Fatal("a live duty that has beaten does not read as beating")
	}
}

func TestLagReportsHowFarBehindTheWorstDutyIs(t *testing.T) {
	t.Parallel()
	clock := newClock()
	_, onStall := caught()
	w := newWatchdog(time.Minute, clock.Now, onStall)

	if lag := w.Lag(); lag != 0 {
		t.Fatalf("lag with nothing watched = %s, want 0", lag)
	}
	slow, quick := &fakePulse{}, &fakePulse{}
	slow.set(clock.Now(), true)
	clock.Advance(30 * time.Second)
	quick.set(clock.Now(), true)
	w.Watch("slow", slow)
	w.Watch("quick", quick)

	if lag := w.Lag(); lag != 30*time.Second {
		t.Fatalf("lag = %s, want the worst duty's 30s", lag)
	}
	// A duty that stopped is not part of the answer.
	slow.set(clock.Now().Add(-time.Hour), false)
	if lag := w.Lag(); lag != 0 {
		t.Fatalf("lag = %s, want 0 once the stale duty stopped", lag)
	}
}

// --- a duty that DECLARES it cannot go on -----------------------------------

// A DECLARED DEATH ENDS THE PROCESS AT ONCE, armed or not.
//
// The embedded broker's Fatalf is the caller: every step a drain would take
// rides that broker, so there is nothing a stand-down would protect, and a
// lease TTL of waiting would only be a node answering /health as alive on a
// broker that has already said it is dead. So Fail fires on a watchdog that
// was never started, one that is running, and one a drain has stopped — and
// only once, for the first reason, whatever arrives after it.
func TestADeclaredDeathEndsTheProcessWhateverTheWatchdogIsDoing(t *testing.T) {
	t.Parallel()
	cause := errors.New("nats-server: Can't start JetStream: storage directory is not writable")
	for name, arm := range map[string]func(*Watchdog){
		"never started": func(*Watchdog) {},
		"running": func(w *Watchdog) {
			w.Watch("seat-heartbeat", &fakePulse{last: time.Now(), live: true})
			w.Start(context.Background())
		},
		"stopped for a drain": func(w *Watchdog) {
			w.Watch("seat-heartbeat", &fakePulse{last: time.Now(), live: true})
			w.Start(context.Background())
			w.Stop()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fired, onStall := caught()
			w := newWatchdog(time.Minute, nil, onStall)
			arm(w)
			defer w.Stop()

			w.Fail("embedded broker", cause)
			w.Fail("embedded broker", errors.New("a second declaration"))

			select {
			case got := <-fired:
				if got.Duty != "embedded broker" || !errors.Is(got.Cause, cause) {
					t.Fatalf("fired for %q because %v, want the broker's own "+
						"declaration", got.Duty, got.Cause)
				}
			default:
				t.Fatal("a duty that declared it cannot go on did not end the process")
			}
			if len(fired) != 0 {
				t.Errorf("the process was ended %d more times — a node ends once, "+
					"for the first reason that reached it", len(fired))
			}
		})
	}
}

// THE EXIT SAYS WHICH OF THE TWO IT WAS, in its code and in its notice. The
// code is what an orchestrator's restart log keeps, often alone — a deployment
// that discards stderr keeps nothing else — so a wedge and a broker that
// declared itself dead must not share one. The notice has to carry the
// broker's own reason, the one fact nothing else in the process outlives,
// and name the code it ends with.
//
// And a stall's notice names its two durations as what they are: how long
// the duty went without a beat, and the TTL that blew. The lag is the whole
// time since the last beat, and the notice used to print it as the time PAST
// the TTL — a duty 5.2 s dark against a 3 s TTL read "stalled 5.2s past the
// seat lease TTL", 2.2 s past it being the truth.
func TestTheExitNoticeTellsAStallFromADeclaredDeath(t *testing.T) {
	t.Parallel()
	stall := exitNotice(Stall{Duty: "seat-host", Lag: 5200 * time.Millisecond,
		Threshold: 3 * time.Second})
	if want := "crewlet: seat-host stalled for 5.2s, past the 3.0s seat lease TTL; " +
		"exiting so peers can take over cleanly (code 75)"; stall != want {
		t.Errorf("a stall's notice is\n  %q\nwant how long it went without a beat "+
			"and the TTL it blew, each named for what it is:\n  %q", stall, want)
	}
	reason := "nats-server: Error listening on router port: 6222 - address already in use"
	death := exitNotice(Stall{Duty: "embedded broker", Cause: errors.New(reason)})
	if !strings.Contains(death, reason) {
		t.Errorf("a declared death's notice drops the broker's reason: %q", death)
	}
	if strings.Contains(death, "stalled") {
		t.Errorf("a declared death is reported as a stall: %q", death)
	}
	if WatchdogExitCode == FailExitCode {
		t.Fatalf("a wedge and a declared death both exit %d, so a restart log "+
			"cannot tell them apart", WatchdogExitCode)
	}
	for _, c := range []struct {
		line string
		s    Stall
		want int
	}{
		{stall, Stall{Duty: "seat-host", Lag: time.Minute}, WatchdogExitCode},
		{death, Stall{Duty: "embedded broker", Cause: errors.New(reason)}, FailExitCode},
	} {
		if got := c.s.exitCode(); got != c.want {
			t.Errorf("%q exits %d, want %d", c.line, got, c.want)
		}
		if !strings.Contains(c.line, "(code "+strconv.Itoa(c.want)+")") {
			t.Errorf("the notice does not name the exit code an orchestrator "+
				"records, %d: %q", c.want, c.line)
		}
	}
}

// A STOP IS ENDED ONLY PAST ITS LIMIT, counted from the last moment it still turned, and its
// notice says that it is the stop that hangs, not a duty whose seats have gone to peers.
func TestAStopIsEndedOnlyPastItsLimit(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	const limit = 150 * time.Second
	now := began
	fired, onStall := caught()
	w := NewStopWatchdog(limit)
	w.clock, w.onStall = func() time.Time { return now }, onStall
	stop := &fakePulse{last: began, live: true}
	w.Watch("the node's stop", stop)

	turned := began.Add(time.Hour)
	stop.set(turned, true)
	for _, since := range []time.Duration{0, limit} {
		if now = turned.Add(since); !w.check() || len(fired) != 0 {
			t.Fatalf("a stop was ended %s after it last turned, inside the %s it may take", since, limit)
		}
	}
	now = turned.Add(limit + time.Second)
	w.check()
	select {
	case got := <-fired:
		want := "crewlet: the node's stop hangs: it isn't over 151s after it had nothing left to wait " +
			"for, past the 150s it may take; ending the process (code 75)"
		if notice := exitNotice(got); notice != want {
			t.Errorf("a stop that hangs is ended with\n  %q\nwant\n  %q", notice, want)
		}
	default:
		t.Fatal("a stop past its limit goes on")
	}
}

// writerFunc is an [io.Writer].
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// hangsHere is what a goroutine of [TestAHangLeavesEveryStackBehind] hangs in.
func hangsHere(until <-chan struct{}) { <-until }

// A PROCESS ENDED FOR A HANG LEAVES EVERY GOROUTINE'S STACK BEHIND, the whole of them past the
// first megabyte too, since nothing else outlives it to say where it hung. One whose duty
// declared why it can't go on has said it.
func TestAHangLeavesEveryStackBehind(t *testing.T) {
	t.Parallel()
	const hanging = 3000 // the race detector takes some eight thousand
	until := make(chan struct{})
	var there, gone sync.WaitGroup
	there.Add(hanging)
	for range hanging {
		gone.Go(func() { there.Done(); hangsHere(until) })
	}
	there.Wait()
	defer gone.Wait()
	defer close(until)

	for name, stall := range map[string]Stall{
		"a duty": {Duty: "seat-heartbeat", Lag: time.Minute, Threshold: SeatLeaseTTL},
		"a stop": {Duty: "the node's stop", Lag: time.Hour, Threshold: time.Minute, Stopping: true},
	} {
		var said strings.Builder
		sayLast(&said, stall, nil, time.Hour)
		if !strings.HasPrefix(said.String(), exitNotice(stall)+"\n") {
			t.Errorf("%s that hangs isn't named first: %.300q", name, said.String())
		}
		if said.Len() <= 1<<20 {
			t.Fatalf("the stacks take %d bytes: the premise, that they are past the first megabyte", said.Len())
		}
		if got := strings.Count(said.String(), "seat.hangsHere("); got < hanging {
			t.Errorf("%s that hangs leaves %d of %d stacks behind", name, got, hanging)
		}
	}

	var said strings.Builder
	declared := Stall{Duty: "embedded broker", Cause: errors.New("disk gone")}
	sayLast(&said, declared, nil, time.Hour)
	if want := exitNotice(declared) + "\n"; said.String() != want {
		t.Errorf("a declared death leaves %.300q, want its reason alone: %q", said.String(), want)
	}
}

// ITS LAST WORDS DON'T KEEP A PROCESS: what reads its stderr may be what hangs.
func TestAProcessEndsWithNobodyToHearWhy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		deaf := make(chan struct{})
		defer close(deaf)
		began := time.Now()
		var kept atomic.Bool // written by a goroutine sayLast gives up on
		sayLast(writerFunc(func(p []byte) (int, error) { <-deaf; return len(p), nil }),
			Stall{Duty: "the node's stop", Stopping: true}, func(Stall) { kept.Store(true) }, lastWordsTerm)
		if took := time.Since(began); took != lastWordsTerm {
			t.Errorf("a process whose stderr nobody reads took %s to end, want %s", took, lastWordsTerm)
		}
		if !kept.Load() {
			t.Error("a stderr nobody reads kept the next start from being told")
		}
		began = time.Now()
		sayLast(io.Discard, Stall{Duty: "the node's stop", Stopping: true}, func(Stall) { <-deaf }, lastWordsTerm)
		if took := time.Since(began); took != lastWordsTerm {
			t.Errorf("a process whose disk hangs took %s to end, want %s", took, lastWordsTerm)
		}
	})
}

// A LAG THAT IS THE WHOLE PROCESS'S IS NOT A DUTY THAT HANGS: a paused container's clock runs
// on, and a starved machine polls as late as it beats, so what the watchdog's own polls came
// late by is not the duty's. Either way the process ends, since its leases have run out.
//
// Mutations, each red: count no lateness; count it since the start, not since the beat; count
// none of the poll that first saw the beat; ask for the whole threshold.
func TestAProcessThatStoodStillIsNotADutyThatHangs(t *testing.T) {
	t.Parallel()
	const second = time.Second
	every := func(d time.Duration, n int) []time.Duration {
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = d
		}
		return out
	}
	for name, c := range map[string]struct {
		// before are the polls while the duty beats, beatAfter how long after the last of
		// them it beats once more, and hung the polls from there.
		before     []time.Duration
		beatAfter  time.Duration
		hung       []time.Duration
		stoodStill bool
	}{
		"a duty that hangs":                           {hung: every(second, 61)},
		"a duty that hangs, polled unevenly":          {hung: slices.Repeat([]time.Duration{900 * time.Millisecond, 1100 * time.Millisecond}, 31)[:61]},
		"a duty that hangs, every poll a little late": {before: every(second, 5), beatAfter: second / 2, hung: every(1010*time.Millisecond, 60)},
		"a duty that hangs after a pause":             {before: append(every(second, 5), time.Hour, second), hung: every(second, 61)},
		"a paused process":                            {before: every(second, 5), hung: []time.Duration{time.Hour}, stoodStill: true},
		"a process paused right after a beat":         {before: every(second, 5), beatAfter: second / 2, hung: []time.Duration{time.Hour}, stoodStill: true},
		"a starved machine":                           {hung: every(3*second, 21), stoodStill: true},
		"a duty that is slow, then a pause of it":     {hung: append(every(second, 40), 30*second), stoodStill: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := newClock()
			fired, onStall := caught()
			w := newWatchdog(time.Minute, clock.Now, onStall)
			w.polled = clock.Now() // as [Watchdog.Start] says
			pulse := &fakePulse{last: clock.Now(), live: true}
			w.Watch("seat-heartbeat", pulse)
			for _, d := range c.before {
				clock.Advance(d)
				pulse.set(clock.Now(), true)
				w.check()
			}
			if c.beatAfter > 0 {
				pulse.set(clock.Now().Add(c.beatAfter), true)
			}
			for _, d := range c.hung {
				if len(fired) > 0 {
					t.Fatal("it fired before the case was through: the premise, that the last poll is the one")
				}
				clock.Advance(d)
				w.check()
			}
			select {
			case stall := <-fired:
				if stall.StoodStill != c.stoodStill {
					t.Errorf("stood still = %v, want %v: %+v", stall.StoodStill, c.stoodStill, stall)
				}
			default:
				t.Fatal("it never fired")
			}
		})
	}
}

// ONLY A DUTY THAT HANGS IS TOLD TO THE NEXT START, with every goroutine's stack.
func TestOnlyADutyThatHangsIsToldToTheNextStart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stall Stall
		told  bool
	}{
		"a duty that hangs":            {Stall{Duty: "seat-heartbeat"}, true},
		"a stop that hangs":            {Stall{Duty: "the node's stop", Stopping: true}, true},
		"a process that stood still":   {Stall{Duty: "seat-heartbeat", StoodStill: true}, false},
		"a broker that declared death": {Stall{Duty: "embedded broker", Cause: errors.New("disk gone")}, false},
	} {
		var told *Stall
		sayLast(io.Discard, c.stall, func(s Stall) { told = &s }, time.Hour)
		if (told != nil) != c.told {
			t.Errorf("%s: told = %v, want %v", name, told != nil, c.told)
		} else if c.told && !strings.Contains(string(told.Stacks), "TestOnlyADutyThatHangsIsToldToTheNextStart") {
			t.Errorf("%s is told without the stacks", name)
		}
	}
}

// hangsFor is a store that, once armed, never answers for one seat's renewal, for the node's
// presence, or for either.
type hangsFor struct {
	coord.Backend
	armed      atomic.Bool
	seat, node string
	released   chan struct{}
}

func (b *hangsFor) Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
	if b.armed.Load() && resource == b.seat {
		<-b.released
	}
	return b.Backend.Renew(ctx, resource, owner, epoch, ttl)
}

func (b *hangsFor) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error) {
	if b.armed.Load() && resource == b.node {
		<-b.released
	}
	return b.Backend.TryAcquire(ctx, resource, opts)
}

// A HEARTBEAT THAT HANGS SAYS WHERE, through the watchdog, its mark and the next start's
// reading of it: found by the name of the loop it runs in. Not parallel: a start arms the
// process's crash output.
//
// AT THE RENEWAL OR THE CLAIM THAT HANGS, on goroutines of the pass's own, not at the pass that
// waits for it, which reads the same whatever hangs.
//
// Mutations: rename [Host.heartbeatLoop], and nothing is found; rename [Host.renewAll] or
// [Host.Heartbeat], and the pass is.
func TestAWedgedHeartbeatSaysWhereItHangs(t *testing.T) {
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
	ceo, node := seatResource("ceo"), coord.NodeResource("node-a")
	for name, c := range map[string]struct {
		seat, node string
		want       issuereport.Site
	}{
		"one renewal, the others answered": {ceo, "", "internal/seat.(*hangsFor).Renew"},
		"the presence's claim alone":       {"", node, "internal/seat.(*hangsFor).TryAcquire"},
		"both, each in its own":            {ceo, node, "internal/seat.(*Host).Heartbeat"},
	} {
		t.Run(name, func(t *testing.T) {
			next, err := issuereport.OpenNextStart(t.TempDir(), issuereport.Origin{})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t)
				store := &hangsFor{Backend: f.store, seat: c.seat, node: c.node, released: make(chan struct{})}
				h := f.newHost("node-a", Config{Backend: store, Clock: time.Now, SweepInterval: time.Hour})
				ended := make(chan struct{})
				w := NewWatchdog(h.TTL())
				w.onStall = func(s Stall) { sayLast(io.Discard, s, w.onWedge, time.Hour); close(ended) }
				w.OnWedge(func(s Stall) {
					if err := next.Wedged(issuereport.WedgedSeats, s.Stacks); err != nil {
						t.Errorf("the mark was not kept: %v", err)
					}
				})
				w.Watch("seat-host", h)
				h.Start(f.ctx)
				store.armed.Store(true)
				w.Start(f.ctx)
				<-ended
				close(store.released)
				w.Stop()
				h.Stop(f.ctx)
			})
			left, err := next.Left()
			if err != nil || len(left) != 1 || left[0].Class != issuereport.ClassProcessWedged {
				t.Fatalf("the next start reads %+v, %v; want one wedge", left, err)
			}
			if left[0].Location.Site != c.want {
				t.Errorf("the heartbeat is said to hang at %q, want %q: %+v", left[0].Location.Site, c.want, left[0].Frames)
			}
		})
	}
}
