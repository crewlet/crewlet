package executor

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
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

// Claude Code's stream-json, read into a transcript: one JSON object a line,
// `system`, `assistant` (`text`, `thinking`, `tool_use` blocks), `user`
// (`tool_result` blocks, `is_error` on a failure) and, last, `result` (how the
// run ended, its usage and cost). A subagent's lines carry its
// `parent_tool_use_id` and are activity like any other; the main thread's
// newest request is measured off the same lines ([claudeEvents.measure]).
//
// The transcript is OpenCode's shape ([activityline]), each call timed by the lines'
// own timestamps. Never thinking, nor a result's body but what others said in a meet
// ([meetTool.hears]); unknown types are skipped, and one system line shows, a hook's
// note ([claudeSteerSaid]).

// claudeEventWire is the part of one stream line this decoder reads: the
// result's keys ([claudeResultWire]), a system line's text and a message, each
// by its exact name and raw, in the line's own bytes ([wireAlias]), read loosely
// by type only where the line's type asks ([claudeEvents.Line]). Exact names, as
// Claude Code's own JSON.parse reads them ([threadDecoding]) and as a message's
// blocks are ([eachClaudeBlock]): encoding/json would take a key differing only
// in case for this one, and merge a message written twice, where a transcript
// reads the last.
type claudeEventWire struct {
	claudeResultWire
	// Content is a system line's text, read only on an informational line
	// ([claudeSteerSaid]); raw, because an unknown subtype may carry anything.
	Content json.RawMessage `json:"content"`
	// Message is an assistant or a user line's message ([claudeMessageWire]).
	Message json.RawMessage `json:"message"`
	// Timestamp is when the harness wrote an assistant or a user line: a
	// call's line and its result's time the call ([claudeEvents.took]).
	Timestamp json.RawMessage `json:"timestamp"`
	// ParentToolUseID is raw AS WRITTEN: null on a main-thread line, the
	// spawning call's id on a subagent's, and nil where the key is absent,
	// which is no main thread's ([claudeEvents.measure]).
	ParentToolUseID json.RawMessage `json:"parent_tool_use_id"`
	// Source and Agent are the guard's line's words ([claudeUnbridgedEvent]).
	Source json.RawMessage `json:"source"`
	Agent  json.RawMessage `json:"agent"`
	// TaskID, TaskType, Status and Patch are a task line's ([claudeEvents.task]).
	TaskID   json.RawMessage `json:"task_id"`
	TaskType json.RawMessage `json:"task_type"`
	// ToolUseID and Description are a `task_started` line's: the call that
	// started the task, and its words for it. Summary is how a task ended, in
	// words ([claudeTaskFailure]).
	ToolUseID   json.RawMessage `json:"tool_use_id"`
	Description json.RawMessage `json:"description"`
	Status      json.RawMessage `json:"status"`
	Patch       json.RawMessage `json:"patch"`
	Summary     json.RawMessage `json:"summary"`
	// HookEvent is the event a `hook_started` line's hook runs for, a sub-agent's
	// finish named apart (SubagentStop).
	HookEvent json.RawMessage `json:"hook_event"`
	// ToolUseResult is what a user line's call returned, as Claude Code itself
	// holds it ([claudeLeft]).
	ToolUseResult json.RawMessage `json:"tool_use_result"`
	// Name and Error are a `plugin_install` line's, of a marketplace, and Plugins and
	// PluginErrors the init event's ([claudePlugins]).
	Name         json.RawMessage `json:"name"`
	Error        json.RawMessage `json:"error"`
	Plugins      json.RawMessage `json:"plugins"`
	PluginErrors json.RawMessage `json:"plugin_errors"`
}

// claudeMessageWire is one line's message, each key raw: its content (blocks,
// or a plain string on a prompt such as a subagent's first message), and an
// assistant message's id and usage. The stream repeats both on every line of
// one message (a line per block), so a usage is counted once, by its id.
type claudeMessageWire struct {
	Content json.RawMessage `json:"content"`
	ID      json.RawMessage `json:"id"`
	Model   json.RawMessage `json:"model"`
	Usage   json.RawMessage `json:"usage"`
	// StopReason is null on an answer that streamed ([claudeEvents.unsaid]).
	StopReason json.RawMessage `json:"stop_reason"`
}

// claudeMessageOf is the message raw holds, its keys raw's own bytes
// ([wireAlias]); the zero message where raw is no object.
func claudeMessageOf(raw json.RawMessage) claudeMessageWire {
	var m claudeMessageWire
	if !wireObject(raw) || wireAlias(raw, &m) != nil {
		return claudeMessageWire{}
	}
	return m
}

// claudeUsage is one API call's tokens as the stream reports them: the
// uncached prompt, the cache's reads and writes, and the reply.
type claudeUsage struct {
	Input       int
	Output      int
	CacheRead   int
	CacheCreate int
}

// claudeUsageWire is a message's usage as its decode leaves it, each count
// raw ([looseUsage]).
type claudeUsageWire struct {
	Input       json.RawMessage `json:"input_tokens"`
	Output      json.RawMessage `json:"output_tokens"`
	CacheRead   json.RawMessage `json:"cache_read_input_tokens"`
	CacheCreate json.RawMessage `json:"cache_creation_input_tokens"`
}

// looseUsage is the usage raw holds, DECODED LOOSELY: a count that is no whole
// number reads as 0, the others as written, and a usage that is no object as
// no tokens.
func looseUsage(raw json.RawMessage) claudeUsage {
	var w claudeUsageWire
	if !wireObject(raw) || wireDecode(raw, &w) != nil {
		return claudeUsage{}
	}
	return claudeUsage{
		Input: int(looseInt(w.Input)), Output: int(looseInt(w.Output)),
		CacheRead: int(looseInt(w.CacheRead)), CacheCreate: int(looseInt(w.CacheCreate)),
	}
}

