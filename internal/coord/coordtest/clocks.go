package coordtest

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// clockCases hold every backend to a node's clock row as a clock measure
// reads it: every node reads it back with its writer's stamp, the stamp-to-ack
// it carries and the instant the store took it, by the clock the positions
// rows are stored by; it carries when an engine last ran as its node read that back; a node's later write replaces its earlier one; a row is
// filed apart from the positions rows beside it, so neither is read as the
// other; and a row naming no node or a negative stamp-to-ack is refused
// before anything is written.
var clockCases = []fleetCase{
	{"a row is read back with both instants, a later one replacing it", func(h *fleetHarness) {
		for _, ack := range []time.Duration{0, 40 * time.Millisecond} {
			if err := h.f.PutClock(h.ctx, coord.NodeClock{NodeID: "node-9", AckWithin: ack}); err != nil {
				h.t.Fatalf("write node-9's clock row: %v", err)
			}
		}
		got, err := h.node().Clocks(h.ctx)
		if err != nil || len(got) != 1 || got[0].NodeID != "node-9" || got[0].AckWithin != 40*time.Millisecond ||
			got[0].At.IsZero() || got[0].StoredAt.IsZero() {
			h.t.Fatalf("the clock rows read %+v, %v, want node-9's later row alone, its instants filled", got, err)
		}
	}},
	{"a row of a start says when an engine last ran as it was read back", func(h *fleetHarness) {
		var ran coord.NodeClock
		for i := range 3 {
			if err := h.f.PutClock(h.ctx, coord.NodeClock{NodeID: "node-9", LastRan: ran.Ran()}); err != nil {
				h.t.Fatal(err)
			}
			got, err := h.node().Clocks(h.ctx)
			if err != nil || len(got) != 1 {
				h.t.Fatalf("the clock rows read %+v, %v, want node-9's alone", got, err)
			}
			if i == 0 {
				ran = got[0]
			}
			if last := got[0].Ran(); last.IsZero() || !last.Equal(ran.StoredAt) {
				h.t.Errorf("by row %d an engine last ran at %v, want as the first was stored, %v", i+1, last, ran.StoredAt)
			}
		}
	}},
	{"a row is filed apart from the positions rows beside it", func(h *fleetHarness) {
		if err := h.f.PutPositions(h.ctx, coord.NodePositions{NodeID: "node-1",
			Domains: map[string]coord.DomainPosition{}}); err != nil {
			h.t.Fatal(err)
		}
		if err := h.f.PutClock(h.ctx, coord.NodeClock{NodeID: "node-2"}); err != nil {
			h.t.Fatal(err)
		}
		peer := h.node()
		clocks, err := peer.Clocks(h.ctx)
		if err != nil || len(clocks) != 1 || clocks[0].NodeID != "node-2" {
			h.t.Errorf("the clock rows read %+v, %v, want node-2's alone", clocks, err)
		}
		rows, _, err := peer.ReadablePositions(h.ctx)
		if err != nil || !slices.EqualFunc(rows, []string{"node-1"},
			func(r coord.NodePositions, id string) bool { return r.NodeID == id }) {
			h.t.Errorf("the positions read %+v, %v, want node-1's row alone", rows, err)
		}
	}},
	{"a row naming no node or a negative stamp-to-ack is refused", func(h *fleetHarness) {
		for _, bad := range []coord.NodeClock{{}, {NodeID: "node-4", AckWithin: -time.Millisecond}} {
			if err := h.f.PutClock(h.ctx, bad); err == nil {
				h.t.Errorf("the clock row %+v was written", bad)
			}
		}
		if got, err := h.node().Clocks(h.ctx); err != nil || len(got) != 0 {
			h.t.Errorf("the clock rows read %+v, %v after two refusals, want none", got, err)
		}
	}},
}
