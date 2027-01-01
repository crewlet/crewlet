package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A Qwen Code run's stream, as its helper writes it (qwen_helper.mjs): every
// ACP session/update notification Qwen Code sent, verbatim, a line each —
// agent_message_chunk, agent_thought_chunk, tool_call and tool_call_update,
// measured on 0.28.4 — and the helper's own lines, each typed
// `crewlet_qwen_*`, saying what the notifications do not: the session, each
// note handed, the window, the 429's words and how the turn ended.

// The helper's own line types.
const (
	qwenSessionEvent = "crewlet_qwen_session"
	qwenNoteEvent    = "crewlet_qwen_note"
	qwenWindowEvent  = "crewlet_qwen_window"
	qwenLimitEvent   = "crewlet_qwen_limit"
	qwenShellsEvent  = "crewlet_qwen_shells"
	qwenEndEvent     = "crewlet_qwen_end"
	// qwenScheduledEvent names the jobs the run scheduled with Qwen Code's own
	// scheduler that were still pending as it ended (qwen_helper.mjs, Schedule).
	qwenScheduledEvent = "crewlet_qwen_scheduled"
	// qwenSaidEvent is a note of the engine's said to a held run as a prompt of
	// its own: its turn's first words start the answer over. qwenCrossedEvent
	// is a scheduled fire, a cron job's or a wakeup's, whose turn crossed such
	// a note (qwen_helper.mjs, crossings).
	qwenSaidEvent    = "crewlet_qwen_said"
	qwenCrossedEvent = "crewlet_qwen_crossed"
	// qwenKeptEvent is a person's note a hook of the person's own kept from the
	// model, by the hook and what it said: not delivered, and the run went on
	// (qwen_helper.mjs, block). It comes before Qwen Code's notice of the
	// block, which starts with qwenBlockedNotice.
	qwenKeptEvent = "crewlet_qwen_kept"
	// qwenStandsEvent says that what the agent has answered stands: the engine
	// ended the run, or a scheduled prompt opened a turn the run does not take,
	// which the helper cancels (qwen_helper.mjs, holdSettle and fires).
	qwenStandsEvent = "crewlet_qwen_stands"
	// qwenExtensionsEvent names the extensions the box lacked that could not be fetched before
	// Qwen Code started ([qwenExtensionNotes]).
	qwenExtensionsEvent = "crewlet_qwen_extensions"
)

// qwenBlockedNotice starts the chunk, with no _meta, in which Qwen Code says a
// UserPromptSubmit hook kept a prompt from the model (measured on 0.28.4).
const qwenBlockedNotice = "\u2717 **UserPromptSubmit blocked**"

// qwenOwnWords is how each notice begins that Qwen Code puts in the frame of its agent's
// words with no _meta to tell it by: that it compacted the conversation or met a limit of
// tokens, that a hook kept a prompt or a call, who read an image or a recording for the
// model, that a scheduled turn failed, and, between turns, that it gave up telling of a
// task's end and which jobs a cancel ended. EACH IS A CHUNK OF ITS OWN and worded alike in
// 0.28.4, 0.33.1 and 0.34.0 (read in their code; three of them recorded), and none is
// known by where it comes: 0.33.1 sends a reply's last words after its request's end.
var qwenOwnWords = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile("^(?:" + strings.Join([]string{
		`IMPORTANT: This conversation .+\. A compressed context will be sent for future messages \(`,
		`Session token limit exceeded: \d`,
		`Cron jobs and loop wakeups disabled for the rest of this session`,
		`\x{2717} \*\*(?:UserPromptSubmit|PreToolUse) blocked\*\*`,
		`Routing this image turn to `,
		`Vision bridge (?:\(|cancelled|failed)`,
		`Converted \d+ (?:image|audio file)\(s\)`,
		`Sent \d+ audio file\(s\) to `,
		`\[(?:cron|loop) error\] `,
		`Background result retained after repeated start failures`,
		`Session ending\. \d+ active loops? cancelled:`,
	}, "|") + ")")
})

// qwenEndTurn is the stopReason of a turn Qwen Code finished: the one success.
const qwenEndTurn = "end_turn"

// qwenMaxTurns is the stopReason of a turn its run's round cap ended
// (settings' model.maxSessionTurns, qwenSettings).
const qwenMaxTurns = "max_turn_requests"

// qwenLimitExit is what the helper exits with where Qwen Code failed the turn
// on its vendor's 429 after its own retries: the status mod 256 (the
// helper's limitExit). Only such a run's limit line is read ([limitGate]):
// the chat file the line quotes is the box's, which the model's shell can
// write.
const qwenLimitExit = 429 % 256

// limitExit reports whether a Qwen Code run that exited with code ended on
// its vendor's 429 ([limitGate]).
func (QwenCode) limitExit(code int) bool { return code == qwenLimitExit }

// qwenContextSentences are the providers' own words for a request past the
// model's window, which Qwen Code relays in the prompt's error details
// (OpenAI's and DashScope's, measured under ACP and stream-json on 0.28.4);
// read off the end line alone, which no tool output reaches.
var qwenContextSentences = []string{"maximum context length", "Range of input length should be"}