// claudeBlock is one content block, as the stream carries it and the session's
// record keeps it ([ReadTranscript]): ONE SHAPE, because they are one format
// and a second decoder is a second answer to what a block holds. Read a block
// at a time ([eachClaudeBlock]).
type claudeBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`

	// A tool_use block. Input is the call's input as written: the live
	// transcript names its subject ([claudeToolSubject]), a session's shows it whole.
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`

	// A tool_result block. Content is a string or blocks ([claudeResultText]):
	// the live transcript reads it for a failed call alone, a session's for all.
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// claudeBlockWire is each key a [claudeBlock] holds, by its exact name and raw,
// in the element's own bytes ([wireAlias]), read into the block by
// [claudeBlockWire.block].
type claudeBlockWire struct {
	Type      json.RawMessage `json:"type"`
	Text      json.RawMessage `json:"text"`
	ID        json.RawMessage `json:"id"`
	Name      json.RawMessage `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID json.RawMessage `json:"tool_use_id"`
	IsError   json.RawMessage `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// block is the block w holds, DECODED LOOSELY: a key of the wrong kind reads as
// its field's zero value, the rest as written.
func (w claudeBlockWire) block() claudeBlock {
	return claudeBlock{
		Type: looseString(w.Type), Text: looseString(w.Text),
		ID: looseString(w.ID), Name: looseString(w.Name), Input: w.Input,
		ToolUseID: looseString(w.ToolUseID), IsError: looseTrue(w.IsError), Content: w.Content,
	}
}

// eachClaudeBlock hands each block of content to each, in order, valid only
// while each runs ([wireAlias]), and returns the first error each returns,
// reading no block after it. Content that is no list (a prompt's string) has no
// blocks, and one that stops decoding part way none after the fault.
//
// A BLOCK AT A TIME ([eachElement]), by exact key names ([threadDecoding]: as
// Claude Code's JSON.parse, invalid UTF-8 or a lone surrogate as U+FFFD) and
// loosely by type ([claudeBlockWire.block]), never the whole list first: that
// holds 136 bytes per element before reading any, over a GiB at a 32 MiB line
// ([maxLineBytes]). An element that is no object is the zero block and still
// handed over, so a reader that checks its caller between blocks does so
// between every two.
func eachClaudeBlock(content json.RawMessage, each func(claudeBlock) error) error {
	var (
		wire    claudeBlockWire
		stopped error
	)
	// The walk's own error is no reader's: the blocks before it were read.
	_ = eachElement(content, func(element json.RawMessage, _ int) error {
		wire = claudeBlockWire{}
		if wireObject(element) && wireAlias(element, &wire) != nil {
			wire = claudeBlockWire{}
		}
		stopped = each(wire.block())
		return stopped
	})
	return stopped
}

// looseString is raw where it is a JSON string, else "" (absent, null, or a
// key a release retyped). The kind is read off the first byte, so a value of
// another kind is never decoded.
func looseString(raw json.RawMessage) string {
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var s string
	if wireDecode(raw, &s) != nil {
		return ""
	}
	return s
}

// looseTrue reports whether raw is JSON's true; anything else is false.
func looseTrue(raw json.RawMessage) bool { return string(raw) == "true" }

// looseInt is raw where it is a JSON number that is a whole int64, else 0
// (absent, another kind, a fraction or out of range). The kind is read off the
// first byte, so a value of another kind is never decoded.
func looseInt(raw json.RawMessage) int64 {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0
	}
	var n int64
	if wireDecode(raw, &n) != nil {
		return 0
	}
	return n
}

// looseFloat is raw where it is a JSON number a float64 holds, else 0 (absent,
// another kind or out of range), read off the first byte as [looseInt] is.
func looseFloat(raw json.RawMessage) float64 {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0
	}
	var f float64
	if wireDecode(raw, &f) != nil {
		return 0
	}
	return f
}

// claudeToolInput is the field each harness tool takes its subject in — Bash
// its command, Read, Edit and Write their file, NotebookEdit its notebook, Grep
// and Glob their pattern, WebFetch its URL, WebSearch its query, Task its
// description — each by its exact name and raw, read loosely ([claudeToolSubject]).
type claudeToolInput struct {
	Command      json.RawMessage `json:"command"`
	FilePath     json.RawMessage `json:"file_path"`
	NotebookPath json.RawMessage `json:"notebook_path"`
	Pattern      json.RawMessage `json:"pattern"`
	URL          json.RawMessage `json:"url"`
	Query        json.RawMessage `json:"query"`
	Path         json.RawMessage `json:"path"`
	Description  json.RawMessage `json:"description"`
}

// claudeEvents decodes one stream into a transcript, read whole or followed
// across reads ([Decoder]). The result itself is read apart
// ([ClaudeCode.Parse]), from the stream's last line.
type claudeEvents struct {
	transcript transcriptLines

	// ended is whether a `result` line was read ([claudeEvents.Ended]), resulted
	// whether the newest line is one, and idled whether it is one of a turn that asked
	// its model nothing, after another's ([claudeEvents.atEnd]).
	ended, resulted, idled bool

	// calls is each pending call by its id, so its result, in this read or a
	// later one, names it ([activityline]). A call is forgotten when its result
	// arrives, so the map holds only calls in flight; seq numbers the run's calls.
	calls peakMap[string, claudeCall]
	seq   int

	// requests is each assistant message id the stream named: one agent
	// step each, its lines repeating the id as the message grows
	// ([claudeEvents.Requests]).
	requests idSet
	// spawned is how many of requests a sub-agent made ([claudeEvents.mainRequests]).
	spawned int
	subagentLedger
	backgroundShells
	// idle is whether the main agent's turn ended, or its Stop hook began, and no
	// turn began since ([claudeEvents.mainBegins]).
	idle bool
	undecidedLines

	// own is the run's own spend, its results' per-model figures summed
	// ([claudeResult.sinceLastResult]); stated whether any result carried
	// them, unread whether one carried them unreadably ([claudeEvents.runSpend]).
	own            runSpend
	stated, unread bool
	// began is whether the harness's opening line was read, since whether a
	// request was answered with no result after it, and saved what its session's
	// own totals say the run spent, nil where they say nothing
	// ([claudeEvents.totals]), then totalsUnread where they were there to read.
	began, since, totalsUnread bool
	saved                      *runSpend
	// selected is whether the run's memory selector ran, whose request no
	// figure counts ([claudeMemorySelected]).
	selected bool
	// plugins is what the stream said of the run's plugins before it began.
	plugins claudePlugins

	// last is the input side of the main thread's newest request, 0 where
	// none since the start or since a line cleared it ([claudeEvents.measure]);
	// usage whether any assistant line carried a usage, main whether any was
	// the main thread's; cleared what the collection says once a line cleared
	// the figure ([claudeEvents.request]), its why empty where none did.
	last        int64
	usage, main bool
	// first is the run's first such request's input side, 0 where that one's
	// usage did not read ([sandbox.Result.FirstRequest]).
	first   int64
	cleared contextRead
	// subagent is whether any assistant line named a parent tool call: a
	// sub-agent's request, which a result's main-thread `usage` leaves out
	// ([claudeEvents.spendGap]).
	subagent bool

	// mainModel is the main thread's newest reply's model, by version
	// ([claudeVersionOf]), and window the context window the run's newest result
	// reported holding it to ([claudeEvents.reportedWindow]), 0 where none did.
	mainModel string
	window    int64

	// limits is the stream's last `rate_limit_event` line, verbatim
	// ([claudeEvents.limitReport]).
	limits string

	// retried is whether the main thread lost a request and sent it again
	// ([requestLoser]); a sub-agent's is the debug log's alone ([claudeLostLine]).
	// again is whether it sent any again, a refused one too ([resender]).
	retried, again bool
	// unsaid is whether the main thread made a request whose loss no `api_retry`
	// is known to say ([claudeEvents.statesLost]).
	unsaid bool
	// refused is each step auto mode's review refused the run and unjudged each
	// refused with no verdict on it, once, at most [maxPendingCalls] of either,
	// unjudgedCalls the calls of the second, and unreviewed why the run took
	// steps with no review ([claudeEvents.reviewed]).
	refused, unjudged []string
	unjudgedCalls     []string
	unreviewed        string
	// models is the models the assistant lines named, by version
	// ([claudeVersionOf]), at most [claudeResultModelsMax]: one the result names
	// and none did made a request the stream never showed ([claudeEvents.state]).
	// BY VERSION, since a line names the dated id the answer did and the result
	// the one asked for (measured on 2.1.310, 2.1.322 and 2.1.330).
	models map[string]bool
}

