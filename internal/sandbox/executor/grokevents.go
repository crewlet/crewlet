package executor

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// grokEvent is the part of one line of Grok Build's `streaming-json` stream
// (2.0.15) this runner reads: `text {data}`, `tool_call {toolCallId, toolName,
// rawInput}` (the tool by its 1.0 name: run_terminal_command, read_file,
// spawn_subagent, use_tool), `tool_call_update {toolCallId, status, rawOutput,
// content}`, `usage {usage}`, `max_turns_reached`, `error {message}` and the
// run's `end {stopReason, sessionId, modelUsage}`. DECODED LOOSELY: a field a
// release retyped reads as zero, and the rest still read.
type grokEvent struct {
	Type       string          `json:"type"`
	Data       string          `json:"data"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	RawInput   json.RawMessage `json:"rawInput"`
	Status     *string         `json:"status"`
	Content    []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"content"`
	RawOutput  json.RawMessage `json:"rawOutput"`
	Usage      grokUsage       `json:"usage"`
	StopReason string          `json:"stopReason"`
	SessionID  string          `json:"sessionId"`
	Message    string          `json:"message"`
	// TaskID and ExitCode are a [grokShellMark] line's, whose Status says how its
	// command ended.
	TaskID   string          `json:"task_id"`
	ExitCode json.RawMessage `json:"exit_code"`
	// Agent is a [grokAgentMark] line's, whose Status says how it ended.
	Agent string `json:"agent"`
	// Said is a [grokSaidEvent] line's.
	Said       *string `json:"said"`
	ModelUsage map[string]struct {
		ModelCalls int `json:"modelCalls"`
	} `json:"modelUsage"`
}

// text is the first of e's content that says anything: what a call answered, or why
// it failed.
func (e grokEvent) text() string {
	for _, c := range e.Content {
		if strings.TrimSpace(c.Content.Text) != "" {
			return c.Content.Text
		}
	}
	return ""
}

// grokUsage is the counts on a `usage` line: 2.0.15 prints one before each
// response's calls, its counts zero, and one a turn carrying the turn's total,
// a subagent's turns their own lines (measured), so their sum is the run's,
// a background subagent's included. InputTokens is the prompt WITHOUT its
// cached part, which CacheRead counts, and OutputTokens the reply with its
// reasoning in it (measured: 1,000 prompt tokens with 400 cached read as 600
// and 400; 50 out with 20 reasoning as 50).
type grokUsage struct {
	InputTokens int `json:"input_tokens"`
	CacheRead   int `json:"cache_read_input_tokens"`
	CacheWrite  int `json:"cache_creation_input_tokens"`
	Output      int `json:"output_tokens"`
}

// The stop reasons of Grok Build's `end` (measured on 2.0.15): a run that ended
// on its own answer, one its turn cap stopped, and one cancelled, a run
// signalled to stop (SIGTERM mid-request or mid-call; its `end` then says
// usage_is_incomplete).
const (
	grokEndTurn   = "end_turn"
	grokCapped    = "max_turn_requests"
	grokCancelled = "cancelled"
)

// grokLimitWords are the words of a refusal Grok Build relays that name a spent
// plan or a rate limit, the grok profile's limit_markers (harnessprofile),
// which classify the run's limit report: its framing of a 402 ("Internal
// error: {"message": "API error (status 402 Payment Required): …"), and of a
// 429, whose code it writes first ("Some resource has been exhausted: Too many
// requests: rate limit exceeded…", measured on 2.0.15); and its own sentences
// (2.0.15's binary). A request past the model's context is not told: 2.0.15
// compacts on the refusal and fails "exceeded max retries" (measured).
var grokLimitWords = []string{"status 402 Payment Required", "Some resource has been exhausted", "Rate limited",
	"usage limit"}

// grokRecordMark is the type of the line a run's script adds to its stream
// once its harness exits, after which every line is one of the main session's
// record ([grokMainRecord]).
const grokRecordMark = "crewlet.main_record"

// grokMemoryMark is the type of the line a run's script adds to its stream
// where a memory-v2 Dream started in the run ([grokMemoryWritten]).
const grokMemoryMark = "crewlet.grok_memory"