// qwenLineWire is the part of one line this runner reads, each value raw and
// read loosely, so a retyped field is skipped rather than the line lost.
type qwenLineWire struct {
	Type          json.RawMessage `json:"type"`
	Method        json.RawMessage `json:"method"`
	Params        json.RawMessage `json:"params"`
	SessionID     json.RawMessage `json:"session_id"`
	Message       json.RawMessage `json:"message"`
	ContextWindow json.RawMessage `json:"context_window"`
	StopReason    json.RawMessage `json:"stop_reason"`
	// BriefReason is how the brief's own turn ended, where turns of Qwen Code's
	// own on its background subagents followed it.
	BriefReason json.RawMessage `json:"brief_reason"`
	Error       json.RawMessage `json:"error"`
	// Shells is the background shells and monitors the run's end stopped
	// ([qwenShellsEvent]).
	Shells json.RawMessage `json:"shells"`
	// Jobs is the scheduled jobs still pending ([qwenScheduledEvent]).
	Jobs json.RawMessage `json:"jobs"`
	// By is the hook that kept a person's note ([qwenKeptEvent]), and Cut
	// whether the note was drained into a turn under way, which the block
	// ended there.
	By  json.RawMessage `json:"by"`
	Cut json.RawMessage `json:"cut"`
	// Folded, Dropped and Unsure are a crossing's jobs ([qwenCrossedEvent]).
	Folded  json.RawMessage `json:"folded"`
	Dropped json.RawMessage `json:"dropped"`
	Unsure  json.RawMessage `json:"unsure"`
	// Missing is the extensions that did not come ([qwenExtensionsEvent]).
	Missing json.RawMessage `json:"missing"`
}

// qwenUpdateWire is one session/update's update.
type qwenUpdateWire struct {
	SessionUpdate json.RawMessage `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content"`
	ToolCallID    json.RawMessage `json:"toolCallId"`
	Status        json.RawMessage `json:"status"`
	Title         json.RawMessage `json:"title"`
	RawInput      json.RawMessage `json:"rawInput"`
	RawOutput     json.RawMessage `json:"rawOutput"`
	Meta          json.RawMessage `json:"_meta"`
}

// qwenMetaWire is an update's `_meta`: Qwen Code's own fields beside ACP's.
type qwenMetaWire struct {
	ToolName         json.RawMessage `json:"toolName"`
	ParentToolCallID json.RawMessage `json:"parentToolCallId"`
	DurationMs       json.RawMessage `json:"durationMs"`
	Usage            json.RawMessage `json:"usage"`
	Source           json.RawMessage `json:"source"`
	BackgroundTask   json.RawMessage `json:"backgroundTask"`
	BackgroundTurn   json.RawMessage `json:"backgroundTurn"`
	Lifecycle        json.RawMessage `json:"executionLifecycle"`
}

// qwenLifecycleWire is how far one execution came: a model request's start, and
// its end with its outcome.
type qwenLifecycleWire struct {
	Kind        json.RawMessage `json:"kind"`
	ExecutionID json.RawMessage `json:"executionId"`
	Phase       json.RawMessage `json:"phase"`
	Outcome     json.RawMessage `json:"outcome"`
	// SubagentID is the agent that asked, none for the main agent, and PromptID
	// the prompt it asked for.
	SubagentID json.RawMessage `json:"subagentId"`
	PromptID   json.RawMessage `json:"promptId"`
}

// qwenTaskWire is the background task a notice of Qwen Code's own is about: what
// it is, the call that started it, its id, and how it ended.
type qwenTaskWire struct {
	Kind      json.RawMessage `json:"kind"`
	ToolUseID json.RawMessage `json:"toolUseId"`
	TaskID    json.RawMessage `json:"taskId"`
	Status    json.RawMessage `json:"status"`
}

// qwenAgentTool starts a sub-agent; qwenStopTool stops a background one and
// qwenSendTool gives it more work, one that ended too, each naming it by its
// task ([qwenTaskOf]). qwenNotified is the source of the notice that opens
// the turn an ended one's answer reaches the main agent in, and qwenReplied that
// of the main agent's words in it (all measured on 0.28.4).
const (
	qwenAgentTool = "agent"
	qwenStopTool  = "task_stop"
	qwenSendTool  = "send_message"
	qwenNotified  = "background_notification"
	qwenReplied   = "background_notification_response"
	// qwenTurnFailed begins Qwen Code's own words for a notice's turn the model's
	// provider refused, on a chunk that names the turn and no source.
	qwenTurnFailed = "[notification error] "
)

// qwenUsageWire is one request's counts, on an empty agent_message_chunk.
type qwenUsageWire struct {
	InputTokens      json.RawMessage `json:"inputTokens"`
	OutputTokens     json.RawMessage `json:"outputTokens"`
	ThoughtTokens    json.RawMessage `json:"thoughtTokens"`
	CachedReadTokens json.RawMessage `json:"cachedReadTokens"`
}

