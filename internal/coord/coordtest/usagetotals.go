package coordtest

import (
	"errors"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the usage totals series ----------------------------------------------- //

var usageTotalsCases = []fleetCase{{
	// MINTED ONCE: every node that agrees after the first reads the series
	// the store kept, whatever it proposed, so no node reports the totals
	// under a series of its own.
	name: "the usage totals series is minted once and every node reads the one kept",
	fn: func(h *fleetHarness) {
		peers := h.nodes(2)
		first := coord.MintUsageTotalsSeries(h.now())
		kept, err := peers[0].AgreeUsageTotals(h.ctx, first)
		if err != nil || kept.Source.Value != first.Source.Value || kept.Epoch.Value != first.Epoch.Value ||
			kept.Source.Version == 0 || kept.Epoch.Version == 0 {
			h.t.Fatalf("AgreeUsageTotals on an empty store = (%+v, %v), want %+v recorded", kept, err, first)
		}
		again, err := peers[1].AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now().Add(time.Hour)))
		if err != nil || again.Source.Value != first.Source.Value || again.Epoch.Value != first.Epoch.Value {
			h.t.Fatalf("another node's AgreeUsageTotals = (%+v, %v), want the series kept, %+v", again, err, first)
		}
		bad := coord.MintUsageTotalsSeries(h.now())
		bad.Epoch.Value = "not an epoch"
		if _, err := h.f.AgreeUsageTotals(h.ctx, bad); !errors.Is(err, coord.ErrInvalidUsageTotals) {
			h.t.Fatalf("an epoch outside the grammar = %v, want it refused", err)
		}
	},
}, {
	// A RESTORE RENEWS THE EPOCH ALONE: the source names the estate, which a
	// restore brings back, and the epoch says the totals went back.
	name: "a renewed epoch replaces the recorded one and keeps the source",
	fn: func(h *fleetHarness) {
		first, err := h.f.AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now()))
		if err != nil {
			h.t.Fatal(err)
		}
		next := coord.MintUsageTotalsSeries(h.now().Add(time.Minute)).Epoch
		previous, err := h.f.RenewUsageTotalsEpoch(h.ctx, next)
		if err != nil || previous != first.Epoch.Value {
			h.t.Fatalf("RenewUsageTotalsEpoch = (%q, %v), want the epoch it replaced, %q", previous, err,
				first.Epoch.Value)
		}
		held, err := h.node().AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now()))
		if err != nil || held.Epoch.Value != next.Value || held.Source.Value != first.Source.Value {
			h.t.Fatalf("the series after a renewal = (%+v, %v), want epoch %q and the source %q", held, err,
				next.Value, first.Source.Value)
		}
	},
}, {
	name: "an epoch renewed before any was minted is the one every node reads",
	fn: func(h *fleetHarness) {
		next := coord.MintUsageTotalsSeries(h.now()).Epoch
		if previous, err := h.f.RenewUsageTotalsEpoch(h.ctx, next); err != nil || previous != "" {
			h.t.Fatalf("RenewUsageTotalsEpoch on an empty store = (%q, %v), want none replaced", previous, err)
		}
		held, err := h.f.AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now()))
		if err != nil || held.Epoch.Value != next.Value || held.Source.Value == "" {
			h.t.Fatalf("the series = (%+v, %v), want the renewed epoch %q and a source minted", held, err,
				next.Value)
		}
	},
}, {
	// THE HIGH-WATER MARK MOVES ONLY AT THE VERSION IT WAS READ AT: two nodes
	// answering at once never both raise it, so the larger is never lost.
	name: "the epoch's high-water mark is written only at the version read",
	fn: func(h *fleetHarness) {
		held, err := h.f.AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now()))
		if err != nil {
			h.t.Fatal(err)
		}
		raised := held.Epoch
		raised.Totals = map[string]int64{"agent_runs": 110, "tool_calls": 4}
		raised.Generation, raised.Sequence = 1, 100
		stored, ok, err := h.f.SetUsageTotalsEpoch(h.ctx, raised)
		if err != nil || !ok || stored.Version == held.Epoch.Version || stored.Totals["agent_runs"] != 110 {
			h.t.Fatalf("SetUsageTotalsEpoch at its version = (%+v, %v, %v)", stored, ok, err)
		}
		if _, lost, staleErr := h.node().SetUsageTotalsEpoch(h.ctx, raised); staleErr != nil || lost {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", lost, staleErr)
		}
		again, err := h.node().AgreeUsageTotals(h.ctx, coord.MintUsageTotalsSeries(h.now()))
		if err != nil || again.Epoch.Totals["agent_runs"] != 110 || again.Epoch.Sequence != 100 ||
			again.Epoch.Value != held.Epoch.Value {
			h.t.Fatalf("another node reads the epoch as %+v (%v), want the raised mark", again.Epoch, err)
		}
		bad := again.Epoch
		bad.Totals = map[string]int64{"Agent-Runs": 1}
		if _, _, err := h.f.SetUsageTotalsEpoch(h.ctx, bad); !errors.Is(err, coord.ErrInvalidUsageTotals) {
			h.t.Fatalf("a meter name outside the grammar = %v, want it refused", err)
		}
	},
}}
