package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// kimiFrame is the part of one line of a Kimi run's stream that this runner
// reads: a KAP event the driver kept (`turn.*`, `item.*`, `context`), one of
// the driver's own (`crewlet.end`, `crewlet.refused`, `crewlet.turn_cap`,
// `crewlet.turn_refused`), or, after the script's mark, a `usage.record` of the
// session's wire.jsonl.
// DECODED LOOSELY: a field a
// release retyped reads as zero, and the rest still read.
type kimiFrame struct {
	Type   string   `json:"type"`
	TurnID string   `json:"turn_id"`
	Turn   kimiTurn `json:"turn"`
	Step   kimiStep `json:"step"`
	Item   kimiItem `json:"item"`
	// ItemID and Set are an `item.updated`'s: whose it is, and what it was
	// given.
	ItemID string `json:"item_id"`
	Set    struct {
		Input json.RawMessage `json:"input"`
	} `json:"set"`
	Max   int64           `json:"max_context_tokens"`
	Asked bool            `json:"asked"`
	Code  json.RawMessage `json:"code"`
	// Why is a `crewlet.refused` line's: why the driver's guard ended the run.
	Why string `json:"why"`
	// By is a `crewlet.note_kept` line's: the hook that kept a person's note
	// from the model, and what it said.
	By string `json:"by"`
	// At is a [kimiEngineEnd] line's: when the engine ended the run.
	At json.RawMessage `json:"at"`
	// PromptID is the prompt that opened a turn, in a [kimiTurnRefused] line and a
	// [kimiTurnPrompt]'s, and JobID the cron job whose fire a refused one was.
	PromptID string `json:"prompt_id"`
	JobID    string `json:"job_id"`
	// Stopped is how many sub-agents a [kimiTurnCapEvent] says are stopped at the cap by then.
	Stopped int `json:"stopped"`

	// A wire line's, after the script's mark: whose it is, a usage record's
	// figures and scope, and how a turn ended, with its error.
	AgentID    string     `json:"agentId"`
	Usage      kimiRecord `json:"usage"`
	UsageScope string     `json:"usageScope"`
	Reason     string     `json:"reason"`
	Error      *kimiError `json:"error"`
	// SubagentID is whose life a `subagent.` line tells ([kimiEvents.subagent]).
	SubagentID string `json:"subagentId"`
	// ParentCall, TaskID and Caller are a `subagent.spawned` line's: the call
	// that started it, its task's id, and the agent that made the call.
	ParentCall string `json:"parentToolCallId"`
	TaskID     string `json:"taskId"`
	Caller     string `json:"callerAgentId"`
	// Call, Tool, Tasks and Failed are the script's line's of a call that
	// concerns one, and of its result ([kimiTaskCall], [kimiTaskResult]).
	Call   string `json:"call"`
	Tool   string `json:"tool"`
	Tasks  string `json:"tasks"`
	Failed bool   `json:"failed"`
	// Task and Command are the shell the driver ended ([kimiShellStopped]).
	Task    string `json:"task"`
	Command string `json:"command"`
	// Info is the task a `task.terminated` line ends.
	Info struct {
		TaskID     string `json:"taskId"`
		Kind       string `json:"kind"`
		Command    string `json:"command"`
		AgentID    string `json:"agentId"`
		Status     string `json:"status"`
		StopReason string `json:"stopReason"`
		// Description is a sub-agent's, as its caller gave it, and ExitCode a
		// shell command's.
		Description string `json:"description"`
		ExitCode    int    `json:"exitCode"`
	} `json:"info"`
}

// kimiTurn is a KAP turn: its id, its steps, and how it ended.
type kimiTurn struct {
	TurnID    string     `json:"turn_id"`
	Steps     []kimiStep `json:"steps"`
	Outcome   string     `json:"outcome"`
	EndReason string     `json:"end_reason"`
	StartedAt string     `json:"started_at"`
	Error     *kimiError `json:"error"`
}

// kimiStep is one step of a turn: one model request.
type kimiStep struct {
	Index        int    `json:"index"`
	Outcome      string `json:"outcome"`
	FinishReason string `json:"finish_reason"`
}

