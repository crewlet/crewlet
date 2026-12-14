package livestate

import (
	"fmt"
	"testing"
)

// Internal because the eviction contract is the point and the type is not
// exported: what a caller sees of it is only that a dedupe stops holding very
// old ids, which is true of any cap.

func TestABoundedSetEvictsOldestFirst(t *testing.T) {
	t.Parallel()
	b := newBoundedSet(3)
	for i := range 5 {
		b.put(fmt.Sprint(i))
	}
	if b.len() != 3 {
		t.Fatalf("len = %d, want the cap of 3", b.len())
	}
	for _, gone := range []string{"0", "1"} {
		if b.has(gone) {
			t.Errorf("%q survived past the cap", gone)
		}
	}
	for _, kept := range []string{"2", "3", "4"} {
		if !b.has(kept) {
			t.Errorf("%q was evicted before an older key", kept)
		}
	}
}

func TestRePuttingAKeyDoesNotPromoteIt(t *testing.T) {
	t.Parallel()
	// The order is an EVICTION order, not a recency ranking. Promoting on
	// every write would let a hot key hold the map open while the cap
	// silently stopped bounding anything.
	b := newBoundedSet(3)
	b.put("a")
	b.put("b")
	b.put("a") // re-put, and still the oldest
	b.put("c")
	b.put("d")

	if b.has("a") {
		t.Error("a re-put key was promoted past its eviction slot")
	}
	if b.len() != 3 {
		t.Errorf("len = %d, want 3", b.len())
	}
}

// A removed key is out of the eviction order too: put again, it is evicted in
// its new place rather than early, in the slot it held before.
func TestARemovedKeyPutAgainIsEvictedInItsNewPlace(t *testing.T) {
	t.Parallel()
	b := newBoundedSet(3)
	b.put("a")
	b.put("b")
	b.remove("a")
	if b.has("a") || b.len() != 1 {
		t.Fatalf("after remove: has(a) = %v, len = %d, want false and 1", b.has("a"), b.len())
	}
	b.put("a") // now the newest
	b.put("c")
	b.put("d") // evicts b, the oldest
	if !b.has("a") || b.has("b") {
		t.Errorf("has(a) = %v, has(b) = %v: the re-put key was evicted in its old slot",
			b.has("a"), b.has("b"))
	}
}

// TestTheBackingArrayStaysBoundedAcrossManyEvictions is the measurement that
// retired a compaction step.
//
// The concern was real — a forward re-slice keeps pointing into the same array
// — but the conclusion was not: the re-slice also REDUCES the remaining
// capacity, so the next append past it reallocates and drops the old array.
// This pins that, so a change to the eviction that broke it would show up as a
// growing array rather than as memory nobody measures.
func TestTheBackingArrayStaysBoundedAcrossManyEvictions(t *testing.T) {
	t.Parallel()
	b := newBoundedSet(4)
	for i := range 10_000 {
		b.put(fmt.Sprint(i))
	}
	if got := cap(b.order); got > 8*b.limit {
		t.Errorf("eviction order capacity = %d after 10k puts, want it bounded "+
			"near the limit of %d", got, b.limit)
	}
	if b.len() != 4 {
		t.Errorf("len = %d, want the cap", b.len())
	}
}
