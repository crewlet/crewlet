package engine

import (
	"reflect"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// unservedDoc is a company whose agents' runs are in containers: dev on one model, qa reviewed on another,
// ops kept in a zone, and lab on a laptop.
const unservedDoc = `
name: Acme
providers:
  sandbox: {local: {image: registry.example.com/coding:1}, default_run_in: container}
  llm:
    claude: {harness: claude-code, model: claude-sonnet-5}
    codex: {harness: codex, model: gpt-5.2-codex}
roles:
  - {name: Dev, handle: dev, llm: claude}
  - {name: Qa, handle: qa, llm: claude, llm_review: codex}
  - {name: Ops, handle: ops, llm: claude, placement: {labels: {zone: eu}}}
  - {name: Lab, handle: lab, llm: claude, placement: {node: laptop}}
  - {name: Boss, handle: boss, kind: human}
`

// AGENTS THAT NO NODE CAN RUN ARE FOUND BY WHAT THEIR MODELS RUN IN, with each node that is without it and
// since when it has been so: never one that some node can run, one that waits for a sign-in alone, which
// another alarm says, or one whose placement names no live node, where nothing is missing on a machine. A
// node that drains its seats takes them again, and counts as there.
//
// Mutations, each red: leave out the node that judges; go by its presence row, where it has none yet; name
// every model of an agent; name a node that the agent's placement leaves out; count a missing sign-in; drop
// a node that is draining; count the wait anew at each reading, or go on counting one that ended.
func TestAgentsThatNoNodeCanRunAreFoundByWhatTheirModelsRunIn(t *testing.T) {
	t.Parallel()
	c := companyFor(t, unservedDoc)
	e := epochEngine(c)
	atWorkOn(e, c)
	seats, err := placement.ParseRoles([]string{"seats"})
	if err != nil {
		t.Fatal(err)
	}
	node := func(id, zone string, lacks ...placement.Thing) placement.NodeProfile {
		return placement.NodeProfile{ID: id, Roles: seats, Labels: map[string]string{"zone": zone}, Lacks: lacks}
	}
	drains := node("b", "us")
	drains.Withdrawn = true
	const noContainer, noCodex = placement.Thing("cell:container"), placement.Thing("program:codex")
	lack := func(said string, nodes ...string) statelog.ModelLack {
		return statelog.ModelLack{Said: said, Nodes: nodes}
	}
	began := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		what  string
		at    time.Duration
		judge placement.NodeProfile
		other []placement.NodeProfile
		want  map[string]statelog.ModelUnserved
	}{
		{"with a node that has it all", 0, node("a", "eu"), nil, map[string]statelog.ModelUnserved{}},
		{"with one that is not signed in", 0, node("a", "eu", "sign-in:claude", "sign-in:codex"), nil,
			map[string]statelog.ModelUnserved{}},
		{"with that one, and one that starts no container", 0, node("a", "eu", "sign-in:claude", "sign-in:codex"),
			[]placement.NodeProfile{node("b", "us", noContainer)}, map[string]statelog.ModelUnserved{}},
		{"with one that starts no container", time.Minute, node("a", "eu", noContainer), nil,
			map[string]statelog.ModelUnserved{"claude": {Seats: []string{"dev", "ops", "qa"},
				Lacks: []statelog.ModelLack{lack("no run starts in a container on", "a")}}}},
		{"with a second that is without a program", 3 * time.Minute, node("a", "eu", noContainer),
			[]placement.NodeProfile{node("b", "us", noCodex)}, map[string]statelog.ModelUnserved{
				"claude": {Seats: []string{"ops", "qa"}, For: 2 * time.Minute,
					Lacks: []statelog.ModelLack{lack("no run starts in a container on", "a")}},
				"codex": {Seats: []string{"qa"}, Lacks: []statelog.ModelLack{lack("the engine doesn't find `codex` on", "b")}}}},
		{"with that one whole, and draining", 4 * time.Minute, node("a", "eu", noContainer), []placement.NodeProfile{drains},
			map[string]statelog.ModelUnserved{"claude": {Seats: []string{"ops"}, For: 3 * time.Minute,
				Lacks: []statelog.ModelLack{lack("no run starts in a container on", "a")}}}},
		{"with all of them running", 5 * time.Minute, node("a", "eu"), nil, map[string]statelog.ModelUnserved{}},
		{"once it starts none again", 6 * time.Minute, node("a", "eu", noContainer, noCodex), nil,
			map[string]statelog.ModelUnserved{
				"claude": {Seats: []string{"dev", "ops", "qa"}, Lacks: []statelog.ModelLack{lack("no run starts in a container on", "a")}},
				"codex":  {Seats: []string{"qa"}, Lacks: []statelog.ModelLack{lack("the engine doesn't find `codex` on", "a")}}}},
	} {
		leases := coordmemory.New()
		for _, n := range step.other {
			lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(n.ID), coord.AcquireOptions{
				Owner: n.ID + ":1", TTL: time.Minute, Meta: n.Meta()})
			if err != nil || lease == nil {
				t.Fatalf("presence of %s: %v", n.ID, err)
			}
		}
		e.backends, e.testNode = &Backends{Coord: leases, Fleet: coordmemory.NewFleet()}, step.judge.ID
		e.profile = step.judge
		e.profile.Lacks = nil
		e.lacks.latest.Store(&seatLacks{of: c, lacks: step.judge.Lacks})
		var reading statelog.Reading
		e.entriesReading(t.Context(), began.Add(step.at), &reading)
		got := map[string]statelog.ModelUnserved{}
		for _, m := range reading.Models {
			if m.Unserved != nil {
				got[m.Key] = *m.Unserved
			}
		}
		if !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s, no node can run\n%+v\nwant\n%+v", step.what, got, step.want)
		}
	}
}
