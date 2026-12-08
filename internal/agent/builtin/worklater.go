package builtin

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/worklet"
)

// laterSchema is `later` on comment_on_work_item: a person's "not yet" to the
// question `answers` names (ADR-0122, [worklet.Deferral]).
func laterSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"description": "A person's answer \"not yet, check back on ...\" to the question " +
			"`answers` names: it closes the question as put off and sets the item aside " +
			"until `until`, when its asker is handed it again to ask with up-to-date steps. " +
			"Only a person answers this way, never with `choice` or `body`; between an hour " +
			"and 90 days ahead, and at most 3 times in a row on one item.",
		"properties": map[string]any{
			"until": map[string]any{
				"type": "string",
				"description": "When to check back: a date (2031-04-16), an instant, or a " +
					"relative word or offset (tomorrow, eow, +2d).",
			},
			"reason": map[string]any{
				"type": "string",
				"description": "One line on what is not ready yet. Defaults to \"" +
					worklet.DefaultDeferralReason + "\".",
			},
		},
		"required": []any{"until"},
	}
}

// readLater reads `later` into the deferral it asks for and the comment's
// words, or refuses it by name; a nil deferral where the call holds none.
func readLater(args map[string]any, actor Actor, now time.Time,
	loc *time.Location) (*worklet.Deferral, string, string) {

	raw, held := args["later"]
	if !held || raw == nil {
		return nil, "", ""
	}
	later, ok := raw.(map[string]any)
	if !ok {
		return nil, "", CommentOnWorkTool + ": `later` is an object, {until, reason}."
	}
	switch {
	case actor.Kind != worklet.AuthorHuman:
		return nil, "", CommentOnWorkTool + ": only a person answers a question \"not yet\" " +
			"with `later`. Answer it, or wait on a real date with " + UpdateWorkItemTool +
			" and `wait_until`."
	case strings.TrimSpace(argString(args, "choice")) != "",
		strings.TrimSpace(argString(args, "body")) != "",
		strings.TrimSpace(argString(args, "ask")) != "", args["decision"] != nil:
		return nil, "", CommentOnWorkTool + ": `later` is an answer of its own, so it takes " +
			"no `choice`, `body`, `ask` or `decision`: put what is not ready in `later.reason`."
	}
	token := strings.TrimSpace(argString(later, "until"))
	if token == "" {
		return nil, "", CommentOnWorkTool + ": `later` needs `until`, when to check back."
	}
	anchor, err := period.Resolve(token, now, loc)
	if err != nil {
		return nil, "", fmt.Sprintf("%s could not read `later.until`: %s", CommentOnWorkTool,
			worklet.Sentence(err))
	}
	until := anchor.At.UTC()
	if ahead := until.Sub(now); ahead < worklet.MinDeferral || ahead > worklet.MaxDeferral {
		return nil, "", fmt.Sprintf("%s: `later.until` %q is %s, and a check back is between "+
			"an hour and %d days ahead. Nothing was written.", CommentOnWorkTool, clip(token),
			until.Format(time.RFC3339), int(worklet.MaxDeferral.Hours()/24))
	}
	reason := strings.TrimSpace(argString(later, "reason"))
	if reason == "" {
		reason = worklet.DefaultDeferralReason
	}
	if len(reason) > worklet.MaxDeferralReason || strings.ContainsAny(reason, "\r\n") {
		return nil, "", fmt.Sprintf("%s: `later.reason` is one line of at most %d bytes.",
			CommentOnWorkTool, worklet.MaxDeferralReason)
	}
	d := &worklet.Deferral{Until: until, Reason: reason}
	return d, worklet.DeferralWords(until, reason, loc), ""
}
