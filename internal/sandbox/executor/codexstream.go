package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// codexRolloutEvent is the type of the lines a Codex run's script appends to
// its stream once the harness has exited: each one line of the session's
// rollout the run appended, of a kind the result reads (usage, model, window,
// limits), or a sub-agent's usage record ([codexSpawned]), wrapped as
// `{"type":…,"line":<the rollout line>}` ([codexScript]).
// `exec --json` carries none of them, and its turn.completed usage is the
// thread's running total, not the run's (measured on 0.171.0).
const codexRolloutEvent = "crewlet.rollout"

// codexLimitsEvent is the type of the limit report a Codex run's result
// carries ([sandbox.Result.Limits]), which the codex profile's
// `limit_reports` reads: the newest token_count.rate_limits the run's rollout
// lines held, each window keyed by its length in minutes and its use a
// fraction. Composed here because Codex writes its windows by position
// (primary, secondary) and its use in percent. An item, as `exec --json`
// writes each of its events, so its type sits at item.type, the profile's one
// event_type_path.
const codexLimitsEvent = "crewlet.codex_rate_limits"

// codexRetryNotice opens the error event Codex writes as it retries a
// request ("Reconnecting... 2/5 (…)", measured on 0.171.0).
const codexRetryNotice = "Reconnecting..."