// measure reads one assistant line for the session's newest request
// ([sandbox.Result.LastRequest]): on a main-thread line (parent present and
// null) whose usage reads ([readUsage]), the input side — uncached input, cache
// reads and writes, summed as measure.go sums a capture's — is the newest figure
// where above zero. A message's lines repeat its input side, so the newest line
// of the newest message is the newest request's.
//
// NO EARLIER FIGURE STANDS FOR A LATER REQUEST: a main-thread usage that does not
// read may be the newest, so it clears the figure, as [claudeEvents.Skipped] and
// [claudeEvents.lost] do; no usage changes nothing. An ABSENT key is no main
// thread: every measured line carries it (2.1.310), so a release dropping it
// leaves jobs unmeasured, warned at [claudeEvents.request], never a subagent's.
func (d *claudeEvents) measure(parent, usage json.RawMessage) {
	if usage == nil {
		return
	}
	d.usage = true
	if !bytes.Equal(parent, jsonNull) {
		d.subagent = d.subagent || parent != nil
		return
	}
	opens := !d.main
	d.main = true
	var u threadUsage
	if err := readUsage(usage, &u); err != nil {
		d.last = 0
		d.cleared = contextRead{why: "the newest main-thread request's usage does not read: " + err.Error(),
			failed: true}
		return
	}
	if n := u.Input + u.CacheRead + u.CacheWrite; n > 0 {
		d.last, d.cleared = n, contextRead{}
		if opens {
			d.first = n
		}
	}
}

// request is what the newest main-thread request carried, as the stream
// reported it, or why there is no figure ([contextReader]). OWN ALWAYS: a run's
// stream reports its own process's requests, never an earlier job's.
func (d *claudeEvents) request() contextRead {
	switch {
	case d.last > 0:
		return contextRead{measure: sandbox.RequestMeasure{Tokens: d.last, Own: true}, first: d.first}
	case d.cleared.why != "":
		return d.cleared
	case d.usage && !d.main:
		return contextRead{why: "the stream's assistant lines carry a usage, and none says it is the main " +
			"thread's (parent_tool_use_id present and null): a release this build does not read", failed: true}
	}
	return contextRead{why: "the stream reports no main-thread request with a usage: the run made none"}
}

// runSpend is the run's own spend summed over every result its stream carried
// (each states only the calls since the one before), and whether any carried
// per-run figures (2.1.310 and later). NONE ONCE ONE RESULT'S FIGURES ARE UNREAD
// ([claudeResult.sinceLastResult]): the run is then charged by its result's
// figures for its session ([Runner.ownSpend]), never some calls and not the rest.
//
// OR WHAT ITS SESSION'S SAVED TOTALS GAINED ([claudeTotalsEvent]), where its last
// requests have no result, and where that is more: a memory extraction runs once
// the answer's result is printed, which counts its first request alone (measured
// on 2.1.358). ONE OF THE TWO, NEVER BOTH: each holds every agent's requests.
func (d *claudeEvents) runSpend() (runSpend, bool) {
	if d.saved != nil && (d.unresulted() || d.stated && !d.unread && d.saved.covers(d.own)) {
		return *d.saved, true
	}
	if d.unread {
		return runSpend{}, false
	}
	return d.own, d.stated
}

// spendGap is how the run's spend falls short of what it spent
// ([spendGapper]): cut where a result's per-model figures did not read, or a
// release states none and the run's sub-agents made requests, so the run is
// charged its result's main-thread `usage` alone; and, where its session saved no
// totals, as a harness killed outright leaves it: unknown where it started and no
// result line was read, which states every figure, and cut where requests
// followed its last one. Otherwise short where its memory selector ran, whose
// request neither a result nor the totals count.
func (d *claudeEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	if gap, why := d.figureGap(); gap != "" || !d.selected {
		return gap, why
	}
	return shortBy(spentOf(d), types.SpendWhyMemoryUncounted)
}

// figureGap is how the figure the run is charged by falls short of what its
// requests the figure counts spent ([claudeEvents.spendGap]).
func (d *claudeEvents) figureGap() (types.SpendGap, types.SpendGapWhy) {
	switch {
	case d.unresulted() && d.saved != nil:
		return "", ""
	case !d.ended && (d.began || d.requests.len() > 0):
		return types.SpendUnknown, types.SpendWhyNoResult
	case d.since && !d.unread:
		return types.SpendCut, types.SpendWhyNoResult
	case d.unread:
		return types.SpendCut, types.SpendWhyModelUsageUnread
	case !d.stated && d.subagent:
		return types.SpendCut, types.SpendWhySubagentsUnsaid
	case d.stated && d.totalsUnread:
		// What it asked after its last result, if anything, was theirs to say.
		return shortBy(d.own, types.SpendWhyUsageTotalUnread)
	}
	return "", ""
}

