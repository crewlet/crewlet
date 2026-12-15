package coordtest

import (
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// keptHomeCases hold what became of each kept home to one record per turn: the
// keep's never writes over a reason already there, a later reason replaces the
// one before, and a removal at a superseded version removes nothing.
var keptHomeCases = []fleetCase{
	{name: "a kept home's record is created once, replaced by the next reason and removed only as read", fn: func(h *fleetHarness) {
		for _, bad := range []coord.KeptHome{
			{Loss: "gone"},
			{Turn: "t1"},
			{Turn: strings.Repeat("t", coord.MaxKeptHomeTurnBytes+1), Loss: "gone"},
			{Turn: "t1", Loss: strings.Repeat("l", coord.MaxKeptHomeLossBytes+1)},
		} {
			if created, err := h.f.CreateKeptHome(h.ctx, bad); err == nil || created {
				h.t.Errorf("CreateKeptHome(%+v) = %v, %v; want a refusal", bad, created, err)
			}
			if err := h.f.PutKeptHome(h.ctx, bad); err == nil {
				h.t.Errorf("PutKeptHome(%+v) was kept, want a refusal", bad)
			}
		}
		if _, ok, err := h.f.KeptHome(h.ctx, "t1"); err != nil || ok {
			h.t.Fatalf("a turn that left no home answered %v (%v), want none", ok, err)
		}
		if created, err := h.f.CreateKeptHome(h.ctx, coord.KeptHome{Turn: "t1", Loss: "gone"}); err != nil || !created {
			h.t.Fatalf("CreateKeptHome = %v, %v; want it written", created, err)
		}
		put := func(turn, loss string) {
			h.t.Helper()
			if err := h.f.PutKeptHome(h.ctx, coord.KeptHome{Turn: turn, Loss: loss}); err != nil {
				h.t.Fatalf("PutKeptHome: %v", err)
			}
		}
		first, ok, err := h.f.KeptHome(h.ctx, "t1")
		if err != nil || !ok || first.Turn != "t1" || first.Loss != "gone" || first.Version == 0 ||
			first.StoredAt.IsZero() {
			h.t.Fatalf("the record read back %+v, %v (%v), want it stamped and versioned", first, ok, err)
		}
		put("t1", "aged")
		created, err := h.f.CreateKeptHome(h.ctx, coord.KeptHome{Turn: "t1", Loss: "gone"})
		if err != nil || created {
			h.t.Fatalf("creating over a record = %v, %v; want nothing written", created, err)
		}
		put("t.2", "evicted")
		all, err := h.f.ListKeptHomes(h.ctx)
		if err != nil || len(all) != 2 || all[0].Turn != "t.2" || all[1].Turn != "t1" || all[1].Loss != "aged" ||
			all[1].StoredAt.IsZero() {
			h.t.Fatalf("every record = %+v (%v), want t.2's and t1's, t1 aged", all, err)
		}
		if removed, err := h.f.DeleteKeptHome(h.ctx, "t1", first.Version); err != nil || removed {
			h.t.Fatalf("removing at a superseded version = %v, %v; want nothing removed", removed, err)
		}
		if removed, err := h.f.DeleteKeptHome(h.ctx, "t1", all[1].Version); err != nil || !removed {
			h.t.Fatalf("removing as read = %v, %v", removed, err)
		}
		if _, ok, _ := h.f.KeptHome(h.ctx, "t1"); ok {
			h.t.Error("a removed record is still read")
		}
		if got, ok, err := h.f.KeptHome(h.ctx, "t.2"); err != nil || !ok || got.Loss != "evicted" {
			h.t.Errorf("removing t1's record left t.2's %+v, %v (%v)", got, ok, err)
		}
	}},
}