// grokUnsavedMark is the type of the line a run's script adds to its stream
// where --memory-flush gave up on the turn's capture ([grokFlushSkipped]).
const grokUnsavedMark = "crewlet.grok_memory_unsaved"

// grokUnsavedNote is what the run's transcript says of a capture
// --memory-flush gave up on.
const grokUnsavedNote = "Grok Build gave up capturing this turn into its memory (--memory-flush), so no " +
	"observation of it was saved"

// grokMemoryOffMark is the type of the line a run's script adds to its stream
// where Grok kept its memory off for the session ([grokFlushSkipped]), `"why":
// "temp"` where the launch found Grok starting in a temporary directory.
const grokMemoryOffMark = "crewlet.grok_memory_off"

// grokMemoryOffNote and grokMemoryTempNote are what the run's transcript says
// of a run whose memory Grok kept off: by a setting, or for where it starts.
const (
	grokMemoryOffNote = "Grok Build kept its memory off for this run, as a setting of the box's or its " +
		"account's says, so it read none of the seat's memory and saved nothing to it"
	grokMemoryTempNote = "Grok Build kept its memory off for this run, as it does where it starts in a " +
		"temporary directory (under /tmp, /var/tmp or TMPDIR), as it does in this box's home, so it read none " +
		"of the seat's memory and saved nothing to it"
)

// grokEvents decodes a Grok Build run's stream ([Decoder]): its answer, the
// words of the main agent's last request that called no tool, off the main
// session's record the script adds after the mark ([grokMainRecord]), and off
// the stream only where it added none; how it ended, off its `end`, any
// `error` and the cap's event; the calls for its transcript; its spend and
// count, off the daemon log lines the script adds ([grokDaemon]).
type grokEvents struct {
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips

	// memory says the run's memory-v2 Dream ran, whose requests no count was
	// measured to hold ([grokMemoryWritten]).
	memory bool

	undecidedLines

	sawLine, sawEvent bool
	sessionID         string

	// prose is the model's words of the request in hand, answer the words of
	// the last request that made no call: the stream's, whose untagged lines
	// may be a subagent's.
	prose  strings.Builder
	answer string

	// marked says the script added the main session's record, recorded the
	// words of its last request since the run's brief that made no call.
	marked   bool
	recorded string
	// said is the last words of the turn the engine ended the run on, as Grok's Stop hook
	// was told them, nil where it ended none ([grokSaidEvent]): the run's answer, whatever
	// the record shows after them. shown is the message they are, once the record has it.
	said  *string
	shown string

	ended bool
	stop  string
	// turnDone is the script's word that the main agent's latest turn ended by itself
	// ([grokTurnDone]), and over that it ended the harness ([grokOver]).
	turnDone    bool
	over        bool
	capped      bool
	failure     string
	failureLine string
	limit       string

	calls peakMap[string, museCall]
	seq   int

	// spawns is each sub-agent the stream shows started, by its call
	// ([grokSpawned]), which the main session's record then follows
	// ([grokEvents.record]), and agents each one's latest call.
	spawns peakMap[string, grokSpawnCall]
	// delegated is whether the stream shows any started, since the record's
	// reading takes spawns, and passed whether a line of the record was past
	// the bound, so who was heard is not all read.
	delegated, passed bool
	agents            peakMap[string, string]
	// agentEnds is how each sub-agent left in the background ended, as the
	// script's lines say ([grokAgentMark]).
	agentEnds peakMap[string, string]
	subagentLedger
	backgroundShells

	// daemon is the run's requests off its daemon logs. spent is every
	// `usage` line's, a subagent's among them, untagged (measured on 2.0.15),
	// read where daemon holds no figure; modelCalls is the end's count;
	// spentLines whether any `usage` line was read.
	daemon     grokDaemon
	spent      grokUsage
	modelCalls int
	spentLines bool

	transcript transcriptLines
	following  bool
}

var (
	_ runSpender    = (*grokEvents)(nil)
	_ limitReporter = (*grokEvents)(nil)
)

