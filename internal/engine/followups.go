package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/executordomain"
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
// ([executordomain.FollowUpRecordVersion]).
func (e *Engine) followUpReaders(ctx context.Context) string {
	return e.executorRecordReaders(ctx, executordomain.FollowUpRecordVersion, "a follow-up")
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
