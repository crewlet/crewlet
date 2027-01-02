package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// copilotEvent is the part of one line of Copilot's `--output-format json`
// stream (1.0.129), or of its session's events.jsonl, that this runner reads:
// `{type, data, id, timestamp, parentId, ephemeral?}`, and on the last line of
// the stream `{type: "result", sessionId, exitCode, usage}`. DECODED LOOSELY: a
// field a release retyped reads as zero, and the rest still read.
type copilotEvent struct {
	Type string `json:"type"`
	// AgentID names a subagent's event, on the line's envelope beside its
	// type; the main agent's and the session's carry none (measured on
	// 1.0.129, subagent-note).
	AgentID   string          `json:"agentId"`
	Data      copilotData     `json:"data"`
	Timestamp string          `json:"timestamp"`
	SessionID string          `json:"sessionId"`
	ExitCode  json.RawMessage `json:"exitCode"`
}

// copilotData is the `data` of the events read: a field each kind names, the
// rest zero. Raw where a kind's field is read only on that kind.
type copilotData struct {
	SessionID string `json:"sessionId"`

	// ParentToolCallID names the call that started the subagent a turn is
	// of.
	ParentToolCallID string `json:"parentToolCallId"`

	// TurnID is the turn a message replies in; one Copilot writes itself, as it
	// hands over a finished sub-agent's answer, names none (measured on 1.0.129).
	TurnID string `json:"turnId"`

	// Content is a message's text; ClientTurnID and Delivery a user
	// message's: the id its sender chose, and `idle` (the brief), `steering`
	// (sent while a tool ran) or `queued` (sent as the agent stopped).
	Content      string          `json:"content"`
	ClientTurnID string          `json:"clientTurnId"`
	Delivery     string          `json:"delivery"`
	ToolRequests json.RawMessage `json:"toolRequests"`

	// A tool call's start and end.
	ToolCallID      string          `json:"toolCallId"`
	ToolName        string          `json:"toolName"`
	Arguments       json.RawMessage `json:"arguments"`
	MCPServerName   string          `json:"mcpServerName"`
	MCPConfigSource string          `json:"mcpConfigSource"`
	Success         json.RawMessage `json:"success"`
	Result          struct {
		Content    string `json:"content"`
		Structured struct {
			ShellID string `json:"shellId"`
		} `json:"structuredContent"`
	} `json:"result"`
	// ShellExecution is on the call of a shell that ended in it, a success
	// whatever its command exited with (measured on 1.0.129).
	ShellExecution *struct {
		ExitCode int `json:"exitCode"`
	} `json:"shellExecution"`
	// Text is a piece of what a call's command printed, on a
	// `tool.shell_output`.
	Text json.RawMessage `json:"text"`
	// Kind is what a `system.notification` tells of, ExitCode a shell's.
	Kind struct {
		Type     string `json:"type"`
		ShellID  string `json:"shellId"`
		ExitCode *int   `json:"exitCode"`
		AgentID  string `json:"agentId"`
		RunID    string `json:"runId"`
	} `json:"kind"`
	// ParentID is a `subagent.started`'s sub-agent that started it, and
	// WorkflowRunID its workflow's run, each none for one of the main agent's.
	ParentID      string          `json:"parentId"`
	WorkflowRunID string          `json:"workflowRunId"`
	Error         json.RawMessage `json:"error"`

	// A session error's kind and words, and the warning or notice a session
	// logs.
	ErrorType string `json:"errorType"`
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message"`

	// Cancelled is a `subagent.completed` whose work was stopped.
	Cancelled bool `json:"cancelled"`
	// FailureKind and StatusCode are a `model.call_failure`'s: how a model
	// request failed, and the HTTP status that refused it.
	FailureKind string          `json:"failureKind"`
	StatusCode  json.RawMessage `json:"statusCode"`
	// Outcome is how a `model.call_finished` says its request ended.
	Outcome string `json:"outcome"`
	// ErrorMessage is how its connection failed, in Copilot's words.
	ErrorMessage string `json:"errorMessage"`

	// Aborted is an `assistant.idle` that ended an aborted turn.
	Aborted bool `json:"aborted"`

	// Turns is the cap the script's [copilotCapMark] line names.
	Turns int `json:"turns"`

	// WarningType is a `session.warning`'s kind ([copilotStaticBlocked]).
	WarningType string `json:"warningType"`

	// A launch attempt's lines ([copilotAttempts]): a relaunch's sets Kept of
	// Sets, or that it Resumed its session out of a checkout, and a refusal's Reason, with the Session, the Node or the Message
	// it names.
	Kept    int  `json:"kept"`
	Sets    int  `json:"sets"`
	Resumed bool `json:"resumed"`
	// Mirror is a relaunch without the mapping to a GitHub mirror
	// ([copilotMapSeen]), and Release the Copilot that needed it.
	Mirror  bool   `json:"mirror"`
	Release string `json:"release"`
	Reason  string `json:"reason"`
	Session string `json:"session"`
	Node    string `json:"node"`

	// Usage is one model request's, on a `session.usage_record`, and
	// CompactionAttempt the compaction whose summary request it was, which
	// Copilot records so only for one it cancelled ([copilotEvents.Requests]).
	Usage             *copilotUsageRecord `json:"usage"`
	CompactionAttempt string              `json:"compactionAttemptId"`

	// Compaction is a compaction's summary requests' usage, on the script's
	// [copilotCompactionMark] line.
	Compaction *copilotCompactionUsage `json:"compactionTokensUsed"`
}

