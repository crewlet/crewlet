package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The seats' follow-ups (ADR-0212): the scheduler's source of the due ones and
// its record of each fire, and a person's cancel, each written to the executor
// log through the estate router once every node the log counts reads the
// record ([Engine.followUpReaders]).

// followUpActor is the engine as it records a follow-up's fire.
var followUpActor = iam.Actor{Name: schedule.DutyName, Kind: iam.ActorSystem}

// followUpReaders is why a follow-up's record may not be written yet, "" once
// every node the executor log counts reads it
// ([executordomain.FollowUpNeeds]).
func (e *Engine) followUpReaders(ctx context.Context) string {
	return e.executorRecordReaders(ctx, executordomain.FollowUpNeeds(), "a follow-up")
}

// followUpAsRead is n as every node the executor log counts reads it, or why it
// may not be set yet. While one of them does not read a follow-up's order
// ([executordomain.FollowUpAskedNeeds]) or its work item
// ([executordomain.FollowUpItemNeeds]) n is set WITHOUT IT, never refused: a
// rolling upgrade then costs its fires their charge, and the check of an email
// they write the order, where a refusal would cost the seat the follow-up. WHAT IT HOLDS
// OF EMAILS AND WHOSE WORDS IT CAME WITH ARE NEVER LEFT OUT, so such a one waits until every
// node reads that: without the first every turn of the seat would be shown the task, and
// without the second it would write first to whomever an outsider had named. A person's word that
// goes along with such a one is left out as its order is: its turn then asks for it once more.
func (e *Engine) followUpAsRead(ctx context.Context, n executordomain.NewFollowUp) (executordomain.NewFollowUp,
	string) {
	// THE WIDEST SET ANSWERS FOR ALL, so an upgraded fleet is read once.
	if n.Asked.Freed {
		why := e.executorRecordReaders(ctx, executordomain.FollowUpFreedNeeds(), "a person's word that a follow-up takes along")
		if why == "" {
			return n, ""
		}
		log.InfoContext(ctx, "followup_persons_word_left_out", "handle", n.Handle, "followup", n.ID.String(),
			"turn", n.Turn, "reason", why,
			"detail", "the turn that this follow-up wakes asks once more before it writes to somebody first")
		n.Asked.Freed = false
	}
	if executorkeep.EmailOf(n.ConversationKey).With(n.Emails) != executorkeep.EmailNone {
		return n, e.executorRecordReaders(ctx, executordomain.FollowUpEmailsNeeds(), "a follow-up planned out of an email")
	}
	if n.WorkingFor != nil && n.WorkingFor.WordsOf != "" {
		return n, e.executorRecordReaders(ctx, executordomain.FollowUpWordsNeeds(), "whose words a follow-up came with")
	}
	if n.Asked != (types.Asked{}) {
		why := e.executorRecordReaders(ctx, executordomain.FollowUpAskedNeeds(), "who asked for a follow-up")
		if why == "" {
			return n, ""
		}
		log.InfoContext(ctx, "followup_order_left_out", "handle", n.Handle, "followup", n.ID.String(),
			"turn", n.Turn, "reason", why,
			"detail", "the check of an email that this follow-up writes is told that nobody knows who asked")
		n.Asked = types.Asked{}
	}
	if n.WorkItem != nil {
		why := e.executorRecordReaders(ctx, executordomain.FollowUpItemNeeds(), "a follow-up's work item")
		if why == "" {
			return n, ""
		}
		log.InfoContext(ctx, "followup_work_item_left_out", "handle", n.Handle, "followup", n.ID.String(),
			"turn", n.Turn, "work_item", n.WorkItem.Ref(), "reason", why,
			"detail", "the turns this follow-up wakes are charged to no work item")
		n.WorkItem = nil
	}
	return n, e.followUpReaders(ctx)
}

// firesFollowUps reports whether the tick has follow-ups to read on this
// company: an estate router to read them through and an agent seat that may
// have scheduled one, so a company with no schedule still fires them.
func (e *Engine) firesFollowUps(c *Company) bool {
	return e.router != nil && c != nil && hasAgentSeat(c.Org)
}

// hasAgentSeat reports whether the chart holds an agent seat.
func hasAgentSeat(o *org.Organization) bool {
	if o == nil {
		return false
	}
	for role := range o.AllRoles() {
		if role.IsAgent() {
			return true
		}
	}
	return false
}

