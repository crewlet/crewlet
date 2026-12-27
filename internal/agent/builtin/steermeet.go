package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// SteerMeetTool is the tool's wire name.
const SteerMeetTool = "steer_meet"

// SteerMeetDeps are steer_meet's dependencies.
type SteerMeetDeps struct {
	// Meets is the fleet's meets, as a person speaks in them. Nil omits the tool.
	Meets MeetSteers

	// Actor is who speaks, as [SteerDeps.Actor] is who sends a turn a note. Its
	// operation key ([Actor.OperationSeed]) is the message's. Required with Meets.
	Actor func(ctx context.Context, turn *turnctx.Turn) (Actor, error)
}

// MeetSteers is how a person speaks in a meet they are not in (internal/engine,
// meetsteer.go). Declared here, by the consumer.
type MeetSteers interface {
	// Seats is the seat of each agent in meet id, once each, or, where nobody is in it
	// any more, of each it called: whose leads may speak in it. Never empty.
	// [meet.ErrNoMeet] is no meet on record.
	Seats(ctx context.Context, id uuid.UUID) ([]string, error)

	// Steer sends said to everyone in meet id, and answers its number there, 0 where
	// it was given none: [meet.ErrNoMeet], [meet.ErrClosed], [meet.ErrSteersSpent], or
	// a record that could not be written. An error beside a number is a message that is
	// in the meet and may not have reached its page or everyone in it, which the same
	// request sends again.
	Steer(ctx context.Context, id uuid.UUID, said MeetSteer) (seq int, err error)
}

// MeetSteer is what a person says in a meet: who says it, as a note to a turn is
// attributed ([steer.Note]), and the request that sends it, the same for a retry.
type MeetSteer struct {
	By         string
	ByKind     iam.ActorKind
	OperatorID string
	Text       string
	Request    uuid.UUID
}

// steerMeet sends everyone in an open meet between agents a message from the person
// calling, who is not in it (internal/meet's package doc). Whoever may send a note to a
// turn of one seat in it may ([steerMeet.maySteer]).
//
// It answers `pending` with the message's number, since each agent reads it at its next
// step; `unknown` where it may not have reached everyone, safe to send again as the
// retry carries the same request; `not_running` for a meet that is over, `notes_spent`
// for one that takes no more from people; else [nodeFailure]'s answer.
type steerMeet struct {
	deps      SteerMeetDeps
	authorize Authorizer
}

var _ tools.SeatCallable = (*steerMeet)(nil)

func (t *steerMeet) Name() string { return SteerMeetTool }

func (t *steerMeet) Description() string {
	return "Say something to every agent in an open meet: a correction, a fact they lack, or an answer to one of " +
		"them. Each reads it at its next step, and any that had said it was done with the outcome is asked " +
		"again. The meet does not wait for you, and ends once its agents are done. To redirect one agent alone, " +
		"steer its turn instead. Only the lead of a seat in the meet or an admin may."
}

func (t *steerMeet) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"meet_id": map[string]any{
				"type":        "string",
				"description": "Its id on the live view.",
			},
			"message": map[string]any{
				"type":        "string",
				"description": fmt.Sprintf("At most %d characters.", steer.MaxWakeRunes),
			},
		},
		"required": []any{"meet_id", "message"},
	}
}

func (t *steerMeet) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *steerMeet) CallForTurn(ctx context.Context, turn *turnctx.Turn, args map[string]any) (tools.Result, error) {
	if t.deps.Meets == nil || t.deps.Actor == nil {
		return refusedBy(tools.RefusalUnavailable, waitless(), SteerMeetTool+
			" is unavailable: this surface was built without a way to reach the fleet's meets."), nil
	}
	actor, err := t.deps.Actor(ctx, turn)
	if err != nil {
		//nolint:nilerr // A tool failure is a RESULT the caller reads.
		return refused(tools.RefusalForbidden, SteerMeetTool+
			" speaks as the person whose credential calls it, and this call carries none."), nil
	}
	id, err := uuid.Parse(strings.TrimSpace(argString(args, "meet_id")))
	if err != nil {
		//nolint:nilerr // As above: a malformed id is the caller's to correct.
		return failedArg("meet_id", SteerMeetTool+" needs `meet_id`, the meet's id on the live view."), nil
	}
	text, refusal := wordsArg(args, "message", SteerMeetTool, "what the agents in the meet should take into account",
		steer.MaxWakeRunes)
	if refusal != nil {
		return *refusal, nil
	}
	if denied := t.maySteer(ctx, id); denied != nil {
		return *denied, nil
	}
	seq, err := t.deps.Meets.Steer(ctx, id, MeetSteer{By: actor.Handle, ByKind: iam.ActorKind(actor.Kind),
		OperatorID: actor.OperatorID, Text: text, Request: meetRequest(id, actor)})
	switch {
	case err != nil && seq == 0:
		return t.unsent(ctx, id, err), nil
	case err != nil:
		log.WarnContext(ctx, "steer_meet_unconfirmed", "meet", id.String(), "seq", seq, "error", err.Error())
		return jsonResult(map[string]any{"meet_id": id.String(), "seq": seq,
			"outcome": string(statelog.OutcomeUnknown)})
	}
	return jsonResult(map[string]any{"meet_id": id.String(), "seq": seq,
		"outcome": string(statelog.OutcomePending)})
}

