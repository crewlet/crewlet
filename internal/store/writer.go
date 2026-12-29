package store

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/runstep"
	"github.com/crewlet/crewlet/internal/tokens"
)

// Category reports the dashboard category an event type is filed under, and
// whether the type is stored at all.
//
// THE TAXONOMY IS [events]'s, and delegating to it is the point: two maps (here
// and in internal/observe, which imports this package) could disagree unseen,
// so a type would be written and never shown, or shown and never written. The
// one map lives in the package that owns the type registry.
//
// An absent type is NOT WRITTEN: deliberate for three types, a hazard for every
// other (its rows reach the live stream, vanish on reload and 404 when
// clicked). See events.Exclusions for which three, and why.
func Category(eventType string) (string, bool) { return events.Category(eventType) }

// tagKeys are the flat JSON fields promoted out of an event into its tags.
//
// THE ONE LIST, for the reason [Category] delegates to internal/events: a
// second copy in internal/observe (which imports this package, so calls
// [ExtractTags]) let a dimension be written by nobody or read by nobody,
// unseen by any test.
//
// Read from the event's own JSON, not typed fields, so an event type this build
// has never heard of is indexed exactly as a known one. The key is the JSON
// field, the value the tag name; they differ only for `role`, `agent_role` in
// the tags because every filter and index uses that name.
var tagKeys = map[string]string{
	"agent_id": "agent_id",
	"role":     "agent_role",
	"task_id":  "task_id",
	"sender":   "sender",
	// WHICH MEET between agent seats the row records (internal/meet): every
	// row of one meet carries it, and node/0088 makes it a column.
	"meet_id": "meet_id",
	// The identity of one unit of agent work. Almost every event a turn
	// publishes carries it — each phase record, the turn's own completion,
	// a provider fallback, a guard breach, a sandbox suspend and its
	// resume — and until it was promoted none of them could be found BY
	// it, so "everything that happened in this turn" was a question with
	// no answer. A trace is NOT a substitute: one trace can span several
	// turns, and a turn resumed after a restart can span several traces.
	// [EventLog.Append] reads it back out of here for the turn_id column,
	// and it was MISSING here while internal/observe's copy of this map
	// carried it — so this mapping and the one the engine actually wrote
	// through disagreed about a dimension Append reads back out of the
	// tags. One map is what makes that disagreement unrepresentable.
	"turn_id": "turn_id",
	// WHO ANSWERED an executor's question: the one dimension a person's
	// answered decisions select the answers' records by (ADR-0068), before
	// reading the few that are theirs whole. A listing never selects the
	// payload, so without it every answer in the window was read whole to
	// find one person's.
	"answered_by": "answered_by",
	// The unit of work behind that run: turn_id names one EXECUTION, which
	// is what a phase row, a live call and the turns list are keyed on, and
	// a trigger that fails without acting is redelivered — so one unit of
	// work legitimately produces several. This is what still groups them,
	// and the only identity a re-run reproduces. See ADR-0017.
	"work_key": "work_key",
	// WHICH CONVERSATION (a chat thread, a work item, a page) the event
	// belongs to.
	//
	// ONE MEANING ACROSS EVERY EVENT TYPE: every payload spelling a field
	// `conversation_key` holds the conversation IDENTITY, never the inbox
	// PARTITION (that is `partition_key` below). The two differ exactly where
	// it matters, since a direct message's identity is the bare channel and
	// its partition can be a thread inside it, and a tag whose meaning
	// depends on the row is worse than an absent one: the query still answers.
	"conversation_key": "conversation_key",
	// WHICH INBOX PARTITION a coalescing record merged.
	//
	// ITS OWN TAG rather than nothing, because the partition is the
	// subject of the only event that carries it — "N deliveries became one
	// turn" is a fact about a batch — and an operator watching how hard
	// batching is kicking in asks it per line: which thread, which DM,
	// which issue is arriving faster than its seat can answer. A listing
	// deliberately never selects the payload column, so without a tag that
	// question is unaskable of history and the panel is left with a count
	// per third-party app. Its own tag rather than the conversation's for
	// the reason stated there: on a direct message the two differ, and one
	// tag meaning either is a dimension that answers neither question.
	"partition_key": "partition_key",
	// A record's parties by handle ([seatTagKeys]).
	"requester": "requester",
	"target":    "target",
	"recipient": "recipient",
	"closed_by": "closed_by",
	// An INBOUND DELIVERY's two identities beside its recipient: the
	// provider's own id for it (what an operator has in front of them in
	// the provider's console, its delivery header), and the ROUTE that
	// authenticated it, which is not always the integration it belongs to:
	// a Forge-relayed Jira event is source `jira`, route `forge`. Tags because a deliveries listing never
	// selects the payload, and the integration counts read the route to
	// say what arrived through the relay.
	"delivery_key": "delivery_key",
	"route":        "route",
	// Which THIRD-PARTY APP a notification event concerns. A tag rather than a
	// payload read for the same reason as `failed` below: a listing
	// deliberately never selects the payload column, so the Integrations
	// room aggregating "how many of this third-party app's deliveries were
	// dropped by the routing gate" has no other way to read it. A row whose
	// event names no app carries none.
	"notification_source": "notification_source",
	// WHICH NODE PUBLISHED THE EVENT — the envelope's own `node`, which the
	// queue stamps on the way out. Not always the node whose store holds the
	// row: a data node also keeps the events of a node without `data` in
	// custody, and their rows name the node that published them. The
	// envelope owns the key (a payload field under
	// it is dropped), so it means one thing on every type. A tag because a
	// listing never selects the payload, and a row read back from history
	// had no other way to say where it came from: a runtime backup's row is
	// the ONLY record of which host's disk holds the copy, and the backup
	// record deliberately leaves the node to the envelope.
	"node": "node",
	// WHAT ITS TURN HELD OF ITS AGENT'S EMAILS (events.Event.Emails), so that a
	// listing, which has no payload, can say whose right the row's words ask.
	EmailsTagKey: EmailsTagKey,
	// The RUNTIME AUDIT's dimensions (types.OperatorActed and
	// types.BackupRequested): the operator tool a call ran, the repository a
	// git push named, the directory a backup was written to, and beside the
	// `actor` column WHAT SORT of author it is and the CREDENTIAL it acted
	// through (the halves of iam.ActorFor that are not the name). Tags because
	// the Audit log and backup history read a listing, which never selects the
	// payload. A refused push writes no row in the code domain, so its record
	// is the only place the repository is named. `operator_id` means the same
	// wherever a payload carries it, so "what did this credential do" is one
	// filter; a person bound to a seat is recorded AS the seat.
	"actor_kind":  "actor_kind",
	"operator_id": "operator_id",
	"tool":        "tool",
	"repo":        "repo",
	"dir":         "dir",
	// WHICH REVISION of the company a record is about, so a listing of what
	// changed can open the revision that did.
	"revision_id": "revision_id",
	// And a model gesture's (types.ModelActed): which gesture, and on which
	// providers.llm entry. `provider_key` means that entry wherever a
	// payload carries it (a phase's record, a fallback, an executor's
	// launch), so "what ran on, and what was done to, this model" is one
	// filter.
	"action":       "action",
	"provider_key": "provider_key",
	// And an MCP server gesture's (types.MCPServerActed): the configured
	// server it was made on, under a key of its own because `server` means
	// other things on other types.
	"mcp_server": "mcp_server",
	// And an order to a node (types.NodeOrdered): the node that was told, under a key
	// of its own because `node` is the one that took the request.
	"ordered_node": "ordered_node",
	// The Dashboard Assistant's CONVERSATION a runtime audit row belongs to
	// (types.AssistantTurnCompleted, and an approved write the act route
	// records under the assistant transport), so the Audit log lists every
	// turn and write of one conversation from a listing.
	"conversation_id": "conversation_id",
	// HOW THE REPORTED WORK FAILED, in its type's closed words (an executor
	// launch's `max_turns`, a turn's `budget_exhausted`), for a listing of
	// failures to tell them apart without reading each payload.
	"error_kind": "error_kind",
}