// Entries implements [Decoder].
func (d *grokEvents) Entries(end bool) []string {
	d.following = true
	return d.transcript.take(end)
}

// Skipped implements [Decoder]. A record line past the bound may be a request
// that made a call, so it takes the answer back.
func (d *grokEvents) Skipped(line LongLine) {
	n, bound := line.Size, line.Bound
	if d.daemon.read && !d.marked {
		d.daemon.partial = true
		return
	}
	switch lineType(line) {
	case "":
		d.undecided++
	case "usage":
		d.skips.skip()
	case "tool_call":
		if windowField(line.Head, "title", false) == grokSpawn {
			d.spawning(windowField(line.Head, "toolCallId", false))
		}
	}
	if d.marked {
		d.recorded, d.passed = "", true
		return
	}
	d.transcript.skip(n, bound)
}

// Line implements [Decoder].
func (d *grokEvents) Line(line []byte) {
	trimmed := bytes.TrimSpace(line)
	switch {
	case len(trimmed) == 0:
		return
	case d.marked:
		d.record(line)
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokRecordMark+`"}`)):
		d.marked = true
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokMemoryMark+`"}`)):
		d.memory = true
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokUnsavedMark+`"}`)):
		d.transcript.add(activityline.Words(activityline.TagNote, grokUnsavedNote))
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokMemoryOffMark+`"}`)):
		d.transcript.add(activityline.Words(activityline.TagNote, grokMemoryOffNote))
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokMemoryOffMark+`","why":"temp"}`)):
		d.transcript.add(activityline.Words(activityline.TagNote, grokMemoryTempNote))
		return
	case bytes.Equal(trimmed, []byte(`{"type":"`+grokUsageMark+`"}`)):
		d.daemon.read = true
		return
	case d.daemon.read:
		d.daemon.line(trimmed)
		return
	}
	d.sawLine = true
	var e grokEvent
	if json.Unmarshal(line, &e) != nil || e.Type == "" {
		return
	}
	d.sawEvent = true
	switch e.Type {
	case "text":
		d.prose.WriteString(e.Data)
	case "usage":
		// A RESPONSE ENDS: its words, before any of its calls, are the answer
		// so far; a call after them takes it back.
		d.spentLines = true
		d.spend(e.Usage)
		d.flush()
	case "tool_call":
		d.flush()
		d.answer = ""
		d.started(e)
	case "tool_call_update":
		d.updated(e)
	case grokShellMark:
		d.commandEnded(e)
	case grokAgentMark:
		if e.Status != nil {
			d.agentEnds.put(e.Agent, *e.Status)
		}
	case grokOverEvent:
		d.over = true
	case grokTurnDone:
		d.turnDone = true
	case grokSaidEvent:
		d.said = e.Said
	case "max_turns_reached":
		d.capped = true
	case "error":
		d.flush()
		d.failure = firstNonBlank(e.Message, "the run failed")
		d.failureLine = boundedEvent(line)
		d.limit = ""
		for _, w := range grokLimitWords {
			if strings.Contains(e.Message, w) {
				d.limit = d.failureLine
			}
		}
		d.transcript.add(activityline.Words(activityline.TagError, d.failure))
	case "end":
		d.flush()
		d.ended, d.stop = true, e.StopReason
		if e.SessionID != "" {
			d.sessionID = e.SessionID
		}
		d.modelCalls = 0
		for _, u := range e.ModelUsage {
			d.modelCalls += u.ModelCalls
		}
	}
}

// flush ends the words of the request in hand: the answer so far, and its
// transcript's line.
func (d *grokEvents) flush() {
	if text := strings.TrimSpace(d.prose.String()); text != "" {
		d.transcript.said(text)
		if !d.following {
			d.answer = text
		}
	}
	d.prose.Reset()
}