// kimiError is a turn's error: its code (`provider.rate_limit`,
// `loop.max_steps_exceeded`, …), its name and its words.
type kimiError struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// kimiItem is one item of a turn: a user or assistant message, or a tool call
// with its input, output or error.
type kimiItem struct {
	Type      string          `json:"type"`
	ItemID    string          `json:"item_id"`
	StepIndex int             `json:"step_index"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	Outcome   string          `json:"outcome"`
	Output    json.RawMessage `json:"output"`
	Error     json.RawMessage `json:"error"`
	// TaskID is what a call left at work: a shell command, or a sub-agent.
	TaskID string `json:"task_id"`
}

// kimiRecord is one request's usage in the wire log: the prompt not served
// from the cache (inputOther), the cache's reads and writes, and the reply.
type kimiRecord struct {
	InputOther         int `json:"inputOther"`
	Output             int `json:"output"`
	InputCacheRead     int `json:"inputCacheRead"`
	InputCacheCreation int `json:"inputCacheCreation"`
}

// The turn errors read as a spent plan or rate limit and as the turn cap
// (2.7.2's error codes, measured). kimiQuotaSpent is a NAME: a used-up quota has
// been a class of its own since (2.10.2, measured), whose code,
// `provider.api_error`, is any failure's of the provider.
const (
	kimiRateLimit   = "provider.rate_limit"
	kimiQuotaSpent  = "APIProviderQuotaExhaustedError"
	kimiMaxSteps    = "loop.max_steps_exceeded"
	kimiMaxStepsEnd = "max_steps"
)

// kimiOverflow is the opening of a turn's error words where the conversation is
// past its model's context: a provider's 400 "exceeded model token limit" is
// APIContextOverflowError, the compaction Kimi then tries fails the same way,
// and the turn ends on `compaction.failed` with "APIContextOverflowError: <the
// provider's words>" (measured on 2.7.2). The code names no reason of its own.
const kimiOverflow = "APIContextOverflowError"

// decodeKimiFrame decodes one line, false where it is no JSON object of a type.
func decodeKimiFrame(line []byte) (kimiFrame, bool) {
	var f kimiFrame
	if err := json.Unmarshal(line, &f); err != nil {
		// A LINE OF ANOTHER SHAPE IS STILL ITS TYPE, and whose: a sub-agent's
		// failure states its error as words, where a turn's is an object.
		var typed struct {
			Type       string `json:"type"`
			SubagentID string `json:"subagentId"`
		}
		if json.Unmarshal(line, &typed) != nil || typed.Type == "" {
			return kimiFrame{}, false
		}
		return kimiFrame{Type: typed.Type, SubagentID: typed.SubagentID}, true
	}
	return f, f.Type != ""
}

// kimiEvents decodes a Kimi run's stream ([Decoder]): its answer, the last
// assistant message's text; how it ended, off its last turn and the driver's
// `crewlet.end`; its calls for the transcript; its model requests, a turn's
// steps; its window; and, after the script's mark ([kimiUsageMark]), the
// run's own usage.
type kimiEvents struct {
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips

	undecidedLines

	sawLine, sawEvent bool

	// answer is the text of the last step's assistant messages, step the
	// step it is of.
	answer, step string

	// last is the turn that ended last, lastLine its line; turns how many
	// turns ended.
	last     kimiTurn
	lastLine string
	turns    int

	// limit is the last rate limit's or used-up quota's line in the session's
	// record ([limitReporter]), failed the last failed turn's.
	limit, failed string

	// ended is whether the driver's `crewlet.end` was read, asked whether it
	// was asked to end, and code its exit code.
	ended, asked bool
	code         int

	// capped is whether the driver cut the run's work at its turn cap
	// ([kimiTurnCapEvent]), and stopped the sub-agents it stopped there.
	capped  bool
	stopped int

	// turnedAway is each prompt whose turn the driver refused ([kimiTurnRefused]), and
	// turnedJobs the cron jobs whose fires were among them; refusedTurns is those turns as
	// the events name them, opener the newest turn's first item and its turn, and
	// refusing whether the record is at one of the main agent's.
	turnedAway, turnedJobs, refusedTurns map[string]bool
	opener                               struct{ turn, prompt string }
	refusing                             bool

	// refused is why the driver's guard ended the run (`crewlet.refused`),
	// which fails it whatever its turns answered: a guard ending a run mid-turn
	// leaves the turn's earlier text as its answer.
	refused string
	// notesKept names each person's note a hook kept from the model
	// ([kimiNoteKept]), and keptTurn is the newest turn such a block opened
	// ([kimiHookKept]), whose hook's word is no answer.
	notesKept []string
	keptTurn  string

	// engineEnd is when the engine ended the run, in the box's milliseconds, 0 before
	// ([kimiEngineEnd]), and endTurn the newest turn begun since with no prompt of the
	// run's in it ([kimiEvents.afterEnd]), which answers only a run that had not
	// (unsaid).
	engineEnd int64
	endTurn   string
	unsaid    bool

	// steps is the most steps each turn was seen to make, a model request
	// each, by turn.
	steps map[string]int

	// calls is each running call's place in the transcript, 0 until its line is
	// written, and its tool.
	calls peakMap[string, museCall]
	seq   int

	// window is the least context window a `context` frame stated.
	window int64

	// marked is whether the script's usage mark was read, and spent what the
	// records after it state.
	marked bool
	spent  kimiRecord

	// made is the steps the records after the mark show the main agent
	// began, compacted its compactions, spawned its sub-agents' steps
	// ([kimiRequest]) and subCompacted their compactions.
	made, compacted, spawned, subCompacted int

	subagentLedger
	// agents is each sub-agent the records show started, by its id, reads each
	// call of the main agent's that asked for tasks' output, by the call's, and
	// dismissed the tasks an agent asked to stop.
	agents    peakMap[string, kimiAgent]
	reads     peakMap[string, string]
	dismissed peakMap[string, bool]
	// backgroundShells holds each shell the run's end killed: one no agent
	// stopped itself.
	backgroundShells
	// scheduled is each cron job the run added and did not delete, in the
	// order added ([kimiEvents.cron]), and scheduledMore how many more past
	// [kimiMaxCronJobs]; timedOut the first tasks Kimi's own time limit
	// stopped, named, and timedOutMore how many more.
	scheduled     []kimiCronJob
	scheduledMore int
	timedOut      []string
	timedOutMore  int

	transcript transcriptLines
	following  bool
}

var (
	_ runSpender     = (*kimiEvents)(nil)
	_ limitReporter  = (*kimiEvents)(nil)
	_ windowReporter = (*kimiEvents)(nil)
)

// Entries implements [Decoder].
func (d *kimiEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	return d.transcript.take(end)
}

// Skipped implements [Decoder]. A usage record whose scope its opening does
// not show is no undecided count: it is never a step, and the live tally drops
// it too ([kimiWireCount.Skipped]).
func (d *kimiEvents) Skipped(line LongLine) {
	d.transcript.skip(line.Size, line.Bound)
	switch lineType(line) {
	case "turn.updated":
		index, ok := windowInt(line.Head, "index", false)
		if turn := windowField(line.Head, "turn_id", false); ok && turn != "" {
			d.stepped(turn, kimiStep{Index: index})
		} else {
			d.undecided++
		}
	case "usage.record":
		if d.marked {
			d.skips.skip()
			switch agent := windowField(line.Head, "agentId", false); windowField(line.Head, "usageScope", false) {
			case "session":
				d.recorded(agent, false)
			case "turn":
				d.replied(agent)
			}
		}
	case "context.append_loop_event":
		// THE SCRIPT ADDS ONLY A STEP'S BEGINNING, one request.
		if d.marked {
			d.recorded(windowField(line.Head, "agentId", false), true)
		}
	case "":
		d.undecided++
	}
}

// Line implements [Decoder].
func (d *kimiEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	f, ok := decodeKimiFrame(line)
	if !ok {
		return
	}
	d.sawEvent = true
	if d.marked && kimiRequest(line) {
		d.recorded(f.AgentID, f.Type != "usage.record")
	}
	switch f.Type {
	case "turn.updated":
		d.stepped(f.TurnID, f.Step)
	case "turn.started":
		d.opener.turn, d.opener.prompt = f.Turn.TurnID, ""
		if at, err := time.Parse(time.RFC3339, f.Turn.StartedAt); d.engineEnd > 0 && err == nil && at.UnixMilli() >= d.engineEnd {
			d.endTurn, d.unsaid = f.Turn.TurnID, strings.TrimSpace(d.answer) == ""
		}
		if kimiHookKept(f.Turn) {
			d.keptTurn = f.Turn.TurnID
		}
	case "turn.ended":
		if !d.marked && kimiHookKept(f.Turn) {
			d.keptTurn = f.Turn.TurnID
			return
		}
		if d.marked {
			if f.Reason == "completed" {
				d.replied(f.AgentID)
				if f.AgentID == kimiMain && !d.refusing {
					d.mainFinished()
				}
			}
			d.recordEnded(f, line)
			return
		}
		if d.refusedTurns[f.Turn.TurnID] {
			return
		}
		for _, s := range f.Turn.Steps {
			d.stepped(f.Turn.TurnID, s)
		}
		d.turnEnded(f.Turn, line)
	case "item.started":
		if f.Item.Type == "tool_call" {
			d.started(f.Item)
		}
	case "item.updated":
		if _, open := d.calls.get(f.ItemID); open && len(f.Set.Input) > 0 {
			d.given(f.ItemID, "", f.Set.Input)
		}
	case "item.ended":
		d.item(f.TurnID, f.Item)
	case "context":
		if f.Max > 0 && (d.window == 0 || f.Max < d.window) {
			d.window = f.Max
		}
	case "crewlet.end":
		d.ended, d.asked, d.code = true, f.Asked, int(looseInt(f.Code))
	case "crewlet.refused":
		d.refused = firstNonBlank(d.refused, f.Why)
	case kimiEngineEnd:
		d.engineEnd = looseInt(f.At)
	case kimiNoteKept:
		d.notesKept = append(d.notesKept, f.By)
	case kimiShellStopped:
		d.shellStopped(f.Task, f.Command)
	case kimiTurnCapEvent:
		d.capped, d.stopped = true, max(f.Stopped, 0)
	case kimiTurnRefused:
		d.refuses(f.PromptID, f.JobID)
	case kimiTurnPrompt:
		if f.AgentID == kimiMain {
			d.refusing = d.turnedAway[f.PromptID]
		}
	case kimiUsageMark:
		d.marked = true
	case "subagent.spawned", "subagent.started", "subagent.completed", "subagent.failed", "subagent.cancelled",
		"task.terminated":
		if d.marked {
			d.subagent(f)
		}
	case "cron.add", "cron.delete":
		if d.marked {
			d.cron(line)
		}
	case kimiTaskCall:
		switch {
		case f.Tool == "TaskStop":
			d.dismissed.put(f.Tasks, true)
		case f.AgentID == kimiMain && slices.Contains(kimiReaders, f.Tool):
			d.reads.put(f.Call, f.Tasks)
		}
	case kimiTaskResult:
		if f.AgentID == kimiMain && !f.Failed {
			d.returned(f.Call)
		}
	case "usage.record":
		// ONLY AFTER THE MARK: the script adds the run's own records there.
		if d.marked {
			if f.UsageScope == "turn" {
				d.replied(f.AgentID)
			}
			u := f.Usage
			d.spent.InputOther += u.InputOther
			d.spent.Output += u.Output
			d.spent.InputCacheRead += u.InputCacheRead
			d.spent.InputCacheCreation += u.InputCacheCreation
		}
	}
}

// stepped notes that turn made at least s's index of steps, its steps
// numbered from one, each a model request.
func (d *kimiEvents) stepped(turn string, s kimiStep) {
	if s.Index <= d.steps[turn] || d.refusedTurns[turn] {
		return
	}
	if d.steps == nil {
		d.steps = map[string]int{}
	}
	d.steps[turn] = s.Index
}

// recorded notes one request agent's own record shows: a step's, or a
// compaction's, which answers no sub-agent and is no step; a sub-agent's
// compaction is spend alone.
func (d *kimiEvents) recorded(agent string, step bool) {
	switch {
	case agent != kimiMain && step:
		d.spawned++
	case agent != kimiMain:
		d.subCompacted++
	case step && d.refusing:
	case step:
		d.made++
		d.mainAsksHanded()
	default:
		d.compacted++
	}
}

// replied notes that agent's latest step was answered: by its usage, or its
// turn's end `completed`. ITS BEGINNING IS NO ANSWER: a step the model refused
// has one too, then no usage, and its turn ends `failed` (measured on 2.7.2).
func (d *kimiEvents) replied(agent string) {
	if agent == kimiMain && !d.refusing {
		d.mainReplied()
	}
}

// kimiTurnRefused is the driver's line for a turn of the main agent's that it cancels
// as it begins, by the prompt that opened it: one on work that ended, of a run whose
// agent has answered and whose turn cap leaves it no such turn, or one begun once the
// run was over (kimi_driver.js, opened). NONE OF THE RUN'S: neither its request, its
// words nor how it ended, though what it spent is the run's.
const kimiTurnRefused = "crewlet.turn_refused"

// kimiTurnPrompt is the script's line for the prompt a turn of the record began on
// ([kimiRecordLines]), by which its refused turns are known there.
const kimiTurnPrompt = "crewlet.turn_prompt"

// refuses notes the turn a prompt opened, or is about to, as one the driver refused.
// The line comes ahead of the turn's first item, or after it where the driver lost the
// session's events for a while.
func (d *kimiEvents) refuses(prompt, job string) {
	if prompt == "" {
		return
	}
	if d.turnedAway == nil {
		d.turnedAway, d.turnedJobs, d.refusedTurns = map[string]bool{}, map[string]bool{}, map[string]bool{}
	}
	d.turnedAway[prompt] = true
	if job != "" {
		d.turnedJobs[job] = true
	}
	if d.opener.prompt == prompt {
		d.refusedTurns[d.opener.turn] = true
		delete(d.steps, d.opener.turn)
	}
}

// kimiShellStopped is the type of the driver's line for a shell it ended: one that
// alone kept a sub-agent's answer back (kimi_driver.js, releaseAnswers), or one its
// server died before it said the end of (endLeft).
const kimiShellStopped = "crewlet.shell_stopped"

// kimiNoteKept is the driver's line for a person's note a hook kept from the
// model: the note was not delivered, and the run went on (kimi_driver.js,
// blocked).
const kimiNoteKept = "crewlet.note_kept"

// kimiEngineEnd is the driver's line once the engine ended a held run, before it
// stops the sub-agents the run left at work (kimi_driver.js, stopHeld).
const kimiEngineEnd = "crewlet.engine_end"

// kimiAskedPrefix opens the prompt_id of everything a run asks Kimi, and so its item's
// id: the brief, each note, each checkout's hand (kimi_driver.js). What opens a turn
// of Kimi's own, a task's end, a cron job's fire or a goal, has another id (measured
// on 2.7.2 and 2.11.1).
const kimiAskedPrefix = "crewlet-"

// afterEnd reports whether turn is one Kimi opened itself once the engine had ended
// the run, as it does to tell of a sub-agent that end stopped. NONE OF THE RUN'S WORK:
// its agent had answered and the run was over, so neither the turn's words nor how it
// ends is the run's. The driver judges the run's end so too (kimi_driver.js, afterEnd).
func (d *kimiEvents) afterEnd(turn string) bool { return d.endTurn != "" && turn == d.endTurn }

// kimiHookKept reports whether t is a turn a hook's block opened and ended:
// `blocked` before any step, its items the prompt and the hook's word (KAP's
// events on 2.7.2, testdata kimi/2.7.2/hook-blocked-note.json). No turn of the
// run's work, so neither its outcome nor its word is the run's.
func kimiHookKept(t kimiTurn) bool { return t.EndReason == "blocked" && len(t.Steps) == 0 }

// kimiReaders are the tools whose result can hold a task's output: one that only
// waits for a task says it ended, and one that stops it says so.
var kimiReaders = []string{"Read", "TaskOutput", "Bash", "Grep"}

// kimiAgent is how a sub-agent was started: by which call, as which task, and
// whether by a sub-agent.
type kimiAgent struct {
	call, task string
	nested     bool
}

// kimiStoppedByAgent is the reason on the end of a task an agent stopped itself
// and gave no reason for (measured on 2.7.2); one the run's end stopped says
// "Aborted by the user" or nothing.
const kimiStoppedByAgent = "Stopped by TaskStop"

// subagent reads one line of a sub-agent's life in its caller's record.
//
// KILLED BY ANYTHING BUT AN AGENT'S OWN CALL, its answer is lost: Kimi Code tells
// the main agent so, which replies once more (measured on 2.7.2), and that reply
// says nothing of the work cut.
func (d *kimiEvents) subagent(f kimiFrame) {
	agent, _ := d.agents.get(f.SubagentID)
	switch f.Type {
	case "subagent.spawned":
		d.agents.put(f.SubagentID, kimiAgent{call: f.ParentCall, task: f.TaskID, nested: f.Caller != kimiMain})
	case "subagent.started":
		d.subagentStarted(f.SubagentID)
	case "subagent.completed", "subagent.failed":
		if agent.nested {
			d.subagentHandedOn(f.SubagentID, false)
		} else {
			d.subagentEnds(f.SubagentID, false)
		}
	case "subagent.cancelled":
		d.subagentEnds(f.SubagentID, true)
	case "task.terminated":
		t := f.Info
		if t.Kind == "process" {
			d.commandEnded(t.TaskID, t.Status, t.ExitCode)
		}
		switch {
		case t.Status != kimiTimedOut:
		case len(d.timedOut) < sandbox.MaxShellsNamed:
			d.timedOut = append(d.timedOut, kimiTaskName(t.Kind, t.Description, t.Command, t.TaskID))
		default:
			d.timedOutMore++
		}
		// A TASK OF THE MAIN AGENT'S THAT ENDED ANOTHER WAY ENDS ITS SUB-AGENT
		// too, stopped unless it completed: one stopped by a `:cancel` naming it
		// ends `failed` ("Aborted by the user"), and the turn Kimi opens to tell
		// the main agent hears it (measured on 2.7.2).
		if t.Status != "killed" {
			if t.Kind == "agent" && f.AgentID == kimiMain && t.Status != "" {
				d.subagentEnds(t.AgentID, t.Status != "completed")
			}
			return
		}
		asked, _ := d.dismissed.get(t.TaskID)
		switch asked = asked || t.StopReason == kimiStoppedByAgent; {
		case t.Kind == "agent" && asked:
			d.subagentDismissed(t.AgentID)
		case t.Kind == "agent":
			d.subagentCut(t.AgentID)
		case t.Kind == "process" && !asked:
			d.shellStopped(t.TaskID, t.Command)
		}
	}
}

// commandEnded writes how a shell command left running ended, which the record
// alone says, with its code and none of what it printed: the notice Kimi opens a
// turn with has neither (measured on 2.7.2).
func (d *kimiEvents) commandEnded(id, status string, code int) {
	switch status {
	case "completed":
		d.transcript.ended(id, "")
	case "failed":
		d.transcript.ended(id, firstNonBlank(exitFailure(code, ""), status))
	case kimiTimedOut:
		d.transcript.ended(id, "timed out")
	default:
		d.transcript.cut(id)
	}
}

// kimiTimedOut is the status of a task Kimi's own time limit stopped: a
// sub-agent's (KIMI_SUBAGENT_TIMEOUT_MS, two hours) or a background shell's
// (600 seconds unless its call set another); read from 2.7.2's bundle.
const kimiTimedOut = "timed_out"

// kimiTaskName is how a run's report names a task: a sub-agent by its
// description, a shell by its command, either by its id where it has none.
func kimiTaskName(kind, description, command, id string) string {
	if kind == "process" {
		return "shell: " + firstNonBlank(command, id)
	}
	return "sub-agent: " + firstNonBlank(description, id)
}

// kimiCronJob is a cron job a run added: its id, and how its report names it.
type kimiCronJob struct{ id, name string }

// kimiMaxCronJobs is the most cron jobs a run's decoder keeps: Kimi refuses a
// session's 51st ("Cron job cap reached (max 50 per session)", 2.7.2's
// bundle), so a record past it is one Kimi did not write, its adds counted.
const kimiMaxCronJobs = 50

// cron reads one of the run's own `cron.add` or `cron.delete` lines: a job is
// pending from its add until a delete names it, which Kimi writes as the model
// deletes it and as a job that fires once has fired. KAP lists no job, so the
// main agent's record is the one place a job shows (measured on 2.7.2).
func (d *kimiEvents) cron(line []byte) {
	var c struct {
		Type string `json:"type"`
		Task struct {
			ID        string `json:"id"`
			Cron      string `json:"cron"`
			Prompt    string `json:"prompt"`
			Recurring bool   `json:"recurring"`
		} `json:"task"`
		IDs []string `json:"ids"`
	}
	if json.Unmarshal(line, &c) != nil {
		return
	}
	if c.Type == "cron.delete" {
		// A JOB WHOSE FIRE WAS REFUSED NEVER RAN: Kimi deletes a one-time job as it fires.
		d.scheduled = slices.DeleteFunc(d.scheduled, func(j kimiCronJob) bool { return slices.Contains(c.IDs, j.id) && !d.turnedJobs[j.id] })
		return
	}
	if c.Task.ID == "" {
		return
	}
	if len(d.scheduled) >= kimiMaxCronJobs {
		d.scheduledMore++
		return
	}
	when := "once"
	if c.Task.Recurring {
		when = "recurring"
	}
	d.scheduled = append(d.scheduled, kimiCronJob{id: c.Task.ID, name: c.Task.Cron + " (" + when + "): " + c.Task.Prompt})
}

// returned says a call of the main agent's came back: it hands over every ended
// sub-agent it started, and every one whose task's output it read.
//
// THE NOTICE OF A BACKGROUND END HANDS OVER NO ANSWER: it holds a path to it, and
// no word of it (measured on 2.7.2), so a main agent that never read it has
// heard it only once its turn after the notice ended by itself ([mainFinished]).
func (d *kimiEvents) returned(call string) {
	tasks, _ := d.reads.take(call)
	for id, a := range d.agents.m {
		if a.call == call || a.task != "" && slices.Contains(strings.Fields(tasks), a.task) {
			d.subagentHanded(id)
		}
	}
}

// subagentsOnRecord implements [subagentsOnRecord]: its main agent's wire.jsonl.
func (d *kimiEvents) subagentsOnRecord() bool { return true }

// subagentGap implements [subagentGapper]: unknown where the script added no
// record, killed before it could.
func (d *kimiEvents) subagentGap() types.SubagentGap {
	if !d.marked || d.made+d.compacted == 0 && d.requests() > 0 {
		return types.SubagentUnknown
	}
	return d.subagentLedger.subagentGap()
}

// requests is how many model requests the main agent's turns made.
func (d *kimiEvents) requests() int {
	n := 0
	for _, steps := range d.steps {
		n += steps
	}
	return n
}

// turnEnded notes a turn's end: the last one read is how the run ended, but for one
// that is none of its work ([kimiEvents.afterEnd]). A turn ended again (KAP corrects
// an ended turn by sending it once more) replaces itself.
func (d *kimiEvents) turnEnded(t kimiTurn, line []byte) {
	if !d.afterEnd(t.TurnID) {
		if t.TurnID != d.last.TurnID {
			d.turns++
		}
		d.last, d.lastLine = t, boundedEvent(line)
	}
	if t.Error != nil && t.Outcome == "failed" {
		d.transcript.add(activityline.Words(activityline.TagError, firstNonBlank(t.Error.Message, t.Error.Code)))
	}
}

// recordEnded notes a main-agent turn's end the script added from the
// session's record (`turn.ended`, its error's code at the top): the line a
// profile's limit and sign-in events read (the kimi-code profile's `in:
// record`), as the text phases read it off the same file.
func (d *kimiEvents) recordEnded(f kimiFrame, line []byte) {
	if f.AgentID != kimiMain || f.Error == nil {
		return
	}
	said := boundedEvent(line)
	if !d.refusing {
		d.failed = said
	}
	if f.Error.Code == kimiRateLimit || f.Error.Name == kimiQuotaSpent {
		d.limit = said
	}
}

// item reads one ended item: a message's words, a call's end.
func (d *kimiEvents) item(turn string, it kimiItem) {
	if d.opener.turn == turn && d.opener.prompt == "" {
		d.opener.prompt = it.ItemID
		if d.turnedAway[it.ItemID] {
			d.refusedTurns[turn] = true
		}
	}
	switch it.Type {
	case "assistant_message":
		text := strings.TrimSpace(it.Text)
		if text == "" {
			return
		}
		if !d.following && turn != d.keptTurn && !d.refusedTurns[turn] && (d.unsaid || !d.afterEnd(turn)) {
			step := fmt.Sprintf("%s:%d", turn, it.StepIndex)
			if step != d.step || d.answer == "" {
				d.answer, d.step = it.Text, step
			} else {
				d.answer += "\n\n" + it.Text
			}
		}
		d.transcript.said(text)
	case "user_message":
		if d.afterEnd(turn) && strings.HasPrefix(it.ItemID, kimiAskedPrefix) {
			d.endTurn = "" // a prompt of the run's opened or joined it: it answers that
		}
		if strings.HasPrefix(it.ItemID, kimiNotePrefix) {
			d.transcript.handed(it.Text)
		}
	case "tool_call":
		d.completed(it)
	}
}

// started notes a call as the model begins to write it, before anything says
// what it is given.
func (d *kimiEvents) started(it kimiItem) {
	if _, seen := d.calls.get(it.ItemID); !seen && d.calls.len() < maxPendingCalls {
		d.calls.put(it.ItemID, museCall{tool: it.Name})
	}
}

// given adds the call id's line, once, and returns its place: with the input
// Kimi Code states as the call starts running, or at the end of one that never
// did.
func (d *kimiEvents) given(id, tool string, input json.RawMessage) int {
	call, open := d.calls.get(id)
	if call.seq == 0 {
		d.seq++
		call = museCall{seq: d.seq, tool: firstNonBlank(call.tool, tool, "tool")}
		d.transcript.call(call.seq, call.tool, kimiSubject(input), input)
		if open {
			d.calls.put(id, call)
		}
	}
	return call.seq
}

// completed adds a call's end.
func (d *kimiEvents) completed(it kimiItem) {
	seq := d.given(it.ItemID, it.Name, it.Input)
	d.calls.take(it.ItemID)
	if it.Outcome != "failed" {
		if it.Name == kimiBash && it.TaskID != "" {
			d.transcript.left(seq, it.TaskID)
			return
		}
		d.transcript.ok(seq, activityline.Took{})
		if meetToolOf(it.Name).hears {
			d.transcript.answeredInMeet(looseString(it.Output))
		}
		return
	}
	why := firstNonBlank(errorText(it.Error), looseString(it.Output))
	d.transcript.failed(seq, firstNonBlank(exitFailure(kimiExit(it.Name, why)), kimiShown(why), "failed"), activityline.Took{})
}

// kimiBash is the tool that runs a command.
const kimiBash = "Bash"

// kimiShown is an answer without the words Kimi Code puts round one past 50,000
// characters, of which it shows the first 4,096 and the last 1,024 (measured on
// 2.7.2).
func kimiShown(answer string) string {
	words, shown, ok := strings.Cut(answer, "\n\n[preview: chars [0, ")
	if !ok || !strings.HasPrefix(words, "Tool output exceeded ") {
		return answer
	}
	_, shown, _ = strings.Cut(shown, "\n")
	return withoutMiddle(shown, kimiLeftOut())
}

// kimiLeftOut is its lines between the two.
var kimiLeftOut = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\n\n\[elided: chars [^\n]+\n\n\[preview: chars [^\n]+\n`)
})

// kimiExit is what the command of a Bash call Kimi Code says failed exited with
// and printed, 0 for a call of any other tool: it says the code on a line after
// what the command printed, the last but for the task it names where that was
// long, and has `Process exited with code 1` for what a command printed that
// printed nothing (measured on 2.7.2). READ OFF NO CALL IT SAYS WENT WELL, whose
// last line is the command's own.
func kimiExit(tool, said string) (code int, printed string) {
	const states = "Command failed with exit code: "
	said = strings.TrimSpace(said)
	at := strings.LastIndex("\n"+said, "\n"+states)
	if tool != kimiBash || at < 0 {
		return 0, ""
	}
	stated, after, _ := strings.Cut(said[at+len(states):], "\n")
	n, err := strconv.Atoi(strings.TrimSuffix(stated, "."))
	if err != nil || after != "" && !strings.HasPrefix(after, "\ntask_id: ") {
		return 0, ""
	}
	if printed = strings.TrimSpace(said[:at]); printed == "Process exited with code "+strconv.Itoa(n) {
		printed = ""
	}
	return n, kimiShown(printed)
}

// kimiSubject is a call's input as a transcript names it: the field that says
// what Kimi's tool acts on (Bash's command, Read's path, Grep's pattern,
// FetchURL's url, Agent's description), else the input as compact JSON.
func kimiSubject(raw json.RawMessage) string {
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

// runSpend is the run's own spend ([runSpender]): the records after the
// script's mark, every request of every agent, compactions included. Stated
// wherever the mark was read, a run that made no request spending nothing.
func (d *kimiEvents) runSpend() (runSpend, bool) {
	if !d.marked {
		return runSpend{}, false
	}
	u := d.spent
	return runSpend{input: u.InputOther, cacheRead: u.InputCacheRead, cacheWrite: u.InputCacheCreation,
		output: u.Output}, true
}

// limitReport is the line of the run's last rate limit or used-up quota
// ([limitReporter]): a turn's end in the session's record whose error is one
// ([kimiRateLimit], [kimiQuotaSpent]), in the service's words (a 429's body; not
// measured against Moonshot's service).
func (d *kimiEvents) limitReport() string { return d.limit }

// reportedWindow is the least context window the session stated
// ([windowReporter]): `max_context_tokens` of its `context` frames, the
// model alias's maxContextSize.
func (d *kimiEvents) reportedWindow() int64 { return d.window }

// Ended implements [Decoder]: a turn Kimi said ended, and the driver's
// `crewlet.end`, printed once the session it drives went idle.
func (d *kimiEvents) Ended() bool { return d.ended && d.turns > 0 }

// Requests implements [Decoder]: [kimiRequests] of its turns' steps
// ([kimiEvents.requests]) and the records the script adds ([kimiUsage]).
func (d *kimiEvents) Requests() int { return kimiRequests(d.requests(), d.made, d.spawned) }

// kimiRequests is a Kimi run's count, its collection's ([kimiEvents.Requests])
// and its live watch's ([Kimi.besideStream]) alike: the main agent's steps, the
// larger of those its stream showed and those its record began, and beside
// them its sub-agents' steps off their records; never a compaction's request,
// which is spend, not a step. The driver mirrors it
// (kimi_driver.js, requests) and MAY COUNT MORE, NEVER LESS: it takes each
// sub-agent's steps off its socket too, which the stream leaves out.
func kimiRequests(streamed, recorded, beside int) int { return max(streamed, recorded) + beside }

// modelCalls is the run's Turns ([sandbox.Result.Turns]): every model call,
// its steps and every agent's compactions, which are spend and no step.
func (d *kimiEvents) modelCalls() int { return d.Requests() + d.compacted + d.subCompacted }

// mainRequests implements [mainRequester]: the main agent's steps its turns
// showed, which the live watch takes the larger of with its record's.
func (d *kimiEvents) mainRequests() int { return d.requests() }

// InFlight implements [Decoder]: none, as Kimi Code's own step limit stops
// before the next request within a turn (measured on 2.7.2: a cap of 3, 3
// requests); where the driver held the run to its cap ([kimiTurnCapEvent]) one of the
// main agent's, Kimi's one request past its cancel, aborted, and one of each sub-agent
// it stopped; and one for each turn it refused, whose request the live count takes
// where it was answered before the cancel ([kimiWireCount]).
func (d *kimiEvents) InFlight() int {
	n := len(d.turnedAway)
	if d.capped {
		n += 1 + d.stopped
	}
	return n
}

// straggling implements [straggler]: one for each sub-agent the driver stopped at the
// cap, where the main agent's last turn ended there with its answer.
func (d *kimiEvents) straggling() int {
	if d.last.Outcome != "completed" {
		return 0
	}
	return d.stopped
}

// kimiTurnCapEvent is the line the driver adds to the stream as it cuts the run's
// work at its turn cap (kimi_driver.js, judged), again as it stops more there: a turn
// cancelled, which earlier turns, a goal's included, or a sub-agent brought on, or the
// sub-agents still at work as the main agent made its last request. Kimi sends one
// request more after a cancel and aborts it (measured on 2.7.2), so a run past its cap
// by that one is stopped at its cap. A RUN WHOSE LAST TURN COMPLETED ANSWERED, and was
// not: a sub-agent cut off there is marked ([kimiEvents.subagentGap]).
const kimiTurnCapEvent = "crewlet.turn_cap"

// Result implements [Decoder]: the answer, and how the run ended, off its last
// turn and the driver's end.
func (d *kimiEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	text := strings.TrimSpace(d.answer)
	res := sandbox.Result{Text: text, DeliveredRefs: deliveredRefs(text), Turns: d.modelCalls()}
	d.transcript.hand(&res)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	last := d.last
	switch {
	case d.refused != "":
		res.Error = d.refused
	case last.Error != nil && (last.Error.Code == kimiMaxSteps || last.EndReason == kimiMaxStepsEnd):
		res.Error = firstNonBlank(last.Error.Message, "the run reached its turn cap")
		res.StoppedAtCap = true
	case last.Outcome == "failed":
		res.Error = "the run's last turn failed"
		if last.Error != nil {
			res.Error = firstNonBlank(last.Error.Message, last.Error.Code, res.Error)
			res.ContextExhausted = strings.HasPrefix(last.Error.Message, kimiOverflow)
		}
		res.Event = firstNonBlank(d.failed, d.lastLine)
	case !d.ended:
		res.Error = "the harness stopped before it reported how its run ended"
	case d.asked:
		res.Error = fmt.Sprintf("the run was ended on request, and exited with status %d", d.code)
	case d.turns == 0:
		res.Error = "the harness ended its run before any turn of it ended"
	case d.capped && last.Outcome != "completed":
		res.Error = "the run reached its turn cap, every turn's requests counted together, a goal's included, and was " +
			"ended there with any sub-agent still at work"
		res.StoppedAtCap = true
	case last.Outcome != "completed":
		res.Error = fmt.Sprintf("the run's last turn ended %s", firstNonBlank(last.Outcome, "without an outcome"))
	case d.code != 0:
		res.Error = fmt.Sprintf("the harness exited with status %d", d.code)
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	res.Limits = d.limit
	jobs := make([]string, len(d.scheduled))
	for i, j := range d.scheduled {
		jobs[i] = j.name
	}
	res.Scheduled, res.ScheduledMore = sandbox.BoundShells(jobs)
	res.ScheduledMore += d.scheduledMore
	res.TimedOut, res.TimedOutMore = sandbox.BoundShells(d.timedOut)
	res.TimedOutMore += d.timedOutMore
	res.NotesKept, res.NotesKeptMore = sandbox.BoundShells(d.notesKept)
	return res
}
