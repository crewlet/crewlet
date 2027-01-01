package coordtest

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
)

// ---- the machines that may become nodes -------------------------------------- //

// joinOf is the join of the code with id, as Ada made it, come as far as step.
func joinOf(h *fleetHarness, id string, step nodejoin.Step) coord.NodeJoin {
	clock := fleettime.New(h.now, nil)
	j := coord.NodeJoin{ID: id, Sealed: "enc:v1:k1:c2VhbGVk", By: "ada", ByKind: iam.ActorHuman, OperatorID: "ada", At: h.now(),
		Step: step, Until: clock.DeadlineIn(time.Hour)}
	if step != nodejoin.Open {
		j.Key, j.From, j.AskedAt = make([]byte, nodejoin.PublicKeyBytes), "192.0.2.7", clock.Started()
		j.Machine = &nodejoin.Machine{Name: "build-box", System: "linux", Arch: "amd64", Cores: 8, Memory: 32 << 30, Version: "v0.2.0"}
	}
	if step == nodejoin.Approved || step == nodejoin.Given {
		j.Node = "node-b"
	}
	return j
}

var nodeJoinCases = []fleetCase{{
	// TWO MACHINES THAT ASK WITH ONE CODE AT ONCE ask through two nodes, and only one of them may be the code's.
	name: "a join is written and dropped only at the version read",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.NodeJoin(h.ctx, "000g40r4"); err != nil || found {
			h.t.Fatalf("an empty store reads a join found=%t (%v)", found, err)
		}
		first, ok, err := h.f.SetNodeJoin(h.ctx, joinOf(h, "000g40r4", nodejoin.Open))
		if err != nil || !ok || first.Version == 0 {
			h.t.Fatalf("SetNodeJoin = (%+v, %v, %v)", first, ok, err)
		}
		if _, over, overErr := h.f.SetNodeJoin(h.ctx, joinOf(h, "000g40r4", nodejoin.Open)); overErr != nil || over {
			h.t.Fatalf("another code was made over it: (%v, %v)", over, overErr)
		}
		asked := joinOf(h, "000g40r4", nodejoin.Asked)
		asked.Version, asked.Machine.Name = first.Version, "build <box>"
		moved, ok, err := h.f.SetNodeJoin(h.ctx, asked)
		if err != nil || !ok || moved.Version == first.Version {
			h.t.Fatalf("SetNodeJoin at its version = (%+v, %v, %v)", moved, ok, err)
		}
		if _, stale, staleErr := h.f.SetNodeJoin(h.ctx, asked); staleErr != nil || stale {
			h.t.Fatalf("a second machine took the code: (%v, %v)", stale, staleErr)
		}
		held, found, err := h.node().NodeJoin(h.ctx, "000g40r4")
		if err != nil || !found || !reflect.DeepEqual(held, moved) || held.Machine.Name != "build <box>" {
			h.t.Fatalf("NodeJoin = (%+v, %v, %v), want the last write %+v", held, found, err, moved)
		}
		for _, stale := range []uint64{0, first.Version} {
			if gone, dropErr := h.f.DropNodeJoin(h.ctx, "000g40r4", stale); dropErr != nil || gone {
				h.t.Fatalf("it was dropped at version %d: (%v, %v)", stale, gone, dropErr)
			}
		}
		if gone, dropErr := h.f.DropNodeJoin(h.ctx, "000g40r4", moved.Version); dropErr != nil || !gone {
			h.t.Fatalf("DropNodeJoin at its version = (%v, %v)", gone, dropErr)
		}
		if _, left, readErr := h.node().NodeJoin(h.ctx, "000g40r4"); readErr != nil || left {
			h.t.Fatalf("a join that was dropped is there: found=%t (%v)", left, readErr)
		}
	},
}, {
	name: "every join is read, by id, whichever node wrote it",
	fn: func(h *fleetHarness) {
		for id, step := range map[string]nodejoin.Step{"zzzzzzzz": nodejoin.Given, "000g40r4": nodejoin.Open, "1ds4hyg3": nodejoin.Refused} {
			if _, ok, err := h.node().SetNodeJoin(h.ctx, joinOf(h, id, step)); err != nil || !ok {
				h.t.Fatalf("SetNodeJoin of %s = (%v, %v)", id, ok, err)
			}
		}
		joins, err := h.f.NodeJoins(h.ctx)
		if err != nil || len(joins) != 3 || joins[0].ID != "000g40r4" || joins[1].ID != "1ds4hyg3" || joins[2].ID != "zzzzzzzz" {
			h.t.Fatalf("NodeJoins = %+v, %v, want the three by id", joins, err)
		}
		if joins[0].Machine != nil || joins[1].Node != "" || joins[2].Node != "node-b" || joins[2].Version == 0 {
			h.t.Errorf("NodeJoins = %+v, want each as it was written, with its version", joins)
		}
	},
}, {
	// A LATER BUILD'S WORDS OUTLAST THE NODE THAT DECIDES: it writes what it read, with one thing changed.
	name: "a join keeps what this build can't read",
	fn: func(h *fleetHarness) {
		j := joinOf(h, "000g40r4", nodejoin.Asked)
		j.Extra = map[string]json.RawMessage{"replaces": json.RawMessage(`"node-a"`)}
		if _, ok, err := h.f.SetNodeJoin(h.ctx, j); err != nil || !ok {
			h.t.Fatalf("SetNodeJoin = (%v, %v)", ok, err)
		}
		held, _, err := h.f.NodeJoin(h.ctx, "000g40r4")
		if err != nil {
			h.t.Fatal(err)
		}
		held.Step, held.Node = nodejoin.Approved, "node-b"
		if _, ok, setErr := h.f.SetNodeJoin(h.ctx, held); setErr != nil || !ok {
			h.t.Fatalf("SetNodeJoin = (%v, %v)", ok, setErr)
		}
		if held, _, err = h.f.NodeJoin(h.ctx, "000g40r4"); err != nil || held.Node != "node-b" || string(held.Extra["replaces"]) != `"node-a"` {
			h.t.Fatalf("NodeJoin = %+v, %v, want what a later build said of it kept", held, err)
		}
	},
}, {
	name: "a join whose parts don't go with its step, or past its bounds, is refused",
	fn: func(h *fleetHarness) {
		for name, bad := range map[string]struct {
			step  nodejoin.Step
			spoil func(j *coord.NodeJoin)
		}{
			"no id":                      {nodejoin.Open, func(j *coord.NodeJoin) { j.ID = "" }},
			"an id no code has":          {nodejoin.Open, func(j *coord.NodeJoin) { j.ID = "node-b" }},
			"no code":                    {nodejoin.Open, func(j *coord.NodeJoin) { j.Sealed = "" }},
			"a code too long":            {nodejoin.Open, func(j *coord.NodeJoin) { j.Sealed = strings.Repeat("s", coord.MaxJoinSealedBytes+1) }},
			"nobody":                     {nodejoin.Open, func(j *coord.NodeJoin) { j.By = "" }},
			"no sort of author":          {nodejoin.Open, func(j *coord.NodeJoin) { j.ByKind = "" }},
			"no instant":                 {nodejoin.Open, func(j *coord.NodeJoin) { j.At = time.Time{} }},
			"no end":                     {nodejoin.Open, func(j *coord.NodeJoin) { j.Until = fleettime.Deadline{} }},
			"no step there is":           {nodejoin.Asked, func(j *coord.NodeJoin) { j.Step = "packing" }},
			"open, and a machine asked":  {nodejoin.Asked, func(j *coord.NodeJoin) { j.Step = nodejoin.Open }},
			"no machine":                 {nodejoin.Asked, func(j *coord.NodeJoin) { j.Machine = nil }},
			"no key":                     {nodejoin.Asked, func(j *coord.NodeJoin) { j.Key = nil }},
			"half a key":                 {nodejoin.Asked, func(j *coord.NodeJoin) { j.Key = j.Key[1:] }},
			"it asked at no time":        {nodejoin.Asked, func(j *coord.NodeJoin) { j.AskedAt = fleettime.Started{} }},
			"a machine with no name":     {nodejoin.Asked, func(j *coord.NodeJoin) { j.Machine.Name = "" }},
			"from no address":            {nodejoin.Asked, func(j *coord.NodeJoin) { j.From = strings.Repeat("1", coord.MaxJoinFromBytes+1) }},
			"a node that nobody let in":  {nodejoin.Asked, func(j *coord.NodeJoin) { j.Node = "node-b" }},
			"a node that was refused":    {nodejoin.Refused, func(j *coord.NodeJoin) { j.Node = "node-b" }},
			"let in as no node":          {nodejoin.Approved, func(j *coord.NodeJoin) { j.Node = "" }},
			"given settings for no node": {nodejoin.Given, func(j *coord.NodeJoin) { j.Node = "" }},
			"a node's id too long":       {nodejoin.Given, func(j *coord.NodeJoin) { j.Node = strings.Repeat("n", coord.MaxNodeIDBytes+1) }},
		} {
			j := joinOf(h, "000g40r4", bad.step)
			bad.spoil(&j)
			if _, ok, err := h.f.SetNodeJoin(h.ctx, j); ok || !errors.Is(err, coord.ErrInvalidNodeJoin) {
				h.t.Errorf("%s: SetNodeJoin = (%v, %v), want it refused", name, ok, err)
			}
		}
		if joins, err := h.f.NodeJoins(h.ctx); err != nil || len(joins) != 0 {
			h.t.Errorf("NodeJoins = %+v, %v, want none written", joins, err)
		}
	},
}}
