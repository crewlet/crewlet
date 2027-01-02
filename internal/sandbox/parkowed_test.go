package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/seat"
)

// parkAnswers is a run store whose parks meet what the case says: refused while
// silent is set, landing first where lands is, or answered with err.
type parkAnswers struct {
	PendingStore
	silent, lands bool
	err           error
	tries         int
}

func (s *parkAnswers) MarkSuspended(ctx context.Context, turnID string, sus Suspension) (bool, error) {
	s.tries++
	if s.err != nil {
		return false, s.err
	}
	if s.silent {
		if s.lands {
			if _, err := s.PendingStore.MarkSuspended(ctx, turnID, sus); err != nil {
				return false, err
			}
		}
		return false, coord.ErrUnavailable
	}
	return s.PendingStore.MarkSuspended(ctx, turnID, sus)
}

// parkedLate is what a park's frame was told after it ended.
type parkedLate struct {
	end   ParkEnd
	cause error
}

// parksT1 launches t1 on a store that answers its park as store says, parks it,
// and hands back what the frame was answered and what it is told later.
func parksT1(t *testing.T, store *parkAnswers) (*coordRig, ParkEnd, *[]parkedLate) {
	t.Helper()
	rig := newCoordRig(t)
	rig.launching("t1")
	rig.coordinator.countRun("swe", StatusLaunching)
	store.PendingStore = rig.pending
	rig.coordinator.pending = store
	late := &[]parkedLate{}
	end, _ := rig.coordinator.Park(t.Context(), parkOf(t, rig, late))
	return rig, end, late
}

// parkOf is t1's park on the job its row holds, under the rig's lease.
func parkOf(t *testing.T, rig *coordRig, late *[]parkedLate) Park {
	t.Helper()
	return Park{Turn: "t1", Handle: "swe",
		Suspension: Suspension{Launch: heldJob(t.Context(), t, rig.pending, "t1"), Fence: rigLease,
			State: json.RawMessage(`{"version":4,"iteration":1}`), Iteration: 1},
		Late: func(_ context.Context, end ParkEnd, cause error) error {
			*late = append(*late, parkedLate{end: end, cause: cause})
			return nil
		}}
}

// A PARK THE STORE DID NOT ANSWER IS MADE AGAIN UNTIL IT LANDS, however many tries
// that takes, spaced as a hand-back's are, with the seat's mail left alone; then
// the run is open to the poll and the frame is told once.
//
// Mutation: keep no park, and the run stays launching with nothing driving it.
func TestAParkTheStoreDidNotAnswerIsMadeUntilItLands(t *testing.T) {
	t.Parallel()
	store := &parkAnswers{silent: true}
	rig, end, late := parksT1(t, store)
	if end != ParkOwed {
		t.Fatalf("a park the store did not answer = %q, want it owed", end)
	}
	var waits []time.Duration
	for range 8 {
		waits = append(waits, rig.retries.delays()...)
		if ran := rig.fireRetries(); ran != 1 {
			t.Fatalf("%d tries armed at once, want one", ran)
		}
	}
	if want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}; !slices.EqualFunc(waits, want,
		func(got, want time.Duration) bool { return got == want*time.Second }) {
		t.Errorf("the tries waited %v, want %v seconds", waits, want)
	}
	if got := rig.get("t1").Status; got != StatusLaunching || len(*late) != 0 || len(rig.failures()) != 0 {
		t.Fatalf("while the store is silent the run is %s, its frame told %v, lost %v; want it launching",
			got, *late, rig.failures())
	}

	store.silent = false
	rig.fireRetries()
	run := rig.get("t1")
	if run.Status != StatusRunning || len(run.ExecuteState) == 0 {
		t.Errorf("once the store answers the run is %s with %d bytes of state, want it open to the poll",
			run.Status, len(run.ExecuteState))
	}
	if len(*late) != 1 || (*late)[0].end != ParkLanded {
		t.Errorf("the frame was told %v, want the landing once", *late)
	}
	if ran := rig.fireRetries(); ran != 0 {
		t.Errorf("%d more tries after the park landed", ran)
	}
}

