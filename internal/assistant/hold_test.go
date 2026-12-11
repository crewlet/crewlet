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
	// publishes one as it ends.
	recorded := len(f.Audit.Events())
	hold.Set("")
	if _, ok := f.Audit.Await(recorded+1, time.Minute); !ok {
		t.Fatal("the lift resumed no segment")
	}
	done := evals.Last(f.Follow(accepted.TurnID, parkedAt), wire.EventDone)
	if done == nil || done.Done.State != wire.TurnCompleted {
		t.Fatalf("after the lift the turn ended %+v, want completed", done)
	}
}