// unresulted is whether a request of the run's may be in no result's figures.
func (d *claudeEvents) unresulted() bool { return !d.ended || d.since }

// lostRequest implements [requestLoser].
func (d *claudeEvents) lostRequest() bool { return d.retried }

// resent implements [resender].
func (d *claudeEvents) resent() bool { return d.again }

// claudeAskingTools is the tools that make a model request of their own, which
// the stream shows as the call alone.
var claudeAskingTools = []string{"WebFetch", "WebSearch"}

// statesLost implements [lostStater]: the main thread's by `api_retry`, but for
// a reply gone quiet, a compaction's summary, a tool's own request and one of a
// model no line named (a hook's, a side call's); and no sub-agent's
// ([claudeLostLine]). A hook's request on the run's own model shows nowhere.
func (d *claudeEvents) statesLost() bool { return !d.subagent && !d.unsaid }

// named notes model as one an assistant line named.
func (d *claudeEvents) named(model string) {
	if d.models == nil {
		d.models = map[string]bool{}
	}
	if id := claudeVersionOf(model); len(d.models) < claudeResultModelsMax {
		d.models[id] = true
	}
}

// state adds one result's per-run figures, model by model in name order, so
// the price is summed in one order on every read.
func (d *claudeEvents) state(models map[string]claudeModelUsage) {
	d.stated = true
	for _, name := range slices.Sorted(maps.Keys(models)) {
		m := models[name]
		d.unsaid = d.unsaid || !d.models[claudeVersionOf(name)]
		if m.ContextWindow > 0 && claudeVersionOf(name) == d.mainModel {
			d.window = m.ContextWindow
		}
		d.own.input += m.InputTokens
		d.own.cacheRead += m.CacheReadInputTokens
		d.own.cacheWrite += m.CacheCreationInputTokens
		d.own.output += m.OutputTokens
		d.own.costUSD += m.CostUSD
	}
}

func (d *claudeEvents) Line(line []byte) {
	d.resulted, d.idled = false, false
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	if line[0] != '{' {
		// Not an event: text the harness printed (a banner, a crash), which
		// is part of what the run said.
		d.transcript.add(string(line))
		return
	}
	var ev claudeEventWire
	if wireAlias(line, &ev) != nil {
		d.totalsUnread = d.totalsUnread || bytes.HasPrefix(line, []byte(`{"type":"`+claudeTotalsEvent+`"`))
		// A partial object: read mid-write (the next read has it whole) or
		// cut short where the harness was killed. Either may be a later
		// request's line.
		d.lost(fmt.Sprintf("a line of %s that does not decode, cut short where its harness was killed "+
			"writing it,", humanSize(int64(len(line)))))
		return
	}
	switch looseString(ev.Type) {
	case claudeLimitEvent:
		d.limits = string(line)
	case claudeUnbridgedEvent:
		// After the harness's result, whose spend is already read: the words alone.
		d.transcript.add(activityline.Words(activityline.TagError, "the run ended: "+firstLine(
			claudeUnbridgedFailure(looseString(ev.Source), looseString(ev.Agent)), transcriptDetailLimit)))
	case claudeTotalsEvent:
		d.totals(line)
	case claudeMemoryEvent:
		d.selected = true
	case claudeRefusedEvent:
		d.refusal(line)
	case claudeUnreviewedEvent:
		d.unreviewed = claudeUnreviewedWhy(line)
	case claudePluginsEvent:
		d.plugins.switched(line)
	case "system":
		switch looseString(ev.Subtype) {
		case "init":
			if !d.began {
				d.pluginsBegan(ev)
			}
			d.began = true
		case "plugin_install":
			d.plugins.fetched(ev)
		case subtypeCompactBoundary:
			d.unsaid = true
		case "api_retry":
			d.again = true
			d.retried = d.retried || string(ev.ErrorStatus) == "null"
		}
		d.task(ev)
		if said, ok := claudeSteerSaid(looseString(ev.Subtype), ev.Content); ok {
			d.transcript.handed(said)
		}
	case "assistant":
		message := claudeMessageOf(ev.Message)
		// A `<synthetic>` MESSAGE IS CLAUDE CODE'S OWN, written for a turn it
		// ended itself ("Autocompact is thrashing", measured on 2.1.330): no
		// request of the model's.
		if looseString(message.Model) != claudeSyntheticModel {
			d.requested(looseString(message.ID), !claudeMainLine(ev.ParentToolUseID))
			d.since = true
			d.named(looseString(message.Model))
			if claudeMainLine(ev.ParentToolUseID) {
				d.mainModel = claudeVersionOf(looseString(message.Model))
			}
			// A reply gone quiet is asked for again without streaming, and no
			// `api_retry` says so: that answer states its `stop_reason`, which a
			// streamed one leaves null (measured on 2.1.310).
			d.unsaid = d.unsaid || looseString(message.StopReason) != ""
		}
		d.measure(ev.ParentToolUseID, message.Usage)
		_ = eachClaudeBlock(message.Content, func(block claudeBlock) error {
			switch block.Type {
			case "text":
				switch text := strings.TrimSpace(block.Text); {
				case text == "":
				case looseString(message.Model) == claudeSyntheticModel:
					d.transcript.add(text) // its own words, a refused request's among them
				default:
					d.transcript.said(text)
				}
			case "tool_use":
				d.seq++
				d.unsaid = d.unsaid || slices.Contains(claudeAskingTools, block.Name)
				d.transcript.call(d.seq, firstNonBlank(block.Name, "tool"), claudeToolSubject(block), block.Input)
				if block.ID != "" {
					d.calls.put(block.ID, claudeCall{seq: d.seq, at: claudeStamp(ev.Timestamp),
						command: claudeShellCommand(block), stops: claudeStops(block), meet: meetToolOf(block.Name).hears})
				}
			}
			return nil
		})
	case "user":
		// A MAIN-THREAD USER LINE, a call's result, leads its next request, as
		// an `init` leads each turn's first.
		if claudeMainLine(ev.ParentToolUseID) {
			d.mainBegins()
		}
		_ = eachClaudeBlock(claudeMessageOf(ev.Message).Content, func(block claudeBlock) error {
			if block.Type != "tool_result" {
				return nil
			}
			call, _ := d.calls.take(block.ToolUseID)
			took := call.took(claudeStamp(ev.Timestamp))
			task := claudeLeft(call, ev.ToolUseResult)
			switch {
			case block.IsError:
				d.transcript.failed(call.seq, claudeFailure(claudeResultText(block.Content)), took)
			case task != "":
				d.transcript.left(call.seq, task)
				if call.over {
					d.transcript.ended(task, call.why)
				}
			default:
				d.transcript.ok(call.seq, took)
				if call.meet {
					d.transcript.answeredInMeet(claudeResultText(block.Content))
				}
			}
			return nil
		})
	case "result":
		// A run that succeeded ends on its final text, already carried as the
		// assistant's last message, so its text is decoded only where it did
		// not, to say how, as [ClaudeCode.Parse] reads the same line.
		wire := ev.claudeResultWire
		text := wire.Result
		wire.Result = nil
		result := wire.result()
		d.idled = d.ended && result.Unasked
		d.resulted = !d.idled
		d.ended, d.idle, d.since = true, true, false
		if !result.succeeded() {
			result.Result = looseString(text)
		}
		switch said := strings.Fields(result.unaskedWords()); {
		case d.idled && len(said) > 0:
			// WHAT THE ANSWER LACKS: a turn a hook refused after it, on a background
			// command's end say, of which the model never heard.
			d.transcript.add(activityline.Words(activityline.TagError, "a turn after the run's result never "+
				"reached the model: "+firstLine(strings.Join(said, " "), transcriptDetailLimit)))
		case !d.idled && !result.succeeded():
			d.transcript.add(activityline.Words(activityline.TagError,
				"the run ended: "+firstLine(result.failure(), transcriptDetailLimit)))
		}
		// PRESENT, EVEN EMPTY, IS STATED: no calls since the last result says
		// nothing more was spent. Unread figures ([claudeResult.sinceLastResult])
		// leave the run's own spend unread, and cost the line nothing else.
		switch models, stated, err := result.sinceLastResult(); {
		case err != nil:
			d.unread = true
		case stated:
			d.state(models)
		}
		d.unjudge(wire.Denials)
	}
}

