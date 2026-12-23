package mcpbridge_test

import (
	"context"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/tools"
)

// filing is a seat tool that commits a work item to the turn it is called for.
type filing struct{}

func (filing) Name() string               { return "create_work_item" }
func (filing) Description() string        { return "files a work item" }
func (filing) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (filing) Call(context.Context, map[string]any) (tools.Result, error) {
	return tools.Result{Output: "unreachable: a seat tool is called for its turn", Failed: true}, nil
}

func (filing) CallForTurn(_ context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	turn.Written.Commit(types.CommittedItem)
	id, _ := args["id"].(string)
	turn.Written.Add(filed(id))
	return tools.Result{Output: "filed"}, nil
}

// filed is the item a filing under id commits, as its tracker names it.
func filed(id string) types.WorkItem {
	return types.WorkItem{Backend: "worklet", ID: id, Key: "ENG-" + id, Project: "ENG"}
}

// A BRIDGED CALL'S RECORD SAYS WHAT IT COMMITTED to the run's turn, which the
// run's collection settles the turn's outcome by, AND WHICH RECORDS IT WROTE,
// which the run's router reads (ADR-3065), the item among them whole: each call
// what its own writes added; a read commits and writes nothing.
//
// Mutation: record no Committed, no Wrote or no WroteItem on the bridge's Call,
// or every record the turn holds rather than the call's own, and a call's record
// is off.
func TestABridgedCallRecordsWhatItCommitted(t *testing.T) {
	t.Parallel()
	g := newGated(t, filing{})
	session := dial(t, g.url)
	callTool(t, session, "read_page", map[string]any{"text": "one"})
	callTool(t, session, "create_work_item", map[string]any{"id": "task-1"})
	callTool(t, session, "create_work_item", map[string]any{"id": "task-2"})

	rows := g.ledger.rows()
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3", len(rows))
	}
	if len(rows[0].Committed) != 0 {
		t.Errorf("the read is recorded as committing %v", rows[0].Committed)
	}
	if !slices.Equal(rows[1].Committed, []types.CommittedChange{types.CommittedItem}) {
		t.Errorf("the filing call is recorded as committing %v, want the item", rows[1].Committed)
	}
	// THE KIND ONCE PER TURN: the second filing adds no kind the set lacked.
	if len(rows[2].Committed) != 0 {
		t.Errorf("the second filing is recorded as committing %v", rows[2].Committed)
	}
	if len(rows[0].Wrote) != 0 || rows[0].WroteItem != nil {
		t.Errorf("the read is recorded as writing %v, item %+v", rows[0].Wrote, rows[0].WroteItem)
	}
	for i, id := range []string{"task-1", "task-2"} {
		want := []types.WrittenRecord{types.ItemWritten(filed(id))}
		if got := rows[i+1].Wrote; !slices.Equal(got, want) {
			t.Errorf("filing %s is recorded as writing %v, want %v", id, got, want)
		}
		if got := rows[i+1].WroteItem; got == nil || *got != filed(id) {
			t.Errorf("filing %s is recorded with the item %+v, want it whole", id, got)
		}
	}
}

// remarking is a seat tool that posts the words it is given on an item.
type remarking struct{}

func (remarking) Name() string               { return "comment_on_work_item" }
func (remarking) Description() string        { return "comments on a work item" }
func (remarking) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (remarking) Call(_ context.Context, args map[string]any) (tools.Result, error) {
	body, _ := args["body"].(string)
	return tools.Result{Output: "said", Posted: tools.Posted{On: named.Item("t-1", "ENG-1"), Words: body}}, nil
}

// A BRIDGED CALL'S RECORD SAYS WHERE IT POSTED AND WHAT, as its tool did, and a
// read's says nothing: the engine reads a meet's outcome off it.
//
// Mutation: drop Posted from the surface's result or from the bridge's Call.
func TestABridgedCallRecordsWhereItPosted(t *testing.T) {
	t.Parallel()
	g := newGated(t, remarking{})
	session := dial(t, g.url)
	callTool(t, session, "read_page", map[string]any{"text": "one"})
	callTool(t, session, "comment_on_work_item", map[string]any{"body": "Two parts."})

	rows := g.ledger.rows()
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2", len(rows))
	}
	want := tools.Posted{On: named.Item("t-1", "ENG-1"), Words: "Two parts."}
	if rows[0].Posted != (tools.Posted{}) || rows[1].Posted != want {
		t.Errorf("the read says it posted %+v and the comment %+v, want nothing and %+v", rows[0].Posted,
			rows[1].Posted, want)
	}
}
