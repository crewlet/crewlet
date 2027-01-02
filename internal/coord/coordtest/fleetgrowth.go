package coordtest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- the company's growth -------------------------------------------------- //

// growOf is a growth onto node-a, which keeps the data, node-b and node-c, as Ada asked for it, over what was read at version.
func growOf(h *fleetHarness, version uint64, step coord.FleetGrowthStep) coord.FleetGrowth {
	return coord.FleetGrowth{ID: "growth-1", Keeper: "node-a", Servers: []coord.FleetGrowthServer{{Node: "node-a", Address: "10.0.0.1"},
		{Node: "node-b", Address: "10.0.0.2"}, {Node: "node-c", Address: "node-c.example.com"}}, Port: 6222, By: "ada",
		ByKind: iam.ActorHuman, OperatorID: "ada", At: h.now(), Step: step, Since: fleettime.New(h.now, nil).Started(), Version: version}
}

var fleetGrowthCases = []fleetCase{{
	// WHO CALLS IT OFF AND THE SERVER THAT SEES TO IT WRITE THE SAME RECORD, so of two at once one is told.
	name: "a growth is written only at the version read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.FleetGrowth(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads a growth found=%t (%v)", found, err)
		}
		first, ok, err := h.f.SetFleetGrowth(h.ctx, growOf(h, 0, coord.FleetGrowthPrepares))
		if err != nil || !ok || first.Version == 0 {
			h.t.Fatalf("SetFleetGrowth = (%+v, %v, %v)", first, ok, err)
		}
		if _, over, overErr := h.f.SetFleetGrowth(h.ctx, growOf(h, 0, coord.FleetGrowthPrepares)); overErr != nil || over {
			h.t.Fatalf("a write that read none wrote over it: (%v, %v)", over, overErr)
		}
		failed := first
		failed.Step, failed.Waits, failed.Why, failed.Now = coord.FleetGrowthFailed, "node-b <finishes>", "node-c didn't come", true
		moved, ok, err := h.f.SetFleetGrowth(h.ctx, failed)
		if err != nil || !ok || moved.Version == first.Version {
			h.t.Fatalf("SetFleetGrowth at its version = (%+v, %v, %v)", moved, ok, err)
		}
		if _, stale, staleErr := h.f.SetFleetGrowth(h.ctx, first); staleErr != nil || stale {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.node().FleetGrowth(h.ctx)
		if err != nil || !found || !reflect.DeepEqual(held, moved) || held.Waits != "node-b <finishes>" || held.Why != "node-c didn't come" ||
			!held.Now || len(held.Servers) != 3 || held.Servers[2].Address != "node-c.example.com" {
			h.t.Fatalf("FleetGrowth = (%+v, %v, %v), want the last write %+v", held, found, err, moved)
		}
		held.Servers[1].Address = "elsewhere"
		if again, _, readErr := h.f.FleetGrowth(h.ctx); readErr != nil || again.Servers[1].Address != "10.0.0.2" {
			h.t.Errorf("what a reader changes for itself comes to be stored: %+v (%v)", again, readErr)
		}
	},
}, {
	name: "every watch sees the growth and each change of it",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchFleetGrowth(ctx)
		if err != nil {
			h.t.Fatalf("WatchFleetGrowth: %v", err)
		}
		if u := next(h, updates, "the growth"); !u.Current || u.Growth != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		version := uint64(0)
		for _, step := range []coord.FleetGrowthStep{coord.FleetGrowthPrepares, coord.FleetGrowthMoves} {
			stored, ok, err := h.f.SetFleetGrowth(h.ctx, growOf(h, version, step))
			if err != nil || !ok {
				h.t.Fatalf("SetFleetGrowth(%s) = (%v, %v)", step, ok, err)
			}
			version = stored.Version
			if u := next(h, updates, "the growth"); u.Current || u.Growth == nil || !reflect.DeepEqual(*u.Growth, stored) {
				h.t.Fatalf("the watch saw %+v, want %+v", u, stored)
			}
		}
		again, err := h.f.WatchFleetGrowth(ctx)
		if err != nil {
			h.t.Fatalf("WatchFleetGrowth again: %v", err)
		}
		if u := next(h, again, "the growth"); u.Growth == nil || u.Growth.Version != version || u.Growth.Step != coord.FleetGrowthMoves {
			h.t.Fatalf("a later watch's first answer = %+v, want the growth as it stands", u)
		}
		if u := next(h, again, "the growth"); !u.Current {
			h.t.Fatalf("a later watch's second answer = %+v, want the marker", u)
		}
	},
}, {
	// WHAT NO SERVER COULD GO BY IS REFUSED AS IT IS WRITTEN.
	name: "a growth that names no three servers, or nobody, is refused",
	fn: func(h *fleetHarness) {
		for what, change := range map[string]func(*coord.FleetGrowth){
			"no id":                   func(g *coord.FleetGrowth) { g.ID = "" },
			"two servers":             func(g *coord.FleetGrowth) { g.Servers = g.Servers[:2] },
			"a keeper that isn't one": func(g *coord.FleetGrowth) { g.Keeper = "node-d" },
			"the keeper second":       func(g *coord.FleetGrowth) { g.Keeper = "node-b" },
			"one server twice":        func(g *coord.FleetGrowth) { g.Servers[2].Node = "node-b" },
			"a server nowhere":        func(g *coord.FleetGrowth) { g.Servers[1].Address = "" },
			"no port":                 func(g *coord.FleetGrowth) { g.Port = 0 },
			"nobody":                  func(g *coord.FleetGrowth) { g.By = "" },
			"no step":                 func(g *coord.FleetGrowth) { g.Step = "growing" },
			"a failure without why":   func(g *coord.FleetGrowth) { g.Step = coord.FleetGrowthFailed },
			"too long a reason":       func(g *coord.FleetGrowth) { g.Why = strings.Repeat("a", coord.MaxFleetGrowthSaysBytes+1) },
		} {
			g := growOf(h, 0, coord.FleetGrowthPrepares)
			change(&g)
			if _, ok, err := h.f.SetFleetGrowth(h.ctx, g); ok || !errors.Is(err, coord.ErrInvalidFleetGrowth) {
				h.t.Errorf("with %s SetFleetGrowth = (%v, %v), want it refused", what, ok, err)
			}
		}
		if _, found, err := h.f.FleetGrowth(h.ctx); err != nil || found {
			h.t.Errorf("a refused growth was written: found=%t (%v)", found, err)
		}
	},
}, {
	// A ROLLING UPGRADE MIXES BUILDS: what a later one keeps on the record outlives this one's write.
	name: "what a later build keeps on a growth is kept",
	fn: func(h *fleetHarness) {
		g := growOf(h, 0, coord.FleetGrowthPrepares)
		g.Extra = map[string]json.RawMessage{"later": json.RawMessage(`{"n":1}`)}
		stored, ok, err := h.f.SetFleetGrowth(h.ctx, g)
		if err != nil || !ok {
			h.t.Fatalf("SetFleetGrowth = (%v, %v)", ok, err)
		}
		stored.Step = coord.FleetGrowthMoves
		if _, ok, err = h.f.SetFleetGrowth(h.ctx, stored); err != nil || !ok {
			h.t.Fatalf("SetFleetGrowth at its version = (%v, %v)", ok, err)
		}
		if held, _, err := h.f.FleetGrowth(h.ctx); err != nil || string(held.Extra["later"]) != `{"n":1}` {
			h.t.Errorf("FleetGrowth = (%+v, %v), want what the later build wrote on it", held, err)
		}
	},
}}