// codexResentNotice matches the notice of a request of the main agent's that
// Codex lost part-way and sends again: a turn's, which its server logs too, or a
// compaction's of its own making, which nothing else says ([codexRetryLog]). A
// refused request's notice has the status's words in their place, and a
// connection never made says it waits for the network (measured on 0.171.0).
var codexResentNotice = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^Reconnecting\.\.\. \d+/\d+ \(stream disconnected before completion: `)
})

// lostRequest reports whether the stream says a request was lost ([requestLoser]).
func (d *codexEvents) lostRequest() bool { return d.resent }

// codexEvent is the part of one `exec --json` line this runner reads.
type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Error    *codexError     `json:"error"`
	Item     *codexItem      `json:"item"`
	Line     json.RawMessage `json:"line"`
	Rounds   int             `json:"rounds"`
	// Said is a [noteTurnEvent]'s note number, 0 on any other.
	Said int `json:"said"`
	// Spawned, Active and Undelivered are a [codexSubagentsEvent]'s.
	Spawned     *int `json:"spawned"`
	Active      int  `json:"active"`
	Undelivered int  `json:"undelivered"`
	// Model and Tokens are a [codexRequestEvent]'s, its thread ThreadID.
	Model  string       `json:"model"`
	Tokens *codexTokens `json:"tokens"`
	// Incomplete is one whose reply ended incomplete, its tokens not stated.
	Incomplete bool `json:"incomplete"`
	// Kept, Cut and By are a [codexHookKeptEvent]'s: what was kept from the model, whether
	// that ended the turn before its agent was done, and the hooks that kept it.
	Kept string          `json:"kept"`
	Cut  bool            `json:"cut"`
	By   []codexHookSaid `json:"by"`
}

// codexError is a turn.failed event's error.
type codexError struct {
	Message string `json:"message"`
}

// codexItem is an item.* event's item, loosely: a field retyped leaves the
// others read.
type codexItem struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Message   string          `json:"message"`
	Command   string          `json:"command"`
	Output    string          `json:"aggregated_output"`
	ExitCode  *int            `json:"exit_code"`
	Status    string          `json:"status"`
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    struct {
		Content json.RawMessage `json:"content"`
	} `json:"result"`
	Error   *codexError `json:"error"`
	Changes []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	} `json:"changes"`
}

// codexEvents decodes a Codex run's stream ([Decoder]): the items of its turn
// for the transcript, the last agent message as its answer, how its turn
// ended, and, once the run is over, the rollout lines its script appends.
type codexEvents struct {
	transcript transcriptLines
	// seq numbers the run's tool calls, and calls each started item's number.
	seq   int
	calls peakMap[string, int]
	// answer is the newest agent message: a turn's final answer is its last
	// (measured: a continued turn writes two).
	answer        string
	answerDropped int
	readBound     int
	threadID      string
	completed     bool
	failure       string
	lastError     string
	sawLine       bool
	following     bool
	// cut is the hook whose refusal of a person's note ended a turn before its agent was done,
	// "" once a later turn's agent answered; stopped is what left the run's turn without its model,
	// or stopped it, and stoppedBy the hook that did ([codexEvents.hookKept]).
	cut, stopped, stoppedBy string
	// capped is the round cap the helper marked a turn interrupted at, 0
	// where none ([codexCappedEvent]); interrupted says the run's rollout lines
	// record a turn aborted as interrupted; helperLost, that the helper ended
	// while Codex worked ([codexHelperLostEvent]).
	capped      int
	interrupted bool
	helperLost  bool
	// subagentsSaid is whether the script counted the run's sub-agent threads
	// ([codexSubagentsEvent]), subagentsWorking those still working as the run
	// ended, and subagentsUndelivered those whose result reached no request.
	subagentsSaid        bool
	subagentsWorking     int
	subagentsUndelivered int
	// beforeFurther is how the run stood before its newest further turn
	// ([codexFurtherEvent]) or note turn ([noteTurnEvent]); furtherFailed and
	// noteFailed say one failed, which leaves the run as it stood then; holdLost
	// that the app-server went with the work the run held ([holdLostEvent]).
	beforeFurther codexEnding
	furtherFailed bool
	noteFailed    bool
	holdLost      bool
	// notesKept is each person's note a hook kept from the model ([codexEvents.hookKept]), and
	// failedBy the hook that stopped the further or note turn that failed, "" for another cause.
	notesKept []string
	failedBy  string
	// noteOwed is the number of the note whose turn the script started and
	// Codex has not yet taken, and holdSaid the newest one whose turn it took
	// (turn.started): the note then in front of the agent ([sandbox.Result.HoldSaid]).
	// saidBefore is holdSaid as the latest note's turn found it, restored when
	// that turn fails: a note Codex dropped was never in front of the agent.
	noteOwed, holdSaid, saidBefore int
	// shells is the shells that ended with the run ([codexShellsEvent]).
	shells shellsSeen
	// resent says a request was lost and sent again ([codexResentNotice]).
	resent bool
	// upToDate is the marketplaces of the run's plugins that need no word of Codex's.
	upToDate codexUpToDate
	// responses is the model responses the run's rollout lines record
	// ([codexEvents.Requests]), counted as each line is fed, whatever the
	// rollout's bound kept of it; skippedResponses, those of lines past the
	// line bound, which name no turn the count can read.
	responses        codexResponses
	skippedResponses int
	undecidedLines
	// rollout is the rollout lines the script appended, each with its line
	// break, held to [codexEvents.bound]; rolloutDropped counts what was not.
	rollout        bytes.Buffer
	rolloutDropped int
	// asked is the requests the app-server logged that no rollout line fed
	// records ([codexAsked]): its memory's.
	asked codexAsked
	// memory is that the run keeps a memory of Codex's own.
	memory bool
	// memoryUncounted is [codexMemoryUncountedEvent].
	memoryUncounted bool
	// lost is the rollout lines that state a response's usage and were not
	// kept, past the bound, and lostSkipped those past the line bound that
	// state or may state one ([codexEvents.spendGap]).
	lost        codexResponses
	lostSkipped int
	// tornUsage is the rollout lines the script appended that came torn, so
	// did not decode, and may hold usage ([codexTornUsage]).
	tornUsage int
	// read is the rollout lines as read, once the result first asks
	// ([codexEvents.figures]); every line has been fed by then.
	read *codexRead
}

// codexRead is what [codexEvents.figures] read.
type codexRead struct {
	rollout codexRollout
	ok      bool
}

// bound is [codexEvents.readBound], or [sandbox.MaxFileBytes] where unset.
func (d *codexEvents) bound() int {
	if d.readBound > 0 {
		return d.readBound
	}
	return sandbox.MaxFileBytes
}

// Entries implements [Decoder].
func (d *codexEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	d.rollout.Reset()
	return d.transcript.take(end)
}

// Line implements [Decoder].
func (d *codexEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	saw := d.sawLine
	d.sawLine = true
	var ev codexEvent
	if json.Unmarshal(line, &ev) != nil {
		if !d.following && codexTornUsage(line) {
			d.tornUsage++
		}
		return
	}
	switch ev.Type {
	case "thread.started":
		d.threadID = ev.ThreadID
	case "item.started":
		d.started(ev.Item)
	case "item.completed":
		d.itemCompleted(ev.Item)
	case "turn.started":
		if d.noteOwed > 0 {
			d.holdSaid, d.noteOwed = max(d.holdSaid, d.noteOwed), 0
		}
	case "turn.completed":
		d.completed = true
	case "turn.failed":
		if ev.Error != nil {
			d.failure = firstNonBlank(ev.Error.Message, "the turn failed")
		} else {
			d.failure = "the turn failed"
		}
		d.transcript.add(activityline.Words(activityline.TagError, d.failure))
	case "error":
		// A retry notice, or the fatal error turn.failed repeats: said, and
		// read as the failure only where the turn says none and never off a
		// retry, which repeats the cause mid-way (a 401 is retried five times,
		// measured on 0.171.0).
		if !strings.HasPrefix(ev.Message, codexRetryNotice) {
			d.lastError = ev.Message
		}
		d.resent = d.resent || codexResentNotice().MatchString(ev.Message)
		d.transcript.add(activityline.Words(activityline.TagNote, ev.Message))
	case codexRolloutEvent:
		d.keepRollout(ev.Line)
	case codexRequestsEvent:
		d.asked = codexAsked{}
	case codexLoggedEvent:
		d.asked.relogged()
	case codexRequestEvent:
		d.asked.logged(ev)
	case codexCappedEvent:
		d.capped = max(ev.Rounds, 1)
	case codexFurtherEvent:
		d.beforeFurther, d.noteOwed = d.ending(), 0
	case noteTurnEvent:
		d.beforeFurther, d.noteOwed, d.saidBefore = d.ending(), max(ev.Said, 0), d.holdSaid
	case codexFurtherFailedEvent:
		d.failedBy = d.stoppedBy
		d.restore(d.beforeFurther)
		d.furtherFailed = true
	case noteTurnFailedEvent:
		d.failedBy = d.stoppedBy
		d.restore(d.beforeFurther)
		d.noteFailed, d.holdSaid, d.noteOwed = true, d.saidBefore, 0
	case codexHookKeptEvent:
		d.hookKept(ev)
	case codexPluginsEvent:
		d.sawLine = saw // the script's, before Codex started
		d.pluginsBrought(line)
	case codexServerUnknownEvent:
		d.transcript.add(activityline.Words(activityline.TagNote, codexServerUnknownWords+ev.Message))
	case holdLostEvent:
		d.holdLost = true
		d.transcript.add(activityline.Words(activityline.TagError, codexHoldLostWords))
	case codexSubagentsEvent:
		if ev.Spawned != nil {
			d.subagentsSaid, d.subagentsWorking, d.subagentsUndelivered = true, ev.Active, ev.Undelivered
		}
	case codexShellsEvent:
		d.shells.line(line)
	case codexHelperLostEvent:
		d.helperLost = true
		d.transcript.add(activityline.Words(activityline.TagError, codexHelperLostWords))
	case codexMemoryUncountedEvent:
		d.memoryUncounted = true
	case codexHelperEndedEvent:
		d.transcript.add(activityline.Words(activityline.TagNote, codexHelperEndedWords))
	}
}

// started numbers a tool item as it starts and says its call, so a live
// reading shows a long command while it runs.
func (d *codexEvents) started(item *codexItem) {
	if item == nil || !codexToolItem(item.Type) {
		return
	}
	d.seq++
	d.calls.put(item.ID, d.seq)
	d.transcript.call(d.seq, codexToolName(item), codexSubject(item), codexGiven(item))
}

// itemCompleted reads a finished item: an agent message's words, a tool's
// result (its call too where its start was not seen), a warning.
func (d *codexEvents) itemCompleted(item *codexItem) {
	if item == nil {
		return
	}
	switch {
	case item.Type == "agent_message":
		text := strings.TrimSpace(item.Text)
		if text == "" {
			return
		}
		if !d.following {
			d.keepAnswer(text)
		}
		d.cut = "" // said of a turn that is over, so this one carried its work on
		d.transcript.said(text)
	case item.Type == "error":
		// A WARNING, never a failure (measured: a model's fallback metadata,
		// a reroute): the run goes on.
		if d.upToDate.repeats(item.Message) {
			return
		}
		d.transcript.add(activityline.Words(activityline.TagNote, item.Message))
	case codexToolItem(item.Type):
		seq, known := d.calls.take(item.ID)
		if !known {
			d.seq++
			seq = d.seq
			d.transcript.call(seq, codexToolName(item), codexSubject(item), codexGiven(item))
		}
		if why := codexItemFailure(item); why != "" {
			d.transcript.failed(seq, why, activityline.Took{})
			return
		}
		d.transcript.ok(seq, activityline.Took{})
		if meetToolOf(codexToolName(item)).hears {
			d.transcript.answeredInMeet(claudeResultText(item.Result.Content))
		}
	}
}

// codexToolItem reports whether an item type is a call the model made.
func codexToolItem(kind string) bool {
	switch kind {
	case "command_execution", "mcp_tool_call", "file_change", "web_search":
		return true
	}
	return false
}

// codexToolName is a tool item's tool, as Codex's hooks name it: the shell,
// a patch, or `mcp__<server>__<tool>`.
func codexToolName(item *codexItem) string {
	switch item.Type {
	case "command_execution":
		return "shell"
	case "file_change":
		return "apply_patch"
	case "mcp_tool_call":
		return mcpToolName(item.Server, item.Tool)
	}
	return item.Type
}

// codexSubject is what a tool item worked on: its command, the paths its
// patch changed, or its arguments compacted.
func codexSubject(item *codexItem) string {
	switch item.Type {
	case "command_execution":
		return item.Command
	case "file_change":
		paths := make([]string, 0, len(item.Changes))
		for _, c := range item.Changes {
			paths = append(paths, c.Path)
		}
		return strings.Join(paths, " ")
	}
	return compactInput(item.Arguments)
}

// codexGiven is the whole of what a tool item was given: its command, or a
// server's arguments; nothing for a patch, of which the stream names the paths
// and not what it changed in them.
func codexGiven(item *codexItem) []byte {
	if item.Type == "command_execution" {
		return []byte(item.Command)
	}
	return item.Arguments
}

// codexItemFailure is why a finished tool item failed, "" for one that did not.
func codexItemFailure(item *codexItem) string {
	switch {
	case item.Error != nil && item.Error.Message != "":
		return item.Error.Message
	case item.ExitCode != nil && *item.ExitCode != 0:
		return exitFailure(*item.ExitCode, item.Output)
	case item.Status == "failed":
		return firstNonBlank(item.Output, "failed")
	}
	return ""
}

// keepAnswer holds text as the run's answer, within [codexEvents.bound].
func (d *codexEvents) keepAnswer(text string) {
	d.answer, d.answerDropped = text, 0
	if len(text) > d.bound() {
		kept, _ := settledHead(text[:d.bound()])
		d.answer = strings.TrimSpace(kept)
		d.answerDropped = len(text) - len(d.answer)
	}
}

// keepRollout holds one appended rollout line for the result's figures,
// within [codexEvents.bound]; a live reading holds none.
func (d *codexEvents) keepRollout(line json.RawMessage) {
	if d.following || len(line) == 0 {
		return
	}
	var aborted struct {
		Type    string `json:"type"`
		Payload struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &aborted) == nil && aborted.Type == "event_msg" &&
		aborted.Payload.Type == "turn_aborted" && aborted.Payload.Reason == "interrupted" {
		d.interrupted = true
	}
	if id, ok := codexCompactionOf(line, line); ok {
		d.responses.compacted(id)
		return
	}
	d.responses.add(line)
	d.asked.record(line)
	if d.rolloutDropped > 0 || d.rollout.Len()+len(line)+1 > d.bound() {
		d.rolloutDropped += len(line) + 1
		d.lost.add(line)
		return
	}
	d.rollout.Write(line)
	d.rollout.WriteByte('\n')
}

// Skipped implements [Decoder].
func (d *codexEvents) Skipped(line LongLine) {
	d.sawLine = true
	d.transcript.skip(line.Size, line.Bound)
	switch lineType(line) {
	case codexRolloutEvent:
		response, undecided := codexRolloutSkipped(line)
		if response {
			d.skippedResponses++
		}
		if undecided {
			d.undecided++
		}
		if response || undecided {
			d.lostSkipped++
		}
	case "":
		d.undecided++
	}
}

// codexRolloutSkipped is whether a rollout line the script appended
// ([codexRolloutEvent]), past the bound, is a response, or may be one the count
// cannot read. A ROLLOUT LINE NAMES ITS KIND AT ITS HEAD; a token_usage_record
// is ids and numbers alone, so its kind and usage are in one window or the other.
func codexRolloutSkipped(line LongLine) (response, undecided bool) {
	switch {
	case !inEither(line, `"token_usage_record"`) && !bytes.Contains(line.Head, []byte(`"payload"`)):
		return false, true
	case inEither(line, `"type":"token_usage_record"`) && inEither(line, `"usage":{`):
		return true, false
	}
	return false, false
}

// codexTornUsage reports whether line, one that did not decode, is a rollout
// line the script appended ([codexRolloutEvent]) that may hold usage: torn
// mid-write (Codex killed while a thread, a sub-agent's included, wrote it),
// which grep ends with a newline all the same ([codexSpawned]). Only a
// token_usage_record holds usage ([codexResponseLine]), so a line torn before
// its kind may be one.
func codexTornUsage(line []byte) bool {
	inner, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte(`{"type":"`+codexRolloutEvent+`","line":`))
	if !ok {
		return false
	}
	kind := codexLineKind().FindSubmatch(inner)
	return kind == nil || string(kind[1]) == "token_usage_record"
}

// codexLineKind reads the kind a rollout line opens with ([codexRolloutKinds]).
var codexLineKind = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[{]"timestamp":"[^"]*","ordinal":[0-9][0-9]*,"type":"([a-z_]+)"`)
})

