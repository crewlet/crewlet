package store

import (
	"maps"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/provenance"
)

// EmailsHeld is what the turn that a row is about held of its agent's emails as the row was written: by its own
// mark, and by the conversation that it was in.
func (r EventRecord) EmailsHeld() executorkeep.EmailHeld {
	return executorkeep.EmailOf(r.Tags["conversation_key"]).With(executorkeep.EmailHeld(r.Tags[EmailsTagKey]))
}

// WithoutEmailWords is the row for a reader who may not read those emails: what happened, on which turn, when and
// at what cost, and no word of what the turn was told, read, said or wrote ([types.WithoutEmailWords]). Whoever
// acted is said as the row's publisher, since the wake of an email is its sender's act.
func (r EventRecord) WithoutEmailWords() EventRecord {
	r.Summary, r.Refs, r.Actor = events.Title(r.Type), nil, r.Source
	r.Tags = maps.Clone(r.Tags)
	maps.DeleteFunc(r.Tags, func(name, _ string) bool { return !wordless[name] })
	if r.Payload != nil {
		r.Payload = types.WithoutEmailWords(r.Payload)
	}
	return r
}

// WithoutEmailWords is the turn for a reader who may not read the emails it held: neither what woke it nor what it
// did, and of why it failed the first line ([types.ReasonLine]).
func (t Turn) WithoutEmailWords() Turn {
	t.Summary, t.Trigger, t.Error = "", "", types.ReasonLine(t.Error)
	return t
}

// emailsExpr is [EventRecord.EmailsHeld] as a statement asks it: whether a row's turn held emails, by its mark or by
// the conversation it was in. col qualifies the column, nil for a statement of one table.
func emailsExpr(col func(string) string) string {
	tags := "tags"
	if col != nil {
		tags = col(tags)
	}
	return "(COALESCE(json_extract(" + tags + ", '$." + EmailsTagKey + "'), '') <> '' OR " +
		"COALESCE(json_extract(" + tags + ", '$.conversation_key'), '') LIKE '" + string(provenance.SourceEmail) + ":%')"
}

// wordless are the tags that stay: each an id, a kind, a flag or a name that the company gave. One that is not here
// goes with the words, so nobody is shown a new tag of such a row before somebody has said that it holds none.
var wordless = map[string]bool{
	"agent_id": true, "agent_role": true, "task_id": true, "meet_id": true, "turn_id": true, "work_key": true,
	"conversation_key": true, "partition_key": true, "conversation_id": true, "work_item": true, "trigger_origin": true,
	"trigger_reason": true, EmailsTagKey: true, "answered_by": true, "requester": true, "target": true,
	"recipient": true, "closed_by": true, "delivery_key": true, "route": true, "notification_source": true,
	"node": true, "ordered_node": true, "actor_kind": true, "operator_id": true, "tool": true, "repo": true,
	"dir": true, "revision_id": true, "action": true, "provider_key": true, "mcp_server": true,
	mcpServersTagKey: true, OutsideUnlinkedTagKey: true, stepMarksTagKey: true, "failed": true,
	WillRetryTagKey: true, "error_kind": true,
}
