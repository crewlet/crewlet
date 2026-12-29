package coordtest

import (
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the object store ------------------------------------------------- //

var objectStoreCases = []fleetCase{{
	// THE LAST REPORT IS THE ANSWER, whoever wrote it: the collector's duty
	// moves between nodes, and every node's status surface reads the latest.
	name: "the collector's last report replaces the one before",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.ObjectCollection(h.ctx); err != nil || found {
			h.t.Fatalf("a fleet with no collection reports one: %v, %v", found, err)
		}
		for _, report := range []string{`{"node":"a"}`, `{"node":"b"}`} {
			if err := h.f.RecordObjectCollection(h.ctx, []byte(report)); err != nil {
				h.t.Fatalf("record %s: %v", report, err)
			}
		}
		got, found, err := h.f.ObjectCollection(h.ctx)
		if err != nil || !found || string(got) != `{"node":"b"}` {
			h.t.Fatalf("the report reads %s (found %v, %v), want the last one", got, found, err)
		}
	},
}, {
	// EVERY RECORD OF THE OBJECTS BUCKET IS A SMALL VALUE, on every backend:
	// the collector's report and the trash reaper's past
	// coord.SmallValueBytes are refused as too large and nothing is written,
	// and at it each is written. Mutation: hold the twin's collection report
	// to coord.MaxValueBytes, and its past case is written.
	name: "an objects record past a small value is refused, and at it is written",
	fn: func(h *fleetHarness) {
		at, past := strings.Repeat("s", coord.SmallValueBytes), strings.Repeat("s", coord.SmallValueBytes+1)
		h.tooLarge("a collection report", h.f.RecordObjectCollection(h.ctx, []byte(past)))
		h.tooLarge("a trash reap report", h.f.RecordTrashReap(h.ctx, []byte(past)))
		if err := h.f.RecordObjectCollection(h.ctx, []byte(at)); err != nil {
			h.t.Errorf("a collection report at a small value = %v, want it written", err)
		}
		if err := h.f.RecordTrashReap(h.ctx, []byte(at)); err != nil {
			h.t.Errorf("a trash reap report at a small value = %v, want it written", err)
		}
	},
}}
