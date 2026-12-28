package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// RequestAccessTool asks a person for one grant from a closed list (ADR-0118).
const RequestAccessTool = toolname.RequestAccess

// MaxAccessReasonBytes bounds the reason, a decision's rationale.
const MaxAccessReasonBytes = decision.MaxRationale

// declineOption is the option that grants nothing, in both forms of the tool.
const declineOption = seataccess.GrantDecline

// requestAccess asks for access as a decision on a work item: one option per
// grant, named by its catalogue key so the change is built by the engine for
// this seat alone, and one that declines. It posts through comment_on_work_item,
// so the item's gates and the ask's routing are that tool's, unchanged.
type requestAccess struct{ comment *commentOnWorkItem }

var _ tools.SeatCallable = (*requestAccess)(nil)

func (t *requestAccess) Name() string { return RequestAccessTool }

func (t *requestAccess) Description() string {
	return "Ask an administrator for one access your work needs, on the work item that needs it: an " +
		"`access`, or the `permission` an `integration` refused you. They see the exact change and " +
		"decide; you are told on your next turn. Your access is set in Crewlet, so never ask anyone to " +
		"change your credential at the vendor. Ask for a level or a scope in words, with " +
		CommentOnWorkTool + "."
}

// outsideList is what a seat does for access neither form names.
const outsideList = "For access neither form names (a level or a scope), ask an " +
	"administrator in words with " + CommentOnWorkTool + ", naming where they set it: " +
	"Settings, Integrations, then the integration's Agents tab."

func (t *requestAccess) Parameters() map[string]any {
	keys := make([]any, 0, len(advisor.AccessKeys()))
	for _, k := range advisor.AccessKeys() {
		keys = append(keys, string(k))
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"item": map[string]any{"type": "string",
				"description": itemRef},
			"ask": map[string]any{"type": "string",
				"description": "An administrator's handle."},
			"access": map[string]any{"type": "string", "enum": keys,
				"description": "`" + string(advisor.AccessHealth) + "` is to watch the engine's health and wake on its alarms; the " +
					"rest are GitHub permissions."},
			"integration": map[string]any{"type": "string",
				"description": "The integration that refused you, named as Your access says."},
			"permission": map[string]any{"type": "string",
				"description": "The one permission it refused you, named as Your access says."},
			"scope": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "Where it applies, named as Your access says."},
			"hours": map[string]any{"type": "integer", "minimum": seataccess.MinGrantHours,
				"maximum": seataccess.MaxGrantHours,
				"description": fmt.Sprintf("%d to %d, %d by default; %d for a permission granted for one change.",
					seataccess.MinGrantHours, seataccess.MaxGrantHours, seataccess.DefaultGrantHours,
					seataccess.MinGrantHours)},
			"target": map[string]any{"type": "string",
				"description": "What the one change is to, such as a bucket. Required for a " +
					"permission granted for one change."},
			"why": map[string]any{"type": "string",
				"description": fmt.Sprintf("What you tried and what it is for, at most %d bytes.", MaxAccessReasonBytes)},
		},
		"required": []any{"item", "ask", "why"},
	}
}