// A PARK WHOSE ANSWER ALONE WAS LOST HAS LANDED: the next try finds the run
// running and reads back that the park is on it.
//
// Mutation: take a declined park for one with nowhere to go, and the turn whose
// run the poll resumes is told its run is over.
func TestAParkWhoseAnswerWasLostIsReadBackAsLanded(t *testing.T) {
	t.Parallel()
	store := &parkAnswers{silent: true, lands: true}
	rig, end, late := parksT1(t, store)
	if end != ParkOwed {
		t.Fatalf("a park whose answer was lost = %q, want it owed", end)
	}
	store.silent = false
	rig.fireRetries()
	if len(*late) != 1 || (*late)[0].end != ParkLanded {
		t.Errorf("the frame was told %v, want the landing", *late)
	}
	if run := rig.get("t1"); run.Status != StatusRunning || len(rig.failures()) != 0 {
		t.Errorf("the run is %s, lost %v; want it running", run.Status, rig.failures())
	}
}

// A PARK IS KEPT UNTIL ITS FRAME HAS SETTLED IT: where the frame could not settle the turn's
// messages, it is told the same end again on the tries' spacing, the landed park written no
// second time, until it says they are settled. A seat let go in between tells it no more.
//
// Mutations, each red: forget the park once it landed; write it again at each telling.
func TestAParkIsToldAgainUntilItsFrameHasSettledIt(t *testing.T) {
	t.Parallel()
	for name, released := range map[string]bool{"settled at the third telling": false, "the seat let go": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &parkAnswers{silent: true}
			rig := newCoordRig(t)
			rig.launching("t1")
			rig.coordinator.countRun("swe", StatusLaunching)
			store.PendingStore = rig.pending
			rig.coordinator.pending = store
			var told []ParkEnd
			unsettled := errors.New("the ledger did not answer")
			park := parkOf(t, rig, nil)
			park.Late = func(_ context.Context, end ParkEnd, _ error) error {
				if told = append(told, end); len(told) < 3 {
					return unsettled
				}
				return nil
			}
			if end, _ := rig.coordinator.Park(t.Context(), park); end != ParkOwed {
				t.Fatalf("a park the store did not answer = %q, want it owed", end)
			}
			store.silent = false
			rig.fireRetries()
			tries := store.tries
			if released {
				rig.coordinator.ReleaseSeat("swe")
				if ran := rig.fireRetries(); ran != 0 || len(told) != 1 {
					t.Fatalf("with the seat let go %d tries ran and the frame was told %v, want it told once", ran, told)
				}
				return
			}
			for range 4 {
				rig.fireRetries()
			}
			if want := []ParkEnd{ParkLanded, ParkLanded, ParkLanded}; !slices.Equal(told, want) || store.tries != tries {
				t.Fatalf("the frame was told %v over %d more writes, want %v over none", told, store.tries-tries, want)
			}
		})
	}
}

// A SEAT IS NOT TAKEN WITHOUT THE MARKS OF ITS PARKED RUNS' MESSAGES, whose turns its inbox
// would start a second time. A run still launching marks none, ended as lost, and a seat
// that has nothing to mark is taken beside a ledger that takes nothing.
//
// Mutations, each red: take the seat all the same; ask for the messages of a launching run.
func TestASeatIsNotTakenWithoutTheMarksOfItsParkedRuns(t *testing.T) {
	t.Parallel()
	refused := errors.New("the ledger took none")
	for name, tc := range map[string]struct {
		parked, unmarked bool
		wakes            []string
		asked            int
		taken            bool
	}{
		"a parked run, its marks written":     {parked: true, wakes: []string{"w-1"}, asked: 1, taken: true},
		"a parked run, its marks not written": {parked: true, unmarked: true, wakes: []string{"w-1"}, asked: 1},
		"a parked run no message started":     {parked: true, unmarked: true, taken: true},
		"a run still launching":               {unmarked: true, wakes: []string{"w-1"}, taken: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			opened, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
				SandboxID: "box-1", WakeIDs: tc.wakes}, rigLease)
			if err != nil {
				t.Fatalf("BeginLaunch: %v", err)
			}
			if tc.parked {
				if ok, err := rig.pending.MarkSuspended(t.Context(), "t1", Suspension{Launch: opened.LaunchID,
					Fence: rigLease, State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
					t.Fatalf("MarkSuspended = %v, %v", ok, err)
				}
			}
			asked := 0
			rig.coordinator.wakesWorked = func(_ context.Context, run PendingRun) error {
				if asked++; tc.unmarked {
					return refused
				}
				return nil
			}
			err = rig.recoverSeat(t.Context(), "node-b:1", 9)
			if (err == nil) != tc.taken || !tc.taken && (!errors.Is(err, refused) || !strings.Contains(err.Error(), "t1")) {
				t.Errorf("the recovery answered %v, want the seat taken %v, or the run and the cause named", err, tc.taken)
			}
			if asked != tc.asked {
				t.Errorf("asked for the marks of %d runs, want %d", asked, tc.asked)
			}
		})
	}
}