// record reads a line of the main session's record after the mark, a
// message as the helper exports it: a brief of the run's (a prompt that is
// neither a hook's answer nor one of Grok's own) starts its answer over; a
// request that made a call takes it back, and one with words is it. GROK'S OWN
// IS NO BRIEF, so the answer before its notice that a sub-agent or a command
// ended stands until the turn on it gives one: a run interrupted before Grok
// opened that turn leaves the notice last (measured on 2.0.15 and 2.0.30). WHAT
// A REPLY PAST THE WORDS THE RUN WAS ENDED ON HEARD, the run did not: they are
// its answer.
func (d *grokEvents) record(line []byte) {
	var l grokRecordLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch {
	case l.User != nil && l.Hook == "":
		if len(l.User.Content) == 0 {
			break
		}
		words := l.User.Content[0].words()
		if l.Own {
			d.notified(words)
			break
		}
		d.recorded, d.shown = "", ""
		// A BRIEF: the record is the session's whole, and a sub-agent an earlier
		// run started, heard or cut, is none of this one's.
		if !strings.HasPrefix(words, grokFeedbackOpen) {
			d.subagentLedger, d.agents = subagentLedger{}, peakMap[string, string]{}
		}
	case l.Assistant != nil:
		var words strings.Builder
		called := false
		for _, p := range l.Assistant.Content {
			called = called || p.ToolCall != nil
			words.WriteString(p.words())
		}
		text := strings.TrimSpace(words.String())
		ends := !called && d.endedOn(text)
		if ends || d.shown == "" {
			d.mainAnswered()
		}
		if ends {
			d.shown = text
		}
		for _, p := range l.Assistant.Content {
			if p.ToolCall != nil && p.ToolCall.Name == grokRecordSpawn {
				d.spawned(p.ToolCall.ID)
			}
		}
		switch {
		case called:
			d.recorded = ""
		case text != "":
			d.recorded = text
		}
	}
}

// endedOn reports whether text is the message the engine ended the run on.
func (d *grokEvents) endedOn(text string) bool {
	return d.said != nil && text != "" && (text == strings.TrimSpace(*d.said) || grokSaidOf(*d.said, text))
}

// grokSaidCut is what Grok ends a message with that it told its hooks cut, past 32,768
// characters (measured on 2.0.15 and 2.0.30).
var grokSaidCut = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`… \[\+[0-9]+ chars\]$`)
})

// grokSaidOf reports whether text is the whole message said is the cut words of.
func grokSaidOf(said, text string) bool {
	cut := grokSaidCut().FindStringIndex(said)
	return cut != nil && strings.HasPrefix(text, strings.TrimRight(said[:cut[0]], "\ufffd \t\r\n"))
}

// The tool that starts a sub-agent, as Grok's stream names it and as its record
// does (measured on 2.0.15).
const (
	grokSpawn       = "spawn_subagent"
	grokRecordSpawn = "Task"
)

// grokUseTool is the tool a model calls an MCP server's tool through, naming it.
const grokUseTool = "use_tool"

// grokSpawned is how a sub-agent's call returned: not yet, with the sub-agent's
// end, or leaving it at work in the background, as one asked for does at once
// and a foreground one after 600 s (measured on 2.0.15).
type grokSpawned string

const (
	grokSpawnRunning    grokSpawned = ""
	grokSpawnDone       grokSpawned = "done"
	grokSpawnBackground grokSpawned = "background"
)

// grokSpawnCall is a sub-agent's call: how it returned, and the sub-agent it
// left at work.
type grokSpawnCall struct {
	how   grokSpawned
	agent string
}

// spawned follows a sub-agent the main agent's record shows it started: one
// whose call returned its end is heard by the reply after it, and one left in
// the background by the reply after its notice ([grokEvents.notified]).
//
// THE MAIN AGENT STOPS NONE: Grok offers its model no tool for it (the one its
// guide names, kill_command_or_subagent, is refused), and one that interrupts a
// sub-agent resumes it, by a call of its own that alone is told of its end, so
// the call before it is owed nothing (both measured on 2.0.15).
func (d *grokEvents) spawned(id string) {
	d.subagentStarted(id)
	call, _ := d.spawns.take(id)
	if call.how == grokSpawnDone {
		d.subagentEnds(id, false)
	}
	if call.agent == "" {
		return
	}
	if earlier, ok := d.agents.get(call.agent); ok {
		d.subagentDismissed(earlier)
	}
	d.agents.put(call.agent, id)
}