// qwenErrorWire is the end line's error: the prompt's JSON-RPC error.
type qwenErrorWire struct {
	Code    json.RawMessage `json:"code"`
	Message json.RawMessage `json:"message"`
	Details json.RawMessage `json:"details"`
}

// qwenCall is one call the stream opened: its number once its line is
// written (0 before), and its tool.
type qwenCall struct {
	seq  int
	tool string
	// background is whether an agent call left its sub-agent in the background,
	// as its result says, asked for or its file's default (`background: true`),
	// and task the one a stop or a message names ([qwenEvents.spawns]).
	background bool
	task       string
}

// qwenTaskOf reports whether task is the sub-agent the call started: its name is
// the sub-agent's kind and that call (`general-purpose-<call>`, 0.28.4). A
// sub-agent of an earlier run's, given more work, is kept by its task's name.
func qwenTaskOf(task, call string) bool {
	return call != "" && (task == call || strings.HasSuffix(task, "-"+call))
}

// qwenEvents decodes one stream into the answer, the result and a readable
// transcript, read whole or followed ([Decoder]).
//
// THE ANSWER IS THE LAST REPLY'S TEXT: the message chunks since the last call
// or note, less what Qwen Code says there for itself ([qwenOwnWords]) and a reply
// the chat file shows started over (qwenagain.go). A thought is never the answer
// nor in the transcript, as Claude Code's thinking is not. A subagent's update
// (`_meta.parentToolCallId`) is passed over but for its request, which the run's
// count and spend take: a subagent the run starts with the agent tool
// ([qwenDenied]) is the run's.
type qwenEvents struct {
	undecidedLines
	subagentLedger
	backgroundShells
	// fresh is whether a notice, or a note of the engine's, opened a turn that
	// has said nothing yet: its first words start the answer over.
	fresh bool
	// firesFolded, firesDropped and firesUnnamed are what the run's crossings
	// named ([qwenCrossedEvent]).
	firesFolded, firesDropped []string
	firesUnnamed              bool

	transcript transcriptLines

	said    strings.Builder
	answer  strings.Builder
	dropped int
	// replies is where in the answer each further request of the main agent's
	// began, one whose reply was cut short and asked for again ([repliesAsked]);
	// prompt is the prompt they answer, and from where its words began, so that
	// what an earlier one said is never among them.
	replies []int
	prompt  string
	from    int

	calls peakMap[string, *qwenCall]
	seq   int
	// asked is the requests started and not ended by the model's own answer or
	// refusal ([qwenEvents.unanswered]).
	asked peakMap[string, struct{}]
	// answered is whether any request of them ended in an answer.
	answered bool

	// scheduled is the jobs still pending as the run ended ([qwenScheduledEvent]).
	scheduled []string
	// kept is each hook that kept a person's note ([qwenKeptEvent]).
	kept []string
	// noted is the answer as the newest person's notes went in, until a reply
	// of the main agent's follows them: a hook keeping them gives it back, and
	// notice is set until Qwen Code's notice of that block, which is neither
	// answer nor transcript, has passed.
	noted  *qwenNoted
	notice bool
	// cut is the newest hook to keep a note drained into the brief's turn,
	// which the block ended there before its agent finished, while no reply of
	// the main agent's has followed to carry the work on: the run is no
	// success. Once the answer stands, only a reply to a prompt of the run's
	// own does: a turn Qwen Code opens itself carries nothing on.
	cut string
	// stands is whether what the agent answered stands: the helper said so
	// ([qwenStandsEvent]) or ended the run. past is whether the turn under way is
	// one Qwen Code opened itself since, of a run that had answered
	// ([qwenEvents.replyAsked]): none of the turn's words or calls touches that
	// answer, and the helper leaves out how it ended (qwen_helper.mjs, afterEnd).
	stands, past bool

	// requests is the steps the stream shows, spawned those of them a subagent made.
	requests, spawned int

	session string
	window  int64
	spend   runSpend
	end     []byte
	endSaid bool
	stop    string
	briefed string
	errText string
	limit   []byte
	sawLine bool

	following bool
}

// Entries implements [Decoder].
func (d *qwenEvents) Entries(end bool) []string {
	d.following = true
	d.answer.Reset()
	if end {
		d.flushSaid()
	}
	return d.transcript.take(end)
}