// figures is what the run's appended rollout lines say, and false where the
// script appended none or they do not read.
func (d *codexEvents) figures() (codexRollout, bool) {
	if d.read == nil {
		d.read = &codexRead{}
		if d.rollout.Len() > 0 {
			read, err := readCodexRollout(bytes.NewReader(d.rollout.Bytes()))
			d.read.rollout, d.read.ok = read, err == nil
		}
	}
	return d.read.rollout, d.read.ok
}

// runSpend implements [runSpender]: the turns the run's own rollout lines
// record, every one appended while it ran ([codexScript]), and what its server
// spent that none records ([codexAsked]).
func (d *codexEvents) runSpend() (runSpend, bool) {
	read, ok := d.figures()
	memory, asked := d.asked.unrecorded()
	switch {
	case ok && len(read.Turns()) > 0:
		return read.Usage().plus(memory).spend(), true
	case asked:
		return memory.spend(), true
	}
	return runSpend{}, false
}

// spendGap implements [spendGapper]: unknown where the rollout lines did not
// read, or a turn completed with none appended, but one a hook stopped before its
// first request ([codexEvents.unasked]); where lines that may state a
// response's usage were not kept, or came torn, cut, or unknown with no turn
// read at all; and cut where a request of its memory's may be uncounted.
func (d *codexEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	read, ok := d.figures()
	switch {
	case d.rollout.Len() > 0 && !ok:
		return types.SpendUnknown, types.SpendWhyRolloutUnread
	case d.completed && d.Requests() == 0 && !d.unasked():
		return types.SpendUnknown, types.SpendWhyNoResponse
	case d.lostResponses() > 0 && len(read.Turns()) == 0:
		return types.SpendUnknown, types.SpendWhyResponsesUnread
	case d.lostResponses() > 0:
		return types.SpendCut, types.SpendWhyResponsesUnread
	case d.tornUsage > 0 && len(read.Turns()) == 0:
		return types.SpendUnknown, types.SpendWhyRolloutLineTorn
	case d.tornUsage > 0:
		return types.SpendCut, types.SpendWhyRolloutLineTorn
	case d.furtherFailed && d.failedBy == "":
		// A FAILED TURN'S LAST REQUEST, a stream that broke, writes no
		// token_usage_record (0.171.0 writes one per response it completes). A turn
		// a hook stopped broke none.
		return types.SpendCut, types.SpendWhyDeliveryFailed
	case d.noteFailed && d.failedBy == "":
		return types.SpendCut, types.SpendWhyNoteTurnFailed
	case d.memoryUncounted, d.asked.uncounted(d.threadID, read.Model(), d.memory):
		return types.SpendCut, types.SpendWhyMemoryUncounted
	}
	return "", ""
}

