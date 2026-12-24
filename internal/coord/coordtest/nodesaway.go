package coordtest

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- nodes away ------------------------------------------------------------ //

// nodeAway is node on its way down for a restart Ada asked for, its entry good for
// d past h's instant.
func nodeAway(h *fleetHarness, node string, d time.Duration) coord.NodeAway {
	return coord.NodeAway{Node: node, Boot: node + ":first", Reason: coord.AwayRestart,
		State: coord.AwayDraining, Mode: "maintenance", By: "ada", ByKind: iam.ActorHuman,
		OperatorID: "ada", Since: h.now(), InFlight: 3,
		Until: fleettime.New(h.now, nil).DeadlineIn(d)}
}

var nodesAwayCases = []fleetCase{{
	// OF TWO NODES TOLD TO GO AT ONCE, ONE GOES: both read that nobody is away, and
	// the second one's write must not land over the first's.
	name: "the nodes away are written only at the version read, so one of two nodes goes",
	fn: func(h *fleetHarness) {
		empty, err := h.f.NodesAway(h.ctx)
		if err != nil || empty.Version != 0 || len(empty.Nodes) != 0 {
			h.t.Fatalf("NodesAway on an empty store = (%+v, %v), want nobody", empty, err)
		}
		first, second := empty, empty
		first.Nodes = []coord.NodeAway{nodeAway(h, "node-a", time.Minute)}
		second.Nodes = []coord.NodeAway{nodeAway(h, "node-b", time.Minute)}
		stored, ok, err := h.f.SetNodesAway(h.ctx, first)
		if err != nil || !ok || stored.Version == 0 || !slices.Equal(stored.Nodes, first.Nodes) {
			h.t.Fatalf("SetNodesAway = (%+v, %v, %v), want node-a on it", stored, ok, err)
		}
		if _, over, overErr := h.f.SetNodesAway(h.ctx, second); overErr != nil || over {
			h.t.Fatalf("a write that read nobody away wrote over node-a: (%v, %v)", over, overErr)
		}
		held, err := h.f.NodesAway(h.ctx)
		if err != nil || held.Version != stored.Version || len(held.Nodes) != 1 {
			h.t.Fatalf("NodesAway = (%+v, %v), want node-a alone", held, err)
		}
		got, want := held.Nodes[0], first.Nodes[0]
		if !got.Since.Equal(want.Since) || !got.Until.Equal(want.Until) {
			h.t.Errorf("read back told at %v until %v, want %v until %v", got.Since, got.Until.Shown(),
				want.Since, want.Until.Shown())
		}
		got.Since, got.Until = want.Since, want.Until
		if got != want {
			h.t.Errorf("read back %+v, want %+v", got, want)
		}
		back := held
		back.Nodes = nil
		if _, ok, err = h.f.SetNodesAway(h.ctx, back); err != nil || !ok {
			h.t.Fatalf("SetNodesAway at its version = (%v, %v), want node-a back", ok, err)
		}
		if _, ok, err = h.f.SetNodesAway(h.ctx, held); err != nil || ok {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", ok, err)
		}
	},
}, {
	// AN ENTRY NOBODY COULD READ BACK AS ONE is refused before anything is stored.
	name: "an entry among the nodes away that says too little or too much is refused",
	fn: func(h *fleetHarness) {
		for why, spoil := range map[string]func(*coord.NodeAway){
			"no node":               func(n *coord.NodeAway) { n.Node = "" },
			"no process":            func(n *coord.NodeAway) { n.Boot = "" },
			"an unknown reason":     func(n *coord.NodeAway) { n.Reason = "nap" },
			"an unknown state":      func(n *coord.NodeAway) { n.State = "asleep" },
			"a long mode":           func(n *coord.NodeAway) { n.Mode = strings.Repeat("m", 17) },
			"an unknown author":     func(n *coord.NodeAway) { n.ByKind = "ghost" },
			"less than no work":     func(n *coord.NodeAway) { n.InFlight = -1 },
			"a long wait":           func(n *coord.NodeAway) { n.Waits = strings.Repeat("w", coord.MaxAwayWaitsBytes+1) },
			"nobody knows when":     func(n *coord.NodeAway) { n.Since = time.Time{} },
			"nobody knows how long": func(n *coord.NodeAway) { n.Until = fleettime.Deadline{} },
		} {
			bad := nodeAway(h, "node-a", time.Minute)
			spoil(&bad)
			if _, _, err := h.f.SetNodesAway(h.ctx, coord.NodesAway{Nodes: []coord.NodeAway{bad}}); !errors.Is(err, coord.ErrInvalidNodesAway) {
				h.t.Errorf("an entry with %s = %v, want it refused", why, err)
			}
		}
		twice := coord.NodesAway{Nodes: []coord.NodeAway{nodeAway(h, "node-a", time.Minute), nodeAway(h, "node-a", time.Hour)}}
		if _, _, err := h.f.SetNodesAway(h.ctx, twice); !errors.Is(err, coord.ErrInvalidNodesAway) {
			h.t.Errorf("one node on it twice = %v, want it refused", err)
		}
	},
}}
