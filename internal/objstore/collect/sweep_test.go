package collect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
)

// upload is an upload begun at the clock's instant under a key minted then, as
// the broker's bucket shows a finished object whose metadata its leader lost.
func (h *harness) upload(id string) objstore.Key {
	h.t.Helper()
	k := objstore.KeyAt(h.clock.Now())
	h.backend.begin(objstore.Pending{ID: id, Name: k.Name(), Started: h.clock.Now()})
	return k
}

// AN UPLOAD WHOSE OBJECT A ROW NAMES IS KEPT AND REPORTED, by its object and
// its own identifier: on the broker those bytes may be the file's only ones,
// their metadata lost by the member that leads. It goes at the first pass after
// the row lets the object go.
//
// Mutation: abandon every upload under a key past the grace, and the file's
// bytes go.
func TestAnUploadStillNamedIsKeptAndReported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	k := h.upload("PIECES")
	h.source.name(objstore.Object{Key: k}, "q3.md")
	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || !r.Completed || r.Abandoned != 0 {
		t.Fatalf("a sweep over an upload a row names = %+v, %v; want it kept, the collection whole", r, err)
	}
	if !slices.Equal(h.backend.pendingIDs(), []string{"PIECES"}) {
		t.Fatal("the bytes of an object a row names were abandoned")
	}
	for _, said := range []string{"kept 1 ", k.Name(), "PIECES"} {
		if !strings.Contains(r.SweepError, said) {
			t.Errorf("the report says %q; want it to say %q", r.SweepError, said)
		}
	}

	h.source.unname(k)
	if r, err = h.c.Collect(t.Context()); err != nil || r.Abandoned != 1 || r.SweepError != "" {
		t.Fatalf("a sweep once no row names it = %+v, %v; want it abandoned, nothing to report", r, err)
	}
}

// A REPORT COUNTS EVERY UPLOAD KEPT AND NAMES THE FIRST FEW: a member that lost
// a block file can leave thousands, and the fleet's record cuts the sentence.
func TestAReportNamesOnlyTheFirstUploadsKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range keptShown + 2 {
		h.source.name(objstore.Object{Key: h.upload(fmt.Sprintf("PIECES-%d", i))}, fmt.Sprintf("%d.md", i))
	}
	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || !strings.Contains(r.SweepError, fmt.Sprintf("kept %d ", keptShown+2)) {
		t.Fatalf("a sweep that kept %d = %+v, %v; want them counted", keptShown+2, r, err)
	}
	if got := strings.Count(r.SweepError, "PIECES-"); got != keptShown {
		t.Errorf("the report names %d uploads in %q, want %d", got, r.SweepError, keptShown)
	}
}

// AN UPLOAD WHOSE OBJECT A COORDINATION RECORD NAMES IS KEPT TOO, as a finished
// object it names is (ADR-0206).
//
// Mutation: judge the sweep by the tables alone, and the export's part goes.
func TestAnUploadARecordNamesIsKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := &recordStore{}
	h.withRecords(records)
	records.set([]objstore.Key{h.upload("PART")}, nil)
	h.clock.advance(PendingGrace + time.Hour)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Abandoned != 0 {
		t.Fatalf("a sweep over an upload a record names = %+v, %v; want it kept", r, err)
	}
	records.set(nil, nil)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Abandoned != 1 {
		t.Fatalf("a sweep once the record is gone = %+v, %v; want it abandoned", r, err)
	}
}

// AN UPLOAD WHOSE NAME THIS BUILD CANNOT READ IS KEPT AND REPORTED, however old:
// a newer build that spells it otherwise may have finished it. One that says no
// name at all goes by the grace.
//
// Mutation: take the one for the other, and the newer build's file goes.
func TestAnUploadWhoseNameCannotBeReadIsKeptAndReported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.backend.begin(objstore.Pending{ID: "NAMELESS", Started: h.clock.Now()})
	h.backend.begin(objstore.Pending{ID: "SPELLED-OTHERWISE", Started: h.clock.Now(), Unreadable: true})
	if r, err := h.c.Collect(t.Context()); err != nil || r.SweepError != "" {
		t.Fatalf("a sweep inside the grace = %+v, %v; want nothing to report", r, err)
	}
	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || !r.Completed || r.Abandoned != 1 {
		t.Fatalf("a sweep = %+v, %v; want the nameless upload alone abandoned", r, err)
	}
	if !slices.Equal(h.backend.pendingIDs(), []string{"SPELLED-OTHERWISE"}) {
		t.Fatalf("left pending: %q", h.backend.pendingIDs())
	}
	for _, said := range []string{"kept 1 ", "cannot read", "SPELLED-OTHERWISE"} {
		if !strings.Contains(r.SweepError, said) {
			t.Errorf("the report says %q; want it to say %q", r.SweepError, said)
		}
	}
}

