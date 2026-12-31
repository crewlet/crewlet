package coordtest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- the nodes that were removed -------------------------------------------- //

// removalOf is node's removal, as Ada asked for it, come as far as step.
func removalOf(h *fleetHarness, node string, step coord.RemovalStep) coord.NodeRemoval {
	return coord.NodeRemoval{Node: node, By: "ada", ByKind: iam.ActorHuman, OperatorID: "ada", At: h.now(),
		OpID: "op-1", Step: step, Since: fleettime.New(h.now, nil).Started(), StaysOut: step.Left()}
}

var nodeRemovalCases = []fleetCase{{
	// WHO SEES TO A REMOVAL AND WHO TAKES IT BACK WRITE THE SAME RECORD, so of two at once one is told.
	name: "a node's removal is written and taken back only at the version read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.NodeRemoval(h.ctx, "node-a"); err != nil || found {
			h.t.Fatalf("an empty store reads a removal found=%t (%v)", found, err)
		}
		first, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-a", coord.RemovalMoves))
		if err != nil || !ok || first.Version == 0 {
			h.t.Fatalf("SetNodeRemoval = (%+v, %v, %v)", first, ok, err)
		}
		if _, over, overErr := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-a", coord.RemovalMoves)); overErr != nil || over {
			h.t.Fatalf("a write that read none wrote over it: (%v, %v)", over, overErr)
		}
		further := first
		further.Step, further.Waits, further.Copies = coord.RemovalStops, "node-b is <restarting>", 3
		further.Unless, further.Behind = coord.LosesRoles, "node-b"
		moved, ok, err := h.f.SetNodeRemoval(h.ctx, further)
		if err != nil || !ok || moved.Version == first.Version {
			h.t.Fatalf("SetNodeRemoval at its version = (%+v, %v, %v)", moved, ok, err)
		}
		if _, stale, staleErr := h.f.SetNodeRemoval(h.ctx, first); staleErr != nil || stale {
			h.t.Fatalf("a write at a version that moved wrote: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.node().NodeRemoval(h.ctx, "node-a")
		held.StoredAt = coord.Stored[coord.InPositions]{}
		if err != nil || !found || !reflect.DeepEqual(held, moved) || held.Copies != 3 ||
			held.Waits != "node-b is <restarting>" {
			h.t.Fatalf("NodeRemoval = (%+v, %v, %v), want the last write %+v", held, found, err, moved)
		}
		for _, stale := range []uint64{0, first.Version} {
			if gone, dropErr := h.f.DropNodeRemoval(h.ctx, "node-a", stale); dropErr != nil || gone {
				h.t.Fatalf("it was taken back at version %d: (%v, %v)", stale, gone, dropErr)
			}
		}
		if gone, dropErr := h.f.DropNodeRemoval(h.ctx, "node-a", moved.Version); dropErr != nil || !gone {
			h.t.Fatalf("DropNodeRemoval at its version = (%v, %v)", gone, dropErr)
		}
		if _, left, readErr := h.node().NodeRemoval(h.ctx, "node-a"); readErr != nil || left {
			h.t.Fatalf("a removal that was taken back is there: found=%t (%v)", left, readErr)
		}
		if _, again, againErr := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-a", coord.RemovalMoves)); againErr != nil || !again {
			h.t.Fatalf("a node taken back can't be removed again: (%v, %v)", again, againErr)
		}
	},
}, {
	// A NODE THAT IS OUT IS WAITED FOR NO MORE BY WHAT IT WROTE BEFORE, and is once it writes again.
	name: "every node's removal is read with the instant the store took it",
	fn: func(h *fleetHarness) {
		write := func(node string) {
			if err := h.f.PutPositions(h.ctx, coord.NodePositions{NodeID: node,
				Domains: map[string]coord.DomainPosition{}}); err != nil {
				h.t.Fatal(err)
			}
		}
		for _, node := range []string{"node-c", "node-a"} {
			write(node)
			if _, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, node, coord.RemovalOut)); err != nil || !ok {
				h.t.Fatalf("SetNodeRemoval of %s = (%v, %v)", node, ok, err)
			}
		}
		h.jump(time.Second)
		write("node-c")
		rows, _, err := h.node().ReadablePositions(h.ctx)
		if err != nil || len(rows) != 2 {
			h.t.Fatalf("the positions read %+v, %v", rows, err)
		}
		removed, err := h.node().NodeRemovals(h.ctx)
		if err != nil || len(removed) != 2 || removed[0].Node != "node-a" || removed[1].Node != "node-c" {
			h.t.Fatalf("NodeRemovals = %+v, %v, want node-a's and node-c's", removed, err)
		}
		if !removed[0].Gone(rows[0].StoredAt) || removed[1].Gone(rows[1].StoredAt) {
			h.t.Errorf("gone: node-a %v, node-c %v; want node-a alone, since node-c wrote again",
				removed[0].Gone(rows[0].StoredAt), removed[1].Gone(rows[1].StoredAt))
		}
	},
}, {
	// WHOEVER SEES TO THE REMOVALS HEARS OF EACH AT ONCE, and of one that was taken back.
	name: "every watch sees the removals and each change of them",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		there, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-a", coord.RemovalOut))
		if err != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = (%v, %v)", ok, err)
		}
		updates, err := h.node().WatchNodeRemovals(ctx)
		if err != nil {
			h.t.Fatalf("WatchNodeRemovals: %v", err)
		}
		sees := func(node string, version uint64) {
			h.t.Helper()
			u := next(h, updates, "node removals")
			if u.Current || u.Node != node || (u.Removal == nil) != (version == 0) || version != 0 && (u.Removal.Version != version ||
				u.Removal.Node != node) {
				h.t.Fatalf("the watch saw %+v, want %s's at version %d", u, node, version)
			}
		}
		sees("node-a", there.Version)
		if u := next(h, updates, "node removals"); !u.Current || u.Removal != nil {
			h.t.Fatalf("the watch saw %+v, want the marker", u)
		}
		asked, ok, err := h.f.SetNodeRemoval(h.ctx, removalOf(h, "node-b", coord.RemovalMoves))
		if err != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = (%v, %v)", ok, err)
		}
		if gone, dropErr := h.f.DropNodeRemoval(h.ctx, "node-a", there.Version); dropErr != nil || !gone {
			h.t.Fatalf("DropNodeRemoval = (%v, %v)", gone, dropErr)
		}
		sees("node-b", asked.Version)
		sees("node-a", 0)
	},
}, {
	// A LATER BUILD'S WORDS OUTLAST WHOEVER SEES TO THE REMOVAL: it writes what it read, with one thing changed.
	name: "a removal keeps what this build can't read",
	fn: func(h *fleetHarness) {
		r := removalOf(h, "node-a", coord.RemovalMoves)
		r.Extra = map[string]json.RawMessage{"drains_for": json.RawMessage(`"90s"`)}
		if _, ok, err := h.f.SetNodeRemoval(h.ctx, r); err != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = (%v, %v)", ok, err)
		}
		held, _, err := h.f.NodeRemoval(h.ctx, "node-a")
		if err != nil {
			h.t.Fatal(err)
		}
		held.Step = coord.RemovalStops
		if _, ok, setErr := h.f.SetNodeRemoval(h.ctx, held); setErr != nil || !ok {
			h.t.Fatalf("SetNodeRemoval = (%v, %v)", ok, setErr)
		}
		if held, _, err = h.f.NodeRemoval(h.ctx, "node-a"); err != nil || held.Step != coord.RemovalStops ||
			string(held.Extra["drains_for"]) != `"90s"` {
			h.t.Fatalf("NodeRemoval = %+v, %v, want what a later build said of it kept", held, err)
		}
	},
}, {
	name: "a removal of no node, by nobody, or past its bounds is refused",
	fn: func(h *fleetHarness) {
		for name, spoil := range map[string]func(r *coord.NodeRemoval){
			"no node":                       func(r *coord.NodeRemoval) { r.Node = "" },
			"a node too long":               func(r *coord.NodeRemoval) { r.Node = strings.Repeat("n", coord.MaxNodeIDBytes+1) },
			"nobody":                        func(r *coord.NodeRemoval) { r.By = "" },
			"no sort of author":             func(r *coord.NodeRemoval) { r.ByKind = "" },
			"no instant":                    func(r *coord.NodeRemoval) { r.At = time.Time{} },
			"since no instant":              func(r *coord.NodeRemoval) { r.Since = fleettime.Started{} },
			"no op id":                      func(r *coord.NodeRemoval) { r.OpID = "" },
			"no step there is":              func(r *coord.NodeRemoval) { r.Step = "packing" },
			"fewer than no copy":            func(r *coord.NodeRemoval) { r.Copies = -1 },
			"no loss there is":              func(r *coord.NodeRemoval) { r.Unless = "with_luck" },
			"behind no node":                func(r *coord.NodeRemoval) { r.Behind = strings.Repeat("n", coord.MaxNodeIDBytes+1) },
			"it left, and may start again":  func(r *coord.NodeRemoval) { r.Step = coord.RemovalLeaves },
			"it is had back, and stays out": func(r *coord.NodeRemoval) { r.Step, r.StaysOut = coord.RemovalReturns, true },
			"more roles than there are":     func(r *coord.NodeRemoval) { r.WithoutRoles = strings.Repeat("r", coord.MaxNodeRolesBytes+1) },
			"roles that are none":           func(r *coord.NodeRemoval) { r.WithoutRoles = "<gitlet>" },
			"a wait too long": func(r *coord.NodeRemoval) {
				r.Waits = strings.Repeat("w", coord.MaxRemovalWaitsBytes+1)
			},
		} {
			bad := removalOf(h, "node-a", coord.RemovalMoves)
			spoil(&bad)
			if _, ok, err := h.f.SetNodeRemoval(h.ctx, bad); ok || !errors.Is(err, coord.ErrInvalidNodeRemoval) {
				h.t.Errorf("%s: SetNodeRemoval = (%v, %v), want it refused", name, ok, err)
			}
		}
		if removed, err := h.f.NodeRemovals(h.ctx); err != nil || len(removed) != 0 {
			h.t.Errorf("NodeRemovals = %+v, %v, want none written", removed, err)
		}
	},
}}