// copilotCompactionUsage is what a `session.compaction_complete` states its
// summary requests spent (`data.compactionTokensUsed`), which no usage record
// carries: Copilot writes one record a request of the conversation and none
// for a compaction's (measured on 1.0.129 against a stand-in: 10 requests, 6
// records, and 4 compactions whose usage only this states, exactly). Its
// prompt counts its cached shares, as a record's does.
type copilotCompactionUsage struct {
	copilotUsageRecord
}

// copilotUsageRecord is one request's usage (`session.usage_record`'s
// `data.usage`): InputTokens is the provider's whole prompt, its cached share
// inside it (measured: `prompt_tokens` 15918 with 7959 cached read as 15918 and
// 7959); Cost is AI credits, not dollars, and never read; MaxPromptTokens is
// the prompt budget Copilot held the model to.
type copilotUsageRecord struct {
	InputTokens      int   `json:"inputTokens"`
	OutputTokens     int   `json:"outputTokens"`
	CacheReadTokens  int   `json:"cacheReadTokens"`
	CacheWriteTokens int   `json:"cacheWriteTokens"`
	MaxPromptTokens  int64 `json:"maxPromptTokens"`
}

// copilotDenied is the code of a tool call a hook refused (`error.code`), and
// copilotDeniedBy the opening of its words: `Denied by preToolUse hook: <the
// hook's reason>` (measured on 1.0.129).
const (
	copilotDenied   = "denied"
	copilotDeniedBy = "Denied by "
)

// copilotHookLost is what it says of a call whose extension ended before it answered
// its hook, by itself or ended by the run's own (copilot_hooks.mjs). NO HOOK REFUSED IT:
// Copilot refuses that one call and asks that extension no more, so the agent may make
// it again. A hook that throws refuses none (both measured on 1.0.129).
const copilotHookLost = `Denied by preToolUse hook from "SDK" (hook errored)`

// The session errors read as a spent plan or rate limit (`errorType`,
// session-events.d.ts on 1.0.129), and as a conversation past its model's
// context (measured: a provider's 400 "prompt is too long").
const (
	copilotRateLimit    = "rate_limit"
	copilotQuota        = "quota"
	copilotContextLimit = "context_limit"
)

// copilotQuery is the errorType of a request Copilot refused before sending it,
// and copilotPastBudget the opening of its words where the reason is the
// conversation past the model's prompt budget: "Request exceeds the model's
// prompt budget after reserving output (51877 tokens; limit 40000)" (measured on
// 1.0.129, budget-refused). `query` names no reason of its own and the line no
// other field, so the words tell this refusal from any other `query`.
const (
	copilotQuery      = "query"
	copilotPastBudget = "Request exceeds the model's prompt budget"
)

// copilotPromptBlocked is the warningType of a prompt a hook refused, its message the
// hook's reason; Copilot names neither the hook nor the prompt. COPILOT EXITS 1 FOR ONE,
// whatever its agent answered before it and its own word on ended work included (measured
// on 1.0.129).
const copilotPromptBlocked = "policy_blocked"

// The words of a run whose brief a hook refused: before what the hook said, and after it.
const (
	copilotBriefKeptWords = "Copilot asked its model nothing, so nothing worked on the brief, which a hook kept from it: "
	copilotHookUnnamed    = ". Copilot does not say which hook: look in the box's ~/.copilot, at its hooks, its " +
		"settings.json, its extensions and its plugins, and in the repositories the seat trusts"
)

// decodeCopilotEvent decodes one line, false where it is no JSON object of a
// type.
func decodeCopilotEvent(line []byte) (copilotEvent, bool) {
	var ev copilotEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		// LOOSELY: a field of another type fails the whole decode, so the
		// line is read again for its type alone.
		var typed struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &typed) != nil || typed.Type == "" {
			return copilotEvent{}, false
		}
		return copilotEvent{Type: typed.Type}, true
	}
	return ev, ev.Type != ""
}