// meetRequest is the id of actor's message to meet id: the same for the request sent
// again, by its operation key as a turn's note is ([steerTurn.CallForTurn]), and a new
// one for a transport that names none.
func meetRequest(id uuid.UUID, actor Actor) uuid.UUID {
	seed := actor.OperationSeed()
	if seed == "" {
		return uuid.New()
	}
	return uuid.NewSHA1(id, []byte(SteerMeetTool+"\x00"+seed))
}

// unsent is the answer for a message the meet's record did not take, for err.
func (t *steerMeet) unsent(ctx context.Context, id uuid.UUID, err error) tools.Result {
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return noMeet(id)
	case errors.Is(err, meet.ErrClosed):
		return toPerson(refused(tools.RefusalNotRunning, fmt.Sprintf("Meet %s is over, so nobody in it would "+
			"read this. Nothing was sent: write it on the work the meet was about.", id)), caveat.MeetOver())
	case errors.Is(err, meet.ErrSteersSpent):
		return toPerson(refused(tools.RefusalNotesSpent, fmt.Sprintf("Meet %s has been sent the %d messages a "+
			"meet takes from people. Nothing was sent: write the rest on the work the meet is about.", id,
			meet.MaxSteers)), caveat.MeetTakesNoMore(meet.MaxSteers))
	}
	return nodeFailure(ctx, SteerMeetTool, err, fmt.Sprintf("Could not write the message on the record of meet %s",
		id), "")
}

// noMeet is the answer for a meet nobody has a record of.
func noMeet(id uuid.UUID) tools.Result {
	return refused(tools.RefusalNotFound, fmt.Sprintf("No meet %s is on record: one is kept for a week after it "+
		"ends. Nothing was sent.", id))
}

// maySteer decides whether the caller may speak in meet id: ONE seat in it whose turn
// they may send a note to is enough ([authz.ActionMeetSteer]), its lead's word being what
// that agent weighs as its lead's, and the others as a colleague's. It is asked first on
// the meet as named, unresolved, as a turn's note is ([steerTurn.maySteer]), and only
// then on each seat the meet's record names. Nil admits.
func (t *steerMeet) maySteer(ctx context.Context, id uuid.UUID) *tools.Result {
	if t.authorize == nil {
		return refusalOf(authorityRefusal(SteerMeetTool, ErrNoAuthorizer))
	}
	object := authz.Object{Kind: authz.KindPerson, ID: id.String(), Owner: authz.UnresolvedOwner, Unresolved: true}
	denied := t.authorize(ctx, authz.ActionMeetSteer, object)
	switch {
	case denied == nil:
		return nil
	case !errors.Is(denied, authz.ErrUnresolved):
		return refusalOf(authorityRefusal(SteerMeetTool, denied))
	}
	seats, err := t.deps.Meets.Seats(ctx, id)
	switch {
	case errors.Is(err, meet.ErrNoMeet):
		return refusalOf(noMeet(id))
	case err != nil:
		return refusalOf(nodeFailure(ctx, SteerMeetTool, err, fmt.Sprintf("Could not read the record of meet %s",
			id), "Nothing was sent."))
	}
	for i, seat := range seats {
		object.Owner, object.Unresolved = seat, false
		err := t.authorize(ctx, authz.ActionMeetSteer, object)
		if err == nil {
			return nil
		}
		// A SEAT THIS NODE COULD NOT DECIDE ON outranks one that refuses: asked again,
		// it may admit.
		if i == 0 || errors.Is(err, ErrUndecidable) {
			denied = err
		}
	}
	return refusalOf(authorityRefusal(SteerMeetTool, denied))
}