func (d *qwenEvents) Line(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	saw := d.sawLine
	d.sawLine = true
	var ev qwenLineWire
	if line[0] != '{' || wireAlias(line, &ev) != nil {
		// Not a line of the stream's, or one cut where the helper was killed:
		// text the helper printed is part of what the run said.
		d.flushSaid()
		d.transcript.add(string(line))
		return
	}
	if looseString(ev.Method) == "session/update" {
		var params struct {
			Update json.RawMessage `json:"update"`
		}
		if wireObject(ev.Params) && wireAlias(ev.Params, &params) == nil {
			d.update(params.Update)
		}
		return
	}
	d.flushSaid()
	switch looseString(ev.Type) {
	case qwenSessionEvent:
		d.session = looseString(ev.SessionID)
	case qwenNoteEvent:
		if d.noted == nil {
			d.noted = &qwenNoted{answer: d.answer.String(), dropped: d.dropped}
		}
		d.resetAnswer()
		d.past = false // a turn a person's note joins answers that
		d.transcript.handed(looseString(ev.Message))
	case qwenWindowEvent:
		if n := looseInt(ev.ContextWindow); n > 0 && (d.window == 0 || n < d.window) {
			d.window = n
		}
	case qwenShellsEvent:
		var shells []struct {
			ID      string `json:"id"`
			Command string `json:"command"`
		}
		_ = json.Unmarshal(ev.Shells, &shells)
		for _, sh := range shells {
			d.shellStopped(sh.ID, sh.Command)
		}
	case qwenSaidEvent:
		d.fresh = true
		d.transcript.handed(looseString(ev.Message))
	case qwenCrossedEvent:
		var folded, dropped []string
		_ = json.Unmarshal(ev.Folded, &folded)
		_ = json.Unmarshal(ev.Dropped, &dropped)
		d.firesFolded, d.firesDropped = append(d.firesFolded, folded...), append(d.firesDropped, dropped...)
		d.firesUnnamed = d.firesUnnamed || string(ev.Unsure) == "true"
	case qwenScheduledEvent:
		d.scheduled = nil
		_ = json.Unmarshal(ev.Jobs, &d.scheduled)
	case qwenStandsEvent:
		d.stands = true
	case qwenExtensionsEvent:
		d.sawLine = saw // the script's, before Qwen Code started
		for _, note := range qwenExtensionNotes(ev.Missing) {
			d.transcript.add(activityline.Words(activityline.TagNote, note))
		}
	case qwenKeptEvent:
		if d.noted != nil {
			d.resetAnswer()
			d.answer.WriteString(d.noted.answer)
			d.dropped, d.noted = d.noted.dropped, nil
			d.from = d.answer.Len()
		}
		d.notice = true
		by := firstNonBlank(looseString(ev.By), "a hook Qwen Code did not name")
		// THE CUT FIRST: the report keeps an entry's head (sandbox.BoundShells).
		if string(ev.Cut) == "true" {
			by = "Qwen Code ended the brief's turn the note came into, before its agent finished; " + by
			d.cut = by
		}
		d.kept = append(d.kept, by)
	case qwenLimitEvent:
		if !d.following {
			d.limit = bytes.Clone(line)
		}
	case qwenEndEvent:
		d.endSaid, d.stands = true, true
		d.stop, d.briefed = looseString(ev.StopReason), looseString(ev.BriefReason)
		d.errText = qwenErrorText(ev.Error)
		if !d.following {
			d.end = bytes.Clone(line)
		}
		if d.stop != qwenEndTurn {
			d.transcript.add(activityline.Words(activityline.TagError,
				"the run ended: "+firstLine(firstNonBlank(d.errText, qwenStopSaid(d.stop)), transcriptDetailLimit)))
		}
	}
}