// A LEDGER SILENT FOR A MOMENT COSTS A SEAT THAT MOMENT, and one silent for longer costs a
// node's other seats little: a takeover asks again for ten seconds, and once one gave up no
// other with a parked run asks for thirty, put off at once with the cause said one time. A
// seat with nothing to mark is taken all along. What a ledger that answers refuses, and a
// takeover cut short, put nobody else off.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutations, each red: ask once; ask without end; let every seat ask for its ten seconds;
// put others off for a refusal, or for a cut; leave the quiet time standing.
func TestASilentLedgerHoldsATakeoverUpOnlySoLong(t *testing.T) {
	refused := errors.New("the record could not be read")
	for name, tc := range map[string]struct {
		answers time.Duration // when the ledger answers again
		err     error         // what it says until then
		cut     time.Duration // when the host cuts the takeover
		took    time.Duration
		taken   bool
		putsOff bool
	}{
		"it answers within the ten seconds": {answers: 2 * time.Second, err: coord.ErrUnavailable,
			took: 3 * time.Second, taken: true},
		"it answers after them":      {answers: 20 * time.Second, err: coord.ErrUnavailable, took: 10 * time.Second, putsOff: true},
		"it refuses this seat's":     {answers: time.Hour, err: refused},
		"the takeover is cut before": {answers: time.Hour, err: coord.ErrUnavailable, cut: 2 * time.Second, took: 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			synctest.Test(t, func(t *testing.T) {
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Now = time.Now })
				for _, handle := range []string{"swe", "ops", "qa"} {
					var wakes []string
					if handle != "qa" {
						wakes = []string{"w-" + handle}
					}
					opened, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t-" + handle, AgentHandle: handle,
						Role: "SWE", SandboxID: "box-" + handle, WakeIDs: wakes}, rigLease)
					if err != nil {
						t.Fatalf("BeginLaunch: %v", err)
					}
					if ok, err := rig.pending.MarkSuspended(t.Context(), "t-"+handle, Suspension{Launch: opened.LaunchID,
						Fence: rigLease, State: json.RawMessage(`{"version":4}`), Iteration: 1}); err != nil || !ok {
						t.Fatalf("MarkSuspended = %v, %v", ok, err)
					}
				}
				start := time.Now()
				asked := map[string]int{}
				rig.coordinator.wakesWorked = func(_ context.Context, run PendingRun) error {
					asked[run.AgentHandle]++
					if time.Since(start) < tc.answers && (run.AgentHandle == "swe" || tc.putsOff) {
						return fmt.Errorf("reading which are marked: %w", tc.err)
					}
					return nil
				}
				takes := func(ctx context.Context, handle string) (time.Duration, error) {
					from := time.Now()
					rig.coordinator.lease = leased(Fence{Owner: "node-b:1", Epoch: 9})
					err := rig.coordinator.RecoverSeat(ctx, handle, "node-b:1", 9, rigInbox, nil)
					return time.Since(from), err
				}
				ctx := t.Context()
				if tc.cut > 0 {
					var done context.CancelFunc
					ctx, done = context.WithTimeout(ctx, tc.cut)
					defer done()
				}
				took, err := takes(ctx, "swe")
				if (err == nil) != tc.taken || took != tc.took || errors.Is(err, seat.ErrPutOff) {
					t.Fatalf("the takeover took %s and answered %v, want %s, taken %v", took, err, tc.took, tc.taken)
				}
				took, err = takes(t.Context(), "ops")
				if putOff := errors.Is(err, seat.ErrPutOff); putOff != tc.putsOff || took != 0 || putOff && asked["ops"] != 0 {
					t.Fatalf("the next seat took %s, asked %d times and answered %v, want it put off %v, at once",
						took, asked["ops"], err, tc.putsOff)
				}
				if took, err = takes(t.Context(), "qa"); took != 0 || err != nil {
					t.Fatalf("a seat with nothing to mark took %s and answered %v", took, err)
				}
				if said := strings.Count(logs.String(), "sandbox_seat_marks_unanswered"); said != map[bool]int{true: 1}[tc.putsOff] {
					t.Errorf("the silence was said %d times:\n%s", said, logs.String())
				}
				if !tc.putsOff {
					return
				}
				<-time.After(wakeMarksQuiet)
				if took, err = takes(t.Context(), "ops"); took != 0 || err != nil {
					t.Errorf("thirty seconds on the next seat took %s and answered %v, want it taken", took, err)
				}
			})
		})
	}
}