func (t *requestAccess) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *requestAccess) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	if turn == nil || turn.Seat == nil || turn.Org == nil {
		return notInATurn(RequestAccessTool), nil
	}
	if refusal := nobodyAsked(RequestAccessTool, turn); refusal != nil {
		return *refusal, nil
	}
	integration := strings.TrimSpace(argString(args, "integration"))
	switch access := strings.TrimSpace(argString(args, "access")); {
	case access != "" && integration != "":
		return failed(RequestAccessTool + ": give `access` or `integration` with `permission`, not both."), nil
	case integration != "":
		return t.requestGrant(ctx, turn, args)
	}
	key := advisor.AccessKey(strings.TrimSpace(argString(args, "access")))
	person := strings.TrimSpace(argString(args, "ask"))
	why := strings.TrimSpace(argString(args, "why"))
	switch err := advisor.CanAsk(turn.Seat, key); {
	case errors.Is(err, advisor.ErrAccessUnknown):
		return failed(RequestAccessTool + ": `access` is one of " + accessList() + ". " +
			outsideList), nil
	case errors.Is(err, advisor.ErrAccessHeld):
		return failed(RequestAccessTool + ": you can already " + key.Does() +
			"; read Your access."), nil
	case errors.Is(err, advisor.ErrAccessNotTakable):
		return failed(RequestAccessTool + ": you have no GitHub App to add this to, which " +
			"an administrator turns on for you under " + key.Place() + "; ask for it in " +
			"words with " + CommentOnWorkTool + ", naming that place."), nil
	}
	if refused := askable(turn, person, why); refused != nil {
		return *refused, nil
	}
	name := turn.Seat.Name
	question := decision.FittingQuestion(fmt.Sprintf("Allow %s to %s?", name, key.Does()),
		fmt.Sprintf("Allow this agent to %s?", key.Does()))
	// THE ENGINE'S OWN OPTIONS, the one path a grant's reserved id is admitted on.
	posted := map[string]any{
		"item": argString(args, "item"), "body": why, "ask": person, "asks": true,
		"decision": map[string]any{
			"question": question, "role": string(decision.RoleApprover),
			"recommended": string(key), "rationale": why,
			"options": []any{
				map[string]any{"id": string(key), "label": "Allow it",
					"detail": fmt.Sprintf("The agent can %s. You review the exact change first.", key.Does())},
				map[string]any{"id": declineOption, "label": "Not now",
					"detail": "Nothing changes, and the agent is told."},
			},
		},
	}
	res, _, err := tools.Invoke(decision.WithEngineOptions(ctx), tools.Invocation{
		Name: CommentOnWorkTool, Tool: t.comment, Args: tools.ArgsOf(t.comment, false, posted),
		AsSeat: true, Turn: turn, Where: RequestAccessTool,
	})
	return res, err
}

// accessList is the catalogue's keys, as the alternatives a sentence offers.
func accessList() string {
	parts := make([]words.Said, 0, len(advisor.AccessKeys()))
	for _, k := range advisor.AccessKeys() {
		parts = append(parts, words.Said(fmt.Sprintf("`%s` (%s)", k, k.Does())))
	}
	return words.Or(parts)
}

// grantChosen decides an answer choosing a grant (ADR-0118): a request's option
// is saved by choosing it; an access key's is refused until its asker holds it.
func (d WorkDeps) grantChosen(ctx context.Context, choice string,
	thread worklet.ResolvedThread) *tools.Result {

	if refused := d.grantRequestChosen(ctx, choice, thread); refused != nil {
		return refused
	}
	if _, _, request := seataccess.GrantOption(choice); request || thread.AnswersDecision == nil ||
		!strings.HasPrefix(choice, advisor.AccessPrefix) {
		return nil
	}
	key := advisor.AccessKey(choice)
	if !key.Valid() {
		refused := failed(fmt.Sprintf("%s: %q is a grant Crewlet no longer offers, so the "+
			"answer was not posted and the agent was not told yes. Answer \"Not now\" and let "+
			"the agent ask again, which offers the grants there are now; an administrator "+
			"grants anything else under Settings, Integrations, then the integration's Agents tab.",
			CommentOnWorkTool, choice))
		return &refused
	}
	if d.FleetSeat == nil {
		refused := failed(CommentOnWorkTool + ": this server cannot confirm the grant, so " +
			"the answer was not posted. Answer from the dashboard, which applies it first.")
		return &refused
	}
	seat, err := d.FleetSeat(ctx, thread.AnsweredAuthor)
	if err != nil {
		refused := failed(fmt.Sprintf("%s: the grant could not be confirmed (%v), so the "+
			"answer was not posted. Try again in a moment.", CommentOnWorkTool, err))
		return &refused
	}
	if !errors.Is(advisor.CanAsk(seat, key), advisor.ErrAccessHeld) {
		refused := failed(fmt.Sprintf("%s: %s cannot %s yet. Apply the grant first, then "+
			"answer: the agent is told yes only once it holds the access.",
			CommentOnWorkTool, thread.AnsweredAuthor, key.Does()))
		return &refused
	}
	return nil
}