// notified reads the ends a notice of Grok's own names, each background task's
// by the call that started it.
func (d *grokEvents) notified(words string) {
	if !strings.HasPrefix(words, "<system_notification>") {
		return
	}
	for line := range strings.Lines(words) {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "tool_call_id: "); ok {
			d.subagentEnds(id, false)
		}
	}
}

// subagentsOnRecord implements [subagentsOnRecord]: its stream shows each
// start, and its main session's record who was heard.
func (d *grokEvents) subagentsOnRecord() bool { return d.delegated }

// subagentGap implements [subagentGapper]: unknown where the run started one
// and its script added no record, killed before it could, or one not all read.
func (d *grokEvents) subagentGap() types.SubagentGap {
	nested, told := d.nestedCut()
	switch {
	case nested || d.cutAgain():
		return types.SubagentCut
	case d.delegated && (!d.marked || d.passed || !told):
		return types.SubagentUnknown
	}
	return d.subagentLedger.subagentGap()
}

// subagentWorked implements [subagentWorker].
func (d *grokEvents) subagentWorked() bool {
	nested, _ := d.nestedCut()
	return nested || d.cutAgain() || d.subagentLedger.subagentWorked()
}

// nestedCut reports whether a sub-agent no call of the main agent's record
// started was cut at work in the background, and whether the script said how
// each of them ended: GROK WAITS FOR NONE A SUB-AGENT STARTED, and stops it as
// it leaves (measured on 2.0.15). One a compaction took out of the record is
// among them.
func (d *grokEvents) nestedCut() (cut, told bool) {
	told = true
	for _, call := range d.spawns.m {
		if call.how != grokSpawnBackground || !d.marked {
			continue
		}
		how, said := d.agentEnds.get(call.agent)
		told = told && said
		cut = cut || said && grokCut(how)
	}
	return cut, told
}

// cutAgain is whether the run's end stopped a background sub-agent its main agent
// had heard: one's own sub-agent's end wakes it to work again, and no line of the
// record says so (measured on 2.0.15).
func (d *grokEvents) cutAgain() bool {
	for agent, call := range d.agents.m {
		if _, open := d.open.get(call); !open {
			if how, said := d.agentEnds.get(agent); said && grokCut(how) {
				return true
			}
		}
	}
	return false
}

// grokCut is whether a sub-agent whose latest turn ended as how was stopped at
// work, "" being a turn that never ended.
func grokCut(how string) bool { return how == "" || how == "aborted" }

// spawning notes a sub-agent's call as the stream shows it.
func (d *grokEvents) spawning(call string) {
	d.spawns.put(call, grokSpawnCall{})
	d.delegated = true
}

// started notes a call's start and adds its line: the tool the model asked for,
// use_tool's by the name it gave.
func (d *grokEvents) started(e grokEvent) {
	if e.ToolName == grokSpawn {
		d.spawning(e.ToolCallID)
	}
	d.seq++
	tool := firstNonBlank(e.ToolName, "tool")
	var input struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	subject, given := compactInput(e.RawInput), e.RawInput
	if tool == grokUseTool && json.Unmarshal(e.RawInput, &input) == nil && input.ToolName != "" {
		tool, subject, given = input.ToolName, compactInput(input.ToolInput), input.ToolInput
	} else if s := kimiSubject(e.RawInput); s != "" {
		subject = s
	}
	if d.calls.len() < maxPendingCalls {
		d.calls.put(e.ToolCallID, museCall{seq: d.seq, tool: tool})
	}
	d.transcript.call(d.seq, tool, subject, given)
}

// shell notes the command a call's update says it left running in the
// background, and is its task, "" where it left none.
func (d *grokEvents) shell(e grokEvent) string {
	var out struct {
		Type    string `json:"type"`
		TaskID  string `json:"task_id"`
		Command string `json:"command"`
	}
	if json.Unmarshal(e.RawOutput, &out) != nil || out.Type != "BackgroundTaskStarted" {
		return ""
	}
	d.shellStarted(out.TaskID, out.Command)
	return out.TaskID
}