// A SEAT WHOSE MARKS ALONE NEVER COME KEEPS NO OTHER AWAY FOR GOOD: asked first in every pass,
// it gives up twice, and then a seat that gave up less often asks before it. So with two such
// seats, which take turns: one whose marks come back is not kept away by the other. It is
// itself taken as soon as its marks are there, and a silence over by the second pass costs
// the seat that met it nothing more.
//
// Mutations, each red: let it ask first each time; let it stand aside after one silence, and
// the seat a short one met comes last; stand aside for any seat that waits; or only for one
// that gave up less than twice.
func TestASeatWhoseMarksNeverComeKeepsNoOtherAway(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		failing []string
		over    time.Duration // when the last failing seat's marks come, zero for never
		first   bool          // whether the first one's never come all the same
		within  time.Duration // by when every other seat is taken
	}{
		"one seat's never come":  {failing: []string{"s0"}, within: 2 * time.Minute},
		"two seats' never come":  {failing: []string{"s0", "s1"}, within: 4 * time.Minute},
		"a silence of a moment":  {failing: []string{"s0"}, over: 12 * time.Second, within: time.Minute},
		"one of two's come back": {failing: []string{"s0", "s1"}, over: 10 * time.Minute, first: true, within: 4 * time.Minute},
		"they come after a time": {failing: []string{"s0", "s1"}, over: 10 * time.Minute, within: 4 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Now = time.Now })
				c, start := rig.coordinator, time.Now()
				taken, back := map[string]time.Duration{}, map[string]time.Duration{}
				seats := []string{"s0", "s1", "s2", "s3"}
				never := func(handle string) bool {
					return slices.Contains(tc.failing, handle) && (tc.over == 0 || tc.first && handle == "s0")
				}
				// AS THE HOST TAKES ITS SEATS: one after the other every five seconds, the same
				// first, one it was refused left alone for the backoff.
				for time.Since(start) < 15*time.Minute {
					for _, handle := range seats {
						if _, done := taken[handle]; done || time.Since(start) < back[handle] {
							continue
						}
						err := c.untilMarked(t.Context(), handle, func(context.Context) error {
							if never(handle) || slices.Contains(tc.failing, handle) && time.Since(start) < tc.over {
								return coord.ErrUnavailable
							}
							return nil
						})
						if err == nil {
							taken[handle] = time.Since(start)
							continue
						}
						back[handle] = time.Since(start) + seat.AcquireBackoff
					}
					<-time.After(5 * time.Second)
				}
				for _, handle := range seats {
					at, done := taken[handle]
					fails := slices.Contains(tc.failing, handle)
					switch {
					case never(handle):
						if done {
							t.Errorf("%s was taken without its marks", handle)
						}
					case !done:
						t.Errorf("%s was never taken", handle)
					case fails && tc.over > time.Minute:
						if at > tc.over+2*seat.AcquireBackoff {
							t.Errorf("%s was taken after %s, its marks there after %s", handle, at, tc.over)
						}
					case at > tc.within:
						t.Errorf("%s was taken after %s, want it within %s", handle, at, tc.within)
					}
				}
			})
		})
	}
}