// copilotEvents decodes a Copilot run's stream ([Decoder]): its answer, the
// last root `assistant.message`'s content; how it ended, off the `result` line,
// the last `session.error`, an abort and the extension's cap line; the calls
// for its transcript; and, after the script's mark ([copilotUsageMark]), the
// run's own usage records.
type copilotEvents struct {
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips
	// lost is whether a request was lost and sent again ([requestLoser]).
	lost bool

	sawLine, sawEvent bool
	sessionID         string

	// answer is the content of the last root assistant message.
	answer string

	// result is whether the stream's `result` line was read, and exit its
	// exitCode.
	result bool
	exit   int

	// failure is the last session error's words, its line and kind; limit the
	// last line of a rate limit or a spent quota ([limitReporter]).
	failure, failureLine, failureType string
	// recovered is whether the main agent replied after its last one, and
	// turnedAway whether a hook, the run's own or a person's, refused it a prompt after
	// its brief ([copilotEvents.promptKept]): neither says how the run ended, and Copilot
	// exits 1 for both.
	recovered, turnedAway bool
	// briefed is whether the main agent was given a turn, briefKept what a hook that refused
	// it the prompt before said, and notesKept what each that refused a person's note said.
	briefed   bool
	briefKept string
	notesKept []string
	limit     string

	// aborted is an `abort` line of the main agent's, idleAborted an
	// `assistant.idle` whose turn was aborted, and capped the extension's line saying
	// the cap stopped the run ([copilotCapMessage]): the three together are a capped run.
	aborted, idleAborted bool
	// over is the script's word that it ended the harness ([copilotOver]), and
	// stopped whether the main agent's latest turn was aborted BEFORE that: by
	// its first idle, since an interrupt at rest writes one more, `aborted`
	// (8 interrupted runs in 8, measured on 1.0.129).
	over, idled, stopped bool
	capped               string
	// unkept is the extension's line saying it stopped a capped run whose
	// count it could not keep or read back ([copilotUnkeptMessage]).
	unkept string

	// capTurns is the turn cap the script said the run had, 0 for none, and
	// armed whether the extension that enforces it said it ran.
	capTurns int
	armed    bool

	// denied is the first seat tool call a hook refused: the tool and why;
	// capDenied the first refused in the extension's words past its stop
	// (copilotSpentMessage), a hook's refusal unless the run reads as capped.
	denied, capDenied string

	// guarded is whether the script said the run had a bridge to guard
	// ([copilotBridgeGuardMark]); unbridged the extension's words where it stopped
	// the run for an agent's server under a bridge's name.
	guarded   bool
	unbridged string

	// calls is each running call's place in the transcript and whether it is
	// a seat tool's (one the run's own MCP configuration declared).
	calls peakMap[string, copilotCall]
	seq   int
	// printed is what each running command printed so far, by its call, and
	// shells the call of each left running, by its shell's id.
	printed peakMap[string, printedEnds]
	shells  peakMap[string, string]

	// marked is whether the script's usage mark was read; spent what the
	// records after it state, requests how many were an agent's step
	// ([copilotEvents.Requests]), and window the least prompt budget one stated.
	marked   bool
	spent    copilotUsageRecord
	requests int
	window   int64
	// compactions is the compactions the run's stream started, and compacted
	// those whose usage a line after the mark states ([copilotEvents.spendGap]).
	compactions, compacted int
	subagentLedger
	// starts is what each sub-agent was started by ([copilotEvents.handed]).
	starts peakMap[string, copilotStart]
	// concluded is each sub-agent whose turn's latest message asks for no tool.
	concluded peakMap[string, struct{}]
	backgroundShells
	undecidedLines

	// asking is each agent, by its id ("" the main one), with a model request
	// out, and cancelled whether one was cut off ([copilotEvents.unanswered]).
	asking    peakMap[string, bool]
	cancelled bool

	// blocked is a refusal of the static budget ([copilotStaticBlocked]),
	// blockedLate one after a request of the attempt was answered (answered),
	// and refused the script's word on a launch it ended ([copilotRefusedMark]).
	blocked, blockedLate, answered bool
	refused                        string

	transcript transcriptLines
	following  bool
}

// copilotCall is one call the stream started: its place in the transcript, its
// tool, and whether the tool is the seat's.
type copilotCall struct {
	seq  int
	tool string
	seat bool
	// command is a shell call's.
	command string
	// given is the sub-agents a call gives more work, read those it reads.
	given, read []string
}

var (
	_ runSpender     = (*copilotEvents)(nil)
	_ limitReporter  = (*copilotEvents)(nil)
	_ windowReporter = (*copilotEvents)(nil)
)

// Entries implements [Decoder].
func (d *copilotEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	return d.transcript.take(end)
}

// copilotUnsent is what Copilot's HTTP client says of a request whose connection
// it could not make, for a refused port or an unknown host alike (measured on
// 1.0.129).
const copilotUnsent = "client error (Connect)"

// lostRequest implements [requestLoser].
func (d *copilotEvents) lostRequest() bool { return d.lost }

// copilotCancelled is the outcome of a request its run's end cut off, where an
// answered one is a success and a refused one an error (measured on 1.0.129).
const copilotCancelled = "cancelled"

// unanswered implements [unanswerer]: the main agent's or a subagent's, one cut
// off ([copilotCancelled]) or, killed outright, one started and never finished.
func (d *copilotEvents) unanswered() bool { return d.cancelled || d.asking.len() > 0 }

// Skipped implements [Decoder].
func (d *copilotEvents) Skipped(line LongLine) {
	d.transcript.skip(line.Size, line.Bound)
	switch lineType(line) {
	case "session.usage_record":
		if d.marked {
			if !copilotAttemptNamed(line) {
				d.requests++
			}
			d.skips.skip()
		}
	case copilotCompactionMark:
		// Never this long: the script prints only the usage object.
		d.undecided++
	case "session.compaction_start":
		d.compactions++
	case "tool.execution_complete":
		// A LONG ANSWER IS HANDED ALL THE SAME: in a result past the bound.
		if windowField(line.Tail, "agentId", true) == "" {
			id := windowField(line.Head, "toolCallId", false)
			call, _ := d.calls.take(id)
			d.returned(id, call.read)
		}
	case "":
		d.undecided++
	}
}

