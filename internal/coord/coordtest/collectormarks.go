package coordtest

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the marks of the company's collectors ---------------------------------- //

// leftIn writes that marks were left in store at version, and answers what is stored then.
func leftIn(h *fleetHarness, store string, version uint64, marks ...uuid.UUID) coord.CollectorMarks {
	h.t.Helper()
	stored, ok, err := h.f.SetCollectorMarks(h.ctx, coord.CollectorMarks{Store: store, Marks: marks, Version: version})
	if err != nil || !ok || stored.Version == 0 {
		h.t.Fatalf("SetCollectorMarks(%q) = (%+v, %v, %v)", store, stored, ok, err)
	}
	return stored
}

// marksIn is the record of those that were left in store, empty where there is none.
func marksIn(h *fleetHarness, store string) (is coord.CollectorMarks) {
	h.t.Helper()
	every, err := h.f.CollectorMarks(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, m := range every {
		if m.Store == store && is.Store == "" {
			is = m
		} else if m.Store == store || m.Store == "" {
			h.t.Fatalf("there are two records of %q, or one of no store: %+v", store, every)
		}
	}
	return is
}

var collectorMarksCases = []fleetCase{{
	// WHOEVER LEAVES THE NEXT ONE HAS READ WHICH THERE ARE: a mark that another node recorded meanwhile would be written
	// over otherwise, and pass for another company's ever after. Each store has a record of its own, and all are read at once.
	name: "a collector's marks are written only at the version read",
	fn: func(h *fleetHarness) {
		const here, elsewhere = "s3:https://s3.example.com/files/acme/", "s3:https://s3.example.com/files/another/"
		if none, err := h.f.CollectorMarks(h.ctx); err != nil || len(none) != 0 {
			h.t.Fatalf("an empty store has marks: (%+v, %v)", none, err)
		}
		first, second := uuid.New(), uuid.New()
		stored := leftIn(h, here, 0, first)
		leftIn(h, elsewhere, 0, second)
		for _, stale := range []uint64{0, stored.Version + 1} {
			if _, over, err := h.f.SetCollectorMarks(h.ctx,
				coord.CollectorMarks{Store: here, Marks: []uuid.UUID{second}, Version: stale}); err != nil || over {
				h.t.Fatalf("a write at version %d wrote over them: (%v, %v)", stale, over, err)
			}
		}
		held := marksIn(h, here)
		if held.Version != stored.Version || !slices.Equal(held.Marks, []uuid.UUID{first}) {
			h.t.Fatalf("the store has the marks %+v, want %s at %d", held, first, stored.Version)
		}
		if other := marksIn(h, elsewhere); !slices.Equal(other.Marks, []uuid.UUID{second}) {
			h.t.Fatalf("the other store has the marks %+v, want %s", other, second)
		}
		held.Marks[0] = second
		if again := marksIn(h, here); !slices.Equal(again.Marks, []uuid.UUID{first}) {
			h.t.Errorf("what a reader changes for itself comes to be stored: %+v", again)
		}
		if both := leftIn(h, here, stored.Version, first, second); both.Version == stored.Version {
			h.t.Errorf("a write left the record at version %d", both.Version)
		}
	},
}, {
	// WHAT A LATER BUILD SAYS STAYS: during an upgrade a node that is still on the older one may leave the next mark.
	name: "what a later build says of a collector's marks is written back",
	fn: func(h *fleetHarness) {
		later := map[string]json.RawMessage{"weather": json.RawMessage(`{"is":"mild"}`)}
		m := coord.CollectorMarks{Store: "s3:a", Marks: []uuid.UUID{uuid.New()}, Extra: later}
		if _, ok, err := h.f.SetCollectorMarks(h.ctx, m); err != nil || !ok {
			h.t.Fatalf("SetCollectorMarks = (%v, %v)", ok, err)
		}
		if held := marksIn(h, "s3:a"); !reflect.DeepEqual(held.Extra, later) {
			h.t.Errorf("the record holds %+v, want what the later build said", held)
		}
	},
}, {
	// REFUSED BEFORE ANYTHING IS STORED: marks of no store or of one that no record can name, one left under nothing, and
	// more than the record keeps.
	name: "a collector's marks refuse no store, no mark and too many",
	fn: func(h *fleetHarness) {
		many := make([]uuid.UUID, coord.MaxCollectorMarks+1)
		for i := range many {
			many[i] = uuid.New()
		}
		long := strings.Repeat("<", coord.MaxObjectBackendBytes/6+1)
		for _, bad := range []coord.CollectorMarks{{Marks: many[:1]}, {Store: long, Marks: many[:1]},
			{Store: "s3:a", Marks: []uuid.UUID{uuid.Nil}}, {Store: "s3:a", Marks: many}} {
			if _, _, err := h.f.SetCollectorMarks(h.ctx, bad); !errors.Is(err, coord.ErrInvalidCollectorMarks) {
				h.t.Errorf("%d marks in %.9q = %v, want them refused", len(bad.Marks), bad.Store, err)
			}
		}
		if every, err := h.f.CollectorMarks(h.ctx); err != nil || len(every) != 0 {
			h.t.Errorf("a refused write left a record behind: (%+v, %v)", every, err)
		}
	},
}}