// A RUN THAT ENDS BEFORE ITS LATE PARK'S FRAME MARKED ITS MESSAGES HAS THEM MARKED FIRST, and
// its record stays until they are: the seat's next holder marks a turn's messages from it,
// and would work them again beside nothing that says they were. An ending whose turn never
// parked, or whose frame has settled, marks none.
//
// Mutations, each red: delete the record all the same; mark those of a turn that never
// parked; go by what this node heard of the park alone.
func TestAnEndingMarksWhatItsLateParkStillOwes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		silent, lands, settled, stopped bool
		asked                           int
	}{
		"its park landed, its messages unmarked": {asked: 2},
		"its frame has settled them":             {settled: true},
		"its park never landed":                  {silent: true},
		"its park landed and nobody heard":       {silent: true, lands: true, asked: 2},
		"a person stopped it before its park":    {silent: true, stopped: true, asked: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := &parkAnswers{silent: true, lands: tc.lands}
			rig := newCoordRig(t)
			rig.launchingAs("t1", rigLease, func(run *PendingRun) { run.WakeIDs = []string{"w-1"} })
			rig.coordinator.countRun("swe", StatusLaunching)
			store.PendingStore = rig.pending
			rig.coordinator.pending = store
			park := parkOf(t, rig, nil)
			park.Late = func(context.Context, ParkEnd, error) error {
				if tc.settled {
					return nil
				}
				return coord.ErrUnavailable
			}
			if end, _ := rig.coordinator.Park(ctx, park); end != ParkOwed {
				t.Fatalf("the premise: the park = %q, want it owed", end)
			}
			store.silent = tc.silent
			rig.fireRetries()
			asked, silent := 0, true
			rig.coordinator.wakesWorked = func(_ context.Context, run PendingRun) error {
				if asked++; run.TurnID != "t1" || !slices.Equal(run.WakeIDs, []string{"w-1"}) {
					t.Errorf("asked for the marks of %s's %v", run.TurnID, run.WakeIDs)
				}
				if silent {
					return coord.ErrUnavailable
				}
				return nil
			}
			decision := Decision{Reason: "over", License: License{WhileIn: Active, Launch: EveryLaunch}}
			if tc.stopped {
				decision.Stop = &RunStop{By: "jane", Collected: true}
			}
			ended, decided, err := rig.pending.DecideEnding(ctx, "t1", decision)
			if err != nil || !decided {
				t.Fatalf("DecideEnding = %v, %v", decided, err)
			}
			finish := func() error { return rig.coordinator.finishEnding(ctx, ended, rigLease, true, true) }
			if tc.asked > 0 {
				if err := finish(); !errors.Is(err, coord.ErrUnavailable) || rig.gone("t1") {
					t.Fatalf("with the ledger silent the ending answered %v, the record gone %v; want it kept", err, rig.gone("t1"))
				}
				silent = false
			}
			if err := finish(); err != nil || !rig.gone("t1") {
				t.Fatalf("the ending answered %v, the record gone %v; want it over", err, rig.gone("t1"))
			}
			if asked != tc.asked {
				t.Errorf("asked for its marks %d times, want %d", asked, tc.asked)
			}
		})
	}
}

// A TURN THAT PARKS AGAIN STILL OWES ITS FIRST PARK'S FRAME its answer: that frame alone settles
// the messages the turn was started for, and dropped for the second they would be worked
// again. Until it has, an ending marks them first, whatever became of the second.
//
// Mutations, each red: keep one park a turn; have an ending go by the run's own job alone.
func TestATurnThatParksAgainStillSettlesItsFirstPark(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]ParkEnd{
		"its first was heard to land":       ParkLanded,
		"its first landed, nobody heard so": ParkLeft,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := &parkAnswers{silent: true, lands: true}
			rig := newCoordRig(t)
			rig.launching("t1")
			rig.coordinator.countRun("swe", StatusLaunching)
			store.PendingStore = rig.pending
			rig.coordinator.pending = store
			ledger, told := coord.ErrUnavailable, []ParkEnd{}
			first := parkOf(t, rig, nil)
			first.Late = func(_ context.Context, end ParkEnd, _ error) error {
				if ledger == nil {
					told = append(told, end)
				}
				return ledger
			}
			if end, _ := rig.coordinator.Park(ctx, first); end != ParkOwed {
				t.Fatalf("the premise: the first park = %q, want it owed", end)
			}
			if want == ParkLanded {
				store.silent = false
				rig.fireRetries()
			}
			rig.launchedAgain()
			store.silent, store.lands = true, false
			second := &[]parkedLate{}
			if end, _ := rig.coordinator.Park(ctx, parkOf(t, rig, second)); end != ParkOwed {
				t.Fatalf("the premise: the second park = %q, want it owed", end)
			}
			asked := 0
			rig.coordinator.wakesWorked = func(context.Context, PendingRun) error { asked++; return nil }
			ending := rig.get("t1")
			if err := rig.coordinator.markSettling(ctx, ending); err != nil || asked != 1 {
				t.Errorf("an ending asked for the marks %d times and answered %v, want once", asked, err)
			}

			store.silent, ledger = false, nil
			rig.fireRetries()
			if !slices.Equal(told, []ParkEnd{want}) {
				t.Errorf("the first park's frame was told %q, want %q once", told, want)
			}
			if len(*second) != 1 || (*second)[0].end != ParkLanded {
				t.Errorf("the second's was told %+v, want that it landed", *second)
			}
			if err := rig.coordinator.markSettling(ctx, ending); err != nil || asked != 1 {
				t.Errorf("with both settled an ending asked %d times more and answered %v, want none", asked-1, err)
			}
		})
	}
}

