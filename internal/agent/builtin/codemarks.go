package builtin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/inbox"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// code_mark_inbox: a person's marks over their code notices, the code log's
// half of Worklet's mark_inbox. Each domain keeps the marks over its own notices
// on its own log (internal/inbox): a position is a coordinate on ONE stream, so a
// gesture across two logs cannot be one decide, and a screen's "mark all read"
// sends both. One gesture, read by the shared parser ([gestureOf]), decided by
// Gitlet on the person's own record (gitlet.Marks).
//
// The caller's floor travels with the gesture (`seen`): the deciding data node
// may be behind the one the inbox was read from, and would refuse a notice the
// person was just shown. The decide waits for that position, and a node that
// cannot reach it hands the mark on (gitlet.MarkWrite's Seen).

// The operator catalogue's alone, and a person's: a seat has no inbox (it is
// woken, never shown a list), and both the authority table
// (authz.ActionCodeMarkInbox: own record, human-only) and Gitlet's writer
// refuse a mark of anybody else's record.

// CodeMarkInboxTool is the tool's name — its authority row's action.
const CodeMarkInboxTool = string(authz.ActionCodeMarkInbox)

// codeMarkVerb is the verb a mark's operation is named by.
const codeMarkVerb = "code-mark"

type codeMarkInbox struct{ deps CodeDeps }

var (
	_ tools.SeatCallable   = (*codeMarkInbox)(nil)
	_ tools.DescribedAmong = (*codeMarkInbox)(nil)
)

func (t *codeMarkInbox) Name() string { return CodeMarkInboxTool }

// Description is [codeMarkInbox.DescriptionAmong] for a reader offered nothing
// beside it.
func (t *codeMarkInbox) Description() string { return t.DescriptionAmong(nil) }

// DescriptionAmong is the tool for a reader offered the tools named in offered:
// the work notices' own marks named where the reader holds that tool, which a
// company on another tracker does not (ADR-0214).
func (t *codeMarkInbox) DescriptionAmong(offered []string) string {
	return "Move your own CODE inbox by one gesture — the notices about changes the `inbox` question lists " +
		"from Gitlet. Name notices by their `record_id`: `read` marks them done, `unread` brings them " +
		"back, `snooze` puts them off until a time, `unsnooze` brings a snoozed one back now. `read_through` " +
		"reads everything up to a position on the code log — the newest code notice you have seen, as " +
		"`<stream>@<generation>:<sequence>` — and never moves your position backwards. Only what you name " +
		"changes. Pass `seen`, the newest code-log position you read (a notice's own `position`), so the " +
		"mark waits for the notices you were shown rather than being refused by a node not yet at them." +
		otherMarks(offered, worklet.MarkInboxTool)
}

func (t *codeMarkInbox) Parameters() map[string]any {
	ids := func(description string) map[string]any {
		return map[string]any{
			"type": "array", "items": map[string]any{"type": "string"},
			"description": description,
		}
	}
	return t.deps.ops.param(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"read":     ids("Record ids of code notices to mark read — done."),
			"unread":   ids("Record ids of code notices to mark unread again."),
			"unsnooze": ids("Record ids of code notices whose snooze to lift now."),
			"snooze": map[string]any{
				"type":        "array",
				"description": "Code notices to put off, each until an instant.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"record_id": map[string]any{"type": "string"},
						"until": map[string]any{
							"type": "string",
							"description": fmt.Sprintf("RFC3339; when it comes back. In the future, and at "+
								"most %d days away.", int(inbox.MaxSnoozeAhead.Hours()/24)),
						},
					},
					"required": []string{"record_id", "until"},
				},
			},
			"read_through": map[string]any{
				"type": "string",
				"description": "Read every code notice at or before this position on the code log, " +
					"`<stream>@<generation>:<sequence>` — a code notice's `log_stream`, `log_generation` and " +
					"`log_seq`. A position at or behind the one you have read to changes nothing.",
			},
			"seen": map[string]any{
				"type": "string",
				"description": "How far you have read the code log, `<stream>@<generation>:<sequence>` — the " +
					"`position` of the newest code notice you were shown, or the code source's `newest`. The mark " +
					"is decided once its node has applied it, so a notice you were shown is never refused as " +
					"unknown because the node asked had not reached it yet. Omit it to wait for nothing.",
			},
			"primary_reasons": map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string"},
				"description": "Which code reasons land in the PRIMARY half of your code notices, the rest " +
					"being context. One of: " + words.Or(gitlet.Reasons()) + ". An empty list takes the " +
					"shipped default (" + words.And(gitlet.DefaultPrimaryReasons) + ") rather than making " +
					"nothing primary; omit it to leave your choice as it is.",
			},
		},
	})
}