// unasked reports that a hook stopped the run before its model was asked anything: nothing of
// the model's is on the stream.
func (d *codexEvents) unasked() bool { return d.stopped != "" && d.answer == "" && d.seq == 0 }

// subagentWorked implements [subagentWorker], by the script's count.
func (d *codexEvents) subagentWorked() bool { return d.subagentsWorking > 0 }

// codexEnding is what of a run's stream its answer and status are read off.
type codexEnding struct {
	answer                  string
	answerDropped           int
	completed               bool
	failure, lastError      string
	cut, stopped, stoppedBy string
}

// ending is how the run stands now.
func (d *codexEvents) ending() codexEnding {
	return codexEnding{answer: d.answer, answerDropped: d.answerDropped, completed: d.completed,
		failure: d.failure, lastError: d.lastError, cut: d.cut, stopped: d.stopped, stoppedBy: d.stoppedBy}
}

// restore puts the run back as e stood.
func (d *codexEvents) restore(e codexEnding) {
	d.answer, d.answerDropped, d.completed, d.failure, d.lastError = e.answer, e.answerDropped, e.completed,
		e.failure, e.lastError
	d.cut, d.stopped, d.stoppedBy = e.cut, e.stopped, e.stoppedBy
}

// codexDeliveryFailedWords is what a run whose further turn failed adds to its
// answer: the engine's turn to hand the main agent its sub-agents' results.
const codexDeliveryFailedWords = "(the turn that was to hand the main agent its sub-agents' results failed, " +
	"so this answer is the one it gave before them)"

