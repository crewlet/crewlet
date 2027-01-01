package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// seatUnlisted is a run store that lists no seat's runs while silent, counting what it is asked.
type seatUnlisted struct {
	PendingStore
	silent bool
	asked  int
}

func (s *seatUnlisted) ListActiveForSeat(ctx context.Context, handle string) ([]PendingRun, error) {
	s.asked++
	if s.silent {
		return nil, coord.ErrUnavailable
	}
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// unreadSeat is swe with one of its two slots at work and two deliveries waiting for its runs
// to be read from a silent store.
func unreadSeat(t *testing.T) (*coordRig, *holdSpy, *seatUnlisted) {
	t.Helper()
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.SeatCap = func(string) int { return 2 } })
	holds := rig.withHold()
	rig.launching("t1")
	rig.coordinator.countRun("swe", StatusLaunching)
	store := &seatUnlisted{PendingStore: rig.pending, silent: true}
	rig.coordinator.pending = store
	if !rig.coordinator.AwaitRuns(t.Context(), "swe", coord.ErrUnavailable) {
		t.Fatal("the seat's mail was not taken to wait")
	}
	holds.setAside("swe", UnreadKey, 2)
	return rig, holds, store
}

// about reports whether each of got is want's seconds, spread by [unreadJitter] and never past
// [answerRetryCeiling].
func about(got []time.Duration, want ...time.Duration) bool {
	return slices.EqualFunc(got, want, func(got, want time.Duration) bool {
		spread := time.Duration(float64(want*time.Second) * unreadJitter)
		return got >= want*time.Second-spread && got <= min(answerRetryCeiling, want*time.Second+spread)
	})
}