func (t *codeMarkInbox) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *codeMarkInbox) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	c, refusal := t.deps.writeCaller(ctx, turn, t.Name())
	if refusal != nil {
		return *refusal, nil
	}
	// A PERSON'S OWN, by the human seat they hold — the table admits nobody
	// else, and a seat that reached this call anyway marks nothing.
	if c.asker.Kind != gitlet.PrincipalOperator || c.asker.Seat == "" {
		return refusedBy(tools.RefusalForbidden, gitlet.ErrNotPermitted, fmt.Sprintf("%s marked nothing: a code "+
			"inbox is a person's, marked by the person who holds it.", t.Name())), nil
	}
	actor, bad := t.deps.bindOperation(c.actor, t.Name(), args)
	if bad != "" {
		return failed(bad), nil
	}
	gesture, bad := gestureOf(args, gitlet.Reasons(), words.And(gitlet.Reasons()))
	if bad != "" {
		return failed(bad), nil
	}
	seen, bad := markFloor(args, topics.CodeLogStream, "code log", "pass the `position` of a code notice")
	if bad != "" {
		return failed(bad), nil
	}
	handle := c.asker.Seat
	opID := opIDFor(actor, t.Name(), codeMarkVerb, handle, args)
	res, err := t.deps.Writer.Mark(ctx, gitlet.MarkWrite{OpID: opID, Asker: c.asker, Handle: handle,
		Gesture: gitlet.MarkGestureOf(gesture), Seen: seen})
	if err != nil {
		var unserved *estate.ErrUnserved
		if errors.Is(err, estate.ErrOutcomeUnknown) || errors.As(err, &unserved) && unserved.Silent() {
			return unknownWrite(actor, t.Name(), fmt.Sprintf("%s's code inbox was marked", handle), opID, false,
				unknownNext(false, sameCall(actor, t.Name()), "Read your inbox again",
					"it marks the same notices again, which changes nothing")), nil
		}
		return codeWriteFailure(ctx, t.Name(), actor, "Gitlet", err), nil
	}
	if res.Refusal != "" {
		return markRefused(t.Name(), res), nil
	}
	if res.Outcome == statelog.OutcomeUnknown {
		return unknownWrite(actor, t.Name(), fmt.Sprintf("%s's code inbox was marked", handle), opID, false,
			unknownNext(false, sameCall(actor, t.Name()), "Read your inbox again",
				"it marks the same notices again, which changes nothing")), nil
	}
	answer, _ := jsonResult(withOperation(map[string]any{
		"handle": handle, "outcome": string(res.Outcome), "unchanged": res.Unchanged,
		"position": positionOf(res.Position),
	}, actor))
	return answer, nil
}

// markFloor is a mark's `seen` as a position on stream, the deciding domain's
// log (logName in a refusal ending with hint): the zero position when the call
// names none, or why it is not one. The one parser for every mark's floor (the
// inbox tools, code_mark_viewed). A position on another log is refused, not
// waited for: it says nothing of how far this log was read, and each writer
// refuses it anyway (gitlet.MarkWrite.Validate, worklet.Writer.MarkInbox).
func markFloor(args map[string]any, stream, logName, hint string) (statelog.Position, string) {
	raw := strings.TrimSpace(argString(args, "seen"))
	if raw == "" {
		return statelog.Position{}, ""
	}
	at, err := statelog.ParsePosition(raw)
	if err != nil {
		return statelog.Position{}, "seen: " + err.Error()
	}
	if at.Stream != stream {
		return statelog.Position{}, fmt.Sprintf("seen: %s is a position on another log than the %s (%s): %s",
			raw, logName, stream, hint)
	}
	return at, ""
}

// markRefused is a mark Gitlet refused, in its class: a mark of
// somebody else's record FORBIDDEN, a list past its ceiling INBOX_FULL, a
// gesture the rules refuse INVALID, and a record that kept moving or a log
// that refused it UNAVAILABLE — nothing was written, and the same call is the
// same write.
func markRefused(tool string, res gitlet.MarkResult) tools.Result {
	cause := writeRefusalError(string(res.Refusal), res.Detail)
	said := fmt.Sprintf("%s marked nothing: %s (%s).", tool, res.Detail, res.Refusal)
	switch res.Refusal {
	case gitlet.MarkNotPermitted:
		return refusedBy(tools.RefusalForbidden, cause, said+" That is a decision about who is asking, so the "+
			"same call is refused again.")
	case gitlet.MarkFull:
		return refusedBy(tools.RefusalInboxFull, cause, said)
	case gitlet.MarkInvalid:
		return refusedBy(tools.RefusalInvalid, cause, said+" Change the arguments — the same ones are refused "+
			"again.")
	case gitlet.MarkEnded:
		return refusedBy(tools.RefusalConflict, cause, said+" That change takes no viewed marks now.")
	case gitlet.MarkBusy, gitlet.MarkUnavailable:
		return refusedBy(tools.RefusalUnavailable, cause, said+" Nothing was written; make the same call again "+
			"— it is the same write.")
	}
	return refusedBy(tools.RefusalInternalError, cause, said+" "+faultSaid+".")
}