// Line implements [Decoder].
func (d *copilotEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	ev, ok := decodeCopilotEvent(line)
	if !ok {
		return
	}
	d.sawEvent = true
	data := ev.Data
	root := ev.AgentID == "" && data.ParentToolCallID == ""
	switch ev.Type {
	case "session.start":
		d.sessionID = firstNonBlank(data.SessionID, d.sessionID)
	case "result":
		d.result = true
		d.sessionID = firstNonBlank(ev.SessionID, d.sessionID)
		d.exit = int(looseInt(ev.ExitCode))
	case "assistant.turn_start":
		if root {
			d.briefed, d.idled, d.stopped = true, false, false
		} else if !d.subagentAtWork(ev.AgentID) {
			// GIVEN MORE WORK after it ended: it starts and ends again with its
			// own turns, and no `subagent` line says so (measured on 1.0.129).
			d.subagentStarted(ev.AgentID)
		}
		d.concluded.take(ev.AgentID)
	case "assistant.turn_end":
		if _, ok := d.concluded.take(ev.AgentID); ok {
			d.agentEnded(ev.AgentID, false)
		}
	case "model.call_start":
		// A REQUEST HOLDS THE ANSWERS HANDED BEFORE IT, never one a main agent
		// at work has yet to be handed ([copilotEvents.handed]).
		if root {
			d.mainAsksHanded()
		}
		if d.asking.len() < maxPendingCalls {
			d.asking.put(ev.AgentID, true)
		}
	case "subagent.started":
		if d.starts.len() < maxPendingCalls {
			d.starts.put(ev.AgentID, copilotStart{call: data.ToolCallID, workflow: data.WorkflowRunID, nested: data.ParentID != ""})
		}
		d.subagentStarted(ev.AgentID)
	case "subagent.completed", "subagent.failed":
		// An abort completes one `cancelled`; Copilot giving up its own wait
		// (`background_task_wait_timeout`) writes no end at all (both measured
		// on 1.0.129).
		d.agentEnded(ev.AgentID, data.Cancelled)
	case "assistant.message":
		d.answered = true
		if !root {
			d.concluded.take(ev.AgentID)
			if string(bytes.TrimSpace(data.ToolRequests)) == "[]" {
				d.concluded.put(ev.AgentID, struct{}{})
			}
			return
		}
		// A TURN THE CAP ABORTED began and has no reply: its sub-agent's answer
		// reached nobody (measured on 1.0.129 at a cap of 3).
		if data.TurnID != "" {
			d.mainReplied()
			// A FAILED TURN A LATER ONE FOLLOWED IS NOT HOW THE RUN ENDED: the main
			// agent a sub-agent's answer wakes goes on. Copilot exits 1 for it all
			// the same (measured on 1.0.129).
			d.recovered = d.recovered || d.failure != ""
			d.failure, d.failureType, d.failureLine = "", "", ""
		}
		if !d.following {
			d.answer = data.Content
		}
		if text := strings.TrimSpace(data.Content); text != "" {
			d.transcript.said(text)
		}
	case "user.message":
		if strings.HasPrefix(data.ClientTurnID, copilotTurnPrefix) || strings.HasPrefix(data.ClientTurnID, copilotHoldPrefix) {
			d.transcript.handed(data.Content)
		}
	case "tool.execution_start":
		d.started(data)
	case "tool.shell_output":
		if so, ok := d.printed.get(data.ToolCallID); ok {
			d.printed.put(data.ToolCallID, so.add(looseString(data.Text)))
		}
	case "tool.execution_complete":
		d.completed(data, root)
	case "model.call_finished":
		d.asking.take(ev.AgentID)
		d.cancelled = d.cancelled || data.Outcome == copilotCancelled
	case "model.call_failure":
		// A REQUEST LOST, the main agent's or a subagent's, where no status
		// refused it ([requestLoser]): measured on 1.0.129, a `transport` failure
		// naming none for one dropped mid-reply, and an `api` one naming it for a
		// 500. One whose connection was never made ([copilotUnsent]) was not sent.
		d.lost = d.lost || data.FailureKind == "transport" && len(data.StatusCode) == 0 &&
			!strings.Contains(data.ErrorMessage, copilotUnsent)
	case "session.error":
		if d.unbridged == "" && strings.HasPrefix(data.Message, copilotUnbridgedMessage) {
			d.unbridged = strings.TrimPrefix(data.Message, "crewlet: ")
		}
		failure, event := firstNonBlank(data.Message, data.ErrorType, "the session failed"), boundedEvent(line)
		if data.ErrorType == copilotRateLimit || data.ErrorType == copilotQuota {
			d.limit = event
		}
		// A SUB-AGENT'S ERROR IS NOT THE RUN'S: its main agent is told it failed
		// and goes on (measured on 1.0.129). A limit it met is the plan's.
		if root {
			d.failure, d.failureType, d.failureLine = failure, data.ErrorType, event
			d.recovered = false
		}
		d.transcript.add(activityline.Words(activityline.TagError, failure))
	case "abort":
		// A SUB-AGENT'S IS NOT THE RUN'S: a run told to end once its main agent is at
		// rest cancels each one at work, whose `abort` names it (measured on 1.0.129).
		d.aborted = d.aborted || root
	case copilotShellsEvent:
		var ended struct {
			Shells []struct{ ID, Command string }
		}
		if json.Unmarshal(line, &ended) == nil {
			for _, sh := range ended.Shells {
				d.shellStopped(sh.ID, sh.Command)
			}
			d.shellsNamed()
		}
	case copilotOverEvent:
		d.over = true
		d.shellsLeft()
	case "system.notification":
		if data.Kind.Type == "shell_completed" {
			d.commandEnded(data.Kind.ShellID, data.Kind.ExitCode, "")
		}
		d.handed(func(id string, by copilotStart) bool {
			return id == data.Kind.AgentID || by.workflow != "" && by.workflow == data.Kind.RunID
		})
	case "assistant.idle":
		d.idleAborted = d.idleAborted || (root && data.Aborted)
		if root && !d.idled {
			d.idled, d.stopped = true, data.Aborted
		}
	case "session.warning", "session.info":
		if data.WarningType == copilotStaticBlocked {
			d.blocked, d.blockedLate = true, d.answered
		}
		if data.WarningType == copilotPromptBlocked && root {
			d.promptKept(data.Message)
			return
		}
		switch {
		case strings.HasPrefix(data.Message, copilotCapMessage):
			d.capped = strings.TrimPrefix(data.Message, "crewlet: ")
		case data.Message == copilotArmedMessage:
			d.armed = true
		case data.Message == copilotUnkeptMessage:
			d.unkept = strings.TrimPrefix(data.Message, "crewlet: ")
		case strings.HasPrefix(data.Message, copilotWaitedMessage), strings.HasPrefix(data.Message, copilotKeptMessage):
			d.transcript.add(activityline.Words(activityline.TagNote, strings.TrimPrefix(data.Message, "crewlet: ")))
			if by, ok := strings.CutPrefix(data.Message, copilotKeptMessage+copilotNoteKept); ok {
				d.notesKept = append(d.notesKept, by)
			}
		}
	case copilotCapMark:
		d.capTurns = data.Turns
	case copilotRelaunchMark:
		d.nextAttempt()
		how := fmt.Sprintf("Copilot refused the launch: its static context passed the model's budget, so the run "+
			"started again with the launch instructions of %d of its %d repositories; the rest arrive when a file in "+
			"them is first viewed", data.Kept, data.Sets)
		if data.Resumed {
			how = "Copilot refused to resume the session in the repository it starts in: its static context passed the " +
				"model's budget, so the run started again in its workspace; that repository's instructions arrive when a " +
				"file in it is first viewed"
		}
		if data.Mirror {
			how = fmt.Sprintf("GitHub Copilot CLI %s does not keep %s from what it starts, so the run started again "+
				"without its repository's GitHub mirror, and is not offered the memory GitHub keeps for it",
				data.Release, copilotMapVar)
		}
		d.transcript.add(activityline.Words(activityline.TagNote, how))
	case copilotRefusedMark:
		d.refused = copilotRefusal(data)
	case copilotUnheldEvent:
		d.refused = copilotNothingHeld + data.Session
	case copilotBridgeGuardMark:
		d.guarded = true
	case copilotUsageMark:
		d.marked = true
	case "session.compaction_start":
		d.compactions++
	case "session.usage_record":
		// ONLY AFTER THE MARK: the script adds the run's own records there,
		// and a stream that printed one of its own would be counted twice.
		if d.marked && data.Usage != nil {
			u := data.Usage
			d.charge(*u)
			if data.CompactionAttempt != "" {
				d.compacted++
			} else {
				d.requests++
			}
			if u.MaxPromptTokens > 0 && (d.window == 0 || u.MaxPromptTokens < d.window) {
				d.window = u.MaxPromptTokens
			}
		}
	case copilotCompactionMark:
		if d.marked && data.Compaction != nil {
			d.charge(data.Compaction.copilotUsageRecord)
			d.compacted++
		}
	}
}