// commandEnded reads a [grokShellMark] line: how a command left running ended,
// where its file says.
func (d *grokEvents) commandEnded(e grokEvent) {
	if e.Status == nil {
		return
	}
	d.flush()
	switch *e.Status {
	case "succeeded":
		d.transcript.ended(e.TaskID, "")
	case "failed":
		d.transcript.ended(e.TaskID, firstNonBlank(exitFailure(int(looseInt(e.ExitCode)), ""), *e.Status))
	case "aborted":
		d.transcript.cut(e.TaskID)
		if d.shellRuns(e.TaskID) {
			d.shellStopped(e.TaskID, "")
		}
	}
}

// grokExit is what the command of a shell's finished call exited with and
// printed, 0 for a call of any other tool: Grok Build files one as completed
// whatever it exited with (measured on 2.0.15).
func grokExit(output json.RawMessage) (code int, printed string) {
	var out struct {
		Type    string `json:"type"`
		Code    int    `json:"exit_code"`
		Printed string `json:"output_for_prompt"`
	}
	if json.Unmarshal(output, &out) != nil || out.Type != "Bash" {
		return 0, ""
	}
	return out.Code, out.Printed
}

// grokSpawnEnd is how a sub-agent's call returned, off its final update: failed,
// as one past its own step limit is, or `SubagentCompleted`, with its end; any
// other completion left it at work.
func grokSpawnEnd(status string, output json.RawMessage) grokSpawnCall {
	var said struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	switch _ = json.Unmarshal(output, &said); {
	case status == "failed", status == "completed" && said.Type == "SubagentCompleted":
		return grokSpawnCall{how: grokSpawnDone}
	case status == "completed":
		_, named, _ := strings.Cut(said.Text, "\nsubagent_id: ")
		agent, _, _ := strings.Cut(named, "\n")
		return grokSpawnCall{how: grokSpawnBackground, agent: strings.Clone(agent)}
	}
	return grokSpawnCall{}
}

// grokServerSaid is what a server's tool answered a call, off its final update, whose
// `content` holds nothing of it (measured on 2.0.25).
func grokServerSaid(output json.RawMessage) string {
	var out struct {
		Output struct {
			Okay string `json:"OkayOutput"`
		} `json:"output"`
	}
	_ = json.Unmarshal(output, &out) // no such answer is none
	return out.Output.Okay
}

// updated adds a call's end: a final status's, `completed` or `failed`, its
// text the reason of one that failed. An update with no status is the call
// starting.
func (d *grokEvents) updated(e grokEvent) {
	if e.Status == nil {
		return
	}
	if _, ok := d.spawns.get(e.ToolCallID); ok {
		d.spawns.put(e.ToolCallID, grokSpawnEnd(*e.Status, e.RawOutput))
	}
	call, ok := d.calls.get(e.ToolCallID)
	if !ok {
		return
	}
	task := d.shell(e)
	switch *e.Status {
	case "completed":
		d.calls.take(e.ToolCallID)
		if task != "" {
			d.transcript.left(call.seq, task)
			return
		}
		code, printed := grokExit(e.RawOutput)
		d.transcript.exited(call.seq, code, printed, activityline.Took{})
		if meetToolOf(call.tool).hears {
			d.transcript.answeredInMeet(grokServerSaid(e.RawOutput))
		}
	case "failed":
		d.calls.take(e.ToolCallID)
		d.transcript.failed(call.seq, firstNonBlank(e.text(), "the call failed"), activityline.Took{})
	}
}

// spend adds u to the run's spend.
func (d *grokEvents) spend(u grokUsage) {
	d.spent.InputTokens += u.InputTokens
	d.spent.CacheRead += u.CacheRead
	d.spent.CacheWrite += u.CacheWrite
	d.spent.Output += u.Output
}

// daemonFigure reports whether the daemon lines are the run's whole spend and
// count: the script added them, each read, and none missing where the stream
// shows a request answered (a log not where the run reads it).
func (d *grokEvents) daemonFigure() bool {
	return d.daemon.read && !d.daemon.partial && (d.daemon.seen.len() > 0 || d.spent == grokUsage{})
}

