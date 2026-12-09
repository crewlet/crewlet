package signedask

import (
	"errors"
	"strconv"
	"strings"
	"sync"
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
	g := c.Guard(signedasktest.Uncounted)
	// A BUCKET BOUNDARY, so each id's window ends where its bucket does and
	// the counts below hold wherever instant sits.
	start := time.Unix(bucketEnd(instant), 0).UTC()
	for i := range 3 {
		until := start.Add(time.Duration(i+1) * guardBucket)
		if why := took(t, g, "r-"+strconv.Itoa(i), until, 0, start); why != "" {
			t.Fatalf("r-%d = %q, want it taken", i, why)
		}
	}
	if g.held != 3 || len(g.buckets) != 3 {
		t.Fatalf("the guard holds %d ids in %d buckets, want 3 in 3", g.held, len(g.buckets))
	}
	later := start.Add(2 * guardBucket)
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

// ONE ID IS ONE TAKE HOWEVER ITS COPIES' DEADLINES DIFFER: a copy whose
// window ends in another bucket than the first's is still a replay, because a
// take probes every live bucket, as the map keyed by id did before buckets.
//
// Mutation: hold probes only the bucket the copy's window ends in: the second
// copy is taken, red.
func TestOneIDIsOneTakeHoweverItsCopiesDeadlinesDiffer(t *testing.T) {
	t.Parallel()
	c := channel(t, "test.channel", fleetRing)
	g := c.Guard(signedasktest.Uncounted)
	first, second := instant.Add(time.Minute), instant.Add(guardBucket+2*time.Minute)
	if bucketEnd(first) == bucketEnd(second) {
		t.Fatalf("both deadlines end in the bucket ending %d: the case needs two", bucketEnd(first))
	}
	if why := took(t, g, "r-1", first, 0, instant); why != "" {
		t.Fatalf("r-1 = %q, want it taken", why)
	}
	if why := took(t, g, "r-1", second, 0, instant); !strings.Contains(why, "taken already") {
		t.Errorf("a copy of r-1 with a deadline in a later bucket = %q, want it refused as a replay", why)
	}
}

// A CHANNEL'S COUNT IS EVERY ID ITS GUARDS HOLD: each take adds one, a dropped
// bucket takes its ids away, and a closed guard withdraws what it held, so the
// count is the ids the channel's guards hold now. Each guard binds the count
// once, as it is built, so a take never looks it up. A closed guard takes
// nothing more.
//
// Mutations: count moves nothing: it reads 0, red. A guard binds its meter on
// every move rather than once: binds reads more than two, red.
func TestAChannelsCountIsEveryIDItsGuardsHold(t *testing.T) {
	t.Parallel()
	held := &signedasktest.Held{}
	c := channel(t, "test.channel", fleetRing)
	first, second := c.Guard(held.Meter), c.Guard(held.Meter)
	for i := range 3 {
		took(t, first, "f-"+strconv.Itoa(i), instant.Add(time.Second), 0, instant)
	}
	took(t, second, "s-0", instant.Add(2*guardBucket), 0, instant)
	if n := held.Of("test.channel"); n != 4 {
		t.Fatalf("after four takes on two guards the count reads %d, want 4", n)
	}
	later := time.Unix(bucketEnd(instant.Add(time.Second)), 0)
	took(t, first, "f-later", later.Add(time.Second), 0, later)
	if n := held.Of("test.channel"); n != 2 {
		t.Errorf("after a take dropped three ids the count reads %d, want 2", n)
	}
	first.Close()
	if n := held.Of("test.channel"); n != 1 {
		t.Errorf("after a guard holding one id closed the count reads %d, want 1", n)
	}
	if why := took(t, first, "f-after", later.Add(time.Minute), 0, later); why == "" {
		t.Error("a closed guard took a request")
	}
	if n := held.Binds("test.channel"); n != 2 {
		t.Errorf("two guards bound the count %d times, want once each", n)
	}
}

// A GUARD WITHOUT A COUNT IS REFUSED WHERE IT IS BUILT: an owner that forgot
// to bind its meter fails the first time anything builds it, where a guard
// counting nothing would hide its ids from the gauge for good. A meter that
// binds nothing is refused alike, and so is a kept guard, before its file is
// asked anything.
//
// Mutation: Guard keeps a nil meter's guard: nothing panics, red.
func TestAGuardWithoutACountIsRefusedWhereItIsBuilt(t *testing.T) {
	t.Parallel()
	c := channel(t, "test.channel", fleetRing)
	for name, build := range map[string]func(){
		"a nil meter":             func() { c.Guard(nil) },
		"a meter binding nothing": func() { c.Guard(func(string) func(int64) { return nil }) },
		"a kept guard's nil meter": func() {
			file := signedasktest.NewLedger()
			file.Refuse(errors.New("the file was asked"))
			_, _ = c.KeptGuard(t.Context(), file, instant, nil)
		},
	} {
		func() {
			defer func() {
				why, _ := recover().(string)
				if !strings.Contains(why, "test.channel") || !strings.Contains(why, "Held") {
					t.Errorf("%s built a guard (recovered %q), want a panic naming the channel and Held",
						name, why)
				}
			}()
			build()
		}()
	}
}

// A GUARD DRIVEN FROM MANY GOROUTINES COUNTS EXACTLY: takes, writes the file
// refuses (each let go again), bucket drops and replays race on one guard,
// and every move is computed under the guard's lock, so once they are done
// the count is what the guard holds, and after Close both are zero.
//
// Mutation: hold reads held after letting go of the lock: -race reports it,
// red.
func TestAGuardDrivenFromManyGoroutinesCountsExactly(t *testing.T) {
	t.Parallel()
	c := channel(t, "test.channel", fleetRing)
	file := signedasktest.NewLedger()
	held := &signedasktest.Held{}
	g, err := c.KeptGuard(t.Context(), file, instant, held.Meter)
	if err != nil {
		t.Fatal(err)
	}
	file.Refuse(errors.New("disk full"))
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 64 {
				// EACH WORKER'S CLOCK WALKS ACROSS BUCKETS, so its takes drop
				// what the others' took into buckets ended by its now.
				now := instant.Add(time.Duration(i) * guardBucket / 8)
				id := "w" + strconv.Itoa(w) + "-" + strconv.Itoa(i)
				_, _ = g.take(t.Context(), id, now.Add(time.Minute), 0, now, i%3 == 0)
				_, _ = g.take(t.Context(), id, now.Add(time.Minute), 0, now, false)
			}
		})
	}
	wg.Wait()
	if n := held.Of("test.channel"); n != int64(g.held) {
		t.Errorf("after the race the count reads %d and the guard holds %d", n, g.held)
	}
	g.Close()
	if n := held.Of("test.channel"); n != 0 || g.held != 0 {
		t.Errorf("after Close the count reads %d and the guard holds %d, want 0 and 0", n, g.held)
	}
}