// A SEAT'S RELEASE WAITS FOR ITS LATE PARKS' FRAMES NO LONGER THAN FIVE SECONDS, a frame that
// waits on a silent ledger included: the try's own bound is what it is told under.
//
// Mutation: tell the frame under a context the try's end does not reach.
func TestASeatsReleaseWaitsForItsLateParksOnlySoLong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &parkAnswers{silent: true}
		rig := newCoordRig(t)
		rig.launching("t1")
		store.PendingStore = rig.pending
		rig.coordinator.pending = store
		park := parkOf(t, rig, nil)
		park.Late = func(ctx context.Context, _ ParkEnd, _ error) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Minute):
				return nil
			}
		}
		if end, _ := rig.coordinator.Park(t.Context(), park); end != ParkOwed {
			t.Fatalf("the premise: the park = %q, want it owed", end)
		}
		store.silent = false
		from := time.Now()
		rig.coordinator.LastParks(t.Context(), "swe")
		if took := time.Since(from); took != lastParkBudget {
			t.Errorf("the release waited %s, want %s", took, lastParkBudget)
		}
	})
}

// A STOP DECIDED WHILE A PARK IS OWED IS TOLD TO ITS FRAME AT ONCE, not on the
// park's next spacing: only that frame closes the turn the stop ended.
//
// Mutation: leave the owed park to its timer, and its next try is thirty seconds off.
func TestAStopEndsAnOwedParkAtOnce(t *testing.T) {
	t.Parallel()
	store := &parkAnswers{silent: true}
	rig, _, late := parksT1(t, store)
	for range 6 {
		rig.fireRetries()
	}
	if waits := rig.retries.delays(); !slices.Equal(waits, []time.Duration{answerRetryCeiling}) {
		t.Fatalf("the premise: the tries armed wait %v, want the park's alone, at the longest", waits)
	}
	store.silent = false
	if err := rig.coordinator.StopSeat(t.Context(), "swe", RunStop{By: "jane"}); err != nil {
		t.Fatalf("StopSeat: %v", err)
	}
	if slices.Contains(rig.retries.delays(), answerRetryCeiling) {
		t.Fatalf("the tries armed after the stop wait %v, want the park's made at once", rig.retries.delays())
	}
	rig.fireRetries()
	if len(*late) != 1 || (*late)[0].end != ParkDeclined {
		t.Fatalf("the frame was told %v, want its park declined", *late)
	}
	if stop, ok := rig.coordinator.LaunchStopped("t1"); !ok || stop.By != "jane" {
		t.Errorf("the stop kept for the frame = %+v, %v; want Jane's", stop, ok)
	}
}

// A NODE LETTING A SEAT GO MAKES ITS OWED PARKS ONCE MORE, and keeps none after:
// a store that answers by then saves the turn, and one that does not leaves the run
// to the seat's next holder.
//
// Mutations: make no last try, and the first run stays launching; keep the park
// past the release, and this node writes on a seat it let go.
func TestASeatLetGoMakesItsOwedParksOnceMore(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]bool{"the store answers by then": true, "the store is still silent": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &parkAnswers{silent: true}
			rig, _, late := parksT1(t, store)
			store.silent = !answers
			rig.coordinator.LastParks(t.Context(), "another")
			if store.tries != 1 {
				t.Fatalf("another seat's release made %d tries of this one's park", store.tries-1)
			}
			rig.coordinator.LastParks(t.Context(), "swe")
			rig.coordinator.ReleaseSeat("swe")
			want, told := StatusLaunching, 0
			if answers {
				want, told = StatusRunning, 1
			}
			if got := rig.get("t1").Status; got != want || len(*late) != told || store.tries != 2 {
				t.Errorf("after the release the run is %s, its frame told %v, on %d tries; want %s, told %d "+
					"times, on 2", got, *late, store.tries, want, told)
			}
			store.silent = false
			rig.fireRetries()
			if store.tries != 2 {
				t.Errorf("%d tries on a seat this node let go", store.tries-2)
			}
		})
	}
}