// runSpend is the run's own spend ([runSpender]): its daemon lines'
// ([grokDaemon]), else, a lower bound, every `usage` line's, its subagents'
// included, the prompt not served from the cache as Grok states it, stated
// wherever a line was read; the session-title request, a compaction's and a
// memory capture's state no `usage` (measured on 2.0.15). Grok's `end` total omits a background
// subagent's and says `usage_is_incomplete`, so it is not read.
func (d *grokEvents) runSpend() (runSpend, bool) {
	if d.daemonFigure() {
		return d.daemon.spent, true
	}
	if !d.spentLines {
		return runSpend{}, false
	}
	u := d.spent
	return runSpend{input: u.InputTokens, cacheRead: u.CacheRead, cacheWrite: u.CacheWrite, output: u.Output}, true
}

// limitReport is the run's rate limit or spent plan line ([limitReporter]): its
// error, only where Grok's words name one.
func (d *grokEvents) limitReport() string {
	if d.recovered() {
		return ""
	}
	return d.limit
}

// recovered is whether a turn that failed is not how the run ended: a sub-agent's end
// opened another, and that one ended by itself, or the engine ended the run on one.
// GROK'S STOP HOOK, WHERE IT DOES, FIRES FOR NO TURN THAT FAILED OR WAS CAPPED (measured on
// 2.0.15 and 2.0.31), so any such turn came before the one it ended, or was opened past it.
func (d *grokEvents) recovered() bool { return d.failure != "" && (d.turnDone || d.said != nil) }

// Ended implements [Decoder]: the run's `end`, its turn cap's event, or an
// `error`, which 2.0.15 prints with no `end` after it (measured).
func (d *grokEvents) Ended() bool { return d.ended || d.capped || d.failure != "" || d.over }

// Requests implements [Decoder]: the run's daemon lines ([grokDaemon]), else
// the model calls its `end` counts, its main agent's and a foreground
// subagent's (measured on 2.0.15), none before it. The cap's count is the
// logs' read live ([Grok.storeRequests]), which a live count and the
// collection read in this one's place; this one is the result's turns alone.
func (d *grokEvents) Requests() int {
	if d.daemonFigure() {
		return d.daemon.seen.len()
	}
	return d.modelCalls
}

// InFlight implements [Decoder]: none, as Grok's own --max-turns stops before
// the next request (measured on 2.0.15: a cap of 3, 3 requests of its loop).
func (d *grokEvents) InFlight() int { return 0 }

// Result implements [Decoder]: the answer, and how the run ended.
func (d *grokEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	d.flush()
	text := strings.TrimSpace(d.answer)
	if d.marked {
		text = d.recorded
	}
	switch {
	case d.shown != "":
		text = d.shown
	case d.said != nil && *d.said != "" && !d.endedOn(text):
		text = strings.TrimSpace(*d.said)
	}
	// TURNS ARE THE PROVIDER CALLS (tokens.LaunchCalls), every agent's
	// ([grokEvents.Requests]); Grok's own `num_turns` counts the main agent's
	// alone.
	res := sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text),
		Turns: d.Requests()}
	d.transcript.hand(&res)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	over := d.over || d.recovered() || d.said != nil
	switch {
	case (d.capped || d.stop == grokCapped) && d.said == nil:
		res.Error = "the run reached its turn cap before it answered"
		res.StoppedAtCap = true
	case d.failure != "" && !d.recovered():
		res.Error = d.failure
		res.Event = d.failureLine
	// ENDED BY THE SCRIPT WITH ITS WORK DONE ([grokOver]), an `end` is that
	// end's, not the run's.
	case !d.ended && !over:
		res.Error = "the harness stopped before it reported how its run ended"
	case d.stop == grokCancelled && !over:
		res.Error = "the harness cancelled its run before it answered: it was signalled to stop"
	case d.stop != grokEndTurn && !over:
		res.Error = "the harness ended its run on " + firstNonBlank(d.stop, "no stop reason")
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	res.Limits = d.limitReport()
	return res
}
