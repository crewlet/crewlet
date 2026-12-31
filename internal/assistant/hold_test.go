package assistant_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// onHoldRig is a rig over a company hold the suite sets, whose turn proposed a
// task and parked on the proposal.
func onHoldRig(t *testing.T) (*assistanttest.Rig, *evals.Hold, wire.TurnAccepted, uint64) {
	t.Helper()
	hold := &evals.Hold{}
	f := assistanttest.NewRig(t, evals.RigOptions{
		Tools: []catalog.Tool{assistanttest.Tool(t, "create_task")},
		Acts:  []string{"create_work_item"}, Hold: hold,
		Rounds: []evals.Round{
			evals.Call("c1", "create_task", map[string]any{"title": "Rotate keys"}),
			evals.Say("Created it.")}})
	hold.Now = f.Clock.Now
	accepted, err := f.Ask("propose", "File a task to rotate keys", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := evals.Last(f.Follow(accepted.TurnID, 0), wire.EventDone)
	if done == nil || done.Done.State != wire.TurnWaitingForApproval {
		t.Fatalf("the proposing turn ended %+v, want waiting_for_approval", done)
	}
	return f, hold, accepted, done.Seq
}

// A HELD COMPANY STARTS NO QUESTION, before any round, naming the hold's
// reason; a hold this node has not read refuses it as unavailable, never lets
// it past (ADR-0205).
func TestAHeldCompanyStartsNoQuestion(t *testing.T) {
	t.Parallel()
	f, hold, _, _ := onHoldRig(t)
	seen := len(f.Model.Seen())
	hold.Set("billing")
	var held *assistant.Held
	if _, err := f.Ask("held", "Anything new?", nil); !errors.As(err, &held) || held.Reason != "billing" {
		t.Fatalf("a question on a held company = %v, want refused naming billing", err)
	}
	hold.Unread(coord.ErrUnavailable)
	if _, err := f.Ask("unread", "Anything new?", nil); !errors.Is(err, assistant.ErrUnavailable) {
		t.Fatalf("a question on an unread hold = %v, want unavailable", err)
	}
	if got := len(f.Model.Seen()); got != seen {
		t.Errorf("the model was asked %d more times on a held company", got-seen)
	}
}

// A DECISION ON A HELD COMPANY IS KEPT, AND ITS TURN RESUMES WHEN THE HOLD
// LIFTS: the turn stays parked and spends nothing while held, the expiry
// backstop leaves it within its proposals' own expiry though its proposal is
// settled, and the lift resumes it to its end, as a seat's recorded answer is
// resumed.
//
// Mutation: refuse the resume on the hold, or let the backstop close a settled
// turn while held, and the turn never completes.
func TestADecisionOnAHeldCompanyResumesItsTurnWhenTheHoldLifts(t *testing.T) {
	t.Parallel()
	f, hold, accepted, parkedAt := onHoldRig(t)
	p := f.Store.Proposals()[0]
	hold.Set("limit")
	f.Store.Settle(p.ID, wire.ProposalApplied)
	seen := len(f.Model.Seen())
	ctx := iam.WithPrincipal(context.Background(), f.Person)
	at, err := f.Svc.Resume(ctx, approval.Resumption{Owner: f.Person.ID,
		Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID,
		Read: f.Grant("approve"), State: wire.ProposalApplied,
		Receipt: &wire.Receipt{Summary: wire.Plain("Created ENG-7.")},
		Card:    cardAt(p, wire.ProposalApplied)})
	if err != nil || at.TurnID != accepted.TurnID {
		t.Fatalf("a decision on a held company = (%+v, %v), want it kept for the lift", at, err)
	}
	if closed, err := f.Svc.ReapLapsed(t.Context()); err != nil || closed != 0 {
		t.Fatalf("the backstop closed %d (%v) while the company is held, want none", closed, err)
	}
	if row, _ := f.Store.Turn(t.Context(), f.Person.ID, accepted.TurnID); row.State != wire.TurnWaitingForApproval {
		t.Fatalf("the turn is %s while the company is held, want still parked", row.State)
	}
	if got := len(f.Model.Seen()); got != seen {
		t.Fatalf("the model was asked %d more times while the company is held", got-seen)
	}

	// THE RESUMED SEGMENT'S OWN RECORD is the signal it ran: every segment
	// publishes one, after its stream has told how it ended, so the parked
	// one's is awaited first and never taken for it.
	if _, ok := f.Audit.Await(1, time.Minute); !ok {
		t.Fatal("the parked segment left no record")
	}
	hold.Set("")
	if _, ok := f.Audit.Await(2, time.Minute); !ok {
		t.Fatal("the lift resumed no segment")
	}
	done := evals.Last(f.Follow(accepted.TurnID, parkedAt), wire.EventDone)
	if done == nil || done.Done.State != wire.TurnCompleted {
		t.Fatalf("after the lift the turn ended %+v, want completed", done)
	}
}

// decideHeld hands the parked turn a decision while the company is held, as the
// deciding request does, its proposal settled; it answers the grant kept.
func decideHeld(t *testing.T, f *assistanttest.Rig, accepted wire.TurnAccepted) evals.Grant {
	t.Helper()
	p := f.Store.Proposals()[0]
	f.Store.Settle(p.ID, wire.ProposalApplied)
	grant := f.Grant("approve")
	ctx := iam.WithPrincipal(context.Background(), f.Person)
	if _, err := f.Svc.Resume(ctx, approval.Resumption{Owner: f.Person.ID,
		Conversation: f.Conversation, Turn: accepted.TurnID, Proposal: p.ID, Read: grant,
		State: wire.ProposalApplied, Card: cardAt(p, wire.ProposalApplied)}); err != nil {
		t.Fatalf("a decision on a held company = %v, want it kept for the lift", err)
	}
	return grant
}

// A LIFT ANOTHER NODE HEARD FIRST DOES NOT CLOSE THE TURN: for HoldLiftGrace
// after this node sees the lift, a settled parked turn within its own expiry
// does not lapse, so the deciding node, hearing the lift later, still finds it
// to resume; past the grace it lapses as any settled turn does.
//
// Mutation: drop the grace from waitsOnHold and the first pass closes it.
func TestALiftedHoldKeepsAParkedTurnForItsGrace(t *testing.T) {
	t.Parallel()
	f, hold, accepted, _ := onHoldRig(t)
	hold.Set("billing")
	// THE DECIDING NODE IS ANOTHER: this one only saw the decision settle.
	f.Store.Settle(f.Store.Proposals()[0].ID, wire.ProposalApplied)
	hold.Set("")
	if closed, err := f.Svc.ReapLapsed(t.Context()); err != nil || closed != 0 {
		t.Fatalf("a pass just after the lift closed %d (%v), want none within the grace", closed, err)
	}
	f.Clock.Advance(assistant.HoldLiftGrace)
	if closed, err := f.Svc.ReapLapsed(t.Context()); err != nil || closed != 1 {
		t.Fatalf("a pass past the grace closed %d (%v), want the settled turn", closed, err)
	}
	if row, _ := f.Store.Turn(t.Context(), f.Person.ID, accepted.TurnID); row.State != wire.TurnExpired {
		t.Errorf("the turn is %s past the grace, want expired", row.State)
	}
}

// A DECISION WHOSE TURN REACHES ITS OWN EXPIRY WHILE HELD IS LET GO: its read
// grant is revoked, and the turn is never resumed.
//
// Mutation: keep the grant when the expiry comes first and this fails.
func TestAHeldDecisionPastItsTurnsExpiryRevokesItsGrant(t *testing.T) {
	t.Parallel()
	f, hold, accepted, _ := onHoldRig(t)
	hold.Set("billing")
	f.Clock.Advance(16 * time.Minute) // past the proposal's 15-minute expiry
	seen := len(f.Model.Seen())
	grant := decideHeld(t, f, accepted)
	if !f.Revoker.Await(grant.ID(), time.Minute) {
		t.Fatal("a decision whose turn's own expiry passed kept its read grant")
	}
	if got := len(f.Model.Seen()); got != seen {
		t.Errorf("the model was asked %d more times for an expired turn", got-seen)
	}
}

// A DECISION HELD WHEN THE NODE DRAINS IS LET GO: its read grant is revoked as
// the service closes, which waits for the wait to end.
//
// Mutation: keep the grant when the drain comes first and this fails.
func TestAHeldDecisionRevokesItsGrantWhenTheNodeDrains(t *testing.T) {
	t.Parallel()
	f, hold, accepted, _ := onHoldRig(t)
	hold.Set("billing")
	grant := decideHeld(t, f, accepted)
	if f.Revoker.Revoked(grant.ID()) {
		t.Fatal("a decision kept for the lift had its grant revoked at once")
	}
	if err := f.Svc.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !f.Revoker.Revoked(grant.ID()) {
		t.Error("a decision waiting for the lift kept its read grant through the drain")
	}
}
