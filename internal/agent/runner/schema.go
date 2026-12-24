package runner

import (
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/kept"
)

// The JSON Schemas the two structured-output tools publish, hand-written
// rather than reflected off the payload structs: the descriptions are the
// model's contract for each field and enum value, and generating them from
// struct tags would bury that prose where it cannot be read or reviewed.
//
// ONE COPY OF EACH RULE: a fact about a field (what an outcome means, that
// `deliveries` is checked, what `completed_work` carries) lives here, on the
// field; a rule about the turn lives in the prompt (internal/agent/prompts).
// Copies drift (TestEachSubmissionRuleLivesOnItsField).
//
// The struct tags and these schemas must agree; the tests assert a submission
// shaped by the schema decodes into the struct.

var workSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"outcome": map[string]any{
			"type": "string",
			"enum": []any{"delivered", "no_action", "blocked", "handed_over"},
			"description": "delivered: the work is done, and what it had to deliver through a tool was " +
				"sent. blocked: you cannot go on; say why in `evidence`. no_action: nobody asked you " +
				"for anything and you changed nothing outside the engine, so the turn ends silently. " +
				"Declining, asking a colleague or reacting is `delivered`. handed_over: another run of " +
				"your seat, `handed_to`, takes over what you were asked and owes the answer.",
		},
		"summary": map[string]any{
			"type":        "string",
			"description": "What you did, for the reviewer and for later turns on this conversation.",
		},
		"deliveries": map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string"},
			"description": "Names of the tools you called that delivered something outside the engine: " +
				"the post, the comment, the status change. Checked against the record of your calls.",
		},
		"evidence": map[string]any{
			"type":        "string",
			"description": "Required when blocked: what you tried, and what stopped you.",
		},
		"open_questions": map[string]any{
			"type":        "string",
			"description": "What the reviewer or the next round should know that the summary leaves out.",
		},
		"handed_to": map[string]any{
			"type": "string",
			"description": "Only with handed_over: the turn id of the run that takes over, or its name in " +
				"a meet. It gets what started your run and what you read and left unanswered, as it " +
				"came, and nothing you found or did.",
		},
	},
	"required": []any{"summary"},
}

// reviewDecisionEnum is the submission schema's copy of what a reviewer may
// decide, taken from [phase.ReviewDecisions] rather than spelled again: a
// schema offering a value the decoder refuses bounces a model that did exactly
// what it was told.
func reviewDecisionEnum() []any {
	out := make([]any, 0, len(phase.ReviewDecisions()))
	for _, d := range phase.ReviewDecisions() {
		out = append(out, d.String())
	}
	return out
}

var reviewSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"decision": map[string]any{
			"type": "string",
			"enum": reviewDecisionEnum(),
			"description": "done: the turn is over. self_iterate: another round, told in `notes` what to do " +
				"differently. failed: no further round could complete it.",
		},
		"notes": map[string]any{
			"type": "string",
			"description": "Required on self_iterate: what was wrong and what to do about it, naming the " +
				"tool or the person. At most " + kept.Size(reviewProseBytes) + ".",
		},
		"completed_work": map[string]any{
			"type": "string",
			"description": "On self_iterate: what already landed this turn (posts, comments, status " +
				"changes), so the next round doesn't send it again. At most " + kept.Size(reviewProseBytes) + ".",
		},
		"final_artifact": map[string]any{
			"type": "string",
			"description": "On done: the final text to return; empty keeps the agent's own. At most " +
				kept.Size(finalArtifactBytes) + ".",
		},
		// ITS PARTS AND THEIR TYPES, NO MORE: a harness that holds a call to its
		// schema answers the model itself on a mismatch, so a cause or a part
		// demanded here would cost the review a request (ADR-2982).
		marksArg: map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"step": map[string]any{"type": "integer", "description": "The step's number in that list."},
					"cause": map[string]any{
						"type": "string",
						"description": "One word. agent: its own mistake. setup: a tool, access, limit or " +
							"instruction that is missing or wrong, which its people can change. crewlet: the " +
							"engine looks broken.",
					},
					"why": map[string]any{
						"type":        "string",
						"description": "In one sentence, what went wrong and what would prevent it.",
					},
				},
			},
			"description": "The steps under `## Steps that failed or repeated` that should not have gone " +
				"wrong, for the people who run this agent; most need none. It changes nothing about your " +
				"decision.",
		},
	},
	"required": []any{"decision"},
}

// The two submission tools' descriptions: what the call is and when to make
// it, and nothing a field's own description or the phase's system prompt
// (each phase's header) already says. The review copy never asks whether the
// answer was delivered, which is settled before the reviewer runs
// (TestTheReviewContractNeverAsksWhetherTheAnswerWasDelivered).
const (
	submitWorkDescription = "Report what you did and end the turn, once the work is finished, you are " +
		"blocked, or another run of your seat takes it over."
	submitReviewDescription = "Submit your decision and end the review."
)