// update reads one session/update.
func (d *qwenEvents) update(raw json.RawMessage) {
	var u qwenUpdateWire
	if !wireObject(raw) || wireAlias(raw, &u) != nil {
		return
	}
	var meta qwenMetaWire
	if wireObject(u.Meta) && wireAlias(u.Meta, &meta) != nil {
		meta = qwenMetaWire{}
	}
	// EVERY REQUEST COUNTS, a subagent's too ([qwenEvents.Requests]); the rest of
	// a subagent's update is its own thread, never the run's answer.
	chunk := looseString(u.SessionUpdate) == "agent_message_chunk"
	if chunk && wireObject(meta.Usage) {
		d.countRequest(meta.Usage, looseString(meta.ParentToolCallID) != "")
	}
	d.request(meta.Lifecycle)
	if looseString(meta.ParentToolCallID) != "" {
		return
	}
	if chunk && wireObject(meta.Usage) {
		d.mainReplied()
		d.noted = nil
		if !d.stands || qwenAsked(d.prompt) {
			d.cut = ""
		}
	}
	if chunk && wireObject(meta.BackgroundTask) && looseString(meta.Source) != qwenReplied {
		// QWEN CODE'S OWN WORDS about a background task, no reply of the model's.
		d.noticed(looseString(meta.Source), meta.BackgroundTask)
		return
	}
	switch looseString(u.SessionUpdate) {
	case "agent_message_chunk":
		var content struct {
			Text json.RawMessage `json:"text"`
		}
		if wireObject(u.Content) && wireAlias(u.Content, &content) == nil {
			chunk := looseString(content.Text)
			if d.notice && !wireObject(u.Meta) {
				d.notice = false
				if strings.HasPrefix(chunk, qwenBlockedNotice) {
					return
				}
			}
			if wireObject(meta.BackgroundTurn) && looseString(meta.Source) == "" && strings.HasPrefix(chunk, qwenTurnFailed) {
				// NO REPLY OF THE MODEL'S, whose words there name their source: the
				// answer before the turn stands.
				d.flushSaid()
				d.transcript.add(activityline.Words(activityline.TagError, strings.TrimPrefix(chunk, qwenTurnFailed)))
				return
			}
			if !wireObject(u.Meta) && qwenOwnWords().MatchString(chunk) {
				d.flushSaid()
				d.transcript.add(chunk)
				return
			}
			d.said.WriteString(chunk)
			if !d.following && !d.past {
				if d.fresh && strings.TrimSpace(chunk) != "" {
					d.resetAnswer()
					d.fresh = false
				}
				d.keepAnswer(chunk)
			}
		}
	case "tool_call":
		d.flushSaid()
		if !d.past {
			d.resetAnswer()
		}
		id := looseString(u.ToolCallID)
		if id == "" {
			return
		}
		call := &qwenCall{tool: firstNonBlank(looseString(meta.ToolName), looseString(u.Title), "tool")}
		d.calls.put(id, call)
		if call.tool == qwenAgentTool {
			d.subagentStarted(id)
		}
		if qwenHasInput(u.RawInput) {
			d.opened(call, u.RawInput)
		}
	case "tool_call_update":
		call, ok := d.calls.get(looseString(u.ToolCallID))
		if !ok {
			return
		}
		// A DEFERRED TOOL'S CALL OPENS AS `tool_call` and is named for the tool it
		// reaches once it starts (task_stop's, measured on 0.28.4).
		if name := looseString(meta.ToolName); call.seq == 0 && strings.TrimSpace(name) != "" {
			call.tool = name
		}
		if call.seq == 0 && qwenHasInput(u.RawInput) {
			d.flushSaid()
			d.opened(call, u.RawInput)
		}
		var made struct {
			Mode json.RawMessage `json:"executionMode"`
		}
		if wireObject(u.RawOutput) && wireAlias(u.RawOutput, &made) == nil {
			call.background = call.background || looseString(made.Mode) == "background"
		}
		d.spawns(looseString(u.ToolCallID), call, looseString(u.Status))
		switch looseString(u.Status) {
		case "completed":
			d.flushSaid()
			d.opened(call, nil)
			d.calls.take(looseString(u.ToolCallID))
			if task := qwenLeft(call.tool, u.RawOutput); task != "" {
				d.transcript.left(call.seq, task)
				return
			}
			code, printed := qwenExit(u.RawOutput)
			d.transcript.exited(call.seq, code, printed, qwenTook(meta.DurationMs))
			if meetToolOf(call.tool).hears {
				d.transcript.answeredInMeet(qwenContentText(u.Content))
			}
		case "failed":
			d.flushSaid()
			d.opened(call, nil)
			why := firstNonBlank(exitFailure(qwenExit(u.RawOutput)), qwenContentText(u.Content), "failed")
			d.transcript.failed(call.seq, why, qwenTook(meta.DurationMs))
			d.calls.take(looseString(u.ToolCallID))
		}
	}
}

// request follows one request's start and end, the main agent's, a subagent's or
// the memory's. One ended `cancelled` was cut off as the run ended, its answer
// never read; a refused or lost one ends an `error`, and is asked again or
// ends the run by itself.
func (d *qwenEvents) request(raw json.RawMessage) {
	var l qwenLifecycleWire
	if !wireObject(raw) || json.Unmarshal(raw, &l) != nil || looseString(l.Kind) != "request" {
		return
	}
	id := looseString(l.ExecutionID)
	switch {
	case id == "":
	case looseString(l.Phase) == "started":
		d.asked.put(id, struct{}{})
		if looseString(l.SubagentID) == "" {
			d.replyAsked(looseString(l.PromptID))
		}
	case looseString(l.Phase) == "ended" && looseString(l.Outcome) != "cancelled":
		d.asked.take(id)
		d.answered = d.answered || looseString(l.Outcome) == "success"
	}
}

// unanswered implements [unanswerer]: the helper's stream says so itself, up to
// a kill that cut it off (measured on 0.28.4).
func (d *qwenEvents) unanswered() bool { return d.asked.len() > 0 }

// noneAnswered implements [noneAnswerer].
func (d *qwenEvents) noneAnswered() bool { return !d.answered }

// opened writes call's line, once: Qwen Code opens a call before its input
// is known (`rawInput` empty) and states it on the update that starts it, so
// the line waits for the input, or for the result of a call that never said.
func (d *qwenEvents) opened(call *qwenCall, input json.RawMessage) {
	if call.seq != 0 {
		return
	}
	d.seq++
	call.seq = d.seq
	d.transcript.call(call.seq, call.tool, qwenToolSubject(input), input)
	if call.tool == qwenStopTool || call.tool == qwenSendTool {
		var asked struct {
			Task json.RawMessage `json:"task_id"`
		}
		if wireObject(input) && wireAlias(input, &asked) == nil {
			call.task = looseString(asked.Task)
		}
	}
}