// noteTurnFailedWords is what a run whose note turn failed adds to its answer.
const noteTurnFailedWords = "(the turn that was to give the main agent the engine's note failed, so this " +
	"answer is the one it gave before it)"

// codexServerUnknownWords begins what a held run's record says where a turn
// failed and codex-alive could not tell ([codexServerUnknownEvent]).
const codexServerUnknownWords = "a turn failed and whether Codex's app-server still served could not be " +
	"told, so the turn is read as failed on its own: "

// codexHoldLostWords is the error of a run whose app-server ended while it held
// work still running.
const codexHoldLostWords = "Codex's app-server ended while the run held work still running, so that work " +
	"was lost"

// subagentGap is the run's sub-agents' end ([sandbox.Result.SubagentGap]):
// cut where the script counted one still working as the run ended, or one
// whose result reached no model request (no further turn took it: the cap, a
// failed turn, an end); unknown where it counted none at all (the run killed
// before it could), a run that reported no thread excepted: it started none.
func (d *codexEvents) subagentGap() types.SubagentGap {
	switch {
	case d.subagentsWorking > 0, d.subagentsUndelivered > 0:
		return types.SubagentCut
	case !d.subagentsSaid && d.threadID != "":
		return types.SubagentUnknown
	}
	return ""
}

// codexRawWindow is the model's own window that a token_count's
// model_context_window states: Codex reports 95% of it (CODEX-MEASURE §16.4).
// Rounded down, so a window read is never above the model's; zero for none.
func codexRawWindow(reported int64) int64 {
	if reported <= 0 {
		return 0
	}
	return reported * 20 / 19
}