// A STOPPED NODE'S OWED PARKS ARE FORGOTTEN, their armed tries with them, or its
// stop would wait for a try nothing makes.
//
// Mutation: leave the armed try, and Stop never returns.
func TestAStoppedNodeForgetsItsOwedParks(t *testing.T) {
	t.Parallel()
	store := &parkAnswers{silent: true}
	rig, end, _ := parksT1(t, store)
	if end != ParkOwed {
		t.Fatalf("the premise: the park = %q, want it owed", end)
	}
	rig.coordinator.Stop()
	if ran := rig.fireRetries(); ran != 0 || store.tries != 1 {
		t.Errorf("%d tries fired after the stop, %d made", ran, store.tries)
	}
	if end, _ := rig.coordinator.Park(t.Context(), parkOf(t, rig, &[]parkedLate{})); end != ParkLeft {
		t.Errorf("a park on a stopped node = %q, want it left to the seat's next holder", end)
	}
}

// ONLY SILENCE IS ASKED AGAIN: every other answer ends the park as the store gave
// it, with no try armed.
//
// Mutations: keep whatever failed, and a state past its share is written for good;
// leave the encoding's error out of what is refused, and so is one that is no JSON.
func TestAParkIsOwedForSilenceAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		row  func(*coordRig)
		park func(*Park)
		want ParkEnd
	}{
		"a state past its share":         {err: ErrStateTooLarge, want: ParkRefused},
		"a row past what a key takes":    {err: coord.ErrValueTooLarge, want: ParkRefused},
		"a state that is no JSON":        {park: func(p *Park) { p.Suspension.State = json.RawMessage(`{"version":`) }, want: ParkRefused},
		"a row this build cannot decode": {row: (*coordRig).undecodable, want: ParkOwed},
		"a write its frame's end cut":    {err: context.Canceled, want: ParkOwed},
		"a newer lease on the run":       {err: ErrSeatNotHeld, want: ParkLeft},
		"a failure nobody wrapped":       {err: errors.New("no route to host"), want: ParkOwed},
		"another launch of the turn":     {park: func(p *Park) { p.Suspension.Launch = "the job before" }, want: ParkLeft},
		"a run with no record":           {park: func(p *Park) { p.Turn = "never-launched" }, want: ParkDeclined},
		"a park that names no job":       {park: func(p *Park) { p.Suspension.Launch = "" }, want: ParkRefused},
		"a store that takes the write":   {want: ParkLanded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			rig.launching("t1")
			rig.coordinator.pending = &parkAnswers{PendingStore: rig.pending, err: c.err}
			park := parkOf(t, rig, &[]parkedLate{})
			if c.park != nil {
				c.park(&park)
			}
			if c.row != nil {
				c.row(rig)
			}
			end, cause := rig.coordinator.Park(t.Context(), park)
			if end != c.want || !end.Valid() {
				t.Fatalf("Park = %q, %v; want %q", end, cause, c.want)
			}
			// WHY IT IS LEFT, which says that the seat moved, and not that the turn launched again.
			if end == ParkLeft && !errors.Is(cause, c.err) {
				t.Errorf("Park = %q for %v, want it for %v", end, cause, c.err)
			}
			if armed := len(rig.retries.delays()); (armed == 1) != (c.want == ParkOwed) {
				t.Errorf("%d tries armed for a park that is %s", armed, end)
			}
		})
	}
}

// A RUN THAT NEVER PARKED IS ENDED THOUGH ITS RECORD COULD NOT BE READ: the
// ending is kept until the store answers, for the frame's own job alone, still
// launching.
//
// Mutations: give up on the refused read, and the run stays launching for good;
// license the ending for every status, and it ends the run whose park had landed;
// license it for every job, and it ends the launch the turn made since; for none
// where the frame names none, and that run stays launching; owe nothing where the lease
// can't be proved, and the run of a node that renews it after all stays launching.
func TestARunThatNeverParkedIsEndedOnceTheStoreAnswers(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		noJob bool // the turn recorded no conversation, and so no job
		late  bool // the node can't prove its lease as it asks, and renews it after
		since func(*coordRig)
		left  string
	}{
		"still launching":                          {},
		"still launching, its frame naming no job": {noJob: true},
		"still launching, its lease renewed late":  {late: true},
		"parked after all":                         {since: func(r *coordRig) { r.suspend("t1") }, left: StatusRunning},
		"launched again":                           {since: (*coordRig).launchedAgain, left: StatusLaunching},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launching("t1")
			rig.coordinator.countRun("swe", StatusLaunching)
			store := &refusingStore{inner: rig.pending, refuse: []string{"Get", "DecideEnding"}}
			rig.coordinator.pending = store
			job := run.LaunchID
			if c.noJob {
				job = ""
			}
			rig.coordinator.provable = func(string) bool { return !c.late }
			ours, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", job, Fence{}, time.Time{},
				types.ExecutorFailureSuspensionUnrecorded, "the state could not be written")
			if ours == c.late || errors.Is(err, ErrSeatNotHeld) != c.late {
				t.Fatalf("FailRun = %v, %v; want the seat lost %v", ours, err, c.late)
			}
			rig.fireRetries()
			if c.since != nil {
				c.since(rig)
			}
			store.refuse = nil
			for range 4 {
				rig.fireRetries()
			}
			if c.left != "" {
				rig.leftAlone(rig.get("t1"), c.left)
				return
			}
			rig.finished("t1")
			if lost := rig.failures(); len(lost) != 1 || lost[0].Reason != types.ExecutorFailureSuspensionUnrecorded {
				t.Errorf("announced %+v, want the run lost once", lost)
			}
			if killed := rig.provider.KilledIDs(); !slices.Contains(killed, run.SandboxID) {
				t.Errorf("killed %v, want the run's box %s", killed, run.SandboxID)
			}
		})
	}
}