// promptKept takes Copilot's word that a hook refused the main agent a prompt, and why. THE
// FIRST PROMPT IS THE BRIEF: refused, nothing ran. One refused later says nothing of how the
// run ended, the hook being a person's own, and the run's extension says which it was
// ([copilotKeptMessage]).
func (d *copilotEvents) promptKept(reason string) {
	if d.briefed || strings.HasPrefix(reason, "crewlet: ") {
		d.turnedAway = true
		return
	}
	d.briefKept = "it said " + strconv.Quote(reason)
}

// charge adds one request's or one compaction's usage to the run's spend.
func (d *copilotEvents) charge(u copilotUsageRecord) {
	d.spent.InputTokens += u.InputTokens
	d.spent.OutputTokens += u.OutputTokens
	d.spent.CacheReadTokens += u.CacheReadTokens
	d.spent.CacheWriteTokens += u.CacheWriteTokens
}

// nextAttempt forgets how a refused launch attempt ended, the stream after
// the script's [copilotRelaunchMark] being the next attempt's.
func (d *copilotEvents) nextAttempt() {
	d.answer, d.result, d.exit = "", false, 0
	d.failure, d.failureLine, d.failureType, d.limit, d.recovered, d.turnedAway = "", "", "", "", false, false
	d.briefed, d.briefKept, d.notesKept = false, "", nil
	d.aborted, d.idleAborted, d.capped, d.unkept, d.armed, d.denied, d.capDenied = false, false, "", "", false, "", ""
	d.idled, d.stopped = false, false
	d.blocked, d.blockedLate, d.answered = false, false, false
	d.calls = peakMap[string, copilotCall]{}
}

// copilotLaunchRefused is why Copilot refused a launch before any request.
const copilotLaunchRefused = "Copilot refused to start the run: its static context (its own prompt, the " +
	"instructions in its home, its tools and its skills) passes the model's budget before any request"

