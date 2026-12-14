package observe_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/observe"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tokens"
)

// AN END THAT REACHES THE STORE AFTER THE SEED READ IS DRAWN WITHIN ONE
// RECONCILE. A node without `data` hands its events over in batches, so a
// seed can read a turn as neither ended nor parked whose end lands a moment
// later, and the stream that would have said so is not replaying it. The turn
// reconcile reads the record again and draws the turn ended.
//
// Mutation: have the reconcile read nothing, or land nothing, and the turn is
// drawn running for good.
func TestAnEndThatReachesTheStoreAfterTheSeedIsDrawnWithinOneReconcile(t *testing.T) {
	t.Parallel()
	o := testOrg()
	ada := seatID(t, o, "ada")
	started := time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)
	history := &turnRecord{}
	history.set(store.Turn{TurnID: "tn-1", AgentID: ada, StartedAt: started, EndedAt: started})
	live := livestate.New()
	live.Apply(&livestate.Envelope{ID: "s1", Type: "agent_turn_started", Category: "system",
		Timestamp: started.Format(time.RFC3339Nano),
		Payload:   map[string]any{"agent_id": ada, "turn_id": "tn-1"}})
	live.FeedGap()
	if _, err := observe.Seed(t.Context(), history, o, live); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	if got := live.AgentOverlay(ada); got == nil || len(got.Turns) != 1 {
		t.Fatalf("set-up: overlay %+v, want tn-1 drawn running after the seed", got)
	}

	history.set(store.Turn{TurnID: "tn-1", AgentID: ada, StartedAt: started,
		EndedAt: started.Add(time.Minute), Complete: true})
	r := observe.NewTurnReconciler(history, func() *org.Organization { return o }, liveTurns{live})
	if err := r.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := live.AgentOverlay(ada)
	if got == nil || len(got.Turns) != 0 {
		t.Fatalf("overlay %+v, want tn-1 off the seat: the record holds its end", got)
	}
	if got.LastTurn == nil || got.LastTurn.TurnID != "tn-1" {
		t.Errorf("last turn = %+v, want tn-1", got.LastTurn)
	}
}

// liveTurns lands a turn reconcile straight on a projection.
type liveTurns struct{ s *livestate.LiveState }

func (l liveTurns) ReconcileTurns(turns []store.Turn) { l.s.ReconcileTurns(turns) }

// turnRecord answers every seat's turn read with the turns set for it.
type turnRecord struct {
	mu    sync.Mutex
	turns []store.Turn
}

func (h *turnRecord) set(turns ...store.Turn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.turns = turns
}

// AskedAt is the wall clock: this fake pins nothing of its own.
func (h *turnRecord) AskedAt() (floorAt, at time.Time) {
	now := time.Now().UTC()
	return now, now
}

func (h *turnRecord) List(context.Context, store.ListQuery) (eventfan.Listing, eventfan.Coverage, error) {
	return eventfan.Listing{}, answered("node-1"), nil
}

func (h *turnRecord) PhaseTokens(context.Context, store.PhaseTokenQuery) ([]tokens.Record, eventfan.Coverage, error) {
	return nil, answered("node-1"), nil
}

func (h *turnRecord) Turns(_ context.Context, q store.TurnQuery) (eventfan.TurnPage, eventfan.Coverage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var page eventfan.TurnPage
	for _, turn := range h.turns {
		if turn.AgentID == q.AgentID {
			page.Turns = append(page.Turns, turn)
		}
	}
	return page, answered("node-1"), nil
}