// claudeLimitEvent is the event Claude Code writes the plan's limit windows in,
// read by the engine's profile ([sandbox.Result.Limits]).
const claudeLimitEvent = "rate_limit_event"

// limitReport is the stream's last limit report line, "" where it wrote none.
func (d *claudeEvents) limitReport() string { return d.limits }

// reportedWindow is the context window the newest result's per-run figures
// reported holding the main thread's model to, 0 where none did
// ([sandbox.Result.ReportedWindow]). THE MAIN THREAD'S ALONE: a run's side calls
// go to a smaller model, whose window is no fact of the session's. Unread
// figures report nothing.
func (d *claudeEvents) reportedWindow() int64 { return d.window }

// claudeVersioned is a Claude model id as Claude Code reads its version off one
// (2.1.322): the family and version, either first, between what a platform adds
// before them and a `-fast`, a `-latest`, a date and a platform's version suffix
// after.
var claudeVersioned = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:(?:[a-z-]+\.)?anthropic\.)?claude-` +
		`(?:([a-z]+)-(\d{1,2})(?:-(\d{1,2}))?|(\d{1,2})(?:-(\d{1,2}))?-([a-z]+))` +
		`(?:-fast|-latest)?(?:-v\d{1,3}@\d{8}|[-@]\d{8})?(?:-v\d{1,3}(?::\d{1,3})?)?$`)
})

// claudeVersionOf names the model an id spells, the same for every spelling of
// one version and for no two versions: its family and version, where a version
// with no minor number is its `.0` (claude-opus-4 is claude-opus-4-0), as Claude
// Code compares two (2.1.322). An id of another form is itself, lowercased, less
// a `[1m]`.
func claudeVersionOf(model string) string {
	m := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(model)), "[1m]")
	v := claudeVersioned().FindStringSubmatch(m[strings.LastIndex(m, "/")+1:])
	if v == nil {
		return m
	}
	family, major, minor := v[1]+v[6], v[2]+v[4], v[3]+v[5]
	return family + " " + major + "." + cmp.Or(minor, "0")
}

// Skipped counts a line past the stream's bound into the transcript and clears
// the newest request's figure ([claudeEvents.lost]). A hook's own line, as long as
// what the hook printed ([ClaudeCode.asksHold]'s --include-hook-events), says
// nothing at any length.
func (d *claudeEvents) Skipped(line LongLine) {
	if lineType(line) == "system" && strings.HasPrefix(windowField(line.Head, "subtype", false), "hook_") {
		return
	}
	n, bound := line.Size, line.Bound
	d.transcript.skip(n, bound)
	d.lost(fmt.Sprintf("a line of %s, past the %s a line of the stream is read within,", humanSize(n),
		humanSize(int64(bound))))
	// THE MESSAGE'S ID LEADS ITS LINE, before its content (measured at 31
	// bytes in), so the head reads it.
	switch lineType(line) {
	case "assistant":
		if id := windowField(line.Head, "id", false); id != "" {
			if windowField(line.Head, "model", false) != claudeSyntheticModel {
				// A SKIPPED LINE WHOSE END NAMES NO PARENT is taken for a
				// sub-agent's, whose transcript counts it: never twice.
				d.requested(id, !bytes.Contains(line.Tail, []byte(`"parent_tool_use_id":null`)))
				d.since = true
			}
		} else {
			d.undecided++
		}
	case "":
		d.undecided++
	}
}

// lost clears the newest request's figure for a line the decoder could not
// read (line says why: past the bound, or not decoding): it may be a later
// request's, so the figure before it measures nothing ([claudeEvents.measure]).
// Said at info: such a line is the run's own circumstance, not an unread
// release. A no-op where no figure stands, keeping the reason as it was.
func (d *claudeEvents) lost(line string) {
	if d.last > 0 {
		d.last = 0
		d.cleared = contextRead{why: line + " followed the newest main-thread request's figure"}
	}
}

// Entries implements [Decoder]. Nothing else here grows with the stream: the
// pending calls are forgotten as their results arrive.
func (d *claudeEvents) Entries(end bool) []string { return d.transcript.take(end) }

// Ended implements [Decoder]: a `result` line, which Claude Code prints as its
// run ends.
func (d *claudeEvents) Ended() bool { return d.ended }

// atEnd implements [endPasser], as the run's script passes over the same line
// ([claudeResults]).
func (d *claudeEvents) atEnd() (ended, passed bool) { return d.resulted, d.idled }

// Requests implements [Decoder]: the run's agent steps, the assistant
// messages the stream named, by id, every thread's, a subagent's included;
// never a compaction's summary request, which is spend and no step (a
// boundary, [subtypeCompactBoundary], and no message), nor a `<synthetic>`
// message, Claude Code's own, nor the result's `num_turns`, its own word on
// its count, absent where it was cut off. Measured on 2.1.330 against a
// stand-in: ids equal the steps answered (31 of 31; 7 of 7 with a subagent's
// 3, where num_turns said 1; 3 under a cap of 3, where it said 4), and a 429
// or 500 retried names no id of its own.
func (d *claudeEvents) Requests() int { return d.requests.len() }

// InFlight implements [Decoder]: none, as Claude Code's own --max-turns
// stops before the next request (measured on 2.1.330: a cap of 3, 3 requests).
func (d *claudeEvents) InFlight() int { return 0 }

// mainRequests implements [mainRequester]: the main agent's replies. A
// sub-agent's reply names the call that started it.
func (d *claudeEvents) mainRequests() int { return d.Requests() - d.spawned }

// claudeMainLine reports whether a line's parent_tool_use_id is the main
// agent's: null, or absent on a release that writes none.
func claudeMainLine(parent json.RawMessage) bool {
	return parent == nil || bytes.Equal(parent, jsonNull)
}

// requested records one assistant message's id, spawned where a sub-agent's.
func (d *claudeEvents) requested(id string, spawned bool) {
	if id == "" || d.requests.has(id) {
		return
	}
	d.requests.add(id)
	if spawned {
		d.spawned++
	} else {
		d.mainReplied()
	}
}

// The tasks of Claude Code's that are sub-agents: one the Agent tool started,
// and a workflow, whose agents answer through it. A background shell is a task
// too, and no sub-agent.
const (
	claudeTaskAgent    = "local_agent"
	claudeTaskWorkflow = "local_workflow"
	claudeTaskShell    = "local_bash"
)

// mainBegins says the main agent makes a request. What was stopped as it rested ended
// before the run did, so no end of the run's stopped it.
func (d *claudeEvents) mainBegins() {
	d.idle, d.stopped = false, nil
	d.mainAsks()
}

// task reads a turn's beginning and its Stop hook's, and one line of a task's life:
// `task_started`, then its end on `task_updated` (its patch's status) and
// `task_notification`, `completed`, `failed`, or `killed` and `stopped` where Claude
// Code's own wait ran out, an agent stopped it, or the run was ended: after its result,
// or in its Stop hook, before the result the run then prints (measured on 2.1.310 and
// 2.1.358). A run killed from outside writes no end.
func (d *claudeEvents) task(ev claudeEventWire) {
	id := looseString(ev.TaskID)
	status := looseString(ev.Status)
	switch looseString(ev.Subtype) {
	case "init":
		d.mainBegins()
		return
	case "hook_started":
		d.idle = d.idle || looseString(ev.HookEvent) == "Stop"
		return
	case "task_started":
		switch looseString(ev.TaskType) {
		case claudeTaskAgent, claudeTaskWorkflow:
			d.subagentStarted(id)
		case claudeTaskShell:
			call, _ := d.calls.get(looseString(ev.ToolUseID))
			d.shellStarted(id, firstNonBlank(call.command, looseString(ev.Description)))
		}
		return
	case "task_updated":
		var patch struct {
			Status json.RawMessage `json:"status"`
		}
		if !wireObject(ev.Patch) || wireAlias(ev.Patch, &patch) != nil {
			return
		}
		status = looseString(patch.Status)
	case "task_notification":
		d.commandEnds(id, status, ev)
	default:
		return
	}
	switch status {
	case "completed", "failed":
		d.subagentEnds(id, false)
		d.shellEnded(id)
	case "killed", "stopped":
		called := d.stoppedByCall(id)
		if called {
			d.subagentDismissed(id)
		}
		d.subagentEnds(id, true)
		// STOPPED AS THE MAIN AGENT RESTS AND BY NO CALL: by the run's end.
		if d.idle && !called && d.shellRuns(id) {
			d.shellStopped(id, "")
		} else {
			d.shellEnded(id)
		}
	}
}

// commandEnds reads a `task_notification` as the end of a command a call left
// running. ONE THAT FAILS AT ONCE IS TOLD ENDED BEFORE THE CALL THAT STARTED IT
// RETURNS, so a call still in flight keeps it: its own result says whether the
// command was left running, and answers for one that was not (measured on
// 2.1.330, where every command past about two seconds is a task).
func (d *claudeEvents) commandEnds(id, status string, ev claudeEventWire) {
	why := ""
	switch status {
	case "completed":
	case "failed":
		why = claudeTaskFailure(looseString(ev.Summary))
	default:
		d.transcript.cut(id)
		return
	}
	started := looseString(ev.ToolUseID)
	if call, inFlight := d.calls.get(started); inFlight {
		call.over, call.why = true, why
		d.calls.put(started, call)
		return
	}
	d.transcript.ended(id, why)
}

// claudeTaskFailure is why a command left running failed, of the words Claude
// Code tells its end in, whose end is its code: `Background command "…" failed
// with exit code 3`, `Monitor "…" script failed (exit 3)` (measured on 2.1.330).
func claudeTaskFailure(summary string) string {
	said := ""
	if m := claudeTaskExit().FindStringSubmatch(summary); m != nil {
		code, _ := strconv.Atoi(m[1])
		said = exitFailure(code, "")
	}
	return firstNonBlank(said, summary, "failed")
}

