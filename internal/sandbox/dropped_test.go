package sandbox_test

import (
	"bytes"
	"errors"
	"strings"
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
// ONCE ITS ENDING TAKES THEM THEY ARE THE ENDING'S: those it gives back, in one
// write that refuses every later copy, whatever a repeat names, and one asked to
// be forgotten is answered as taken, never removed.
//
// Mutations: report a copy kept that the store undid, and the gone run's is; take
// without closing, and a copy joins or leaves what the ending publishes.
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
	for _, c := range []sandbox.DroppedCopy{copyOf("w4", "four"), copyOf("w5", "five")} {
		if kept, err := store.KeepDropped(ctx, "t1", c); err != nil || !kept {
			t.Fatalf("keeping %s: %v, %v", c.Wake, kept, err)
		}
	}
	if _, taken, err := store.ForgetDropped(ctx, "t1", "w2"); err != nil || taken {
		t.Fatalf("forgetting w2 = %v, %v, want it removed", taken, err)
	}
	for _, wakes := range [][]string{{"w4", "w2", "w1"}, {"w5"}} {
		got, err := store.TakeDropped(ctx, "t1", wakes)
		if err != nil || len(got) != 2 || string(got[0].Sealed) != "one" || got[1].Wake != "w4" {
			t.Fatalf("the ending takes %+v (%v), want the first copy of w1, then w4", got, err)
		}
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w6", "six")); err != nil || kept {
		t.Errorf("a copy kept after the ending took them = %v, %v, want none kept", kept, err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w4", "again")); err != nil || !kept {
		t.Errorf("a taken copy kept again = %v, %v, want it standing", kept, err)
	}
	if c, taken, err := store.ForgetDropped(ctx, "t1", "w4"); err != nil || !taken || string(c.Sealed) != "four" {
		t.Errorf("forgetting a taken copy = %+v, %v, %v, want it answered as taken", c, taken, err)
	}
	if _, taken, err := store.ForgetDropped(ctx, "t1", "w5"); err != nil || taken {
		t.Errorf("forgetting a copy the ending left = %v, %v, want it not taken", taken, err)
	}
	if got, err := store.TakeDropped(ctx, "t1", nil); err != nil || len(got) != 2 {
		t.Errorf("the ending repeated takes %+v (%v), want the same two", got, err)
	}
}

// WHAT STARTED A TURN IS KEPT WHOLE OR NOT AT ALL, in one write: a part that held
// some of it would have its run give its work away without the rest. One kept
// already stands beside those it came with, and what is held reads back in order.
//
// Mutations: keep those that fit, and a refused write leaves one; answer kept for
// the first alone, and a part closed on one of two says both are kept.
func TestTheCopiesOfOneWriteAreKeptTogether(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	copyOf := func(wake string, size int) sandbox.DroppedCopy {
		return sandbox.DroppedCopy{Wake: wake, Sealed: bytes.Repeat([]byte("x"), size)}
	}
	if held, err := store.HeldDropped(ctx, "t1"); err != nil || len(held) != 0 {
		t.Fatalf("a run with no record holds %d copies (%v), want none", len(held), err)
	}
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if kept, err := store.KeepDropped(ctx, "t1"); err == nil || kept {
		t.Errorf("a write of no copy = %v, %v, want it refused", kept, err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w1", 1), copyOf("w2", sandbox.RowBytes)); !errors.Is(err,
		sandbox.ErrDroppedFull) || kept {

		t.Errorf("two copies, the second past the part's bound = %v, %v, want ErrDroppedFull", kept, err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w1", 1)); err != nil || !kept {
		t.Fatalf("keeping w1: %v, %v", kept, err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w1", 2), copyOf("w3", 3)); err != nil || !kept {
		t.Fatalf("keeping w1 again beside w3: %v, %v", kept, err)
	}
	held, err := store.HeldDropped(ctx, "t1")
	if err != nil || len(held) != 2 || held[0].Wake != "w1" || len(held[0].Sealed) != 1 || held[1].Wake != "w3" {
		t.Fatalf("the run holds %+v (%v), want the first copy of w1, then w3", held, err)
	}
	if _, err := store.TakeDropped(ctx, "t1", []string{"w1"}); err != nil {
		t.Fatal(err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", copyOf("w1", 1), copyOf("w3", 3)); err != nil || kept {
		t.Errorf("two copies, one the ending took and one it left = %v, %v, want them not kept", kept, err)
	}
}

// A PART CLOSED EMPTY STAYS CLOSED: an ending that found no copy still refuses
// one kept behind it, which nothing would publish.
//
// Mutation: write nothing where there is no copy to take, and one is kept.
func TestAnEndingThatFoundNoCopyRefusesOneKeptBehindIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.TakeDropped(ctx, "t1", []string{"w1"}); err != nil || len(got) != 0 {
		t.Fatalf("a run with no copy = %+v, %v", got, err)
	}
	if kept, err := store.KeepDropped(ctx, "t1", sandbox.DroppedCopy{Wake: "w1", Sealed: []byte("one")}); err != nil || kept {
		t.Errorf("a copy kept behind the ending = %v, %v, want none", kept, err)
	}
}

// A PART ITS ENDING CANNOT CLOSE IS NEVER WRITTEN: the copies leave room for the mark
// their ending adds, or that ending is refused on every try and its seat's inbox waits
// behind it for good.
//
// Mutation: hold a copy to the row's whole bound, and the first is kept.
func TestACopyLeavesRoomForItsEndingsMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	if _, err := store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe",
		CreatedAt: time.Now().UTC()}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	// weighing is a copy whose part, holding it alone, weighs size bytes: a seal
	// is written four bytes to three, and the wake's id makes up the rest.
	weighing := func(size int) sandbox.DroppedCopy {
		rest := size - len(`{"copies":[{"wake":"","sealed":""}]}`)
		wake := 4 + rest%4
		return sandbox.DroppedCopy{Wake: strings.Repeat("w", wake), Sealed: bytes.Repeat([]byte("x"), (rest-wake)/4*3)}
	}
	room := sandbox.RowBytes - len(`,"closed":true`)
	if kept, err := store.KeepDropped(ctx, "t1", weighing(room+1)); !errors.Is(err, sandbox.ErrDroppedFull) || kept {
		t.Errorf("a copy that leaves its ending's mark a byte short = %v, %v, want ErrDroppedFull", kept, err)
	}
	last := weighing(room)
	if kept, err := store.KeepDropped(ctx, "t1", last); err != nil || !kept {
		t.Fatalf("a copy that leaves the mark its room = %v, %v, want it kept", kept, err)
	}
	if got, err := store.TakeDropped(ctx, "t1", []string{last.Wake}); err != nil || len(got) != 1 {
		t.Errorf("the ending takes %d copies (%v), want the one", len(got), err)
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