// reportedWindow implements [windowReporter]: the window Codex held the run's
// model to ([codexRawWindow]).
func (d *codexEvents) reportedWindow() int64 {
	read, ok := d.figures()
	if !ok {
		return 0
	}
	return codexRawWindow(read.ContextWindow())
}

// limitReport implements [limitReporter]: the run's newest plan limits as a
// [codexLimitsEvent] line, "" where its rollout lines carried none (an API
// key's run).
func (d *codexEvents) limitReport() string {
	read, ok := d.figures()
	if !ok {
		return ""
	}
	limits, ok := read.Limits()
	if !ok {
		return ""
	}
	return codexLimitsLine(limits)
}

// codexLimitsLine is limits as a [codexLimitsEvent] item: `reached` where a
// window is used up, naming it and its reset as `window` and `resets_at`; each
// window by its minutes, its use as a fraction and its reset in epoch seconds.
func codexLimitsLine(limits codexLimits) string {
	type window struct {
		Used     float64 `json:"used"`
		ResetsAt int64   `json:"resets_at,omitempty"`
	}
	type report struct {
		Type     string            `json:"type"`
		State    string            `json:"state"`
		Window   string            `json:"window,omitempty"`
		ResetsAt int64             `json:"resets_at,omitempty"`
		Windows  map[string]window `json:"windows"`
	}
	line := report{Type: codexLimitsEvent, State: "ok", Windows: map[string]window{}}
	for _, w := range []*codexLimitWindow{limits.Primary, limits.Secondary} {
		if w == nil || w.Window <= 0 || math.IsNaN(w.UsedPercent) {
			continue
		}
		key := strconv.FormatInt(int64(w.Window.Minutes()), 10)
		entry := window{Used: w.UsedPercent / 100}
		if !w.ResetsAt.IsZero() {
			entry.ResetsAt = w.ResetsAt.Unix()
		}
		line.Windows[key] = entry
		if w.UsedPercent >= 100 {
			line.State, line.Window, line.ResetsAt = "reached", key, entry.ResetsAt
		}
	}
	raw, err := json.Marshal(struct {
		Item report `json:"item"`
	}{line})
	if err != nil {
		return ""
	}
	return string(raw)
}