// followUpSource is the tick's follow-ups on this node, nil where it has no
// estate router to read them through.
func (e *Engine) followUpSource() schedule.FollowUps {
	if e.router == nil {
		return nil
	}
	return followUpBook{e: e}
}

// followUpBook is the seats' follow-ups as the scheduler fires them.
type followUpBook struct{ e *Engine }

var _ schedule.FollowUps = followUpBook{}

func (b followUpBook) DueFollowUps(ctx context.Context, at time.Time,
	after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error) {
	return b.e.router.ExecutorReads().DueFollowUps(ctx, at, after)
}

// FollowUpFired records f's fire, under an operation minted at the fire's
// instant while the retention vouches for it: a repeat under another is
// weighed against the row's last fire and writes nothing.
func (b followUpBook) FollowUpFired(ctx context.Context, f executordomain.FollowUp, fire time.Time,
	label string) error {
	if why := b.e.followUpReaders(ctx); why != "" {
		return fmt.Errorf("%w: %s", builtin.ErrFollowUpsNotYet, why)
	}
	minted, _ := statelog.MintAt(fire, b.e.now())
	call := executordomain.Call{By: followUpActor,
		OpID: executordomain.FollowUpFiredOpID(minted, f.Handle, f.ID, label)}
	_, err := b.e.router.ExecutorWrites().FollowUpFired(ctx, call, f.Handle, f.ID, fire, label)
	return err
}

// FollowUpCancelToolDeps is cancel_followup's half on this node: the engine,
// or the zero value, which omits the tool, on a node with no estate router.
// Who cancels and the chart are set per call.
func FollowUpCancelToolDeps(e *Engine) builtin.FollowUpCancelDeps {
	if e == nil || e.router == nil {
		return builtin.FollowUpCancelDeps{}
	}
	return builtin.FollowUpCancelDeps{Canceller: e}
}

var _ builtin.FollowUpCanceller = (*Engine)(nil)

// CancelFollowUp takes one of handle's pending follow-ups off, as by: a person,
// or the seat itself (executordomain's writer refuses another seat's).
func (e *Engine) CancelFollowUp(ctx context.Context, by iam.Actor, handle string, id uuid.UUID) (statelog.Result,
	error) {
	if e.router == nil {
		return statelog.Result{}, errors.New("this node has no estate router to write the executor log through")
	}
	if why := e.followUpReaders(ctx); why != "" {
		return statelog.Result{}, fmt.Errorf("%w: %s", builtin.ErrFollowUpsNotYet, why)
	}
	call := executordomain.Call{By: by, OpID: executordomain.FollowUpCancelOpID(e.now(), handle, id, by)}
	return e.router.ExecutorWrites().CancelFollowUp(ctx, call, handle, id)
}

// FollowUpToolDeps is a seat's follow-up tools on this node: the engine, on the
// company's clock, or the zero value, which omits them, on a node with no
// estate router.
func FollowUpToolDeps(e *Engine) builtin.FollowUpDeps {
	if e == nil || e.router == nil {
		return builtin.FollowUpDeps{}
	}
	return builtin.FollowUpDeps{Book: e, Zone: e.Zone, Now: e.now}
}

var _ builtin.FollowUpBook = (*Engine)(nil)

// SetFollowUp records n AS its seat, under the operation its call was asked
// at while the retention vouches for that instant, else now: a retry of the
// call is the same operation, and schedules nothing twice.
func (e *Engine) SetFollowUp(ctx context.Context, asked time.Time, n executordomain.NewFollowUp) (
	executordomain.FollowUpResult, error) {
	n, why := e.followUpAsRead(ctx, n)
	if why != "" {
		return executordomain.FollowUpResult{}, fmt.Errorf("%w: %s", builtin.ErrFollowUpsNotYet, why)
	}
	if e.router == nil {
		return executordomain.FollowUpResult{}, errors.New("this node has no estate router to write the " +
			"executor log through")
	}
	minted, _ := statelog.MintAt(asked, e.now())
	by := iam.Actor{Name: n.Handle, Kind: iam.ActorAgent}
	call := executordomain.Call{By: by, OpID: executordomain.FollowUpSetOpID(minted, n.Handle, n.ID)}
	return e.router.ExecutorWrites().SetFollowUp(ctx, call, n)
}

// FollowUps is handle's pending follow-ups, read through the estate router.
func (e *Engine) FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) (
	[]executordomain.FollowUp, error) {
	if e.router == nil {
		return nil, errors.New("this node has no estate router to read the executor log through")
	}
	return e.router.ExecutorReads().FollowUps(ctx, handle, fresh)
}