// copilotRefusal is the failure a [copilotRefusedMark] line names.
func copilotRefusal(data copilotData) string {
	switch data.Reason {
	case "alone":
		return copilotLaunchRefused + ", with no repository's instructions handed: what is in the home, the run's " +
			"instructions, its tools or its skills are over it by themselves"
	case "resume":
		return "Copilot refused to resume the session: its static context, with the repositories' instructions the " +
			"session was started with, passes the model's budget, which Copilot checks again at every launch; " +
			"nothing of the session was removed"
	case "state":
		return fmt.Sprintf("Copilot refused a launch attempt, and its session %s was not removed: its directory "+
			"is still in Copilot's session-state, so the run is not started again onto it", data.Session)
	case "store":
		return fmt.Sprintf("Copilot refused a launch attempt, and its session %s was not removed from Copilot's "+
			"session store, so the run is not started again onto it: %s", data.Session, data.Message)
	case "extension":
		return "Copilot refused the launch for its static budget, and the run's extension, which removes a refused " +
			"attempt before the run starts again with fewer repositories' instructions, is switched off in the box's " +
			"Copilot settings or policy (the run's error stream names the setting), so it is not started again"
	case "node":
		return fmt.Sprintf("Copilot refused the launch for its static budget, and before starting it again with "+
			"fewer repositories' instructions the run checks Copilot's session store with the box's node, which must "+
			"load node:sqlite without a flag (Node 22.13, 23.4 or later); this box's node is %s: install one in the "+
			"box image", data.Node)
	}
	return "the run's launch was refused: " + firstNonBlank(data.Message, data.Reason, "for a reason it did not name")
}

// copilotStart is what started a sub-agent: the call, the workflow's run where one
// did, and whether another sub-agent did.
type copilotStart struct {
	call, workflow string
	nested         bool
}

// agentEnded says the sub-agent id ended, stopped where it was stopped.
func (d *copilotEvents) agentEnded(id string, stopped bool) {
	if by, _ := d.starts.get(id); by.nested {
		d.subagentHandedOn(id, stopped)
		return
	}
	d.subagentEnds(id, stopped)
}

// handed says the main agent was handed the answer of each sub-agent of: in the
// notice that names it or its workflow's run, in the result of a `read_agent`,
// or in its own call's. Copilot hands an answer over only between the main
// agent's turns, once its tool at work has ended (measured on 1.0.129: a shell
// call 4 s on), so a sub-agent's end alone answers nothing.
func (d *copilotEvents) handed(of func(id string, by copilotStart) bool) {
	for id, by := range d.starts.m {
		if of(id, by) {
			d.subagentHanded(id)
		}
	}
}

// returned says the call id returned to the main agent, with the answer of the
// sub-agent it started or read.
func (d *copilotEvents) returned(call string, read []string) {
	d.handed(func(id string, by copilotStart) bool { return by.call == call || slices.Contains(read, id) })
}

// started notes a call's start and adds its line.
func (d *copilotEvents) started(data copilotData) {
	d.seq++
	tool := firstNonBlank(data.ToolName, "tool")
	// A SEAT TOOL is one of an MCP server the run's own configuration
	// declared, which Copilot files as the user's (`mcpConfigSource`); a
	// repository's `.mcp.json` server is the workspace's.
	seat := data.MCPServerName != "" && data.MCPConfigSource == "user"
	if d.calls.len() < maxPendingCalls {
		d.calls.put(data.ToolCallID, copilotCall{seq: d.seq, tool: tool, seat: seat, command: copilotShellCommand(data),
			given: copilotCallAgents(data, "write_agent"), read: copilotCallAgents(data, "read_agent")})
	}
	if tool == copilotShell && d.printed.len() < copilotPrinting {
		d.printed.put(data.ToolCallID, printedEnds{})
	}
	d.transcript.call(d.seq, tool, copilotSubject(data.Arguments), data.Arguments)
}

// completed adds a call's end, and notes a seat tool a hook refused.
func (d *copilotEvents) completed(data copilotData, root bool) {
	call, ok := d.calls.take(data.ToolCallID)
	if root {
		d.returned(data.ToolCallID, call.read)
	}
	if !ok {
		d.seq++
		call = copilotCall{seq: d.seq, tool: firstNonBlank(data.ToolName, "tool")}
	}
	if id := data.Result.Structured.ShellID; id != "" && d.shell(id, call, data) {
		return
	}
	streamed, _ := d.printed.take(data.ToolCallID)
	if looseTrue(data.Success) {
		for _, id := range call.given {
			// It takes the work up only as the main agent's turn ends.
			if !d.subagentAtWork(id) {
				d.subagentStarted(id)
			}
		}
		code, printed := copilotExit(data, streamed.String())
		d.transcript.exited(call.seq, code, printed, activityline.Took{})
		if meetToolOf(call.tool).hears {
			d.transcript.answeredInMeet(data.Result.Content)
		}
		return
	}
	var failed struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	_ = json.Unmarshal(data.Error, &failed)
	why := firstNonBlank(failed.Message, errorText(data.Error), "failed")
	d.transcript.failed(call.seq, why, activityline.Took{})
	if !call.seat || failed.Code != copilotDenied || !strings.HasPrefix(failed.Message, copilotDeniedBy) ||
		failed.Message == copilotHookLost {
		return
	}
	denied := fmt.Sprintf("a hook refused the seat's tool %s, so the run could not do its work through it: %s",
		call.tool, failed.Message)
	// THE CAP'S REFUSAL, kept aside: the extension refuses the main agent's
	// tools past its stop, which a capped run's result drops ([copilotEvents.Result]).
	switch {
	case strings.HasSuffix(failed.Message, ": "+copilotSpentMessage):
		d.capDenied = firstNonBlank(d.capDenied, denied)
	case d.denied == "":
		d.denied = denied
	}
}

