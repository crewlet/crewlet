package engine

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// historyNode is one engine of a two-node fleet on one broker: armed as
// armHistory arms it, its store holding row.
func historyNode(t *testing.T, b *memory.Broker, id string, data bool, row store.EventRecord) *Engine {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), id+".db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("start %s's queue client: %v", id, err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	if row.Payload == nil {
		row.Payload = json.RawMessage(`{}`)
	}
	if err := db.Events().Append(t.Context(), row); err != nil {
		t.Fatalf("%s: append %s: %v", id, row.ID, err)
	}
	e := &Engine{id: id, backends: &Backends{Store: db, Queue: q}, answerBudget: queue.NewAnswerBudget(nil)}
	if data {
		e.local = newLocalEstate(e)
	}
	if err := e.armHistory(t.Context()); err != nil {
		t.Fatalf("arm %s: %v", id, err)
	}
	t.Cleanup(func() { e.stopHistory(context.WithoutCancel(t.Context())) })
	return e
}

// liveDataNodes names the live data nodes a reader asks, as presence would.
func liveDataNodes(nodes ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return nodes, nil }
}

// A NODE WITHOUT DATA READS THE FLEET'S HISTORY WHOLE: its turns run there, so
// its reader asks every data node and reads the rows they keep, complete, and
// never its own scratch store, nor names itself in the coverage.
//
// Mutation: keep armHistory's old role check (no reader without data), read
// the scratch store as a part, or name the asker in the coverage, and this goes
// red.
func TestANodeWithoutDataReadsTheDataNodesHistoryWhole(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	now := time.Now().UTC()
	historyNode(t, b, "data-1", true, store.EventRecord{ID: "kept", Type: "webhook_received",
		Category: "webhook", Time: now.Add(-time.Minute), Node: "agent-1"})
	stateless := historyNode(t, b, "agent-1", false, store.EventRecord{ID: "scratch",
		Type: "webhook_received", Category: "webhook", Time: now.Add(-time.Minute)})

	fleet := stateless.History()
	if fleet == nil || fleet.Local != nil {
		t.Fatalf("the node without data's reader is %+v, want one with no local part", fleet)
	}
	fleet.Roster = liveDataNodes("data-1")
	page, coverage, err := fleet.List(t.Context(), store.ListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for _, row := range page.Rows {
		ids = append(ids, row.ID)
	}
	if !slices.Equal(ids, []string{"kept"}) {
		t.Errorf("the page is %v, want the data node's row alone", ids)
	}
	want := []eventfan.NodeCoverage{{ID: "data-1", Answered: true}}
	if !coverage.Complete || !slices.Equal(coverage.Nodes, want) {
		t.Errorf("coverage = %+v, want complete from data-1 alone", coverage)
	}
}

// A NODE WITHOUT DATA ANSWERS NO PEER: it keeps no history, so a reply from it
// would be its scratch store passed off as part of the fleet's. Asked with a
// roster nobody can read, a data node merges whoever replies inside the whole
// budget, and the node without data is not among them.
//
// Mutation: serve the history on a node without data, and it replies with its
// scratch row and is named.
func TestANodeWithoutDataAnswersNoPeer(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	now := time.Now().UTC()
	data := historyNode(t, b, "data-1", true, store.EventRecord{ID: "kept", Type: "webhook_received",
		Category: "webhook", Time: now.Add(-time.Minute)})
	historyNode(t, b, "agent-1", false, store.EventRecord{ID: "scratch", Type: "webhook_received",
		Category: "webhook", Time: now.Add(-time.Minute)})

	fleet := data.History()
	fleet.Roster = func(context.Context) ([]string, error) { return nil, errors.New("presence is unreadable") }
	page, coverage, err := fleet.List(t.Context(), store.ListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, n := range coverage.Nodes {
		if n.ID == "agent-1" {
			t.Errorf("the node without data was heard: %+v", n)
		}
	}
	for _, row := range page.Rows {
		if row.ID == "scratch" {
			t.Error("a node without data answered from its scratch store")
		}
	}
}

// A SEAT'S PAST IS READ ON A NODE WITHOUT DATA: its pause, kept on a data
// node, is a stop the backfill sees there, never "nothing covered".
//
// Mutation: answer seatPast nothing where the node keeps no history, and the
// pause is not read.
func TestASeatsPastIsReadOnANodeWithoutData(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, browserWaitCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	b := memory.NewBroker()
	paused := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	historyNode(t, b, "data-1", true, store.EventRecord{ID: "paused", Type: types.SeatPaused{}.EventType(),
		Category: "agent", Time: paused, Tags: map[string]string{"agent_id": derivedAgentID(c, "dev")}})
	stateless := historyNode(t, b, "agent-1", false, store.EventRecord{ID: "scratch",
		Type: "webhook_received", Category: "webhook", Time: paused})
	stateless.epoch.current.Store(c)
	stateless.History().Roster = liveDataNodes("data-1")

	got, err := seatPast{engine: stateless}.SeatPast(t.Context(), "dev", paused.Add(-time.Hour), time.Now().UTC())
	if err != nil {
		t.Fatalf("SeatPast: %v", err)
	}
	if got.Covered.IsZero() || len(got.Stops) != 1 || got.Stops[0].Cause != worklet.FlowCausePaused ||
		!got.Stops[0].From.Equal(paused) {
		t.Errorf("the seat's past is %+v, want its pause from %s", got, paused)
	}
}
