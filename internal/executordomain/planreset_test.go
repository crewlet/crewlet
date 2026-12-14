package executordomain_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// personCall is a write as a person makes one through the engine's port.
func personCall() executordomain.Call {
	return executordomain.Call{By: iam.Actor{Name: "ada", Kind: iam.ActorHuman, OperatorID: "ada"},
		OpID: statelog.NewOpID(time.Now(), "person")}
}

// capturedFrom captures a new turn of conversation that read h (none for a
// turn that read nothing), and answers the turn.
func (n *writeNode) capturedFrom(h *executordomain.Head, handle, conversation string) string {
	n.t.Helper()
	turn := newTurnID()
	c := newCaptureOf(handle, conversation, turn, 1, 1<<20, 64<<20)
	if h != nil {
		c.ReadThrough, c.Absorbs = h.Position, h.Absorbs()
	}
	n.recorded(c)
	return turn
}

// reset resets handle's plans of conversation through turn, as a person, and
// fails the test unless it was read back.
func (n *writeNode) reset(handle, conversation, turn string) executordomain.PlanReset {
	n.t.Helper()
	res, err := n.writer.ResetPlans(n.t.Context(), personCall(), handle, conversation, turn)
	if err != nil || !res.Recorded {
		n.t.Fatalf("reset %s's plans of %s: (%+v, %v)", handle, conversation, res, err)
	}
	return res.Reset
}

// A RESET HIDES THE PLANS OF EVERY SESSION READ BEFORE IT, AND NONE READ AT
// IT: a turn that read nothing, or read the conversation before a person's
// reset, restores without its plans, at the head and at its own row's read; a
// turn whose read reached the reset's own position read it, and keeps the
// plans it wrote since.
//
// Mutation: weigh the reset with `>=` against the row's read, and the turn
// that read at it loses its plans.
func TestAResetHidesPlansOfEverySessionReadBeforeIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	first := n.capturedFrom(nil, "ana", "chat:a")
	n.completed("ana", first, "chat:a")
	h := n.headOf("ana", "chat:a")
	second := n.capturedFrom(&h, "ana", "chat:a")
	n.completed("ana", second, "chat:a")
	reset := n.reset("ana", "chat:a", second)
	if s := n.session("ana", second); !s.Kept().PlansReset {
		t.Errorf("a turn that read at %s, before the reset at %s, keeps its plans at its relaunch",
			s.ReadThrough, reset.Position)
	}
	if h := n.headOf("ana", "chat:a"); !h.Kept().Session.PlansReset {
		t.Errorf("the head %s read before the reset and its continuation keeps its plans", h.Session.Turn)
	}
	at := n.headOf("ana", "chat:a")
	if at.Position.Packed() != reset.Position.Packed() {
		t.Fatalf("the head after the reset was read at %s, want the reset's own %s", at.Position, reset.Position)
	}
	third := n.capturedFrom(&at, "ana", "chat:a")
	if s := n.session("ana", third); s.Kept().PlansReset {
		t.Errorf("a turn that read at the reset's own position %s loses its plans", reset.Position)
	}
	lone := n.capturedFrom(nil, "ana", "chat:c")
	n.completed("ana", lone, "chat:c")
	n.reset("ana", "chat:c", lone)
	if s := n.session("ana", lone); !s.Kept().PlansReset {
		t.Errorf("a turn that read nothing keeps its plans past a reset of its conversation")
	}
}

// A RESET DURING A TURN COVERS ITS LATER CAPTURES: the turn read the
// conversation before the reset, so what it captures after it, and its head
// once it ends, restore without plans; its relaunch (its own row's read) too.
//
// Mutation: join the reset into ended rows alone, and the live turn's
// relaunch keeps its plans.
func TestAResetDuringATurnCoversItsLaterCaptures(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	first := n.capturedFrom(nil, "ana", "chat:a")
	n.completed("ana", first, "chat:a")
	h := n.headOf("ana", "chat:a")
	running := n.capturedFrom(&h, "ana", "chat:a")
	n.reset("ana", "chat:a", running)
	later := newCaptureOf("ana", "chat:a", running, 2, 1<<20, 64<<20)
	later.ReadThrough, later.Absorbs = h.Position, h.Absorbs()
	n.recorded(later)
	if s := n.session("ana", running); !s.Kept().PlansReset {
		t.Errorf("the running turn's capture after the reset keeps its plans at its relaunch")
	}
	n.completed("ana", running, "chat:a")
	if h := n.headOf("ana", "chat:a"); h.Session.Turn != running || !h.Kept().Session.PlansReset {
		t.Errorf("the head %s, ended after the reset it read before, keeps its plans", h.Session.Turn)
	}
}

