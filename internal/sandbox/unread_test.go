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
	if want := []time.Duration{1, 2, 4, 8, 16, 30, 30}; !slices.EqualFunc(waits, want,
		func(got, want time.Duration) bool { return got == want*time.Second }) {
		t.Errorf("the looks waited %v, want %v seconds", waits, want)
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
	if got := rig.retries.delays(); !slices.Equal(got, []time.Duration{30 * time.Second}) {
		t.Errorf("the next wait is %v, want it as long as the last", got)
	}
	rig.fireRetries()
	c.RunsRead(ctx, "swe")
	c.AwaitRuns(ctx, "swe", coord.ErrUnavailable)
	if got := rig.retries.delays(); !slices.Equal(got, []time.Duration{time.Second}) {
		t.Errorf("a wait after a delivery was decided is %v, want it anew", got)
	}
}

// failingReadmit is an inbox that hands nothing back while it fails.
type failingReadmit struct {
	*holdSpy
	fails bool
}

func (h *failingReadmit) Readmit(ctx context.Context, handle, key, turn string, but ...uuid.UUID) (int, error) {
	if h.fails {
		return 0, errors.New("the queue refused")
	}
	return h.holdSpy.Readmit(ctx, handle, key, turn, but...)
}

// EVERY WAIT ENDS: with the seat's last run, though the store stays silent; at the next look
// where the queue handed nothing back; and with the seat, whose next holder owes none of it.
//
// Mutations, each red: ask on for a seat with no run; count a refused hand-back as done; keep
// the wait past the seat's release.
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
}