var claudeTaskExit = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`exit (?:code )?(\d+)\)?$`)
})

func (d *claudeEvents) Result() sandbox.Result {
	var r sandbox.Result
	d.transcript.hand(&r)
	return r
}

// claudeSteerPrefix opens the `system/informational` line a hook of the run's
// own prints as it hands the model a note, a message or a late call
// ([ClaudeCode.hookAnswer]): the event that fired it, before its system message
// (measured on 2.1.263, 2.1.310 and 2.1.330), and before EVERY LINE of one that
// has several (2.1.357).
var claudeSteerPrefix = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:` + claudeEventToolBatch + `|` + claudeEventFinish + `) says: `)
})

// claudeHookOpening opens every line the run's own hook says.
const claudeHookOpening = "crewlet: "

// claudeSteerSaid is what the run's own hook said as it handed the model a
// note, a message or a late call, of the stream's `system/informational` line, the
// one place a person watching sees it arrive ([transcriptLines.handed]): after the
// event's opening, its system message read as the session's record of it is
// ([claudeHookSaid]); false for any other system message. Neither redaction
// nor a bound is here, because each reader applies its own: the live view
// redacts the whole and cuts a line; the session reader redacts and bounds an
// entry only as it hands it out, so a record before its page is never redacted.
func claudeSteerSaid(subtype string, raw json.RawMessage) (string, bool) {
	if subtype != "informational" {
		return "", false
	}
	var content string
	if wireDecode(raw, &content) != nil {
		return "", false
	}
	event := claudeSteerPrefix().FindString(content)
	if event == "" {
		return "", false
	}
	return claudeHookSaid(strings.ReplaceAll("\n"+content, "\n"+event, "\n")[len("\n"):])
}

// claudeHookSaid is what the run's own hook said, of its system message AS
// THE HARNESS RECORDED IT (the session's `hook_system_message` content, with
// no event before it): the words after the hook's opening, less the take's
// token, cut here alone ([withoutTakeToken]); false where it opens otherwise.
// ONE READING for the live transcript ([claudeSteerSaid]) and a captured
// session's ([claudeReading.attachment]).
func claudeHookSaid(content string) (string, bool) {
	said, ok := strings.CutPrefix(content, claudeHookOpening)
	if !ok {
		return "", false
	}
	return withoutTakeToken(said), true
}

// claudeToolSubject is what one call works on, whole: its subject field
// ([claudeToolInput]), or for a tool with none (an MCP server's) its input as
// compact JSON. [activityline.Call] previews and bounds it.
func claudeToolSubject(block claudeBlock) string {
	// DECODED LOOSELY by exact key names, as the block is: a retyped field
	// leaves the others named, and an input that is no object names no
	// subject — the call's name is still its line.
	var in claudeToolInput
	if wireObject(block.Input) && wireDecode(block.Input, &in) != nil {
		in = claudeToolInput{}
	}
	if subject := firstNonBlank(looseString(in.Command), looseString(in.FilePath),
		looseString(in.NotebookPath), looseString(in.Pattern), looseString(in.URL), looseString(in.Query),
		looseString(in.Path), looseString(in.Description)); subject != "" {
		return subject
	}
	return compactInput(block.Input)
}

// claudeShellCommand is the command of a call that may leave a shell running,
// "" for any other.
func claudeShellCommand(block claudeBlock) string {
	var in claudeToolInput
	if (block.Name != "Bash" && block.Name != "Monitor") || !wireObject(block.Input) || wireDecode(block.Input, &in) != nil {
		return ""
	}
	return looseString(in.Command)
}

// claudeCall is a call in flight: its number in the run, and when the line
// that made it was written (zero where the line says no time).
type claudeCall struct {
	seq int
	at  time.Time
	// command is a shell call's, which the task it starts names by the call, and
	// stops the task a TaskStop call names.
	command, stops string
	// meet is whether its answer holds what others said in a meet ([meetTool.hears]).
	meet bool
	// over is whether that task was told ended while the call was in flight, and
	// why how it failed ([claudeEvents.commandEnds]).
	over bool
	why  string
}

// claudeDenied is a step the harness refused, as its hook was told of it
// ([claudeRefusedEvent]) and as a result lists it (`permission_denials`).
type claudeDenied struct {
	Tool   json.RawMessage `json:"tool_name"`
	Input  json.RawMessage `json:"tool_input"`
	Call   json.RawMessage `json:"tool_use_id"`
	Reason json.RawMessage `json:"reason"`
	// Unchecked is a result's alone, on a step auto mode refused without judging
	// it or a later try of it.
	Unchecked json.RawMessage `json:"auto_mode_unchecked"`
}

// noteIn adds the step to steps, once and at most [maxPendingCalls]: what a shell was to run,
// else the tool and what it was to work on.
func (c claudeDenied) noteIn(steps []string) []string {
	block := claudeBlock{Name: looseString(c.Tool), Input: c.Input}
	step := firstNonBlank(claudeShellCommand(block), strings.TrimSpace(block.Name+" "+
		recordedSubject(block.Name, claudeToolSubject(block), block.Input)))
	if step == "" || len(steps) >= maxPendingCalls || slices.Contains(steps, step) {
		return steps
	}
	return append(steps, step)
}

// unjudge notes the steps a result lists as refused unjudged: the whole run's so far, whichever
// result it is (measured on 2.1.358), so the newest list stands alone.
func (d *claudeEvents) unjudge(denials json.RawMessage) {
	d.unjudged, d.unjudgedCalls = nil, nil
	var denied claudeDenied
	_ = eachElement(denials, func(raw json.RawMessage, _ int) error {
		denied = claudeDenied{}
		if len(d.unjudgedCalls) < maxPendingCalls && wireObject(raw) && wireAlias(raw, &denied) == nil &&
			looseString(denied.Unchecked) != "" {
			d.unjudged = denied.noteIn(d.unjudged)
			d.unjudgedCalls = append(d.unjudgedCalls, looseString(denied.Call))
		}
		return nil
	})
}

// refusal notes the step auto mode's review refused, of its script's line
// ([claudeRefusedEvent]), written after the last result. ONE IT GAVE NO VERDICT ON IS NO
// REFUSAL OF ITS OWN: the result says so of it, or, where a later try was judged, its reason.
func (d *claudeEvents) refusal(line []byte) {
	var (
		ev struct {
			Step json.RawMessage `json:"step"`
		}
		denied claudeDenied
	)
	if wireAlias(line, &ev) != nil || !wireObject(ev.Step) || wireAlias(ev.Step, &denied) != nil ||
		slices.Contains(d.unjudgedCalls, looseString(denied.Call)) || !claudeJudged(looseString(denied.Reason)) {
		return
	}
	d.refused = denied.noteIn(d.refused)
}

// reviewed implements [reviewTeller]. A RUN THAT WENT ON UNREVIEWED NAMES NO UNJUDGED STEP: it
// may have taken each since, and the result lists it as refused all the same (measured on 2.1.358).
func (d *claudeEvents) reviewed() sandbox.Review {
	review := sandbox.Review{Unreviewed: d.unreviewed}
	review.Refused, review.RefusedMore = sandbox.BoundShells(d.refused)
	if d.unreviewed == "" {
		review.Unjudged, review.UnjudgedMore = sandbox.BoundShells(d.unjudged)
	}
	return review
}

// claudeLeft is the task a shell call's result says its command was left running
// as, "" where the command ended with the call: `backgroundTaskId` of a Bash
// call and `taskId` of a Monitor one (measured on 2.1.330). Read of a call with
// a command alone, since other tools' results have a `taskId` that is no
// command's.
func claudeLeft(call claudeCall, result json.RawMessage) string {
	var made struct {
		Background json.RawMessage `json:"backgroundTaskId"`
		Monitor    json.RawMessage `json:"taskId"`
	}
	if call.command == "" || !wireObject(result) || wireAlias(result, &made) != nil {
		return ""
	}
	return firstNonBlank(looseString(made.Background), looseString(made.Monitor))
}

// claudeStops is the background task a call stops, "" for any other call.
func claudeStops(block claudeBlock) string {
	var in struct {
		TaskID json.RawMessage `json:"task_id"`
	}
	if block.Name != "TaskStop" || !wireObject(block.Input) || wireAlias(block.Input, &in) != nil {
		return ""
	}
	return looseString(in.TaskID)
}

// stoppedByCall reports whether a TaskStop call in flight names the task id: its
// stop is told of before the call's result (measured on 2.1.310), and one the
// run's end made has no call.
func (d *claudeEvents) stoppedByCall(id string) bool {
	for _, call := range d.calls.m {
		if call.stops == id {
			return true
		}
	}
	return false
}

// took is how long the call ran, from its line's time to its result's: known
// only where both lines carry one, in order.
func (c claudeCall) took(done time.Time) activityline.Took {
	if c.at.IsZero() || done.IsZero() || done.Before(c.at) {
		return activityline.Took{}
	}
	return activityline.Took{D: done.Sub(c.at), Known: true}
}

// claudeStamp is a line's timestamp, or zero where it carries none that reads.
func claudeStamp(raw json.RawMessage) time.Time {
	at, err := time.Parse(time.RFC3339Nano, looseString(raw))
	if err != nil {
		return time.Time{}
	}
	return at
}

// claudeResultText is a tool result's text, from a string or its blocks
// ([toolAnswer]): each text block's, a line apart, and an image named where it
// was, since a screenshot read as empty would say the tool answered nothing.
// "" for content of any other kind.
func claudeResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return looseString(raw)
	}
	return toolAnswer(raw, func(kind, text, _ string) (string, bool) {
		switch kind {
		case "text":
			return text, strings.TrimSpace(text) != ""
		case "image":
			return claudeImagePlaceholder, true
		}
		return "", false
	})
}

// claudeFailure is why a call failed, off its result's text: a command's is its
// exit code on a line of its own, then what it printed.
func claudeFailure(said string) string {
	head, printed, _ := strings.Cut(said, "\n")
	code, command := strings.CutPrefix(head, "Exit code ")
	n, err := strconv.Atoi(code)
	if !command || err != nil {
		return withoutMiddle(said, claudeLeftOut())
	}
	m := claudeLeftOut().FindStringSubmatchIndex(printed)
	if m != nil && printed[m[2]:m[3]] == strconv.Itoa(len(head)+1+claudeKeeps-claudeShows) {
		printed = cutShort(printed[:m[0]])
	}
	return firstNonBlank(exitFailure(n, withoutMiddle(printed, claudeLeftOut())), said)
}

// claudeLeftOut is Claude Code's line for the middle of a failure longer than
// claudeShows characters, of which it shows the first and the last 5,000. THE LAST
// IT SHOWS OF A COMMAND'S MAY NOT BE THE LAST PRINTED, and no word says so: it keeps
// an output's first claudeKeeps characters alone, so a result of all of those was
// cut (measured on 2.1.330).
var claudeLeftOut = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\n\n\.\.\. \[(\d+) characters truncated\] \.\.\.\n\n`)
})