// A TURN THAT READ AFTER A RESET KEEPS ITS PLANS: a reset is a point in the
// conversation's log, not a standing ban, so a turn whose read is past it, its
// relaunch and the next turn continuing it keep the plans it writes.
//
// Mutation: hide every session of a reset conversation, and they go.
func TestATurnThatReadAfterAResetKeepsItsPlans(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	first := n.capturedFrom(nil, "ana", "chat:a")
	n.completed("ana", first, "chat:a")
	n.reset("ana", "chat:a", first)
	other := n.capturedFrom(nil, "ana", "chat:b")
	n.completed("ana", other, "chat:b")
	h := n.headOf("ana", "chat:a")
	after := n.capturedFrom(&h, "ana", "chat:a")
	n.completed("ana", after, "chat:a")
	if s := n.session("ana", after); s.Kept().PlansReset {
		t.Errorf("a turn that read at %s, past the reset, loses its plans at its relaunch", s.ReadThrough)
	}
	if h := n.headOf("ana", "chat:a"); h.Session.Turn != after || h.Kept().Session.PlansReset {
		t.Errorf("the head %s read past the reset and its continuation loses its plans", h.Session.Turn)
	}
}

// A RESET RECORDS THE PERSON WHO MADE IT, and only a person makes one: the
// row names the call's actor, as the conversation's every read shows it; the
// engine's own call and a seat's are refused, and so is a turn the
// conversation does not hold.
//
// Mutation: record the reset as the engine (`system`), or accept the engine's
// call, and a check goes red.
func TestAResetRecordsThePersonWhoMadeIt(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	turn := n.capturedFrom(nil, "ana", "chat:a")
	n.completed("ana", turn, "chat:a")
	for name, call := range map[string]executordomain.Call{
		"the engine": engineCall(),
		"a seat": {By: iam.Actor{Name: "ana", Kind: iam.ActorAgent},
			OpID: statelog.NewOpID(time.Now(), "seat")},
	} {
		if _, err := n.writer.ResetPlans(t.Context(), call, "ana", "chat:a", turn); !errors.Is(err,
			executordomain.ErrInvalid) {
			t.Errorf("%s's reset answered %v, want ErrInvalid: only a person resets plans", name, err)
		}
	}
	if _, err := n.writer.ResetPlans(t.Context(), personCall(), "ana", "chat:b", turn); !errors.Is(err,
		executordomain.ErrNotFound) {
		t.Errorf("a reset naming a turn of another conversation answered %v, want ErrNotFound", err)
	}
	reset := n.reset("ana", "chat:a", turn)
	read := n.session("ana", turn).PlansReset
	for _, got := range []executordomain.PlanReset{reset, read} {
		if got.By != "ada" || got.ByKind != string(iam.ActorHuman) || got.At.IsZero() {
			t.Errorf("the reset names %s %q at %v, want the person human \"ada\" and an instant",
				got.ByKind, got.By, got.At)
		}
	}
}

// A RESET GOES WITH ITS CONVERSATION'S LAST ROW: the retention taking one of
// its turns keeps it while another row stands, and takes it with the last, so
// a key used again begins a conversation no reset hides; a seat's removal
// takes every reset it held.
//
// Mutation: keep the reset past the last row, or drop it with any row, and a
// check goes red.
func TestAResetGoesWithItsConversationsLastRow(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	first := n.capturedFrom(nil, "ana", "chat:a")
	n.completed("ana", first, "chat:a")
	h := n.headOf("ana", "chat:a")
	second := n.capturedFrom(&h, "ana", "chat:a")
	n.completed("ana", second, "chat:a")
	n.reset("ana", "chat:a", second)
	expire := func(turn string) {
		t.Helper()
		if _, err := n.writer.DeleteExpired(ctx, engineCall(), "ana", "chat:a", turn,
			time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("expire %s: %v", turn, err)
		}
	}
	expire(first)
	if s := n.session("ana", second); !s.Kept().PlansReset {
		t.Errorf("the retention of one turn took the reset its conversation's other row still needs")
	}
	expire(second)
	again := n.capturedFrom(nil, "ana", "chat:a")
	if s := n.session("ana", again); s.Kept().PlansReset {
		t.Errorf("a key used again past its conversation's last row is hidden by the reset of before")
	}
	n.completed("ana", again, "chat:a")
	n.reset("ana", "chat:a", again)
	if _, err := n.writer.DeleteSeat(ctx, engineCall(), "ana"); err != nil {
		t.Fatalf("remove the seat: %v", err)
	}
	var left int
	if err := n.db.Reader().Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM executor_plan_resets`).Scan(&left)
	}); err != nil || left != 0 {
		t.Errorf("the removed seat's resets left %d rows (%v), want none", left, err)
	}
}