// spawns follows a sub-agent by its calls: one that answered inline ended as its
// call did, its answer the call's result; one in the background works on
// ([qwenEvents.noticed]); one a message names works again; and one a stop call
// names was stopped by the main agent itself, whose turn goes on: Qwen Code opens
// none about it (measured on 0.28.4).
func (d *qwenEvents) spawns(id string, call *qwenCall, status string) {
	if status != "completed" && status != "failed" {
		return
	}
	switch {
	case call.tool == qwenAgentTool && (status == "failed" || !call.background):
		d.subagentEnds(id, false)
	case call.tool == qwenStopTool && status == "completed":
		for agent := range d.open.m {
			if qwenTaskOf(call.task, agent) {
				d.subagentDismissed(agent)
			}
		}
	case call.tool == qwenSendTool && status == "completed" && call.task != "":
		agent := call.task
		for id := range d.open.m {
			if qwenTaskOf(call.task, id) {
				agent = id
			}
		}
		d.subagentStarted(agent)
	default:
		return
	}
	d.mainAsks()
}

// noticed reads a notice about a background task: the one that opens the main
// agent's turn on it is the request its answer is in.
func (d *qwenEvents) noticed(source string, task json.RawMessage) {
	d.fresh = d.fresh || source == qwenNotified
	var t qwenTaskWire
	if wireAlias(task, &t) != nil {
		return
	}
	switch looseString(t.Kind) {
	case "shell", "monitor":
		d.commandEnded(looseString(t.TaskID), looseString(t.Status))
		return
	case qwenAgentTool:
	default:
		return
	}
	if source != qwenNotified {
		return
	}
	for agent := range d.open.m {
		if qwenTaskOf(agent, looseString(t.ToolUseID)) {
			d.subagentEnds(agent, false)
		}
	}
	d.mainAsks()
}

// qwenAsked reports whether prompt is one the run asked Qwen Code, which numbers them
// (`<session>########2`); a turn it opens itself, on a task's end or a scheduled fire,
// has a name there (`…########notification<uuid>`, `…########cron<ms>`, measured on
// 0.28.4 and 0.33.1).
func qwenAsked(prompt string) bool {
	_, number, ok := strings.Cut(prompt, "########")
	return ok && number != "" && strings.Trim(number, "0123456789") == ""
}

// commandEnded reads how a command a call left running ended, which two notices
// say and neither with its code: the first may come BEFORE THE CALL RETURNS, for
// a command that fails at once, and then the second settles it (measured on
// 0.28.4). What the model said before it stands before it.
func (d *qwenEvents) commandEnded(id, status string) {
	d.flushSaid()
	switch status {
	case "completed":
		d.transcript.ended(id, "")
	case "failed":
		d.transcript.ended(id, status)
	case "cancelled":
		d.transcript.cut(id)
	}
}

// countRequest adds one request's counts to the run's spend. INPUT HOLDS THE
// CACHE: inputTokens is the request's whole prompt, cachedReadTokens the part
// of it served from the cache (OpenAI's prompt_tokens and its cached share;
// measured under ACP on 0.28.4, where each request's context_usage total is its
// inputTokens, the cached prefix inside it). OUTPUT HOLDS THE THOUGHTS:
// outputTokens is the reply's whole count, reasoning included (OpenAI's
// completion_tokens; every request's totalTokens is its input and output
// alone), so thoughtTokens is never added to it.
func (d *qwenEvents) countRequest(raw json.RawMessage, spawned bool) {
	var u qwenUsageWire
	if wireAlias(raw, &u) != nil {
		return
	}
	input, cached := int(looseInt(u.InputTokens)), int(looseInt(u.CachedReadTokens))
	d.spend.input += max(0, input-cached)
	d.spend.cacheRead += max(0, cached)
	d.spend.output += max(0, int(looseInt(u.OutputTokens)))
	d.requests++
	if spawned {
		d.spawned++
	}
}

func (d *qwenEvents) resetAnswer() {
	d.answer.Reset()
	d.dropped, d.replies, d.from = 0, nil, 0
}

// qwenNoted is the answer, and what of it lay past its bound, as a person's
// note went in ([qwenEvents.noted]).
type qwenNoted struct {
	answer  string
	dropped int
}

// replyAsked notes a request of the main agent's for prompt, the turn's own. One that
// follows words of the same prompt with no call or note between asks again for a reply
// that was cut short, and what it says is a transcript entry of its own.
func (d *qwenEvents) replyAsked(prompt string) {
	d.flushSaid()
	at, opens := d.answer.Len(), prompt != d.prompt
	if opens {
		d.prompt = prompt
		d.past = d.stands && !qwenAsked(prompt) && strings.TrimSpace(d.answer.String()) != ""
	}
	switch {
	case d.past:
	case opens:
		d.replies, d.from = nil, at
	case at > d.from:
		d.replies = append(d.replies, at)
	}
}

// askedReplies implements [repliesAsked]: none of an answer past its bound,
// whose end is not held.
func (d *qwenEvents) askedReplies() askedReplies {
	if d.dropped > 0 {
		return askedReplies{}
	}
	answer, from := d.answer.String(), d.from
	out := askedReplies{before: answer[:from]}
	for _, at := range append(slices.Clone(d.replies), len(answer)) {
		if at > from {
			out.parts = append(out.parts, answer[from:at])
		}
		from = at
	}
	return out
}

