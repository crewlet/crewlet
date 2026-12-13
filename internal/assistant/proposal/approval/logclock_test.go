package approval_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval/approvaltest"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// A BROWSER CALL'S CLAIM WINDOW CLOSES AT ITS EDGE ON THE ASSISTANT LOG'S
// CLOCK, on a node an hour ahead of it and on one an hour behind (ADR-0210):
// a nanosecond before, a claim is taken and an unanswered report is not due;
// past the edge's microsecond, a claim is refused and the call settles failed.
// The node's own clock, unmeasured, is its fleet time too. Mutation: judge
// the window on the node's fleet clock, its raw clock or time.Now.
func TestAClaimWindowClosesAtItsEdgeOnTheLogsClockWhateverTheNodeReads(t *testing.T) {
	t.Parallel()
	edge := approvaltest.Noon.Add(proposal.BrowserClaimWindow)
	for _, skew := range []time.Duration{time.Hour, -time.Hour} {
		for _, state := range []wire.ActionState{wire.ActionApplying, wire.ActionUnanswered} {
			t.Run(skew.String()+"/"+string(state), func(t *testing.T) {
				t.Parallel()
				ada := approvaltest.Person(approvaltest.Noon.Add(time.Hour))
				send := func(f *approvaltest.Fleet, id uuid.UUID) error {
					_, err := f.NodeOff(t, skew).Report(approvaltest.As(t.Context(), ada), approval.Report{
						Action: id, Key: uuid.NewString(),
						Report: wire.ActionReport{State: state, Revision: browserScope}})
					return err
				}
				inside := approvaltest.NewFleet()
				id := browserCall(t, inside, ada)
				inside.Set(edge.Add(-time.Nanosecond))
				err := send(inside, id)
				switch {
				case state == wire.ActionApplying && (err != nil || inside.Store.State(id) != wire.ProposalApplying):
					t.Errorf("a claim a nanosecond inside the window answered %v, the call %s; want it taken",
						err, inside.Store.State(id))
				case state == wire.ActionUnanswered && !errors.Is(err, approval.ErrNotDue):
					t.Errorf("an unanswered report a nanosecond inside the window answered %v, want not due", err)
				}

				at := approvaltest.NewFleet()
				id = browserCall(t, at, ada)
				at.Set(edge.Add(time.Microsecond))
				err = send(at, id)
				var decided *approval.Decided
				switch {
				case state == wire.ActionApplying && (!errors.As(err, &decided) || decided.State != wire.ProposalFailed):
					t.Errorf("a claim at the window's edge answered %v, want refused as failed", err)
				case state == wire.ActionUnanswered && err != nil:
					t.Errorf("an unanswered report at the window's edge answered %v", err)
				}
				if at.Store.State(id) != wire.ProposalFailed {
					t.Errorf("at the window's edge the call is %s, want failed", at.Store.State(id))
				}
			})
		}
	}
}

// A CLAIM ON AN UNREAD LOG CLOCK IS REFUSED RETRYABLY, never as a closed
// window: a claim and an unanswered report a day past the edge both answer
// ErrLogUnread, record nothing and resume nothing, and the same claim once the
// clock reads is decided on it (ADR-0210). Mutation: read an unread log as
// passed, or answer it as the window closed, and the call settles failed.
func TestAClaimOnAnUnreadLogClockIsRefusedRetryably(t *testing.T) {
	t.Parallel()
	f := approvaltest.NewFleet()
	ada := approvaltest.Person(approvaltest.Noon.Add(48 * time.Hour))
	ctx := approvaltest.As(t.Context(), ada)
	id := browserCall(t, f, ada)
	f.Set(approvaltest.Noon.Add(24 * time.Hour))
	f.LogUnread(errors.New("the stream leader is being elected"))
	for _, state := range []wire.ActionState{wire.ActionApplying, wire.ActionUnanswered} {
		_, err := report(ctx, t, f, id, wire.ActionReport{State: state, Revision: browserScope})
		if !errors.Is(err, approval.ErrLogUnread) || errors.Is(err, approval.ErrAlreadyDecided) {
			t.Errorf("a %s report on an unread log answered %v, want ErrLogUnread", state, err)
		}
	}
	if got := f.Store.State(id); got != wire.ProposalApproved {
		t.Fatalf("on an unread log the call moved to %s, want it still approved", got)
	}
	if r := f.Turns.Resumed(); len(r) != 0 {
		t.Fatalf("on an unread log the turn was resumed with %+v", r)
	}
	f.LogUnread(nil)
	var decided *approval.Decided
	if _, err := report(ctx, t, f, id, wire.ActionReport{State: wire.ActionApplying,
		Revision: browserScope}); !errors.As(err, &decided) || decided.State != wire.ProposalFailed {
		t.Errorf("the claim once the log read answered %v, want refused as failed", err)
	}
}

// A WRITE'S UNKNOWN WAITS FOR A LOG CLOCK THAT READS: an executing write a day
// past UnknownAfter is not offered a Retry while the log is unread, so nothing
// is sent, and it is once the clock reads. Mutation: read an unread log as
// passed and the write is sent again.
func TestAnUnreadLogClockOffersNoRetry(t *testing.T) {
	t.Parallel()
	f := approvaltest.NewFleet()
	ada := approvaltest.Person(approvaltest.Noon.Add(48 * time.Hour))
	p := f.Propose(t, ada, nil)
	p.State, p.DecidedAt = wire.ProposalExecuting, approvaltest.Noon
	f.Store.Put(p)
	ctx := approvaltest.As(t.Context(), ada)
	f.Set(approvaltest.Noon.Add(proposal.UnknownAfter + 24*time.Hour))
	f.LogUnread(errors.New("the stream leader is being elected"))
	if _, err := f.Node(t).Approve(ctx, approvaltest.Approve(p)); !errors.Is(err, approval.ErrAlreadyDecided) {
		t.Fatalf("on an unread log an executing write's Retry answered %v, want it still executing", err)
	}
	if n := len(f.API.Sent()); n != 0 {
		t.Fatalf("on an unread log the write was sent %d times", n)
	}
	f.LogUnread(nil)
	if got, err := f.Node(t).Approve(ctx, approvaltest.Approve(p)); err != nil ||
		got.Proposal.State != wire.ProposalApplied || len(f.API.Sent()) != 1 {
		t.Fatalf("once the log read, the Retry answered %v, %v after %d sends", got.Proposal.State, err,
			len(f.API.Sent()))
	}
}

// AN APPROVER ON NO LOG CLOCK IS REFUSED, naming Deps.LogClock: the windows that
// age what the assistant log stamped have no other clock. Mutation: drop the
// field from New's checks and the approver is built.
func TestAnApproverOnNoLogClockIsRefused(t *testing.T) {
	t.Parallel()
	d := approvaltest.NewFleet().Deps(0)
	d.LogClock = nil
	if _, err := approval.New(d); err == nil || !strings.Contains(err.Error(), "Deps.LogClock") {
		t.Errorf("an approver with no log clock answered %v, want a refusal naming Deps.LogClock", err)
	}
}