// Ended implements [Decoder]: the turn's end, `turn.completed` or
// `turn.failed`.
func (d *codexEvents) Ended() bool { return d.completed || d.failure != "" }

// Requests implements [Decoder]: the agents' steps, the model responses the
// rollout lines the script appends after Codex exits record less each that made
// a compaction's summary ([codexResponses]). exec --json's
// own stdout marks no response, so a stream cut before those lines counts none,
// and a run with no rollout lines never ended as a success anyway.
func (d *codexEvents) Requests() int { return d.responses.count() + d.skippedResponses }

// lostResponses is the responses the rollout lines not kept state, or may
// state, by the rule [codexEvents.Requests] counts them by: a sub-agent's
// only under one of the run's own turns, whose lines every line fed names.
func (d *codexEvents) lostResponses() int {
	return d.lost.own + d.lost.spawnedUnder(d.responses.turns) + d.lostSkipped
}

// InFlight implements [Decoder]: one. The note helper interrupts the turn
// once it goes on past the cap-th response, and Codex may have made the next
// request by then: measured on 0.171.0 with the per-run
// helper, a cap of 3 stopped after 3 requests in 14 runs of 20 and after 4 in 6.
func (d *codexEvents) InFlight() int { return 1 }

// codexResponseLine reports whether line, a rollout line, records one model
// response: a token_usage_record, which Codex writes as each response
// completes, a compaction's summary included, naming its response_id. Not a
// token_count: Codex writes one twice before an inline compaction and a zeroed
// one after it. Measured on 0.171.0 against a stand-in: 10 records for 10
// requests, 3 of them compactions inline on a custom provider and 3 remote on
// OpenAI's (16 token_counts for the inline 10); none for a 429 or a 500 it
// retried.
func codexResponseLine(line []byte) bool {
	_, ok := codexResponseOf(line)
	return ok
}

// codexResponseOf is the response line records ([codexResponseLine]): the
// turn it was made in, and the root thread's turn it ran under where a
// sub-agent made it, by the rule [codexRollout.take] reads the same record by.
func codexResponseOf(line []byte) (codexResponse, bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			TurnID     string          `json:"turn_id"`
			RootTurnID string          `json:"root_turn_id"`
			ResponseID string          `json:"response_id"`
			Usage      json.RawMessage `json:"usage"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "token_usage_record" || ev.Payload.ResponseID == "" ||
		!wireObject(ev.Payload.Usage) {
		return codexResponse{}, false
	}
	at := codexResponse{id: ev.Payload.ResponseID, turn: ev.Payload.TurnID}
	if root := ev.Payload.RootTurnID; root != "" && root != ev.Payload.TurnID {
		at.root = root
	}
	return at, true
}

// codexResponse is a response and where it was made: its turn, and root, the
// root thread's turn a sub-agent's ran under ("" for the root thread's own).
type codexResponse struct{ id, turn, root string }

// codexCompactedID matches the response a `compacted` line names; a text that
// quotes the key has its quotes escaped.
var codexCompactedID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`"compaction_response_id":"([^"]*)"`)
})

// codexCompactionOf is whether the rollout line opening with head and ending with
// tail ends a compaction ([codexCompactedOpens]), and the response that made its
// summary, "" where it names none.
func codexCompactionOf(head, tail []byte) (string, bool) {
	if kind := codexLineKind().FindSubmatch(head); kind == nil || string(kind[1]) != "compacted" {
		return "", false
	}
	id := codexCompactedID().FindSubmatch(tail)
	if id == nil {
		return "", true
	}
	return string(id[1]), true
}

// codexResponses counts the steps among a run's model responses, each under the
// turn its charge counts it under ([codexRollout.Usage]): every one its own
// thread made, and a sub-agent's only under one of the own thread's turns. A
// sub-agent's thread an earlier run spawned keeps that run's records in its
// rollout, which the script appends once the thread writes again, and they are
// that run's. A COMPACTION'S SUMMARY IS A RESPONSE AND NO STEP
// ([codexResponses.compacted]).
type codexResponses struct {
	own   int
	turns map[string]bool
	// under is each sub-agent response by the root turn it ran under.
	under map[string]int
	// newest is the response last counted, nil once a compaction took it.
	newest *codexResponse
}