// THE LOOKS ARE SPREAD, thirty seconds apart at most: a store that answers a few seconds in
// every thirty is met all the same.
//
// Mutation: space them evenly.
func TestTheLooksAtASilentStoreAreSpread(t *testing.T) {
	t.Parallel()
	seen := map[time.Duration]bool{}
	for range 64 {
		d := unreadDelay(20)
		if !about([]time.Duration{d}, 30) {
			t.Fatalf("a look after %s", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Errorf("64 looks were all %v apart", seen)
	}
}

// A SILENT LISTING IS ASKED FOR AT A GROWING INTERVAL AND THE INBOX STAYS HELD; the answer
// hands the mail back and lifts the hold. What else a delivery reads being silent still, the
// next wait goes on where this one ended, until one was decided.
//
// Mutations, each red: start each wait at a second; hand the mail back unasked; let a second
// delivery arm a look of its own.
func TestASeatsMailWaitsUntilItsRunsCanBeRead(t *testing.T) {
	t.Parallel()
	rig, holds, store := unreadSeat(t)
	ctx, c := t.Context(), rig.coordinator
	var waits []time.Duration
	for range 7 {
		if !c.AwaitRuns(ctx, "swe", coord.ErrUnavailable) || !c.AwaitsRuns(ctx, "swe") || !holds.holding("swe") {
			t.Fatal("the seat's mail does not wait on a held inbox")
		}
		waits = append(waits, rig.retries.delays()...)
		rig.fireRetries()
	}
	if !about(waits, 1, 2, 4, 8, 16, 30, 30) {
		t.Errorf("the looks waited %v, want about 1, 2, 4, 8, 16, 30 and 30 seconds", waits)
	}
	if store.asked != 7 || len(holds.readmitted()) != 0 {
		t.Errorf("the store was asked %d times, want once a look and nothing handed back", store.asked)
	}

	store.silent = false
	rig.fireRetries()
	if got := holds.readmitted(); !slices.Equal(got, []string{"swe/" + UnreadKey}) || holds.holding("swe") ||
		c.AwaitsRuns(ctx, "swe") {
		t.Fatalf("once the store answered %v was handed back, the inbox held %v; want the mail, and the inbox open",
			got, holds.holding("swe"))
	}
	if ran := rig.fireRetries(); ran != 0 {
		t.Errorf("%d more looks after the answer", ran)
	}
	// A RUN'S LOG IS SILENT STILL.
	c.AwaitRuns(ctx, "swe", coord.ErrUnavailable)
	if got := rig.retries.delays(); !about(got, 30) {
		t.Errorf("the next wait is %v, want it as long as the last", got)
	}
	rig.fireRetries()
	c.RunsRead(ctx, "swe")
	c.AwaitRuns(ctx, "swe", coord.ErrUnavailable)
	if got := rig.retries.delays(); !about(got, 1) {
		t.Errorf("a wait after a delivery was decided is %v, want it anew", got)
	}
}

// failingReadmit is an inbox that hands nothing back while it fails, and runs meanwhile, where
// set, as it hands back.
type failingReadmit struct {
	*holdSpy
	fails     bool
	meanwhile func()
}

func (h *failingReadmit) Readmit(ctx context.Context, handle, key, turn string, but ...uuid.UUID) (int, error) {
	if h.meanwhile != nil {
		h.meanwhile()
	}
	if h.fails {
		return 0, errors.New("the queue refused")
	}
	return h.holdSpy.Readmit(ctx, handle, key, turn, but...)
}

// EVERY WAIT ENDS: with the seat's last run, though the store stays silent; at the next look
// where the queue handed nothing back, whatever was decided meanwhile; and with the seat, whose
// next holder owes none of it.
//
// Mutations, each red: ask on for a seat with no run; count a refused hand-back as done; go on
// only with the wait that was refused; keep the wait past the seat's release.
func TestASeatsWaitForItsRunsEnds(t *testing.T) {
	t.Parallel()
	t.Run("with its last run", func(t *testing.T) {
		t.Parallel()
		rig, holds, _ := unreadSeat(t)
		rig.coordinator.mu.Lock()
		delete(rig.coordinator.runs, "swe")
		rig.coordinator.mu.Unlock()
		rig.fireRetries()
		if got := holds.readmitted(); len(got) != 1 || holds.holding("swe") {
			t.Errorf("%v was handed back, the inbox held %v; want the mail, and the inbox open", got, holds.holding("swe"))
		}
	})
	t.Run("at the next look where the queue refused", func(t *testing.T) {
		t.Parallel()
		rig, holds, store := unreadSeat(t)
		queue := &failingReadmit{holdSpy: holds, fails: true}
		rig.coordinator.hold, store.silent = queue, false
		rig.fireRetries()
		if !rig.coordinator.AwaitsRuns(t.Context(), "swe") || !holds.holding("swe") {
			t.Fatal("a hand-back the queue refused ended the wait")
		}
		queue.fails = false
		rig.fireRetries()
		if got := holds.readmitted(); len(got) != 1 || holds.holding("swe") {
			t.Errorf("%v was handed back, the inbox held %v; want the mail, and the inbox open", got, holds.holding("swe"))
		}
	})
	t.Run("at the next look where it refused and a delivery was decided meanwhile", func(t *testing.T) {
		t.Parallel()
		rig, holds, store := unreadSeat(t)
		queue := &failingReadmit{holdSpy: holds, fails: true,
			meanwhile: func() { rig.coordinator.RunsRead(t.Context(), "swe") }}
		rig.coordinator.hold, store.silent = queue, false
		rig.fireRetries()
		if !rig.coordinator.AwaitsRuns(t.Context(), "swe") || !holds.holding("swe") {
			t.Fatal("what the queue kept aside waits for no look")
		}
		queue.fails, queue.meanwhile = false, nil
		rig.fireRetries()
		if got := holds.readmitted(); len(got) != 1 || holds.holding("swe") {
			t.Errorf("%v was handed back, the inbox held %v; want the mail, and the inbox open", got, holds.holding("swe"))
		}
	})
	t.Run("with the seat", func(t *testing.T) {
		t.Parallel()
		rig, _, store := unreadSeat(t)
		rig.coordinator.ReleaseSeat("swe")
		if rig.coordinator.AwaitsRuns(t.Context(), "swe") {
			t.Error("the seat was let go and its mail waits on")
		}
		if ran := rig.fireRetries(); ran != 0 || store.asked != 0 {
			t.Errorf("%d looks ran and the store was asked %d times for a seat let go", ran, store.asked)
		}
	})
	t.Run("at a look that finds the seat's lease gone", func(t *testing.T) {
		t.Parallel()
		rig, holds, store := unreadSeat(t)
		rig.coordinator.lease = notLeased
		rig.fireRetries()
		if rig.coordinator.AwaitsRuns(t.Context(), "swe") || store.asked != 0 || len(holds.readmitted()) != 0 {
			t.Errorf("without the lease the mail waits on: %v; the store was asked %d times, %v handed back",
				rig.coordinator.AwaitsRuns(t.Context(), "swe"), store.asked, holds.readmitted())
		}
		if ran := rig.fireRetries(); ran != 0 {
			t.Errorf("%d more looks without the lease", ran)
		}
	})
}

// A WAIT UNDER WAY KEEPS ITS HOLD AND ITS LOOK whatever else the seat meets: a delivery that
// raced the hold and was decided for another reason; a hold the queue refused, asked for again
// by the next delivery; and a seat whose only run is parked on another run, which has work still.
//
// Mutations, each red: have a decided delivery end the wait; leave a refused hold; count the
// runs at work alone.
func TestASeatsWaitForItsRunsGoesOn(t *testing.T) {
	t.Parallel()
	t.Run("beside a delivery that was decided", func(t *testing.T) {
		t.Parallel()
		rig, holds, store := unreadSeat(t)
		ctx, c := t.Context(), rig.coordinator
		c.RunsRead(ctx, "swe")
		if !c.AwaitsRuns(ctx, "swe") || !holds.holding("swe") {
			t.Fatal("a delivery decided meanwhile ended the wait of the others")
		}
		store.silent = false
		rig.fireRetries()
		if got := holds.readmitted(); len(got) != 1 || holds.holding("swe") {
			t.Errorf("%v was handed back, the inbox held %v; want the mail, and the inbox open", got, holds.holding("swe"))
		}
	})
	t.Run("where the queue refused the hold", func(t *testing.T) {
		t.Parallel()
		rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.SeatCap = func(string) int { return 2 } })
		refusing := &flakyHold{fail: true}
		rig.coordinator.hold = refusing
		rig.coordinator.AwaitRuns(t.Context(), "swe", coord.ErrUnavailable)
		refusing.fail = false
		if !rig.coordinator.AwaitsRuns(t.Context(), "swe") || !refusing.held {
			t.Errorf("a delivery that reached the waiting seat left its inbox held %v, want it", refusing.held)
		}
	})
	t.Run("for a run parked on another", func(t *testing.T) {
		t.Parallel()
		rig, holds, _ := unreadSeat(t)
		rig.coordinator.mu.Lock()
		delete(rig.coordinator.runs, "swe")
		rig.coordinator.waitingRuns["t1"] = heldRun{handle: "swe"}
		rig.coordinator.mu.Unlock()
		rig.fireRetries()
		if !rig.coordinator.AwaitsRuns(t.Context(), "swe") || len(holds.readmitted()) != 0 {
			t.Errorf("with a run parked on another and the store silent, %v was handed back", holds.readmitted())
		}
	})
}

// A WAIT IS OVER BEFORE ITS MAIL IS HANDED BACK: a delivery that comes back at once asks for
// itself, and where the store is silent for it still, its own wait stands once the look is done.
// One that joined the wait just ending would be left aside by it, with no look to come.
//
// Mutation: end the wait after the hand-back.
func TestAWaitIsOverBeforeItsMailIsHandedBack(t *testing.T) {
	t.Parallel()
	rig, holds, store := unreadSeat(t)
	ctx, c := t.Context(), rig.coordinator
	joined := false
	c.hold = &failingReadmit{holdSpy: holds, meanwhile: func() {
		joined = c.AwaitsRuns(ctx, "swe")
		c.AwaitRuns(ctx, "swe", coord.ErrUnavailable)
	}}
	store.silent = false
	rig.fireRetries()
	if joined {
		t.Error("what was handed back joined the wait that had just ended")
	}
	if got := rig.retries.delays(); !c.AwaitsRuns(ctx, "swe") || !holds.holding("swe") || len(got) != 1 {
		t.Errorf("its own wait is on %v, the inbox held %v, looks armed %v; want it, held, and one",
			c.AwaitsRuns(ctx, "swe"), holds.holding("swe"), got)
	}
}