// BYTES THE BACKEND KNOWS ARE NO OBJECT'S GO WHATEVER NAMES THE KEY: a put that
// failed before the one that finished the object. Nothing is asked of the
// estate for them.
//
// Mutation: judge a leftover by the rows, and an S3 upload of a file that was
// tried again is billed for as long as the file stands.
func TestALeftoverGoesWhateverNamesItsKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	k := objstore.KeyAt(h.clock.Now())
	h.source.name(objstore.Object{Key: k}, "q3.md")
	h.backend.begin(objstore.Pending{ID: "FIRST-TRY", Name: k.Name(), Started: h.clock.Now(), Leftover: true})
	h.clock.advance(PendingGrace + time.Hour)
	if r, err := h.c.Collect(t.Context()); err != nil || r.Abandoned != 1 || r.SweepError != "" {
		t.Fatalf("a sweep over a leftover = %+v, %v; want it abandoned", r, err)
	}
	if h.source.barriers != 0 {
		t.Errorf("a sweep of a leftover alone took %d barriers, want none", h.source.barriers)
	}
}

// AN UPLOAD NOTHING CAN JUDGE IS KEPT, by each condition a deletion has, and the
// report says why. What needs no judgement goes all the same.
//
// Mutation: abandon on a judgement's error, and every case loses the bytes.
func TestAnUploadThatCannotBeJudgedIsKept(t *testing.T) {
	t.Parallel()
	unread := errors.New("coord: the store is unavailable")
	for _, tc := range []struct {
		name string
		set  func(h *harness, o *Options)
		says string
		// barriers is how many the pass takes before it knows.
		barriers int
		// failed is whether the collection itself fails, its own object
		// being as impossible to judge.
		failed bool
	}{
		{name: "a record this node could not apply", says: errIncomplete.Error(), barriers: 1,
			set: func(h *harness, _ *Options) { h.source.incomplete = true }},
		{name: "rows this build cannot see", says: "a newer build's log",
			set: func(_ *harness, o *Options) {
				o.Unseen = func(context.Context) (string, error) { return "a newer build's log", nil }
			}},
		{name: "an estate that could not be brought current", says: unread.Error(), barriers: 1, failed: true,
			set: func(h *harness, _ *Options) { h.source.barrierErr = unread }},
		{name: "records that cannot be read", says: unread.Error(), failed: true,
			set: func(_ *harness, o *Options) {
				o.References = append(o.References, Records("company_export",
					func(context.Context) ([]objstore.Key, error) { return nil, unread }))
			}},
	} {
		// WITH AN OBJECT TO JUDGE AND WITHOUT ONE: the sweep meets the
		// reason itself, or finds the collection stopped by it and takes no
		// second barrier.
		for _, beside := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/beside an object %v", tc.name, beside), func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				opts := Options{Store: h.store, References: References{h.source}, Now: h.clock.Now}
				tc.set(h, &opts)
				c, err := New(opts)
				if err != nil {
					t.Fatal(err)
				}
				h.upload("KEYED")
				h.backend.begin(objstore.Pending{ID: "nameless", Started: h.clock.Now()})
				h.backend.begin(objstore.Pending{ID: "leftover", Name: objstore.KeyAt(h.clock.Now()).Name(),
					Started: h.clock.Now(), Leftover: true})
				if beside {
					h.put("an orphan")
				}
				h.clock.advance(PendingGrace + time.Hour)
				r, err := c.Collect(t.Context())
				if (err != nil) != (tc.failed && beside) {
					t.Errorf("the collection = %v; want it failed %v", err, tc.failed && beside)
				}
				if got := h.backend.pendingIDs(); !slices.Equal(got, []string{"KEYED"}) || r.Abandoned != 2 {
					t.Fatalf("the sweep left %q and abandoned %d; want the keyed upload alone kept", got, r.Abandoned)
				}
				if !strings.Contains(r.SweepError, "kept 1 ") || !strings.Contains(r.SweepError, tc.says) {
					t.Errorf("the report says %q; want one kept, and %q", r.SweepError, tc.says)
				}
				if h.source.barriers != tc.barriers {
					t.Errorf("the pass took %d barriers, want %d", h.source.barriers, tc.barriers)
				}
			})
		}
	}
}

// A SWEEP JUDGES BY THE COLLECTION'S OWN PIN, A BATCH AT A TIME: one barrier a
// pass, and no question wider than the one a domain's plan gate plans.
//
// Mutation: judge the uploads all at once, or pin the sweep on its own.
func TestASweepJudgesInBatchesByTheCollectionsPin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.put("an orphan")
	for i := range JudgeBatch + 1 {
		h.upload(fmt.Sprintf("PIECES-%d", i))
	}
	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Deleted != 1 || r.Abandoned != JudgeBatch+1 || r.SweepError != "" {
		t.Fatalf("the pass = %+v, %v; want the orphan deleted and every upload abandoned", r, err)
	}
	if h.source.barriers != 1 {
		t.Errorf("the pass took %d barriers, want one", h.source.barriers)
	}
	// The orphan's question, the uploads' full batch and what was left.
	if h.source.judged != 3 {
		t.Errorf("the pass asked the estate %d times, want 3", h.source.judged)
	}
}

// AN UNDATED UPLOAD DOES NOT KEEP THE DATED ONES: a listing that could not date
// some handed on the rest, which are judged before it is reported.
func TestASweepJudgesWhatAnUndatedListingHandedOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.upload("PIECES")
	h.backend.pendingTail = objstore.ErrUndated
	h.clock.advance(PendingGrace + time.Hour)
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Abandoned != 1 || !strings.Contains(r.SweepError, objstore.ErrUndated.Error()) {
		t.Fatalf("the pass = %+v, %v; want the dated upload abandoned and the others reported", r, err)
	}
}