// keepAnswer adds chunk to the answer within [sandbox.MaxFileBytes], counting
// what lies past it.
func (d *qwenEvents) keepAnswer(chunk string) {
	if d.dropped > 0 || d.answer.Len()+len(chunk) > sandbox.MaxFileBytes {
		d.dropped += len(chunk)
		return
	}
	d.answer.WriteString(chunk)
}

// flushSaid writes the assistant's text so far to the transcript as one entry.
func (d *qwenEvents) flushSaid() {
	if text := strings.TrimSpace(d.said.String()); text != "" {
		d.transcript.said(text)
	}
	d.said.Reset()
}

// Skipped counts a line past the stream's bound into the transcript.
func (d *qwenEvents) Skipped(line LongLine) {
	d.sawLine = true
	d.flushSaid()
	d.transcript.skip(line.Size, line.Bound)
	// A CHUNK'S USAGE FOLLOWS ITS TEXT (in `_meta`, the line's last field), so
	// the tail reads it, and a chunk whose tail shows none carries none.
	update := windowField(line.Head, "sessionUpdate", false)
	switch {
	case update == "agent_message_chunk" && bytes.Contains(line.Tail, []byte(`"usage":{`)):
		d.requests++
	case update == "" && bytes.Contains(line.Head, []byte(`"session/update"`)):
		d.undecided++
	}
}

// runSpend is the run's own spend, off its requests' counts: every request of
// a session the run started, which it spent alone ([runSpender]).
func (d *qwenEvents) runSpend() (runSpend, bool) { return d.spend, d.requests > 0 }

// reportedWindow is the window Qwen Code said it holds the run's model to
// (qwen/status/session/context_usage), 0 for none ([windowReporter]).
func (d *qwenEvents) reportedWindow() int64 { return d.window }

// Ended implements [Decoder]: the stream's end line.
func (d *qwenEvents) Ended() bool { return d.endSaid }

// Requests implements [Decoder]: the usage the driver writes for each step, one
// of a subagent the main agent waits for included. Measured against a stand-in:
// 31 for 31 on 0.28.4, where a 429 and a 500 it retried wrote none of their own;
// 17 of 22 on 0.31.1, the 5 of a subagent in the background left out, and none
// for a compression, a recall or an extraction. The run's record shows those 5
// ([QwenCode.agentRecord]).
func (d *qwenEvents) Requests() int { return d.requests }

// mainRequests implements [mainRequester]: a subagent's usage names the call
// that started it.
func (d *qwenEvents) mainRequests() int { return d.requests - d.spawned }

// InFlight implements [Decoder]: none, as Qwen Code's own maxSessionTurns
// stops before the next request (measured on 0.28.4: a cap of 3, 3 requests).
func (d *qwenEvents) InFlight() int { return 0 }

func (d *qwenEvents) Result() sandbox.Result {
	d.flushSaid()
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	text := strings.TrimSpace(d.answer.String())
	if d.dropped > 0 {
		kept, held := settledHead(d.answer.String())
		text = withNote(strings.TrimSpace(kept), fmt.Sprintf("(%s more of the answer not kept: past the %s "+
			"a run's answer is read to)", humanSize(int64(d.dropped+held)), humanSize(sandbox.MaxFileBytes)))
	}
	success := d.endSaid && d.stop == qwenEndTurn && d.cut == ""
	if !success && d.briefed != qwenEndTurn {
		// A FAILED RUN'S WORDS ARE ITS ERROR'S, but where its brief was answered
		// before a later turn failed.
		text = ""
	}
	res := sandbox.Result{Text: text, Success: success, SessionID: d.session,
		DeliveredRefs: deliveredRefs(text), Turns: d.requests}
	d.transcript.hand(&res)
	res.Scheduled, res.ScheduledMore = sandbox.BoundShells(d.scheduled)
	res.NotesKept, res.NotesKeptMore = sandbox.BoundShells(d.kept)
	res.Folded, res.FoldedMore = sandbox.BoundShells(d.firesFolded)
	res.Dropped, res.DroppedMore = sandbox.BoundShells(d.firesDropped)
	res.DroppedUnnamed = d.firesUnnamed
	if spend, ok := d.runSpend(); ok {
		res = spend.on(res)
	}
	if success {
		return res
	}
	switch {
	case !d.endSaid:
		res.Error = "the harness stopped before it reported how its run ended: its stream has no end line"
	case d.stop == qwenEndTurn:
		res.Error = "a UserPromptSubmit hook of the person's own kept a person's note from the model, and no turn of " +
			"the agent's carried on the work it stopped: " + d.cut
	default:
		res.Error = firstNonBlank(d.errText, qwenStopSaid(d.stop))
		res.StoppedAtCap = d.stop == qwenMaxTurns
		// THE LIMIT LINE WHERE THERE IS ONE, the provider's words for the 429,
		// else the end line: what the run's ending is classified by.
		res.Event = string(firstNonEmpty(d.limit, d.end))
		for _, s := range qwenContextSentences {
			res.ContextExhausted = res.ContextExhausted || strings.Contains(d.errText, s)
		}
	}
	return res
}

// firstNonEmpty is the first of lines that holds anything.
func firstNonEmpty(lines ...[]byte) []byte {
	for _, l := range lines {
		if len(l) > 0 {
			return l
		}
	}
	return nil
}

