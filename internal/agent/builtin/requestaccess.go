package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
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
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"item": map[string]any{"type": "string",
				"description": itemRef},
			"ask": map[string]any{"type": "string",
				"description": "An administrator's handle."},
			"access": map[string]any{"type": "string", "enum": []any{string(advisor.AccessHealth)},
				"description": "`" + string(advisor.AccessHealth) + "` is to watch the engine's health and wake on its alarms."},
			"integration": map[string]any{"type": "string",
				"description": "The integration that refused you, named as Your access says."},
			"permission": map[string]any{"type": "string",
				"description": "The one permission it refused you, named as Your access says."},
			"level": map[string]any{"type": "string",
				"enum":        []any{string(config.PermissionRead), string(config.PermissionWrite)},
				"description": "Required where Your access says a permission has a level; it is held until somebody takes it away."},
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
	company := t.company()
	key := advisor.AccessKey(strings.TrimSpace(argString(args, "access")))
	if key != advisor.AccessHealth {
		return failed(fmt.Sprintf("%s: `access` is `%s` (%s). A permission at an integration is asked for with "+
			"`integration` and `permission`. %s", RequestAccessTool, advisor.AccessHealth,
			advisor.AccessHealth.Does(company), outsideList)), nil
	}
	return t.ask(ctx, turn, args, key)
}

// company is the running company document, nil where this server has none to read.
func (t *requestAccess) company() *config.Company {
	if desk := t.comment.deps.Grants; desk != nil {
		return desk.Company()
	}
	return nil
}

// requestPermission is request_access for a permission of spec's, which the seat holds
// at a level until somebody takes it away.
func (t *requestAccess) requestPermission(ctx context.Context, turn *turnctx.Turn, args map[string]any,
	spec seataccess.LaneSpec) (tools.Result, error) {

	asked := strings.TrimSpace(argString(args, "permission"))
	level := config.PermissionLevel(strings.TrimSpace(argString(args, "level")))
	name := seataccess.LaneNameIn(t.company(), spec.Lane)
	// BY ITS KEY OR ITS NAME: Your access shows a seat the name.
	i := slices.IndexFunc(spec.Permissions, func(p seataccess.PermissionSpec) bool {
		return p.Key == asked || strings.EqualFold(p.Name, asked)
	})
	_, hours := args["hours"]
	switch {
	case i < 0:
		all := make([]words.Said, 0, len(spec.Permissions))
		for _, p := range spec.Permissions {
			all = append(all, words.Said("`"+p.Key+"` ("+p.Name+")"))
		}
		return failed(fmt.Sprintf("%s: %s offers an agent no permission %q: `permission` is %s.", RequestAccessTool,
			name, asked, words.Or(all))), nil
	case !level.Valid():
		return failed(fmt.Sprintf("%s: `level` is %s for a permission on %s.", RequestAccessTool,
			permissionLevels(spec.Permissions[i]), name)), nil
	case !spec.Permissions[i].Offers(level):
		return failed(fmt.Sprintf("%s: %s gives %s as `%s` or not at all.", RequestAccessTool, name,
			spec.Permissions[i].Name, config.PermissionWrite)), nil
	case hours || len(argStrings(args, "scope")) > 0 || strings.TrimSpace(argString(args, "target")) != "":
		return failed(fmt.Sprintf("%s: a permission on %s is held wherever you reach there, until somebody takes "+
			"it away: leave out `scope`, `hours` and `target`.", RequestAccessTool, name)), nil
	}
	return t.ask(ctx, turn, args, advisor.PermissionKey(spec.Lane, spec.Permissions[i].Key, level))
}

// permissionLevels is what `level` may be for p.
func permissionLevels(p seataccess.PermissionSpec) string {
	if p.WriteOnly {
		return "`" + string(config.PermissionWrite) + "`"
	}
	return "`" + string(config.PermissionRead) + "` or `" + string(config.PermissionWrite) + "`"
}

// ask posts the grant of key as a decision of the person asked's.
func (t *requestAccess) ask(ctx context.Context, turn *turnctx.Turn, args map[string]any,
	key advisor.AccessKey) (tools.Result, error) {

	company := t.company()
	person := strings.TrimSpace(argString(args, "ask"))
	why := strings.TrimSpace(argString(args, "why"))
	does := key.Does(company)
	switch err := advisor.CanAsk(company, turn.Seat.Handle(), key); {
	case errors.Is(err, advisor.ErrAccessHeld):
		return failed(RequestAccessTool + ": you can already " + does + "; read Your access."), nil
	case errors.Is(err, advisor.ErrAccessNotTakable):
		return failed(RequestAccessTool + ": you have no access there to add this to, which " +
			"an administrator turns on for you under " + key.Place(company) + "; ask for it in " +
			"words with " + CommentOnWorkTool + ", naming that place."), nil
	case err != nil:
		return failed(fmt.Sprintf("%s: this server cannot tell what you hold (%v). %s", RequestAccessTool, err,
			outsideList)), nil
	}
	if refused := askable(turn, person, why); refused != nil {
		return *refused, nil
	}
	name := turn.Seat.Name
	question := decision.FittingQuestion(fmt.Sprintf("Allow %s to %s?", name, does),
		fmt.Sprintf("Allow this agent to %s?", does))
	// THE ENGINE'S OWN OPTIONS, the one path a grant's reserved id is admitted on.
	posted := map[string]any{
		"item": argString(args, "item"), "body": why, "ask": person, "asks": true,
		"decision": map[string]any{
			"question": question, "role": string(decision.RoleApprover),
			"recommended": string(key), "rationale": why,
			"options": []any{
				map[string]any{"id": string(key), "label": "Allow it",
					"detail": fmt.Sprintf("The agent can %s. You review the exact change first.", does)},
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
	if d.Grants == nil {
		refused := failed(CommentOnWorkTool + ": this server cannot confirm the grant, so " +
			"the answer was not posted. Answer from the dashboard, which applies it first.")
		return &refused
	}
	company, err := d.Grants.FleetCompany(ctx)
	if err != nil {
		refused := failed(fmt.Sprintf("%s: the grant could not be confirmed (%v), so the "+
			"answer was not posted. Try again in a moment.", CommentOnWorkTool, err))
		return &refused
	}
	key := advisor.AccessKey(choice)
	if !key.Known(company) {
		refused := failed(fmt.Sprintf("%s: %q is a grant Crewlet no longer offers, so the "+
			"answer was not posted and the agent was not told yes. Answer \"Not now\" and let "+
			"the agent ask again, which offers the grants there are now; an administrator "+
			"grants anything else under Settings, Integrations, then the integration's Agents tab.",
			CommentOnWorkTool, choice))
		return &refused
	}
	if !errors.Is(advisor.CanAsk(company, thread.AnsweredAuthor, key), advisor.ErrAccessHeld) {
		refused := failed(fmt.Sprintf("%s: %s cannot %s yet. Apply the grant first, then "+
			"answer: the agent is told yes only once it holds the access.",
			CommentOnWorkTool, thread.AnsweredAuthor, key.Does(company)))
		return &refused
	}
	return nil
}
