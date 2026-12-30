package coordtest

import (
	"reflect"

	"github.com/crewlet/crewlet/internal/coord"
)

// captureStampCases hold every backend to a node's capture stamp record as the
// media gate reads it: every node reads it back with the instant the store
// took it, by the clock a removal is stored by, so a node that is out counts
// no more by a record it wrote before; a node's later write replaces its earlier
// one; a record is filed apart from the rows and removals beside it; and a
// record naming no node or a version below zero is refused before anything
// is written.
var captureStampCases = []fleetCase{
	{"a record is read back at the store's instant, a later one replacing it", func(h *fleetHarness) {
		for _, version := range []int{0, 1} {
			if err := h.f.PutCaptureStamp(h.ctx, coord.CaptureStampRecord{NodeID: "node-9",
				CaptureStampVersion: version}); err != nil {
				h.t.Fatalf("record node-9 at %d: %v", version, err)
			}
		}
		if _, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-9", coord.RemovalOut)); err != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = %v, %v", ok, err)
		}
		nodes, err := h.node().NodeRecords(h.ctx, coord.NodeRecordsRead{CaptureStamps: true, Removals: true})
		got, removed := nodes.CaptureStamps, nodes.Removals
		if err != nil || len(got) != 1 || got[0].NodeID != "node-9" || got[0].CaptureStampVersion != 1 ||
			got[0].At.IsZero() || got[0].StoredAt.IsZero() {
			h.t.Fatalf("the records read %+v, %v, want node-9's at 1 alone, its instants filled", got, err)
		}
		if len(removed) != 1 {
			h.t.Fatalf("the removals read %+v, want node-9's", removed)
		}
		if !removed[0].Gone(got[0].StoredAt) {
			h.t.Errorf("node-9, out since %v, isn't gone by the record it wrote before, stored at %v",
				removed[0].StoredAt, got[0].StoredAt)
		}
	}},
	{"one listing answers each node's records of what it is asked for, and nothing filed beside them", func(h *fleetHarness) {
		if err := h.f.PutPositions(h.ctx, coord.NodePositions{NodeID: "node-1",
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			h.t.Fatal(err)
		}
		if _, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-2", coord.RemovalMoves)); err != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = %v, %v", ok, err)
		}
		if err := h.f.PutCaptureStamp(h.ctx, coord.CaptureStampRecord{NodeID: "node-3",
			CaptureStampVersion: 1}); err != nil {
			h.t.Fatal(err)
		}
		if err := h.f.PutClock(h.ctx, coord.NodeClock{NodeID: "node-5"}); err != nil {
			h.t.Fatal(err)
		}
		if err := h.f.PutAdmission(h.ctx, coord.Admission{NodeID: "node-6", Incarnation: "node-6:a"}); err != nil {
			h.t.Fatal(err)
		}
		if err := h.f.PutRecordReads(h.ctx, coord.RecordReads{Log: "tracker", NodeID: "node-4",
			Fields: []string{}}); err != nil {
			h.t.Fatal(err)
		}
		peer := h.node()
		nodes, err := peer.NodeRecords(h.ctx,
			coord.NodeRecordsRead{Positions: true, Clocks: true, CaptureStamps: true, Admissions: true, Removals: true})
		if err != nil || len(nodes.Positions) != 1 || len(nodes.CaptureStamps) != 1 || len(nodes.Removals) != 1 ||
			nodes.Positions[0].NodeID != "node-1" || nodes.Removals[0].Node != "node-2" ||
			nodes.CaptureStamps[0].NodeID != "node-3" || len(nodes.Clocks) != 1 || nodes.Clocks[0].NodeID != "node-5" ||
			len(nodes.Admissions) != 1 || nodes.Admissions[0].Incarnation != "node-6:a" {
			h.t.Fatalf("the nodes' records read %+v, %v, want node-1's row, node-2's removal, node-3's "+
				"record, node-5's clock row and node-6's admission", nodes, err)
		}
		if nodes.Positions[0].StoredAt.IsZero() || nodes.Clocks[0].StoredAt.IsZero() || nodes.Removals[0].StoredAt.IsZero() ||
			nodes.Admissions[0].StoredAt.IsZero() {
			h.t.Errorf("a record came without the instant the store took it: %+v", nodes)
		}
		// NO OTHER IS SENT, since whoever reads a few has only the time that these take.
		for read, want := range map[coord.NodeRecordsRead]coord.NodeRecords{
			{}:                    {},
			{Positions: true}:     {Positions: nodes.Positions},
			{Clocks: true}:        {Clocks: nodes.Clocks},
			{CaptureStamps: true}: {CaptureStamps: nodes.CaptureStamps},
			{Admissions: true}:    {Admissions: nodes.Admissions},
			{Removals: true}:      {Removals: nodes.Removals},
		} {
			if got, some := peer.NodeRecords(h.ctx, read); some != nil || !reflect.DeepEqual(got, want) {
				h.t.Errorf("a reading of %+v alone answered %+v, %v, want %+v", read, got, some, want)
			}
		}
		rows, _, err := peer.ReadablePositions(h.ctx)
		if err != nil || len(rows) != 1 || rows[0].NodeID != "node-1" {
			h.t.Errorf("the positions read %+v, %v, want node-1's row alone", rows, err)
		}
	}},
	{"a record naming no node or a version below zero is refused", func(h *fleetHarness) {
		for _, bad := range []coord.CaptureStampRecord{{CaptureStampVersion: 1},
			{NodeID: "node-4", CaptureStampVersion: -1}} {
			if err := h.f.PutCaptureStamp(h.ctx, bad); err == nil {
				h.t.Errorf("the record %+v was written", bad)
			}
		}
		if got, err := h.node().NodeRecords(h.ctx, coord.NodeRecordsRead{CaptureStamps: true}); err != nil || len(got.CaptureStamps) != 0 {
			h.t.Errorf("the records read %+v, %v after two refusals, want none", got.CaptureStamps, err)
		}
	}},
}
