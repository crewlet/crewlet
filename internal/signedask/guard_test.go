package signedask

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// A GUARD'S MEMORY RETURNS AS ITS BUCKETS END: ids whose windows end in three
// buckets are held in three, and a take past the first two's ends drops them,
// so both the ids held and the buckets holding them fall, with nothing left
// for a later sweep to scan.
//
// Mutation: hold skips dropping an ended bucket: three buckets and four ids
// stay, red.
func TestAGuardsMemoryReturnsAsItsBucketsEnd(t *testing.T) {
	t.Parallel()
	c := channel(t, "test.channel", fleetRing)
	g := c.Guard(nil)
	for i := range 3 {
		until := instant.Add(time.Duration(i+1) * guardBucket)
		if why := took(t, g, "r-"+strconv.Itoa(i), until, 0, instant); why != "" {
			t.Fatalf("r-%d = %q, want it taken", i, why)
		}
	}
	if g.held != 3 || len(g.buckets) != 3 {
		t.Fatalf("the guard holds %d ids in %d buckets, want 3 in 3", g.held, len(g.buckets))
	}
	later := instant.Add(2 * guardBucket)
	if why := took(t, g, "r-later", later.Add(guardBucket+time.Minute), 0, later); why != "" {
		t.Fatalf("r-later = %q, want it taken", why)
	}
	if g.held != 2 || len(g.buckets) != 2 {
		t.Errorf("past two buckets' ends the guard holds %d ids in %d buckets, want 2 in 2 "+
			"(r-2's and r-later's)", g.held, len(g.buckets))
	}
}

// TWO IDS SHARING A KEY NEVER ADMIT A REPLAY: the later is refused as one, so
// nothing runs and its asker asks again. Here r-fresh is given r-held's key by
// hand, as a 64-bit collision would; the write is refused before the node's
// file is asked, so the file never holds r-fresh.
//
// Mutation: hold ignores a held key whose id it cannot confirm (admits on a
// match): r-fresh is admitted and kept, red.
func TestTwoIDsSharingAKeyNeverAdmitAReplay(t *testing.T) {
	t.Parallel()
	c := channel(t, "test.channel", fleetRing)
	file := signedasktest.NewLedger()
	g := keptGuard(t, c, file, instant)
	held := ask{ID: "r-held", Deadline: instant.Add(time.Minute), Do: "remove node-c", Write: true}
	if got := c.Admit(t.Context(), sealed(t, c, held), g, instant); got.Disposition != Admitted {
		t.Fatalf("r-held = %+v, want it admitted", got)
	}
	ids := g.buckets[bucketEnd(held.Deadline)]
	delete(ids, g.key(held.ID))
	ids[g.key("r-fresh")] = struct{}{}

	fresh := ask{ID: "r-fresh", Deadline: instant.Add(time.Minute), Do: "remove node-d", Write: true}
	got := c.Admit(t.Context(), sealed(t, c, fresh), g, instant)
	if got.Disposition != Stale || !strings.Contains(got.Why, "taken already") {
		t.Fatalf("a fresh write sharing a held key = %+v, want it refused as a replay", got)
	}
	if file.Holds("test.channel", fresh.ID) {
		t.Error("the node file kept a write its guard refused")
	}
}

// A CHANNEL'S METER IS TOLD EVERY ID ITS GUARDS HOLD: each take adds one, a
// dropped bucket takes its ids away, and a closed guard withdraws what it held,
// so the sum of a channel's reports is the ids its guards hold now. A closed
// guard takes nothing more.
//
// Mutation: report tells the meter nothing: it reads 0, red.
func TestAChannelsMeterIsToldEveryIDItsGuardsHold(t *testing.T) {
	t.Parallel()
	held := map[string]int{}
	meter := func(channel string, by int) { held[channel] += by }
	c := channel(t, "test.channel", fleetRing)
	first, second := c.Guard(meter), c.Guard(meter)
	for i := range 3 {
		took(t, first, "f-"+strconv.Itoa(i), instant.Add(time.Second), 0, instant)
	}
	took(t, second, "s-0", instant.Add(2*guardBucket), 0, instant)
	if n := held["test.channel"]; n != 4 || len(held) != 1 {
		t.Fatalf("after four takes on two guards the meter reads %v, want test.channel 4", held)
	}
	later := instant.Add(guardBucket)
	took(t, first, "f-later", later.Add(time.Second), 0, later)
	if n := held["test.channel"]; n != 2 {
		t.Errorf("after a take dropped three ids the meter reads %d, want 2", n)
	}
	first.Close()
	if n := held["test.channel"]; n != 1 {
		t.Errorf("after a guard holding one id closed the meter reads %d, want 1", n)
	}
	if why := took(t, first, "f-after", later.Add(time.Minute), 0, later); why == "" {
		t.Error("a closed guard took a request")
	}
}