// The three events that carry an LLM call's cost: a phase's record, one launch
// of an executor's run, and an auxiliary record's coalesced calls.
//
// Gated on the type rather than on "does the payload happen to have these
// fields", because several other events carry a `model` or a `turn_id` and a
// rollup that counted them would be counting calls that never happened.
// THREE, and taken from their payload types for the reason [phaseCompleted] is.
var (
	phaseSpendType     = types.AgentPhaseCompleted{}.EventType()
	launchSpendType    = types.ExecutorCollected{}.EventType()
	auxiliarySpendType = types.AuxiliarySpend{}.EventType()
)

// repoReadType is the one event the repository-read columns are filled from
// (node/0061), taken from its payload type for the reason [phaseCompleted] is.
var repoReadType = types.CodeFetched{}.EventType()

// spendTypes are all three, as a statement's arguments take them — every read
// that folds spend reads the same three, one `event_type = ?` statement or
// branch per type (see [phaseTokenSQL] for why never an `IN (…)`).
func spendTypes() []any {
	return []any{phaseSpendType, launchSpendType, auxiliarySpendType}
}

// isSpendType reports whether an event type is one of [spendTypes].
func isSpendType(eventType string) bool {
	return eventType == phaseSpendType || eventType == launchSpendType ||
		eventType == auxiliarySpendType
}

