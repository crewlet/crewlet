package coordtest

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// recordReadsCases hold every backend to a node's record of which fields it
// reads on a log as a waiting writer reads it: one log's records list alone; a
// later write replaces an earlier; "reads none" comes back as an answer and no
// record as none, never as each other; and a record saying neither is refused
// before anything is written.
var recordReadsCases = []fleetCase{
	{"one log's records list alone, a later write replacing an earlier", func(h *fleetHarness) {
		for _, r := range []coord.RecordReads{
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A.B"}},
			{Log: "tracker", NodeID: "node.2", Fields: []string{}},
			{Log: "tracker_two", NodeID: "node-1", Fields: []string{"Other.Log"}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A.B", "Subject.Kind file"}},
		} {
			if err := h.f.PutRecordReads(h.ctx, r); err != nil {
				h.t.Fatalf("record %+v: %v", r, err)
			}
		}
		got, err := h.node().RecordReads(h.ctx, "tracker")
		if err != nil || len(got) != 2 {
			h.t.Fatalf("the tracker's records read %+v, %v, want node-1's and node.2's alone", got, err)
		}
		slices.SortFunc(got, func(a, b coord.RecordReads) int { return strings.Compare(a.NodeID, b.NodeID) })
		if got[0].NodeID != "node-1" || !got[0].Says([]string{"A.B", "Subject.Kind file"}) || got[0].At.IsZero() {
			h.t.Errorf("node-1's record reads %+v, want its later write, stamped", got[0])
		}
		if got[1].NodeID != "node.2" || got[1].Fields == nil || len(got[1].Fields) != 0 {
			h.t.Errorf("node.2's record reads %+v, want the empty list it said", got[1])
		}
	}},
	{"one record is read by its key, and none is not an empty answer", func(h *fleetHarness) {
		if err := h.f.PutRecordReads(h.ctx, coord.RecordReads{Log: "tracker", NodeID: "node-1",
			Fields: []string{}}); err != nil {
			h.t.Fatal(err)
		}
		peer := h.node()
		if got, said, err := peer.RecordReadsOf(h.ctx, "tracker", "node-1"); err != nil || !said ||
			!got.Says([]string{}) || got.Fields == nil {
			h.t.Errorf("node-1's record reads %+v, %v, %v, want the empty list it said", got, said, err)
		}
		for _, key := range [][2]string{{"tracker", "node-2"}, {"pages", "node-1"}} {
			if got, said, err := peer.RecordReadsOf(h.ctx, key[0], key[1]); err != nil || said {
				h.t.Errorf("%v reads %+v, %v, %v, want no record", key, got, said, err)
			}
		}
	}},
	{"a record that says nothing, or names a field badly, is refused", func(h *fleetHarness) {
		long := strings.Repeat("a", coord.MaxReadFieldBytes+1)
		for _, bad := range []coord.RecordReads{
			{Log: "tracker", NodeID: "node-1"},
			{NodeID: "node-1", Fields: []string{}},
			{Log: "tracker", Fields: []string{}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{""}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{long}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{"B", "A"}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A", "A"}},
		} {
			if err := h.f.PutRecordReads(h.ctx, bad); err == nil {
				h.t.Errorf("the record %+v was written", bad)
			}
		}
		if got, err := h.node().RecordReads(h.ctx, "tracker"); err != nil || len(got) != 0 {
			h.t.Errorf("the records read %+v, %v after the refusals, want none", got, err)
		}
	}},
}
