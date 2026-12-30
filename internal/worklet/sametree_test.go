package worklet_test

import (
	"fmt"
	"maps"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE TASKS IN ONE'S TREE ARE THE LIVE ONES UNDER ITS TOP-LEVEL TASK, that task among them, at
// any depth and from wherever in the tree it is asked, each by its title: never the task
// itself, one of another tree, nor one that was removed.
//
// Mutations, each red: match the parent alone (siblings-only); leave the top-level task out,
// or the task itself in; or keep a removed one.
func TestTheTasksInOnesTreeAreTheLiveOnesUnderItsTopLevelTask(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	for _, spec := range []struct{ id, parent string }{
		{"goal", ""}, {"read", "goal"}, {"parse", "goal"}, {"lexer", "parse"}, {"gone", "parse"},
		{"other", ""}, {"far", "other"},
	} {
		task := newTask(spec.id)
		task.Title = "the " + spec.id
		if spec.parent != "" {
			task.Parent = ptr(spec.parent)
		}
		if _, err := r.writer.CreateTask(t.Context(), "op-"+spec.id, task, nil); err != nil {
			t.Fatalf("CreateTask %s: %v", spec.id, err)
		}
		r.drain()
	}
	if _, err := r.writer.RemoveTask(t.Context(), "op-remove", "gone", "ENG", false, nil); err != nil {
		t.Fatalf("RemoveTask: %v", err)
	}
	r.drain()
	fresh := statelog.Freshness{Level: statelog.ReadStale}
	all := []string{"goal", "read", "parse", "lexer", "gone", "other", "far", "nothing", "", "read"}
	for of, want := range map[string][]string{
		"goal": {"read", "parse", "lexer"}, "lexer": {"goal", "read", "parse"}, "far": {"other"},
		"nothing": nil, "": nil,
	} {
		got, err := r.reader.SameTree(t.Context(), worklet.SameTreeQuery{Of: of, Among: all, Fresh: fresh})
		if err != nil {
			t.Fatalf("SameTree of %q: %v", of, err)
		}
		tree := map[string]worklet.TreeTask{}
		for _, id := range want {
			tree[id] = worklet.TreeTask{Title: "the " + id}
		}
		if !maps.Equal(got, tree) {
			t.Errorf("the tree of %q is %v, want %v", of, got, tree)
		}
	}
	if _, err := r.reader.SameTree(t.Context(), worklet.SameTreeQuery{Of: "goal", Among: all}); err == nil {
		t.Error("a read naming no level was served")
	}
	var many []string
	for i := range worklet.MaxSameTree + 1 {
		many = append(many, fmt.Sprintf("t-%d", i))
	}
	if _, err := r.reader.SameTree(t.Context(), worklet.SameTreeQuery{Of: "goal", Among: many, Fresh: fresh}); err == nil {
		t.Errorf("a read of %d tasks was served, past its bound", len(many))
	}
}
