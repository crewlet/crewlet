package coordtest

import (
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// recordReadsCases hold every backend to a node's record of which fields it
// reads on a log: it answers for that node and that log alone; a later write
// replaces an earlier; "reads none" comes back as an answer and no record as
// none, never as each other; and a record saying neither is refused before
// anything is written.
var recordReadsCases = []fleetCase{
	{"a record answers for its node and log alone, a later write replacing an earlier", func(h *fleetHarness) {
		for _, r := range []coord.RecordReads{
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A.B"}},
			{Log: "tracker", NodeID: "node.2", Fields: []string{"A.C"}},
			{Log: "tracker_two", NodeID: "node-1", Fields: []string{"Other.Log"}},
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A.B", "Subject.Kind file"}},
		} {
			if err := h.f.PutRecordReads(h.ctx, r); err != nil {
				h.t.Fatalf("record %+v: %v", r, err)
			}
		}
		peer := h.node()
		for _, want := range []coord.RecordReads{
			{Log: "tracker", NodeID: "node-1", Fields: []string{"A.B", "Subject.Kind file"}},
			{Log: "tracker", NodeID: "node.2", Fields: []string{"A.C"}},
			{Log: "tracker_two", NodeID: "node-1", Fields: []string{"Other.Log"}},
		} {
			got, said, err := peer.RecordReadsOf(h.ctx, want.Log, want.NodeID)
			if err != nil || !said || got.Log != want.Log || got.NodeID != want.NodeID ||
				!got.Says(want.Fields) || got.At.IsZero() {
				h.t.Errorf("%s's record for %s reads %+v, %v, %v, want its last write %q, stamped",
					want.NodeID, want.Log, got, said, err, want.Fields)
			}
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
		if got, said, err := h.node().RecordReadsOf(h.ctx, "tracker", "node-1"); err != nil || said {
			h.t.Errorf("node-1's record reads %+v, %v, %v after the refusals, want none", got, said, err)
		}
	}},
}