// shell follows the shell id a call's result names, and reports whether the call
// left its command running there, so has no result yet: by the call that began it,
// or found ended, or stopped, by one that asked after it (measured on 1.0.129),
// whose last line says so: those before are the shell's own output, whatever they
// say.
func (d *copilotEvents) shell(id string, call copilotCall, data copilotData) (left bool) {
	said := data.Result.Content
	last := strings.LastIndexByte(said, '\n') + 1
	stated, over := strings.CutPrefix(said[last:], "<shellId: "+id+" completed")
	switch {
	case call.tool == copilotShell && data.ShellExecution == nil && looseTrue(data.Success):
		if call.command != "" {
			d.shellStarted(id, call.command)
		}
		if d.shells.len() < maxPendingCalls {
			d.shells.put(id, data.ToolCallID)
		}
		d.transcript.left(call.seq, id)
		return true
	case call.tool == "stop_bash" && looseTrue(data.Success):
		d.commandEnded(id, nil, "")
	case over:
		var code *int
		if n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(stated, " with exit code "), ">")); err == nil {
			code = &n
		}
		d.commandEnded(id, code, said[:last])
	}
	return false
}

// commandEnded says the shell id is over, its command having exited code, and
// printed what the stream showed as it ran or, where that was not held, what
// said, a result's text, has of it; stopped where there is no code.
func (d *copilotEvents) commandEnded(id string, code *int, said string) {
	d.shellEnded(id)
	call, _ := d.shells.take(id)
	streamed, _ := d.printed.take(call)
	if code == nil {
		d.transcript.cut(id)
		return
	}
	d.transcript.ended(id, exitFailure(*code, firstNonBlank(streamed.String(), copilotPrinted(said, ""))))
}

// copilotPrinting is how many running commands at once have what they print held:
// past what a run leaves behind, at 2 KiB each.
const copilotPrinting = 64

// copilotExit is what the command of a shell's finished call exited with and
// printed, without the line Copilot ends its result on, which names the shell
// and the code; 0 for a call of any other tool.
func copilotExit(data copilotData, streamed string) (code int, printed string) {
	if data.ShellExecution == nil {
		return 0, ""
	}
	said := data.Result.Content
	if last := strings.LastIndexByte(said, '\n') + 1; strings.HasPrefix(said[last:], "<shellId: ") {
		said = said[:last]
	}
	return data.ShellExecution.ExitCode, copilotPrinted(said, streamed)
}

// copilotPrinted is what a command printed, off said, its result's text. Past
// some 20 KB that is Copilot's own words on the file it saved the output to and
// the output's first 500 characters (measured on 1.0.129), so it is streamed
// then, what the command's pieces showed, or those 500 where none were held.
func copilotPrinted(said, streamed string) string {
	if !strings.HasPrefix(said, "Output too large to read at once (") {
		return said
	}
	_, said, _ = strings.Cut(said, "\n\nPreview (first ")
	_, start, _ := strings.Cut(said, "):\n")
	return firstNonBlank(streamed, cutShort(start))
}

// copilotCallAgents is the sub-agents a call of the tool names, none for
// another tool's: those `write_agent` writes to, or the one `read_agent` reads.
func copilotCallAgents(data copilotData, tool string) []string {
	var input struct {
		Agent  string   `json:"agent_id"`
		Agents []string `json:"agent_ids"`
	}
	if data.ToolName != tool || json.Unmarshal(data.Arguments, &input) != nil {
		return nil
	}
	if input.Agent != "" {
		input.Agents = append(input.Agents, input.Agent)
	}
	return input.Agents
}

// copilotShell is the tool that runs a command.
const copilotShell = "bash"

// copilotShellCommand is the command a `bash` call runs, "" for another tool's
// and for one the model detached, which Copilot's end does not stop.
func copilotShellCommand(data copilotData) string {
	var input struct {
		Command string `json:"command"`
		Detach  bool   `json:"detach"`
	}
	if data.ToolName != copilotShell || json.Unmarshal(data.Arguments, &input) != nil || input.Detach {
		return ""
	}
	return input.Command
}

// copilotSubject is a call's input as a transcript names it: the field that
// says what it acts on, else the input as compact JSON.
func copilotSubject(raw json.RawMessage) string {
	var input struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
		URL     string `json:"url"`
		Desc    string `json:"description"`
	}
	_ = json.Unmarshal(raw, &input)
	if subject := firstNonBlank(input.Command, input.Path, input.Pattern, input.URL, input.Desc); subject != "" {
		return subject
	}
	return compactInput(raw)
}

// runSpend is the run's own spend ([runSpender]): the records and the
// compactions' usage after the script's mark, the prompt not served from the cache being the whole less
// its cached shares, since Copilot's inputTokens counts them. Stated wherever
// the mark was read, a run that made no request spending nothing.
func (d *copilotEvents) runSpend() (runSpend, bool) {
	if !d.marked {
		return runSpend{}, false
	}
	u := d.spent
	return runSpend{input: u.InputTokens - u.CacheReadTokens - u.CacheWriteTokens, cacheRead: u.CacheReadTokens,
		cacheWrite: u.CacheWriteTokens, output: u.OutputTokens}, true
}

// limitReport is the run's last rate limit or spent quota line
// ([limitReporter]): a `session.error` of errorType `rate_limit` or `quota`,
// whose `errorCode` names the window (`user_weekly_rate_limited`,
// `quota_exceeded`, …; not measured against GitHub's service).
func (d *copilotEvents) limitReport() string { return d.limit }

// reportedWindow is the least prompt budget a request of the run was held to
// ([windowReporter]): `maxPromptTokens` of its usage records.
func (d *copilotEvents) reportedWindow() int64 { return d.window }

