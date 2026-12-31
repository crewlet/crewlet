package types

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/textcut"
)

// WithoutEmailWords is an event, as it is stored, for a reader who may not read the emails that its turn held
// ([events.Event.Emails]): how the turn ended, which tools ran, when and at what cost, and no word that it was
// told, read, said or wrote. Nil for what is no JSON object.
//
// IT LISTS WHAT STAYS, never what goes. A field that a newer build writes, and one added to a type of this
// build's, is shown once somebody said here that it holds no words, and until then to nobody without the right.
func WithoutEmailWords(event []byte) []byte {
	var fields map[string]any
	read := json.NewDecoder(bytes.NewReader(event))
	// AS IT WAS WRITTEN: a number too wide for a float would come out as another one.
	read.UseNumber()
	if err := read.Decode(&fields); err != nil || fields == nil {
		return nil
	}
	out, err := json.Marshal(FieldsWithoutEmailWords(fields))
	if err != nil {
		return nil
	}
	return out
}

// FieldsWithoutEmailWords is [WithoutEmailWords] of an event that is decoded already, as a new map: fields is
// what every other reader of the event is shown too.
func FieldsWithoutEmailWords(fields map[string]any) map[string]any {
	out, _ := withoutWords("", fields).(map[string]any)
	if event, ok := fields["type"].(string); ok {
		delete(out, emailWordsOf[event])
	}
	return out
}

// withoutWords is what stays of v, which stands at path, and nil for nothing of it. A NUMBER, A TIME'S LENGTH
// AND A YES OR NO STAY wherever their object does, since each of those objects has names of the engine's own.
func withoutWords(path string, v any) any {
	switch v := v.(type) {
	case map[string]any:
		if path != "" && !emailShownWithin[path] {
			return nil
		}
		out := make(map[string]any, len(v))
		for key, field := range v {
			at := strings.TrimPrefix(path+"."+key, ".")
			if emailOpenObjects[path] && !emailShown[at] {
				continue
			}
			if kept := withoutWords(at, field); kept != nil {
				out[key] = kept
			}
		}
		return out
	case []any:
		if !emailShown[path] && !emailShownWithin[path] {
			return nil
		}
		out := make([]any, 0, len(v))
		for _, each := range v {
			if kept := withoutWords(path, each); kept != nil {
				out = append(out, kept)
			}
		}
		return out
	case string:
		switch {
		case emailShown[path]:
			return v
		case emailShownLine[path]:
			return ReasonLine(v)
		}
		return nil
	}
	return v
}

// ReasonLine is why something failed, without what its turn read and wrote: the first line, which is the engine's
// sentence or the error that a harness or its vendor gave, and of that no more than says what went wrong. Whoever
// writes such a text puts what a run or a tool had said below that line (internal/sandbox's launchFailure).
func ReasonLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return textcut.Ellipsis(strings.TrimSuffix(strings.TrimSpace(line), ":"), maxReasonLine)
}

// maxReasonLine is how much of a failure's first line is shown, in bytes. The engine's own sentences fit, and
// a document that somebody's decoder quoted in one line does not.
const maxReasonLine = 300

// emailShown are the texts that stay, by where they stand in an event: `rounds.model` is each round's model.
var emailShown = pathSet(
	// WHICH EVENT IT IS, and of which turn, run and conversation.
	`id type timestamp source node emails trace_id span_id parent_span_id parent_turn_id delegation_chain
	agent_id agent_handle role turn_id run_turn_id work_key conversation_key partition_key launch_id asked_in
	sandbox_id handed_to wake_id trigger_id trigger_ids note_id task_id meet_id`,
	// WHAT STARTED IT: its kind and its ids, never who wrote it or what it said.
	`trigger.id trigger.type trigger.timestamp trigger.integration trigger.source_event_type
	trigger.origin.kind trigger.origin.id trigger.origin.reason
	trigger.origins.kind trigger.origins.id trigger.origins.reason
	trigger_type disposition notification_source source_event_type origin.kind origin.id origin.reason
	schedule schedule_name scheduled_at scope_type scope_id
	followup.id followup.turn followup.seat followup.cron followup.emails`,
	// THE WORK IT WAS CHARGED TO, which the tracker's own rule shows or not.
	`work_item.backend work_item.id work_item.key work_item.project work_item_basis`,
	// WHO SERVED IT, and what it cost.
	`model execute_model review_model provider_key harness strategy fleet fleet_reason
	provider_chain from_harness from_provider_key to_provider_key
	rounds.started_at rounds.model rounds.stop_reason
	invocations.started_at invocations.model invocations.outcome invocations.provider_key
	invocations.strategy invocations.fleet invocations.fleet_reason
	spend_days.day spend_gap spend_gap_why subagent_gap purpose stage`,
	// WHEN, AND HOW IT WENT.
	`started_at ended_at at resets_at first_at last_at sent_at
	phase decision outcome review_outcome pickup_answer result ended_by boundary kind over via
	error_kind last_error_kind error_file error_function budget_type period window
	steers.note_id steers.boundary step_marks.cause step_marks.problem passes.pass passes.outcome
	browser.state browser.reason browser.cause session_not_continued.loss session_not_continued.instead
	session_not_kept_loss`,
	// WHO STOPPED, STEERED OR ANSWERED IT, never with what words.
	`stopped_by stopped_by_kind steered_by steered_by_kind answered_by answered_by_kind written_by_kind
	operator_id audience audience_handles`,
	// THE NAMES OF ITS TOOLS, and never what one was asked or answered.
	`tools_available elided_calls.name tool tool_name skill_keys skill_name
	tool_executions.name tool_executions.round tool_executions.success tool_executions.call_id
	tool_executions.started_at tool_executions.duration_ms tool_executions.origin tool_executions.server
	tool_executions.source tool_executions.refusal tool_executions.held tool_executions.approved
	tool_executions.arguments_unknown running_calls.id running_calls.name running_calls.started_at
	held_call.id held_call.server held_call.tool`,
	// THE WHOLE TURN, as the record that ends it counts it.
	`turn.wake turn.outcome turn.tools.server turn.tools.tool turn.tools.last_at
	turn.refusals.server turn.refusals.tool turn.refusals.class`,
)

// emailShownLine are the texts of which the engine's own first line stays ([ReasonLine]). A `reason` is a word of
// the engine's nearly everywhere, but where a wake is given up ([TurnTriggerSkipped]) it says all that its turn broke on.
var emailShownLine = pathSet(`error last_error detail reason`)

// emailWordsOf is the field that is a person's words in one type of event, and in the others the engine's by the same
// name: why somebody stopped the run, as they put it.
var emailWordsOf = map[string]string{
	AgentTurnStopped{}.EventType(): "reason",
	ExecutorStopped{}.EventType():  "reason",
}

// emailOpenObjects are the objects whose names a producer picks as it writes them ([ToolExecution]), so none
// of them stays by its kind alone.
var emailOpenObjects = pathSet(`tool_executions`)

// emailShownWithin are the objects something stays of.
var emailShownWithin = withinSet(emailShown)

// pathSet is the paths that groups name, each apart by white space.
func pathSet(groups ...string) map[string]bool {
	out := map[string]bool{}
	for _, group := range groups {
		for path := range strings.FieldsSeq(group) {
			out[path] = true
		}
	}
	return out
}

// withinSet is every object on the way to one of paths.
func withinSet(paths map[string]bool) map[string]bool {
	out := map[string]bool{}
	for path := range paths {
		for at := strings.LastIndexByte(path, '.'); at > 0; at = strings.LastIndexByte(path[:at], '.') {
			out[path[:at]] = true
		}
	}
	return out
}