const claudeKeeps, claudeShows = 30_000, 10_000

// claudeImagePlaceholder is what a tool result's image reads as in text.
const claudeImagePlaceholder = "[an image]"

// toolAnswer is a tool's answer as text, from list, its parts: what said makes
// of each part by its `type`, `text` and `mime` (each its string, or "" where of
// another kind or the part is no object), a line apart, in order, skipping a
// part said passes over. "" for a list that does not decode to its end:
// Claude Code's result blocks ([claudeResultText]), which an OpenCode call's
// answer is joined as, a part at a time ([callResult]).
//
// A PART AT A TIME ([eachElement]), by exact key names ([threadDecoding]) and
// loosely by type, each read in place ([eachKeyInPlace]), never the whole list
// first, which would hold a part per element before reading any. AN ANSWER OF
// ONE PART IS ITS TEXT, never copied again into a builder.
func toolAnswer(list json.RawMessage, said func(kind, text, mime string) (string, bool)) string {
	var (
		answer strings.Builder
		first  string
		kept   int
	)
	if eachElement(list, func(element json.RawMessage, _ int) error {
		// A part that is no object is the zero part, which says nothing.
		var kind, text, mime json.RawMessage
		if wireObject(element) {
			_ = eachKeyInPlace(element, func(name []byte, value json.RawMessage) error {
				switch string(name) {
				case "type":
					kind = value
				case "text":
					text = value
				case "mime":
					mime = value
				}
				return nil
			})
		}
		line, ok := said(looseString(kind), looseString(text), looseString(mime))
		switch {
		case !ok:
			return nil
		case kept == 0:
			first = line
		case kept == 1:
			answer.WriteString(first)
			fallthrough
		default:
			answer.WriteByte('\n')
			answer.WriteString(line)
		}
		kept++
		return nil
	}) != nil {
		return ""
	}
	if kept == 1 {
		return first
	}
	return answer.String()
}
