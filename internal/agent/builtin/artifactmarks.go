package builtin

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// artifact_mark_inbox is a person's marks over their comment notices: the
// artifacts log's `mark_inbox`, decided on the person's own reader subject
// with the caller's `seen` floor. A seat has no inbox.

// ArtifactMarkInboxTool is the tool's name, its authority row's action.
const ArtifactMarkInboxTool = string(authz.ActionArtifactMarkInbox)

type artifactMarkInbox struct{ deps ArtifactDeps }

var (
	_ tools.SeatCallable   = (*artifactMarkInbox)(nil)
	_ tools.DescribedAmong = (*artifactMarkInbox)(nil)
)

func (t *artifactMarkInbox) Name() string { return ArtifactMarkInboxTool }

// Description is [artifactMarkInbox.DescriptionAmong] for a reader offered
// nothing beside it.
func (t *artifactMarkInbox) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong is the tool for a reader offered the tools named in offered:
// the work and code notices' own marks, each named where the reader holds that
// tool, which a company on another tracker does not for the work's, nor one
// that hosts no code for the code's (ADR-0214).
func (t *artifactMarkInbox) DescriptionAmong(offered []string) string {
	return "Mark your own notices about comments on artifacts, by their `record_id`: `read` them, bring them " +
		"back, snooze them, or read everything up to a position. Only what you name changes." +
		otherMarks(offered, worklet.MarkInboxTool, CodeMarkInboxTool)
}

func (t *artifactMarkInbox) Parameters() map[string]any {
	ids := func() map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	}
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"read":     ids(),
			"unread":   ids(),
			"unsnooze": ids(),
			"snooze": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"record_id": map[string]any{"type": "string"},
						"until": map[string]any{
							"type":        "string",
							"description": fmt.Sprintf("RFC 3339, at most %d days ahead.", int(inbox.MaxSnoozeAhead.Hours()/24)),
						},
					},
					"required": []string{"record_id", "until"},
				},
			},
			"read_through": map[string]any{
				"type":        "string",
				"description": "A notice's `position` on the artifacts log, `<stream>@<generation>:<sequence>`.",
			},
			"seen": map[string]any{
				"type": "string",
				"description": "The newest `position` you were shown, so a node that has not reached it yet " +
					"waits rather than refuses.",
			},
			"primary_reasons": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string", "enum": spelled(artifactsdomain.NotifyReasons)},
				"description": "The reasons in the primary half of your comment notices. An empty list " +
					"restores the default.",
			},
		},
	})
}

func (t *artifactMarkInbox) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *artifactMarkInbox) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	c, refusal := t.deps.caller(ctx, turn, t.Name(), args, true)
	if refusal != nil {
		return *refusal, nil
	}
	// A person's own, by the human seat they hold: the table admits nobody
	// else, and the writer refuses anybody else again.
	if c.actor.Kind != iam.ActorHuman || c.principal.Seat == "" {
		return refusedBy(tools.RefusalForbidden, artifactsdomain.ErrInvalid, fmt.Sprintf("%s marked nothing: "+
			"an artifacts inbox is a person's, marked by the person who holds it.", t.Name())), nil
	}
	gesture, bad := gestureOf(args, artifactsdomain.NotifyReasons, words.And(artifactsdomain.NotifyReasons))
	if bad != "" {
		return failed(bad), nil
	}
	seen, bad := markFloor(args, topics.ArtifactsLogStream, "artifacts log",
		"pass the `position` of a comment notice")
	if bad != "" {
		return failed(bad), nil
	}
	written, err := t.deps.Writer.MarkInbox(ctx, t.deps.call(c, "", false), artifactsdomain.MarkInput{
		Gesture: artifactsdomain.MarkGestureOf(gesture), Seen: seen})
	switch {
	case errors.Is(err, inbox.ErrFull):
		return refusedBy(tools.RefusalInboxFull, err, fmt.Sprintf("%s marked nothing: %s.", t.Name(),
			inbox.Sentence(err))), nil
	case errors.Is(err, artifactsdomain.ErrInvalid):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s marked nothing: %s. Change the "+
			"arguments; the same ones are refused again.", t.Name(), artifactsdomain.Sentence(err))), nil
	case err != nil:
		return publishFailure(ctx, t.Name(), c, err), nil
	case written.Result.Outcome == statelog.OutcomeUnknown:
		return artifactUnknown(t.Name(), c, written.Result, "Read your inbox again: a mark sent twice "+
			"changes nothing."), nil
	}
	answer, _ := jsonResult(map[string]any{"handle": c.principal.Seat, "outcome": string(written.Result.Outcome),
		"unchanged": written.Result.Position.IsZero(), "position": positionOf(written.Result.Position)})
	return answer, nil
}
