package sandbox_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A COPY LASTS AS LONG AS ITS RUN'S RECORD, AND NO LONGER. One a wake, kept in
// order; one forgotten is gone; a run with no record keeps none and says so with
// no error, which its caller reads as an ending already made; and one past what
// a value may hold is refused, leaving those kept.
//
// Mutation: report a copy kept that the store undid, and the gone run's is.
func TestACopyOfADroppedDeliveryLastsAsLongAsItsRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := memory.NewFleet()
	store := sandbox.NewCoordStore(fleet, unmeasuredFleet)
	copyOf := func(wake, words string) sandbox.DroppedCopy {
		return sandbox.DroppedCopy{Wake: wake, Sealed: []byte(words)}
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w1", "one")); err != nil || kept {
		t.Fatalf("a run with no record kept a copy: %v, %v", kept, err)
	}
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []sandbox.DroppedCopy{copyOf("w1", "one"), copyOf("w2", "two"), copyOf("w1", "again")} {
		if kept, err := store.KeepDropped(ctx, "t1", c); err != nil || !kept {
			t.Fatalf("keeping %s: %v, %v", c.Wake, kept, err)
		}
	}
	huge := sandbox.DroppedCopy{Wake: "w3", Sealed: bytes.Repeat([]byte("x"), sandbox.RowBytes)}
	if kept, err := store.KeepDropped(ctx, "t1", huge); !errors.Is(err, sandbox.ErrDroppedFull) || kept {
		t.Errorf("a copy past the part's bound = %v, %v, want ErrDroppedFull", kept, err)
	}
	got, err := store.Dropped(ctx, "t1")
	if err != nil || len(got) != 2 || string(got[0].Sealed) != "one" || got[1].Wake != "w2" {
		t.Fatalf("the run keeps %+v (%v), want the first copy of each wake in order", got, err)
	}
	if err := store.ForgetDropped(ctx, "t1", "w1"); err != nil {
		t.Fatal(err)
	}
	if got, err = store.Dropped(ctx, "t1"); err != nil || len(got) != 1 || got[0].Wake != "w2" {
		t.Errorf("after forgetting one the run keeps %+v (%v), want the other", got, err)
	}
}

// WHO STOPPED A TURN IN ITS FRAME IS KEPT WITH THE END THAT FRAME OWED, and only
// that end's: a second end, dropped because the first stands, leaves the first
// one's stopper.
//
// Mutation: write the facts whether or not the end is taken, and a stop refused
// names its stopper for an end that was no stop.
func TestAnEndsFactsAreTheDecidedEnds(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]*sandbox.FrameStop{
		"stopped first": {By: "ana", ByKind: "human"}, "ended first": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
			if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
				CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
				t.Fatal(err)
			}
			for _, stop := range []*sandbox.FrameStop{first, {By: "bob", ByKind: "human"}} {
				if _, _, err := store.OweEnd(ctx, "t1", []byte(`{"outcome":"stopped"}`),
					sandbox.EndFacts{Stop: stop}); err != nil {
					t.Fatal(err)
				}
			}
			run, _, err := store.Get(ctx, "t1")
			if err != nil {
				t.Fatal(err)
			}
			if got := run.FrameStop; (got == nil) != (first == nil) || got != nil && *got != *first {
				t.Errorf("the row names the stopper %+v, want the first end's, %+v", got, first)
			}
		})
	}
}