// add counts line where it records a response, the order of the turns aside:
// a sub-agent's is held under its root turn until that turn is the run's.
func (c *codexResponses) add(line []byte) {
	if at, ok := codexResponseOf(line); ok {
		c.step(at)
	}
}

// compacted takes back the response a compaction's line names, or, where it
// names none, the thread's newest, which made the summary: a step the count is
// not sure of is never one too many.
func (c *codexResponses) compacted(id string) {
	at := c.newest
	if at == nil || id != "" && id != at.id {
		return
	}
	c.newest = nil
	if at.root == "" {
		c.own--
	} else {
		c.under[at.root]--
	}
}

// step counts one response.
func (c *codexResponses) step(at codexResponse) {
	c.newest = &at
	switch {
	case at.root == "":
		c.own++
		if c.turns == nil {
			c.turns = map[string]bool{}
		}
		c.turns[at.turn] = true
	default:
		if c.under == nil {
			c.under = map[string]int{}
		}
		c.under[at.root]++
	}
}

// count is the run's responses: its own, and its sub-agents' under its turns.
func (c *codexResponses) count() int { return c.own + c.spawnedUnder(c.turns) }

// spawnedUnder is c's sub-agent responses under one of turns.
func (c *codexResponses) spawnedUnder(turns map[string]bool) int {
	n := 0
	for root, k := range c.under {
		if turns[root] {
			n += k
		}
	}
	return n
}

// Result implements [Decoder].
func (d *codexEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	res := sandbox.Result{Text: d.answer, SessionID: d.threadID, DeliveredRefs: deliveredRefs(d.answer),
		SubagentGap: d.subagentGap(), HoldSaid: d.holdSaid}
	res = d.notesKeptOn(d.shells.on(res))
	if d.furtherFailed {
		res.Text = withNote(res.Text, turnFailedWords(codexDeliveryFailedWords, d.failedBy))
	}
	if d.noteFailed {
		res.Text = withNote(res.Text, turnFailedWords(noteTurnFailedWords, d.failedBy))
	}
	if d.answerDropped > 0 {
		res.Text = withNote(res.Text, fmt.Sprintf("(%s more of the answer not kept: past the %s a run's "+
			"answer is read to)", humanSize(int64(d.answerDropped)), humanSize(int64(d.bound()))))
	}
	res.Success = d.completed && d.failure == "" && d.answer != "" && !d.roundCapped() && !d.helperLost && !d.holdLost &&
		d.stopped == "" && d.cut == ""
	d.transcript.hand(&res)
	if !res.Success {
		res.Error = firstNonBlank(d.failure, d.lastError, "the harness produced no answer")
		// A SERVER GONE WITH THE RUN'S WORK is the cause of what failed after
		// it, a turn it cut short or the helper it left with no server, each
		// said in the transcript.
		switch {
		case d.roundCapped():
			res.Error, res.StoppedAtCap = d.cappedWords(), true
		case d.holdLost:
			res.Error = codexHoldLostWords
		case d.helperLost && d.failure == "":
			res.Error = codexHelperLostWords
		case d.stopped != "":
			res.Error, res.NoLimitExit = d.stopped, true
		case d.cut != "" && d.failure == "":
			res.Error, res.NoLimitExit = codexNoteCutWords+d.cut, true
		default:
			// By the kind the rollout records, never by the words, which open
			// otherwise where it was the summary that was refused.
			read, ok := d.figures()
			res.ContextExhausted = ok && read.outOfRoom
		}
	}
	return res
}

// codexHelperLostWords is what a run whose helper ended under it says.
const codexHelperLostWords = "the note helper ended while Codex worked, so the run's turn was interrupted " +
	"rather than left without its round cap, notes or skill loads"

// codexHelperEndedWords is what a run whose guard found its helper ended and
// its server gone says: only what the guard saw.
const codexHelperEndedWords = "the note helper ended, and Codex's app-server was gone when the guard found it"

// roundCapped reports that the run ended on its round cap: the helper marked
// it, and the rollout records the turn interrupted. An interrupt with no mark
// keeps its own cause.
func (d *codexEvents) roundCapped() bool { return d.capped > 0 && d.interrupted }

// cappedWords is what a run ended at its round cap says of its end.
func (d *codexEvents) cappedWords() string {
	return fmt.Sprintf("the run reached its round cap of %d model responses before it finished", d.capped)
}