// qwenStopSaid is how a turn that did not finish ended, in a person's words.
func qwenStopSaid(stop string) string {
	switch stop {
	case "cancelled":
		return "the turn was cancelled before it finished"
	case qwenMaxTurns:
		return "the run reached its turn cap before it finished"
	case "":
		return "the harness reported its run ended with no stop reason"
	}
	return "the harness reported its turn stopped: " + stop
}

// qwenErrorText is the end line's error in words: the provider's details
// where Qwen Code relayed them, else its own message.
func qwenErrorText(raw json.RawMessage) string {
	var e qwenErrorWire
	if !wireObject(raw) || wireAlias(raw, &e) != nil {
		return ""
	}
	return firstNonBlank(looseString(e.Details), looseString(e.Message))
}

// qwenHasInput reports whether raw is a call's input with anything in it.
func qwenHasInput(raw json.RawMessage) bool {
	return wireObject(raw) && !bytes.Equal(bytes.TrimSpace(raw), []byte("{}"))
}

// qwenToolInput is the field each of Qwen Code's own tools takes its subject
// in, as in the harness it was forked from: run_shell_command its command,
// the file tools their file, the directory tools their directory, glob and
// grep their pattern, the web tools their query or URL.
type qwenToolInput struct {
	Command     json.RawMessage `json:"command"`
	FilePath    json.RawMessage `json:"file_path"`
	DirPath     json.RawMessage `json:"dir_path"`
	Path        json.RawMessage `json:"path"`
	Pattern     json.RawMessage `json:"pattern"`
	Query       json.RawMessage `json:"query"`
	URL         json.RawMessage `json:"url"`
	Description json.RawMessage `json:"description"`
}

// qwenToolSubject is what one call works on ([qwenInputSubject]), where its
// input has anything in it ([qwenHasInput]).
func qwenToolSubject(raw json.RawMessage) string {
	if !qwenHasInput(raw) {
		return ""
	}
	return qwenInputSubject(raw)
}

// qwenInputSubject is a call's subject field ([qwenToolInput]), or for a tool
// with none (an MCP server's) its input as compact JSON.
func qwenInputSubject(raw json.RawMessage) string {
	var in qwenToolInput
	if wireObject(raw) && wireAlias(raw, &in) != nil {
		in = qwenToolInput{}
	}
	if subject := firstNonBlank(looseString(in.Command), looseString(in.FilePath), looseString(in.DirPath),
		looseString(in.Path), looseString(in.Pattern), looseString(in.Query), looseString(in.URL),
		looseString(in.Description)); subject != "" {
		return subject
	}
	return compactInput(raw)
}

// qwenTook is a call's duration as its update states it.
func qwenTook(raw json.RawMessage) activityline.Took {
	if ms := looseInt(raw); ms > 0 {
		return activityline.Took{D: time.Duration(ms) * time.Millisecond, Known: true}
	}
	return activityline.Took{}
}

// qwenLeft is the task a finished call left its command running as, "" for one
// that left none: a background command's result says `Background shell bg_…
// started (pid 720).`, and a monitor's `Monitor started: … (mon_…)`, its own
// words for it before the id (measured on 0.28.4).
func qwenLeft(tool string, result json.RawMessage) string {
	said := looseString(result)
	if started, left := strings.CutPrefix(said, "Background shell "); left && tool == "run_shell_command" {
		id, _, _ := strings.Cut(started, " ")
		return id
	}
	if strings.HasPrefix(said, "Monitor started: ") && tool == "monitor" {
		return strings.TrimSuffix(said[strings.LastIndexByte(said, '(')+1:], ")")
	}
	return ""
}

// qwenExit is what the command of a shell's finished call exited with and
// printed, 0 for a call of any other tool.
func qwenExit(raw json.RawMessage) (code int, printed string) {
	var out struct {
		Type     json.RawMessage `json:"type"`
		ExitCode json.RawMessage `json:"exitCode"`
		Output   json.RawMessage `json:"output"`
	}
	if !wireObject(raw) || wireAlias(raw, &out) != nil || looseString(out.Type) != "shell_result" {
		return 0, ""
	}
	return int(looseInt(out.ExitCode)), withoutMiddle(looseString(out.Output), qwenLeftOut())
}

// qwenLeftOut is Qwen Code's line for the middle of an output past 32,000
// characters, of which it shows the first and last 16,000 (measured on 0.28.4).
var qwenLeftOut = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\n\[\.\.\. truncated for saved session preview; [^\n]+\n`)
})

// qwenContentText is a failed call's words: the text of its content blocks.
func qwenContentText(raw json.RawMessage) string {
	var blocks []struct {
		Content struct {
			Text json.RawMessage `json:"text"`
		} `json:"content"`
	}
	if len(raw) == 0 || raw[0] != '[' || wireDecode(raw, &blocks) != nil {
		return ""
	}
	var texts []string
	for _, b := range blocks {
		if t := looseString(b.Content.Text); t != "" {
			texts = append(texts, t)
		}
	}
	return strings.Join(texts, "\n")
}
