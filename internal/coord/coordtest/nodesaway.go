package coordtest

import (
	"encoding/json"
	"errors"
	"reflect"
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
		if err != nil || !ok || stored.Version == 0 || !reflect.DeepEqual(stored.Nodes, first.Nodes) {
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
		if !reflect.DeepEqual(got, want) {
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
	// THE NODES OF A FLEET CAN RUN TWO RELEASES, and each writes the whole record: what the
	// later one's nodes say of themselves in words this one doesn't have stays there.
	name: "a write keeps what a later release said of its node",
	fn: func(h *fleetHarness) {
		later := nodeAway(h, "node-later", time.Minute)
		later.Reason, later.State, later.ByKind = "nap", "asleep", "ghost"
		later.Extra = map[string]json.RawMessage{"dreams": json.RawMessage(`{"of":"sheep"}`)}
		stored, ok, err := h.f.SetNodesAway(h.ctx, coord.NodesAway{Nodes: []coord.NodeAway{later},
			Extra: map[string]json.RawMessage{"weather": json.RawMessage(`"mild"`)}})
		if err != nil || !ok {
			h.t.Fatalf("SetNodesAway = (%v, %v), want the later release's entry on it", ok, err)
		}
		both, err := stored.With(nodeAway(h, "node-a", time.Minute), fleettime.New(h.now, nil))
		if err != nil {
			h.t.Fatalf("With = %v", err)
		}
		if _, ok, err = h.f.SetNodesAway(h.ctx, both); err != nil || !ok {
			h.t.Fatalf("SetNodesAway beside the later release's entry = (%v, %v), want node-a on it too", ok, err)
		}
		held, err := h.f.NodesAway(h.ctx)
		if err != nil || len(held.Nodes) != 2 || string(held.Extra["weather"]) != `"mild"` {
			h.t.Fatalf("NodesAway = (%+v, %v), want both and what the later release keeps beside them", held, err)
		}
		if got := held.Nodes[0]; got.Reason != later.Reason || got.State != later.State ||
			got.ByKind != later.ByKind || string(got.Extra["dreams"]) != string(later.Extra["dreams"]) {
			h.t.Errorf("the later release's entry reads back as %+v, want %+v", got, later)
		}
	},
}, {
	// A RECORD NOBODY COULD READ BACK AS ONE is refused before anything is stored.
	name: "a record of the nodes away that names nobody, or one node twice, is refused",
	fn: func(h *fleetHarness) {
		nobody := nodeAway(h, "", time.Minute)
		for why, nodes := range map[string][]coord.NodeAway{
			"an entry of no node": {nobody},
			"one node twice":      {nodeAway(h, "node-a", time.Minute), nodeAway(h, "node-a", time.Hour)},
		} {
			if _, _, err := h.f.SetNodesAway(h.ctx, coord.NodesAway{Nodes: nodes}); !errors.Is(err, coord.ErrInvalidNodesAway) {
				h.t.Errorf("%s = %v, want it refused", why, err)
			}
		}
	},
}}