// A FAILED PARK ENDS NO OTHER JOB, though its record is read at once: the turn
// launched again before the frame came to end its own, or between the read and
// the decision.
//
// Mutations: settle whatever job the row launches, and the first case's is ended;
// license the decision for every job, and the second's is.
func TestAFailedParkEndsNoLaunchButItsOwn(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]bool{"before the read": false, "between the read and the decision": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launching("t1")
			if between {
				rig.coordinator.pending = &readThen{PendingStore: rig.pending, then: rig.launchedAgain}
			} else {
				rig.launchedAgain()
			}
			if _, err := rig.coordinator.FailRun(t.Context(), "swe", "t1", run.LaunchID, Fence{}, time.Time{},
				types.ExecutorFailureSuspensionUnrecorded, "the state could not be written"); err != nil {
				t.Fatalf("FailRun: %v", err)
			}
			got := rig.get("t1")
			if got.LaunchID == run.LaunchID {
				t.Fatal("the turn did not launch again, so this case asserts nothing")
			}
			rig.leftAlone(got, StatusLaunching)
		})
	}
}

// readThen is a run store on which something happens right after the first read.
type readThen struct {
	PendingStore
	then func()
}

func (s *readThen) Get(ctx context.Context, turnID string) (PendingRun, bool, error) {
	run, found, err := s.PendingStore.Get(ctx, turnID)
	if then := s.then; then != nil {
		s.then = nil
		then()
	}
	return run, found, err
}

// launchedAgain ends t1's launch, as somebody else would, and opens another.
func (r *coordRig) launchedAgain() {
	r.t.Helper()
	ctx := r.t.Context()
	decided, ok, err := r.pending.DecideEnding(ctx, "t1", Decision{
		License: License{Fence: rigLease, WhileIn: Active, Launch: EveryLaunch}, Reason: "over"})
	if err != nil || !ok {
		r.t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if _, ok, err := r.pending.Finish(ctx, "t1", decided.Ending.ID); err != nil || !ok {
		r.t.Fatalf("Finish = %v, %v", ok, err)
	}
	r.launching("t1")
}

// leftAlone fails the case unless got, t1's run, is in status, its box kept and
// nothing said of it.
func (r *coordRig) leftAlone(got PendingRun, status string) {
	r.t.Helper()
	if got.Status != status || got.Ending != nil || len(r.failures()) != 0 {
		r.t.Errorf("the run is %s (ending %+v), lost %v; want it %s and nothing announced",
			got.Status, got.Ending, r.failures(), status)
	}
	if killed := r.provider.KilledIDs(); slices.Contains(killed, got.SandboxID) {
		r.t.Errorf("killed %v, the box of a run that works on", killed)
	}
}

// undecodable leaves t1 a record this build cannot read, as a newer one might write.
func (r *coordRig) undecodable() {
	r.t.Helper()
	if _, _, err := r.pending.runs.MutateSandboxRun(r.t.Context(), "t1",
		func(coord.Record) (coord.SandboxRunChange, error) {
			return coord.SandboxRunChange{Put: []byte(`{"status":7}`)}, nil
		}); err != nil {
		r.t.Fatalf("MutateSandboxRun: %v", err)
	}
	if _, _, err := r.pending.Get(r.t.Context(), "t1"); err == nil {
		r.t.Fatal("this build reads the record, so the case asserts nothing")
	}
}
