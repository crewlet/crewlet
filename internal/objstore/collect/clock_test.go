package collect

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// aheadBy rebuilds h's collector on a node whose clock runs d ahead of the
// store's, which dates every put and every upload's beginning.
func aheadBy(t *testing.T, h *harness, d time.Duration) {
	t.Helper()
	c, err := New(Options{Store: h.store, References: References{h.source},
		Now: func() time.Time { return h.clock.Now().Add(d) }})
	if err != nil {
		t.Fatal(err)
	}
	h.c = c
}

// A COLLECTOR WHOSE CLOCK RUNS AHEAD DELETES NOTHING EARLY: an object's age is
// its stamp against the store's own clock, the one that stamped it. Two hours
// ahead, a pass on the node's clock read an object the store wrote 23 hours
// ago as 25 hours old and deleted it an hour inside its grace. Its key, minted
// 23 hours ago on a true clock, is past the grace on the node's (the minted
// half's argued allowance), so only the stored half keeps it.
func TestACollectorAheadOfTheStoreDeletesNothingEarly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	aheadBy(t, h, 2*time.Hour)
	orphan := h.putAt(h.clock.Now(), "an upload whose record never came")

	h.clock.advance(23 * time.Hour)
	if r, err := h.c.Collect(t.Context()); err != nil || !r.Completed || r.Aged != 0 || r.Deleted != 0 {
		t.Fatalf("a pass 23 hours after the store wrote the object = %+v, %v; want it inside "+
			"the grace", r, err)
	}
	if !h.held(orphan) {
		t.Fatal("an object the store wrote 23 hours ago was deleted by a collector two hours ahead")
	}
	h.clock.advance(time.Hour + time.Minute)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Deleted != 1 {
		t.Fatalf("a pass past the grace on the store's clock = %+v, %v; want it deleted", r, err)
	}
}

// AND ABANDONS NO UPLOAD EARLY: an upload's beginning is the store's stamp
// too, and one still finishing (or a put the grace allows) is failed under
// its writer when it is abandoned an hour inside the grace.
func TestACollectorAheadOfTheStoreAbandonsNothingEarly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	aheadBy(t, h, 2*time.Hour)
	start := h.clock.Now()
	h.backend.begin(objstore.Pending{ID: "nameless", Started: start})
	h.backend.begin(objstore.Pending{ID: "keyed", Name: objstore.KeyAt(start).Name(), Started: start})

	h.clock.advance(23 * time.Hour)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Abandoned != 0 {
		t.Fatalf("a sweep 23 hours after the uploads began = %+v, %v; want nothing abandoned", r, err)
	}
	if got := h.backend.pendingIDs(); !slices.Equal(got, []string{"keyed", "nameless"}) {
		t.Fatalf("pending = %q; a collector two hours ahead abandoned an upload early", got)
	}
	h.clock.advance(time.Hour + time.Minute)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Abandoned != 2 {
		t.Fatalf("a sweep past the grace on the store's clock = %+v, %v; want both abandoned", r, err)
	}
}

// A STAMP EXACTLY A GRACE BEFORE THE STORE'S READING IS NOT PAST IT: S3's
// reading is floored to the second its stamp may share, so the object may be
// up to a second younger than it reads.
func TestAStampExactlyAGraceOldIsKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	orphan := h.putAt(start.Add(-time.Hour), "stored exactly a grace before the reading")
	h.backend.begin(objstore.Pending{ID: "nameless", Started: start})

	h.clock.advance(PendingGrace)
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Deleted != 0 || r.Abandoned != 0 {
		t.Fatalf("a pass exactly a grace after the store's stamps = %+v, %v; want nothing judged "+
			"past it", r, err)
	}
	if !h.held(orphan) {
		t.Fatal("an object stored exactly a grace before the reading was deleted")
	}
}

// A STORE WHOSE CLOCK CANNOT BE READ HAS NOTHING JUDGED: no node's clock
// stands in for it, since one running ahead deletes early. The pass deletes
// and abandons nothing, ends incomplete, and its report names the cause.
func TestAStoreWhoseClockCannotBeReadHasNothingJudged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	orphan := h.put("an orphan past its grace")
	h.backend.begin(objstore.Pending{ID: "nameless", Started: h.clock.Now()})
	h.clock.advance(PendingGrace + time.Hour)
	h.backend.clockErr = fmt.Errorf("s3obj: read the bucket's clock: %w", objstore.ErrNoClock)

	r, err := h.c.Collect(t.Context())
	if !errors.Is(err, objstore.ErrNoClock) {
		t.Fatalf("a pass over a store whose clock was not read = %v; want ErrNoClock", err)
	}
	if r.Completed || r.Deleted != 0 || r.Abandoned != 0 || h.backend.listings() != 0 {
		t.Fatalf("the pass = %+v after %d listings; want nothing listed, deleted or abandoned",
			r, h.backend.listings())
	}
	if !h.held(orphan) || !slices.Equal(h.backend.pendingIDs(), []string{"nameless"}) {
		t.Fatal("a pass with no reading of the store's clock deleted or abandoned something")
	}
	if got := h.c.Status().Collect; !strings.Contains(got.Error, "clock could not be read") ||
		!strings.Contains(got.Error, objstore.ErrNoClock.Error()) {
		t.Fatalf("the report = %+v; want it to name the unread clock", got)
	}
}