// phaseAuxiliary is the phase an auxiliary record is filed under. Its event
// carries no phase of its own because it is none, and every reader — the
// rollup's bands, the worker breakdown, the usage cells — already keys the
// auxiliary spend on this value.
const phaseAuxiliary = string(types.PhaseAuxiliary)

// phaseExecute is the phase a launch's record is filed under: its event
// carries no phase either, and what it spent is the executor's, which every
// reader — the rollup's Execute band, the usage cells, the turn's own sums —
// already keys on this value.
const phaseExecute = string(types.PhaseExecute)

// SpendFor pulls a spend record's cost out of a phase completion, a collected
// launch or an auxiliary record.
//
// Read from the serialized form, as [ExtractTags] is, so an unknown event type
// from a newer node is recorded like a known one. Nil for every other event,
// leaving the promoted columns at their defaults (schema/0015).
//
// SHALLOW: map[string]any would deep-decode the engine's largest payload (a
// phase completion carries the whole prompt and tool log) on every LLM call's
// publishing goroutine; map[string]json.RawMessage leaves the rest as bytes. A
// struct decode fails the whole call on one wrong-typed field, where the
// per-field accessors zero only the offender.
func SpendFor(eventType string, payload []byte) *Spend {
	if !isSpendType(eventType) {
		return nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(payload, &body); err != nil {
		// The call happened, and dropping it because its payload would
		// not decode understates the spend this exists to report.
		return &Spend{Calls: 1}
	}
	spend := &Spend{
		Phase:        jsonString(body["phase"]),
		Model:        jsonString(body["model"]),
		TurnID:       jsonString(body["turn_id"]),
		WorkKey:      jsonString(body["work_key"]),
		Iteration:    jsonInt(body["iteration"]),
		InputTokens:  jsonInt(body["input_tokens"]),
		OutputTokens: jsonInt(body["output_tokens"]),
		TotalTokens:  jsonInt(body["total_tokens"]),

		CacheReadTokens:  jsonInt(body["cache_read_tokens"]),
		CacheWriteTokens: jsonInt(body["cache_write_tokens"]),
		ProviderKey:      jsonString(body["provider_key"]),
		Calls:            phaseCalls(body),
	}
	switch eventType {
	case launchSpendType:
		// THE EXECUTOR'S SPEND, filed where every reader already looks for
		// it: phase `execute`, under the round that launched it — the
		// record's own `iteration`. Its calls are its harness's own turns, by
		// the rule the live projection counts it by.
		spend.Phase, spend.Worker = phaseExecute, ""
		spend.Calls = tokens.LaunchCalls(jsonInt(body["harness_turns"]))
		// WHAT OF IT WENT UNREAD, kept as written: a kind a newer build writes
		// still marks the figure short ([types.SpendGap.Gapped]).
		spend.Gap = types.SpendGap(jsonString(body["spend_gap"]))
		spend.GapExpected = string(body["spend_gap_expected"]) == "true"
	case auxiliarySpendType:
		// AUXILIARY SPEND, filed where every reader already
		// looks for it: phase `auxiliary`, its purpose as the worker. The
		// record names no phase or iteration of its own, and its
		// calls are the ones it coalesced: none on an earlier day's share of
		// a call that ended on a later one (internal/auxspend).
		spend.Phase, spend.Iteration = phaseAuxiliary, 0
		spend.Worker = jsonString(body["purpose"])
		spend.Stage = jsonString(body["stage"])
		spend.Calls = jsonInt(body["calls"])
	}
	spend.Days = spendDays(body["spend_days"], spend.Calls)
	if spend.Model == "" {
		// An entry that names no model is identified by the provider
		// slot it ran on, so the rollup always has a model to group by.
		spend.Model = jsonString(body["provider_key"])
	}
	return spend
}

// spendDays is a spend record's `spend_days` as its rows: the days named, the
// oldest first, one entry a day, and none with nothing to count.
//
// ITS CALLS SUM TO THE RECORD'S, so a day counts no call twice and none is
// lost: each day takes the charges it names, as many as are left, and the
// newest takes the rest. A count of the record's own decides how many calls
// it is ([tokens.PhaseCalls]); the days only say where they fell.
func spendDays(raw json.RawMessage, calls int) []SpendDay {
	var named []SpendDay
	if len(raw) == 0 || json.Unmarshal(raw, &named) != nil {
		return nil
	}
	named = slices.DeleteFunc(named, func(d SpendDay) bool { return d.Day == "" })
	slices.SortStableFunc(named, func(a, b SpendDay) int { return strings.Compare(a.Day, b.Day) })
	var days []SpendDay
	for _, d := range named {
		if n := len(days); n > 0 && days[n-1].Day == d.Day {
			last := &days[n-1]
			last.InputTokens += d.InputTokens
			last.OutputTokens += d.OutputTokens
			last.CacheReadTokens += d.CacheReadTokens
			last.CacheWriteTokens += d.CacheWriteTokens
			last.TotalTokens += d.TotalTokens
			last.Calls += d.Calls
			continue
		}
		days = append(days, d)
	}
	left := max(calls, 0)
	for i := range days {
		if i == len(days)-1 {
			days[i].Calls = left
			break
		}
		days[i].Calls = min(max(days[i].Calls, 0), left)
		left -= days[i].Calls
	}
	return slices.DeleteFunc(days, func(d SpendDay) bool {
		return d == SpendDay{Day: d.Day}
	})
}

// phaseCalls is a phase record's provider calls, by [tokens.PhaseCalls] — the
// rule the live projection counts by too.
//
// The list is counted, never decoded: a phase can run a hundred rounds and this
// runs on the publishing goroutine of every LLM call.
func phaseCalls(body map[string]json.RawMessage) int {
	var rounds []json.RawMessage
	if raw, ok := body["rounds"]; ok {
		_ = json.Unmarshal(raw, &rounds)
	}
	return tokens.PhaseCalls(tokens.PhaseCounts{
		Phase:      jsonString(body["phase"]),
		Rounds:     len(rounds),
		RoundsUsed: jsonInt(body["rounds_used"]),
	})
}

// ExtractTags pulls the filterable dimensions out of an event's serialized
// form.
//
// "Which agent does this event concern" is a RULE, not a field, with one copy
// beside the columns it feeds. Exported for internal/observe, the publish
// listener that writes the rows; see [tagKeys].
//
// It takes the SERIALIZED event rather than a decoded map so the publishing
// goroutine pays a shallow decode (see [SpendFor]).
func ExtractTags(payload []byte) map[string]string {
	var flat map[string]json.RawMessage
	if err := json.Unmarshal(payload, &flat); err != nil {
		return map[string]string{}
	}
	tags := map[string]string{}
	for field, tag := range tagKeys {
		if s := jsonString(flat[field]); s != "" {
			tags[tag] = s
		}
	}
	// Whether the work this event reports failed. A tag because a listing
	// never selects the payload, so a feed hydrated from history has no other
	// way to know a phase died. Only set when true, so it doubles as a filter.
	var failed bool
	if raw, ok := flat["failed"]; ok {
		_ = json.Unmarshal(raw, &failed)
	}
	if failed {
		tags["failed"] = "true"
	}
	// AND WHETHER A LATER TURN TRIES ITS MESSAGES AGAIN
	// (types.AgentTurnCompleted), so a count of the work that ended failed is
	// read off a listing too.
	var retried bool
	if raw, ok := flat[WillRetryTagKey]; ok {
		_ = json.Unmarshal(raw, &retried)
	}
	if retried {
		tags[WillRetryTagKey] = "true"
	}
	// THE WORK ITEM A TURN IS CHARGED TO, from the object
	// `work_item{backend, id, key, project}` every turn-level record carries.
	// The tag is its identity across trackers, `<backend>:<id>`
	// ([types.WorkItem.Ref]): the one of the four a move or rename leaves alone
	// and two trackers cannot both mint. [EventLog.Append] reads it back for
	// the work_item column (schema/0033), making "everything on this item" an
	// index seek.
	//
	// BOTH HALVES OR NOTHING: a backend with no id names no item, and `native:`
	// would make every such row the same one. The backend is a string, not
	// checked with [types.WorkBackend.Valid]: what an event says is indexed as it
	// says it.
	if raw, ok := flat["work_item"]; ok {
		var item struct {
			Backend string `json:"backend"`
			ID      string `json:"id"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Backend != "" && item.ID != "" {
			tags["work_item"] = types.WorkItem{
				Backend: types.WorkBackend(item.Backend), ID: item.ID,
			}.Ref()
		}
	}
	// WHAT STARTED THE TURN, the third nested read: every turn record
	// carries its trigger, and the trigger names its PRIMARY origin
	// (types.TriggerOrigin) as `trigger.origin{kind, id, reason}`. The tag is
	// `<kind>:<id>`, BOTH HALVES OR NOTHING for work_item's reason, and the
	// reason rides beside it: what the turns list's row reads its origin
	// from. Finding a turn BY an origin, a coalesced trigger's every message
	// included, is the turn start's own index ([TurnOrigins], node/0059).
	if raw, ok := flat["trigger"]; ok {
		var trigger struct {
			Origin types.TriggerOrigin `json:"origin"`
		}
		if json.Unmarshal(raw, &trigger) == nil {
			if origin := OriginRef(trigger.Origin.Kind, trigger.Origin.ID); origin != "" {
				tags["trigger_origin"] = origin
				if trigger.Origin.Reason != "" {
					tags["trigger_reason"] = trigger.Origin.Reason
				}
			}
		}
	}
	// THE MCP SERVERS A RECORD'S CALLS WERE FOR, the fourth nested read: every
	// `tool_executions[].source` that names a server (types.ToolExecution),
	// answered or refused. A server's recent calls are read out of the phase
	// records that made them ([EventLog.ToolCalls]), and a listing never
	// selects the payload (a phase record carries its whole prompt and tool
	// log), so without the tag every phase record in the window was read
	// whole to find the few that called one server.
	if raw, ok := flat["tool_executions"]; ok {
		if servers := mcpServersTag(raw); servers != "" {
			tags[mcpServersTagKey] = servers
		}
	}
	// THE VENDORS AN ASK CREWLET ANSWER STILL SENT A PERSON TO IN WORDS
	// (types.AssistantTurnCompleted), `,kind,` per kind as mcpServersTag
	// spells its set: the advisor counts them off a listing.
	if raw, ok := flat[OutsideUnlinkedTagKey]; ok {
		var kinds []string
		if json.Unmarshal(raw, &kinds) == nil && len(kinds) > 0 {
			tags[OutsideUnlinkedTagKey] = "," + strings.Join(slices.Sorted(slices.Values(kinds)), ",") + ","
		}
	}
	// THE PROBLEMS A REVIEW MARKED (types.AgentPhaseCompleted's `step_marks`),
	// so the Advisor counts a week of them off a listing ([ListQuery.Marked]).
	if raw, ok := flat["step_marks"]; ok {
		if problems := stepMarksTag(raw); problems != "" {
			tags[stepMarksTagKey] = problems
		}
	}
	return tags
}

// WillRetryTagKey is the tag [ExtractTags] marks a failed turn under whose
// messages went back to its seat's inbox.
const WillRetryTagKey = "will_retry"

// EmailsTagKey is the tag that says what the turn an event is about held of its
// agent's emails ([events.Event.Emails]), absent where it held none.
const EmailsTagKey = "emails"

// OutsideUnlinkedTagKey is the tag [ExtractTags] writes an answer's unlinked
// vendors under.
const OutsideUnlinkedTagKey = "outside_unlinked"

// stepMarksTagKey is the tag [ExtractTags] names the problems a review marked
// under.
const stepMarksTagKey = "step_marks"

// stepMarksTag is the problems a review's marks name ([runstep.Mark]), each as
// `cause:problem` between commas, sorted ([mcpServersTag]'s form), and "" for
// marks that name none. Each is there once, with the cause of the first mark
// that names it: the one a finding's page shows. No more of a mark is read: the
// rest is what a tool printed and what a review said of it, which no tag holds.
func stepMarksTag(raw json.RawMessage) string {
	var marks []struct {
		Cause   string `json:"cause"`
		Problem string `json:"problem"`
	}
	if json.Unmarshal(raw, &marks) != nil {
		return ""
	}
	var problems, pairs []string
	for _, m := range marks {
		if m.Cause != "" && m.Problem != "" && !slices.Contains(problems, m.Problem) {
			problems, pairs = append(problems, m.Problem), append(pairs, m.Cause+":"+m.Problem)
		}
	}
	if len(pairs) == 0 {
		return ""
	}
	slices.Sort(pairs)
	return "," + strings.Join(pairs, ",") + ","
}

// MarkedProblem is one problem a review marked, and the cause it gave.
type MarkedProblem struct {
	Cause   runstep.Cause
	Problem string
}

// MarkedProblems is the problems a phase record's review marked, off its tags
// ([ExtractTags]), a cause this build has no name for included.
func MarkedProblems(tags map[string]string) []MarkedProblem {
	var out []MarkedProblem
	for pair := range strings.SplitSeq(tags[stepMarksTagKey], ",") {
		if cause, problem, ok := strings.Cut(pair, ":"); ok {
			out = append(out, MarkedProblem{Cause: runstep.Cause(cause), Problem: problem})
		}
	}
	return out
}

// OriginOfTags is the origin a record's tags name ([ExtractTags]), or nil: what
// the turn detail reads off the earliest of its rows that names one, as the
// turns list's aggregate does.
func OriginOfTags(tags map[string]string) *types.TriggerOrigin {
	kind, id, ok := strings.Cut(tags["trigger_origin"], ":")
	if !ok || kind == "" || id == "" {
		return nil
	}
	return &types.TriggerOrigin{Kind: kind, ID: id, Reason: tags["trigger_reason"]}
}

// turnStarted is the record a turn's origins are indexed from: its own start,
// one per segment, rather than every phase record, which repeat the trigger.
var turnStarted = types.AgentTurnStarted{}.EventType()

// TurnOrigins is every object a turn's start record says started it, as
// `<kind>:<id>`, each once, the primary origin first and then every object a
// COALESCED trigger took in ([types.Trigger.Origins]); nil for any other
// record. What [EventLog.Append] writes into crewlet_turn_origins (node/0059).
//
// READ OFF THE SERIALIZED TRIGGER, as the tags are, so a newer peer's record
// is indexed as a known one is.
func TurnOrigins(eventType string, payload []byte) []string {
	if eventType != turnStarted {
		return nil
	}
	var body struct {
		Trigger struct {
			Origin  types.TriggerOrigin   `json:"origin"`
			Origins []types.TriggerOrigin `json:"origins"`
		} `json:"trigger"`
	}
	if json.Unmarshal(payload, &body) != nil {
		return nil
	}
	var out []string
	for _, o := range append([]types.TriggerOrigin{body.Trigger.Origin}, body.Trigger.Origins...) {
		if ref := OriginRef(o.Kind, o.ID); ref != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// OriginRef is a turn origin's identity as the log files it, `<kind>:<id>`,
// or empty when either half is missing: a kind with no id names no object, and
// an id with no kind could be two objects.
//
// ONE SPELLING, read by the tag above and by every reader that asks the log
// for the turns an object started, so the two can never compose it apart.
func OriginRef(kind, id string) string {
	if kind == "" || id == "" {
		return ""
	}
	return kind + ":" + id
}

// mcpServersTagKey is the tag [ExtractTags] names a record's MCP servers under.
const mcpServersTagKey = "mcp_servers"

// mcpServersTag is the servers a record's tool calls named, as the tag holds
// them: each between commas, sorted, once (`,github,linear,`), and "" for a
// record whose calls named none.
//
// ONE STRING because a tag is one (the tags are a flat map the listing reads
// whole), and DELIMITED AT BOTH ENDS so [mcpServerTagNeedle] matches one whole
// name: a server name is letters, digits and hyphens (config's server name
// rule), so no name holds a comma and `,git,` never matches inside
// `,github,`. Only the `source` of each call is decoded; the rest of the tool
// log stays bytes.
func mcpServersTag(raw json.RawMessage) string {
	var calls []struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(raw, &calls) != nil {
		return ""
	}
	var servers []string
	for _, c := range calls {
		if server, ok := mcp.OriginServer(c.Source); ok && !slices.Contains(servers, server) {
			servers = append(servers, server)
		}
	}
	if len(servers) == 0 {
		return ""
	}
	slices.Sort(servers)
	return "," + strings.Join(servers, ",") + ","
}

// mcpServerTagNeedle is what a record whose calls named server holds inside
// its [mcpServersTag].
func mcpServerTagNeedle(server string) string { return "," + server + "," }

// jsonInt reads a number out of a raw JSON field.
//
// json.Number rather than float64, so a token count past 2^53 is not silently
// rounded on its way into a column an operator bills from.
func jsonInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0
	}
	v, err := n.Int64()
	if err != nil {
		return 0
	}
	return int(v)
}

// jsonString reads a JSON value as a string, yielding "" for anything that is
// not one — including absent, null, and a number that happens to sit in a
// field a tag names.
func jsonString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}
