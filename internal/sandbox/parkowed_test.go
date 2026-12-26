package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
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
		Late: func(_ context.Context, end ParkEnd, cause error) {
			*late = append(*late, parkedLate{end: end, cause: cause})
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
// Mutation: keep whatever failed, and a state past its share is written for good.
func TestAParkIsOwedForSilenceAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		park func(*Park)
		want ParkEnd
	}{
		"a state past its share":       {err: ErrStateTooLarge, want: ParkRefused},
		"a row past what a key takes":  {err: coord.ErrValueTooLarge, want: ParkRefused},
		"a newer lease on the run":     {err: ErrSeatNotHeld, want: ParkLeft},
		"a failure nobody wrapped":     {err: errors.New("no route to host"), want: ParkOwed},
		"another launch of the turn":   {park: func(p *Park) { p.Suspension.Launch = "the job before" }, want: ParkLeft},
		"a run with no record":         {park: func(p *Park) { p.Turn = "never-launched" }, want: ParkDeclined},
		"a park that names no job":     {park: func(p *Park) { p.Suspension.Launch = "" }, want: ParkRefused},
		"a store that takes the write": {want: ParkLanded},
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
			end, cause := rig.coordinator.Park(t.Context(), park)
			if end != c.want || !end.Valid() {
				t.Fatalf("Park = %q, %v; want %q", end, cause, c.want)
			}
			if armed := len(rig.retries.delays()); (armed == 1) != (c.want == ParkOwed) {
				t.Errorf("%d tries armed for a park that is %s", armed, end)
			}
		})
	}
}

// A RUN THAT NEVER PARKED IS ENDED THOUGH ITS RECORD COULD NOT BE READ: the
// ending is kept until the store answers, for a launching run alone.
//
// Mutations: give up on the refused read, and the run stays launching for good;
// license the ending for every status, and it ends the run whose park had landed.
func TestARunThatNeverParkedIsEndedOnceTheStoreAnswers(t *testing.T) {
	t.Parallel()
	for name, parked := range map[string]bool{"still launching": false, "parked after all": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launching("t1")
			rig.coordinator.countRun("swe", StatusLaunching)
			if parked {
				rig.suspend("t1")
			}
			store := &refusingStore{inner: rig.pending, refuse: []string{"Get", "DecideEnding"}}
			rig.coordinator.pending = store
			if err := rig.coordinator.FailRun(t.Context(), "swe", "t1",
				types.ExecutorFailureSuspensionUnrecorded, "the state could not be written"); err != nil {
				t.Fatalf("FailRun: %v", err)
			}
			rig.fireRetries()
			store.refuse = nil
			for range 4 {
				rig.fireRetries()
			}
			if parked {
				if got := rig.get("t1").Status; got != StatusRunning || len(rig.failures()) != 0 {
					t.Errorf("a run whose park had landed is %s, lost %v; want it running", got, rig.failures())
				}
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