// Ended implements [Decoder]: the stream's `result` event, which Copilot
// prints as its run ends, with its exit status; or the script's word that it
// ended the harness once its main agent was at rest ([copilotOver]), as an
// interrupted Copilot prints none (measured on 1.0.129: 8 interrupted runs in
// 8). [copilotEvents.Result] reads how that main agent's last turn ended.
func (d *copilotEvents) Ended() bool { return d.result || d.over }

// done reports whether the script ended the run with its work done
// ([copilotOver]): the abort and the status after it are that end's, unless the
// main agent's latest turn was aborted before.
func (d *copilotEvents) done() bool { return d.over && d.idled && !d.stopped }

// Requests implements [Decoder]: the usage records of the session's own
// events the script appends, one an agent's step, a subagent's included. NEVER A
// COMPACTION'S SUMMARY, which is spend: Copilot writes no such record for one,
// or, where it cancelled the compaction, one naming its attempt. Measured on
// 1.0.129 against a stand-in: 31 records for 31 requests, none for a 429 or a
// 500 it retried; a run compacting before each request made 10, 6 recorded and
// 4 compactions.
func (d *copilotEvents) Requests() int { return d.requests }

// InFlight implements [Decoder]: none, as the extension aborts before the
// next request (measured on 1.0.129: a cap of 3, 3 requests).
func (d *copilotEvents) InFlight() int { return 0 }

// unheld implements [enforcerReporter]: a run its script named a cap for,
// whose extension never said it ran.
func (d *copilotEvents) unheld() string {
	if d.capTurns <= 0 || d.armed {
		return ""
	}
	return fmt.Sprintf("this run had a turn cap of %d model turns, and the extension that enforces it never "+
		"ran, so the cap was not enforced: %s", d.capTurns, (Copilot{}).notesOffWhy())
}

// Result implements [Decoder]: the answer, and how the run ended.
//
// A RUN WITH A CAP WHOSE EXTENSION NEVER RAN fails whatever it answered: its
// script named the cap ([copilotCapMark]) and its stream lacks the extension's
// [copilotArmedMessage], so nothing held it to the cap. A launch that never
// began work, refused by the run's script ([copilotRefusedMark]) or by
// Copilot's static budget before any answer, is said first, as its cause.
//
// A CAPPED RUN is one the extension aborted ([copilotCapMessage]): its line, an
// `abort`, an aborted idle and exit 1 with no session error; or, where the script
// ended one that stayed ([copilotOver]), the line and a latest turn aborted before
// that. The line alone labels nothing: a run that went on is read by how it ended.
func (d *copilotEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	text := strings.TrimSpace(d.answer)
	res := sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text), Turns: d.Requests()}
	d.transcript.hand(&res)
	res.NotesKept, res.NotesKeptMore = sandbox.BoundShells(d.notesKept)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	capped := d.capped != "" && d.failure == "" && (d.aborted && d.idleAborted && d.result && (d.exit == 1 || d.over) ||
		d.over && d.idled && d.stopped)
	done := d.done()
	switch {
	case d.refused != "":
		res.Error = d.refused
	case d.blocked && !d.blockedLate:
		res.Error = copilotLaunchRefused
	case d.briefKept != "":
		res.Error, res.NoLimitExit = copilotBriefKeptWords+d.briefKept+copilotHookUnnamed, true
	case d.unheld() != "":
		// FAILED CLOSED: the run went on with nothing holding it to its cap.
		res.Error = d.unheld()
	case d.unbridged != "":
		res.Error, res.Unbridged = d.unbridged, true
	case d.guarded && !d.armed:
		// FAILED CLOSED, as for the cap: nothing held another server off the
		// bridge's names.
		res.Error, res.Unbridged = "this run had Crewlet's own MCP server, and the extension that refuses another "+
			"server under its names never ran, so nothing held them: "+(Copilot{}).notesOffWhy(), true
	case d.denied != "" || (d.capDenied != "" && !capped):
		// A HOOK NEVER HIDES BEHIND THE CAP'S WORDS: refused in them in a run
		// that does not read as capped, the call was a hook's refusal.
		res.Error = firstNonBlank(d.denied, d.capDenied)
	case d.blocked:
		// NEVER "nothing ran": a tool of the run may have run before it.
		res.Error = "Copilot stopped the run after it began: its static context grew past the model's budget " +
			"(an MCP server announcing tools late, for one), so a tool the run called may have run"
	case d.failure != "":
		res.Error = d.failure
		res.ContextExhausted = d.failureType == copilotContextLimit ||
			(d.failureType == copilotQuery && strings.HasPrefix(d.failure, copilotPastBudget))
		res.Event = d.failureLine
	case capped:
		res.Error = d.capped
		res.StoppedAtCap = true
	case d.unkept != "":
		// A FAILURE THAT SAYS WHY, never a cap: the extension stopped the run
		// because no restart of it could have held the cap.
		res.Error = d.unkept
	case !d.result && !d.over:
		res.Error = "the harness stopped before it reported how its run ended"
	case d.aborted && !done && !d.result:
		res.Error = "the run was aborted before it finished"
	case d.aborted && !done:
		res.Error = fmt.Sprintf("the run was aborted before it finished, and exited with status %d", d.exit)
	case d.exit != 0 && !done && (d.exit != 1 || !d.recovered && !d.turnedAway):
		res.Error = fmt.Sprintf("the harness exited with status %d", d.exit)
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	res.Limits = d.limit
	return res
}
