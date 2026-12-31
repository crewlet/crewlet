package executor

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// agyEvent is the part of one line of Antigravity CLI's `stream-json` output
// (1.5.30) this runner reads: `init {init.tools}`, one `step_update` per step
// as it changes state, and one `result` per input line. DECODED LOOSELY: a
// field a release retyped reads as zero, and the rest still read.
type agyEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           *struct {
		Tools []string `json:"tools"`
	} `json:"init"`
	Step   *agyStep   `json:"step_update"`
	Result *agyResult `json:"result"`
	// Tool is [agyDeniedEvent]'s: the refused tool the run's watch saw run.
	Tool string `json:"tool"`
	// Agents is [agyAgentsEvent]'s: the sub-agents whose end the main agent never read of,
	// and whether each was at work still.
	Agents []struct {
		ID      string `json:"id"`
		Working bool   `json:"working"`
	} `json:"agents"`
	// The rest is [agyOverEvent]'s: whether the script's stop ended the run; the failure its
	// main agent had come to rest on, or its cap's words; the commands left running; and the
	// jobs the agent set that were still to come.
	Stopped bool   `json:"stopped"`
	Error   string `json:"error"`
	Shells  []struct {
		ID      string `json:"id"`
		Command string `json:"command"`
	} `json:"shells"`
	Scheduled []string `json:"scheduled"`
}

// agyDeniedEvent is the line the run's script appends to the stream once
// Antigravity CLI is over, where its watch ended the run on a refused tool
// that ran ([agyWatch]).
const agyDeniedEvent = "crewlet_denied"

// agyStep is one `step_update` of the conversation it names, the main agent's in agy's own
// stream and any agent's in [agyStepEvent]: a model response (`agent_response`, ACTIVE for
// each piece of its words as agy reads them, then DONE with the last piece and
// that request's own usage, all under one index: [agyReply]), a checkpoint
// (written once, DONE, with the summed usage of the summary requests that
// compacted the conversation), a tool step (ACTIVE as it starts, then DONE or
// ERROR), or the run's input (`user_input`). Measured on 1.5.30 and 1.6.2: how
// many pieces is timing's alone, and one chunk of the model's may be two.
type agyStep struct {
	ConversationID string   `json:"conversation_id"`
	Index          int      `json:"step_index"`
	State          string   `json:"state"`
	Type           string   `json:"step_type"`
	Text           string   `json:"text_delta"`
	ToolName       string   `json:"tool_name"`
	Usage          agyUsage `json:"usage"`
	Tool           struct {
		Name       string          `json:"name"`
		Parameters json.RawMessage `json:"parameters"`
		Output     string          `json:"output"`
		Error      *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"tool_info"`
}

// agyUsage is a response's counts: InputTokens the prompt WITHOUT its cached
// part, which CacheRead counts, and OutputTokens the reply with its thinking
// in it (measured on 1.5.30: a 1,000-token prompt with 200 cached read as 800
// and 200).
type agyUsage struct {
	InputTokens int `json:"input_tokens"`
	Output      int `json:"output_tokens"`
	CacheRead   int `json:"cache_read_tokens"`
}

// agyResult is a `result`: how the input line it answers ended, its error
// the harness's own words of a failure (an API error after its retries, a
// spent quota, a hook's termination, an interrupt).
type agyResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Error          string `json:"error"`
	Finished       string `json:"finished_reason"`
}

// The step states and types a run's stream is read by (measured on 1.5.30 and 1.6.4).
const (
	agyDone        = "DONE"
	agyFailed      = "ERROR"
	agyActive      = "ACTIVE"
	agyResponse    = "agent_response"
	agyCheckpoint  = "checkpoint"
	agyToolStep    = "tool"
	agySubagent    = "subagent"
	agyUserInput   = "user_input"
	agyError       = "error_message"
	agySucceeded   = "SUCCESS"
	agyInterrupted = "interrupted"
)

// agyLimitWords are the words of a spent daily quota in a failed `result`: the
// API's QuotaFailure, whose quota ids name the day ("…PerDay…"), failed at
// once with exit 3 (measured on 1.5.30). A per-minute 429 is retried and,
// still refused after nine requests over some 140 s, fails "Error 429 …
// Details: []" with exit 3 too: a passing limit, which sits nothing out.
var agyLimitWords = []string{"QuotaFailure", "PerDay"}

// agyReply is the words of the response being written, joined from the pieces
// of its step.
type agyReply struct {
	at    int
	lost  bool // a piece past the line bound was skipped, so none is told as the whole
	words strings.Builder
}

// begin starts on the response of the step at index.
func (r *agyReply) begin(index int) { *r = agyReply{at: index} }

// add joins a piece of the step at index, starting anew where it is another's.
func (r *agyReply) add(index int, piece string) {
	if index != r.at {
		r.begin(index)
	}
	r.words.WriteString(piece)
}

// take is the response's words so far, trimmed, and leaves none; "" where a
// piece was lost.
func (r *agyReply) take() string {
	text := strings.TrimSpace(r.words.String())
	if r.lost {
		text = ""
	}
	r.begin(0)
	return text
}

// agyEvents decodes an Antigravity CLI run's stream ([Decoder]): its answer,
// the words of the last response that made no call, never the `result` line's
// `response`, which runs the words of every response of the turn together
// (measured); how it ended, off its last `result`, or what the script's stop found
// ([agyOverEvent]); the calls for its
// transcript; its spend, off every response's and checkpoint's own usage,
// never a result's, which sums the whole conversation a resumed run continues.
// A SUB-AGENT'S STEPS ARE COUNTED AND CHARGED, whatever [agyRecords] adds of them, and
// never the run's words or calls.
type agyEvents struct {
	undecidedLines
	backgroundShells
	subagentLedger

	sawLine, sawEvent bool
	sessionID         string

	// answer is the newest whole response's words, taken back by a call after
	// it; reply the one being written.
	answer string
	reply  agyReply

	results int
	status  string
	failure string
	limit   string
	// unsaid is whether failure is only how the run was stopped, which what the stop found
	// may put another end in place of: it goes in the transcript once nothing does.
	unsaid bool
	// scheduled is the jobs its agent set that were still to come as the run ended.
	scheduled []string

	// of is the conversation of the newest step: what the steps say of one another holds
	// within one alone.
	of string

	// denied is the first of [agyRefused] that ran: one whose step went on
	// past its start other than to the hook's refusal, the step right after
	// it ([agyEvents.refused]); the hook that refuses each failed open, so
	// the run is failed, never collected. A run denied the web has its search
	// named by the script's watch alone ([agyDeniedEvent]), this stream not
	// saying which run it is. starting is such a tool's start, at its step
	// index, until the next step decides it.
	denied, starting string
	startedAt        int

	calls peakMap[int, museCall]
	seq   int

	// requests is every model call, the run's Turns ([sandbox.Result.Turns]);
	// [agyEvents.Requests], its steps, leaves out the checkpoints'.
	requests, checkpoints int
	spent                 agyUsage
	spentLines            bool
	skips                 usageSkips
	// lost is whether a reply was cut off and asked for again ([requestLoser]).
	// bare is whether the newest step is a reply that stated no usage, said whether
	// it is one that did, broke whether a request failed with no reply of its own,
	// and again whether another was made after that ([agyEvents.failed]).
	lost, bare, said, broke, again bool
	// searched is whether the run searched the web, whose own model request
	// nothing records ([agyWebSearch]).
	searched bool
	// delegated is whether the main agent gave a sub-agent work.
	delegated bool

	transcript transcriptLines
	following  bool
}

var (
	_ runSpender    = (*agyEvents)(nil)
	_ limitReporter = (*agyEvents)(nil)
	_ spendGapper   = (*agyEvents)(nil)
)

// Entries implements [Decoder].
func (d *agyEvents) Entries(end bool) []string {
	d.following = true
	if end {
		d.closes()
	}
	return d.transcript.take(end)
}

// Skipped implements [Decoder]. A response or a checkpoint past the bound is
// still a call: its head names its type and its tail its usage (both measured
// within the windows on 1.5.30), so it is charged and its call counted, its
// words lost, a response as a step and a checkpoint never one
// ([agyEvents.Requests]); one whose tail shows no usage is counted, its tokens
// unread. A piece of a response still being written is no call: its step's
// DONE is.
func (d *agyEvents) Skipped(line LongLine) {
	response := inEither(line, `"step_type":"`+agyResponse+`"`)
	d.bare, d.said = false, response
	if response {
		d.again, d.broke = d.again || d.broke, false
		d.answer = ""
		at, _ := windowInt(line.Head, "step_index", false)
		d.reply.begin(at)
		d.reply.lost = true
	}
	if response && inEither(line, `"state":"`+agyActive+`"`) {
		d.transcript.skip(line.Size, line.Bound)
		return
	}
	if response || inEither(line, `"step_type":"`+agyCheckpoint+`"`) {
		d.requests++
		if !response {
			d.checkpoints++
		}
		in, ok1 := windowInt(line.Tail, "input_tokens", true)
		out, ok2 := windowInt(line.Tail, "output_tokens", true)
		cached, _ := windowInt(line.Tail, "cache_read_tokens", true)
		if ok1 && ok2 {
			d.spend(agyUsage{InputTokens: in, Output: out, CacheRead: cached})
		} else {
			d.skips.skip()
		}
	} else if windowField(line.Head, "event", false) == "" {
		d.undecided++
	}
	d.transcript.skip(line.Size, line.Bound)
}

// Line implements [Decoder].
func (d *agyEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	var e agyEvent
	if json.Unmarshal(line, &e) != nil || e.Event == "" {
		return
	}
	d.sawEvent = true
	switch {
	case e.Event == "init" && e.ConversationID != "":
		d.sessionID = e.ConversationID
	case e.Event == "step_update" && e.Step != nil:
		d.step(e.Step, false)
	case e.Event == agyStepEvent && e.Step != nil:
		d.step(e.Step, true)
	case e.Event == "result" && e.Result != nil:
		d.result(e.Result, line)
	case e.Event == agyDeniedEvent:
		d.denied = firstNonBlank(d.denied, e.Tool, "a refused tool")
	case e.Event == agyAgentsEvent:
		for _, agent := range e.Agents {
			if d.subagentStarted(agent.ID); !agent.Working {
				d.subagentEnds(agent.ID, false)
			}
		}
	case e.Event == agyOverEvent:
		d.over(&e, line)
	}
}

// over reads what was left as the run ended, and how it had come to an end where the
// script's stop is what ended it: agy writes the stop over that ([agyOver]).
func (d *agyEvents) over(e *agyEvent, line []byte) {
	for _, sh := range e.Shells {
		d.shellStopped(sh.ID, sh.Command)
	}
	d.scheduled = e.Scheduled
	if !e.Stopped || d.results > 0 && !d.unsaid {
		return
	}
	d.results, d.unsaid = max(d.results, 1), false
	d.status, d.failure, d.limit = agySucceeded, "", ""
	if e.Error != "" {
		d.status = agyFailed
		d.fails(e.Error, line)
	}
}

// fails has the run end on why, which line says.
func (d *agyEvents) fails(why string, line []byte) {
	d.failure = why
	d.transcript.add(activityline.Words(activityline.TagError, why))
	if agyQuotaSpent(why) {
		d.limit = boundedEvent(line)
	}
}

// closes puts in the transcript what the stream ended in: a reply never finished, and a
// stop nothing told more of.
func (d *agyEvents) closes() {
	d.transcript.said(d.reply.take())
	if d.unsaid && d.failure != "" {
		d.transcript.add(activityline.Words(activityline.TagError, d.failure))
	}
	d.unsaid = false
}

// refused follows a refused tool's start to the next step: the hook's
// refusal is that step's ERROR, written next (1.5.30 runs one response's
// calls in turn, measured), so any other next step means the tool ran.
func (d *agyEvents) refused(s *agyStep) {
	name := firstNonBlank(s.Tool.Name, s.ToolName)
	if d.starting != "" && (s.Index != d.startedAt || s.State != agyFailed) && d.denied == "" {
		d.denied = d.starting
	}
	d.starting = ""
	if (s.Type == agyToolStep || s.Type == agySubagent) && slices.Contains(agyRefused(false), name) {
		switch s.State {
		case agyActive:
			d.starting, d.startedAt = name, s.Index
		case agyFailed:
		default:
			d.denied = firstNonBlank(d.denied, name)
		}
	}
}

// step reads one step of an agent of the run, whole where it says a response's words all
// at once and not in pieces ([agyStepEvent]).
func (d *agyEvents) step(s *agyStep, whole bool) {
	of := firstNonBlank(s.ConversationID, d.sessionID)
	if of != d.of {
		d.of, d.starting, d.bare, d.said, d.broke = of, "", false, false, false
	}
	d.refused(s)
	d.failed(s)
	main := d.sessionID == "" || of == d.sessionID
	if main && whole && s.Type == agyResponse {
		d.reply.begin(s.Index)
	}
	switch {
	case s.Type == agyResponse && s.State == agyActive:
		if main {
			d.reply.add(s.Index, s.Text)
		}
	case s.Type == agyResponse && s.State == agyDone:
		d.requests++
		d.spend(s.Usage)
		if main {
			d.replied(s)
		}
	case s.Type == agyResponse && s.State == agyFailed && s.Usage != (agyUsage{}):
		// A REPLY CUT OFF: 1.5.30 states the prompt it sent and no output, then asks
		// again in a step of its own (1.6.4 states neither, [agyEvents.failed]), so the prompt is
		// charged and the run marked short by the reply ([requestLoser]), its
		// request counted once, with the answer. A 500 writes no step at all:
		// a capped run's firings count its request ([collectedFirings]). Its
		// pieces go as the step asked again begins ([agyReply.add]).
		d.spend(s.Usage)
		d.lost = true
	case s.Type == agyCheckpoint && s.State == agyDone:
		d.requests++
		d.checkpoints++
		d.spend(s.Usage)
	case s.Type == agyUserInput:
		if main {
			d.answer = ""
		}
	case s.Type == agyToolStep || s.Type == agySubagent:
		d.searched = d.searched || agySearched(s)
		if main {
			d.tool(s)
		}
	}
}

// replied takes the words of a whole response of the main agent's.
func (d *agyEvents) replied(s *agyStep) {
	d.reply.add(s.Index, s.Text)
	text := d.reply.take()
	if text != "" {
		d.transcript.said(text)
	}
	if !d.following {
		d.answer = text
	}
}

// failed reads what the steps say of a request that failed. An `error_message` step
// right after a reply that stated no usage says that reply broke off or came empty: it
// is lost, by the stream alone. One after a reply that did state its usage is about
// what that reply said. Any other is a request that got no reply, for a reason only
// the log words ([agyLostLine]), and sent again where a reply follows ([resender]).
// Measured on 1.6.4.
func (d *agyEvents) failed(s *agyStep) {
	switch {
	case s.Type == agyResponse:
		d.again = d.again || d.broke
		d.broke = false
		ended := s.State == agyDone || s.State == agyFailed
		d.bare, d.said = ended && s.Usage == (agyUsage{}), ended && s.Usage != (agyUsage{})
	case s.Type == agyError:
		d.lost = d.lost || d.bare
		d.broke = d.broke || !d.bare && !d.said
		d.bare, d.said = false, false
	default:
		d.bare, d.said = false, false
	}
}

// tool adds a call's start and end to the transcript: the tool the model
// asked for, an MCP tool's as `<server>/<tool>`, whether declared by name or
// called through call_mcp_tool.
func (d *agyEvents) tool(s *agyStep) {
	name := firstNonBlank(s.Tool.Name, s.ToolName, "tool")
	switch s.State {
	case agyActive:
		d.answer = ""
		d.started(s.Index, name, s.Tool.Parameters)
	case agyDone, agyFailed:
		d.answer = ""
		call, ok := d.calls.take(s.Index)
		if !ok {
			call = d.started(s.Index, name, s.Tool.Parameters)
			d.calls.take(s.Index)
		}
		if s.State == agyDone {
			d.delegated = d.delegated || slices.Contains(agyAgentTools, call.tool)
			code, printed := agyExit(call.tool, s.Tool.Output)
			d.transcript.exited(call.seq, code, printed, activityline.Took{})
			if meetToolOf(call.tool).hears {
				d.transcript.answeredInMeet(s.Tool.Output)
			}
			return
		}
		why := "the call failed"
		if s.Tool.Error != nil {
			why = firstNonBlank(s.Tool.Error.Message, why)
		}
		d.transcript.failed(call.seq, why, activityline.Took{})
	}
}

// agyAgentTools are the tools that give a sub-agent work: a new one's, and more for one
// that ended.
var agyAgentTools = []string{agySpawnTool, "send_message"}

// agyUnspent matches the error of a search that cost nothing: one a hook refused,
// one of an agent that does not have the tool, and one whose request the API
// refused with a status (measured on 1.5.30 and 1.6.4).
var agyUnspent = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(tool call denied by pre-tool hook|unknown tool|GenerateContent failed: Error [0-9])`)
})

// agySearched reports whether s is a web search that ended, and made a request that was
// answered, or may have been.
func agySearched(s *agyStep) bool {
	if s.State == agyActive || firstNonBlank(s.Tool.Name, s.ToolName) != agyWebSearch {
		return false
	}
	return s.State == agyDone || s.Tool.Error == nil || !agyUnspent().MatchString(s.Tool.Error.Message)
}

// agyExit is what the command of a finished run_command exited with and printed,
// 0 for any other tool. Antigravity files one as DONE whatever it exited with,
// and says the code in its output alone (measured on 1.5.30): its time where it
// took long, `Command exited with code 1.`, then `Command output:` and the
// output, a terminal's, each line ended "\r\n", or in its own words that there
// was none. All of it stands under words of its own where the output was long, so
// the code is looked for up to `Command output:`.
func agyExit(tool, output string) (code int, printed string) {
	head, printed, _ := strings.Cut(strings.ReplaceAll(output, "\r\n", "\n"), "Command output:\n")
	_, said, _ := strings.Cut(head, "Command exited with code ")
	said, _, _ = strings.Cut(said, ".")
	code, err := strconv.Atoi(said)
	if err != nil || tool != agyRunCommand {
		return 0, ""
	}
	return code, withoutMiddle(printed, agyLeftOut())
}

// agyLeftOut is Antigravity's line for the middle of an output past some 10,000
// bytes, of which it shows the first and last 5,000 (measured on 1.5.30).
var agyLeftOut = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\n<truncated \d+ of \d+ bytes from the middle of the output>\n`)
})

// agySubject is what a builtin was given as a transcript names it: a command by
// its CommandLine, a field no other harness has, else as [kimiSubject] reads it.
func agySubject(params json.RawMessage) string {
	var ran struct {
		CommandLine string `json:"CommandLine"`
	}
	_ = json.Unmarshal(params, &ran)
	return firstNonBlank(ran.CommandLine, kimiSubject(params))
}

// agyFileAlone is the tools whose stream states the file each call writes and not
// what it writes there (measured on 1.5.30): no two calls of one are known to be
// the same ([whatGiven]).
var agyFileAlone = []string{"edit_file", "write_file"}

// started notes a call's start and adds its line.
func (d *agyEvents) started(index int, name string, params json.RawMessage) museCall {
	d.seq++
	tool, subject, given := name, agySubject(params), params
	var lazy struct {
		ServerName string          `json:"ServerName"`
		ToolName   string          `json:"ToolName"`
		Arguments  json.RawMessage `json:"Arguments"`
	}
	if name == agyCallMCPTool && json.Unmarshal(params, &lazy) == nil && lazy.ToolName != "" {
		// Arguments as the model wrote them: an object, or a string (measured).
		tool, subject, given = lazy.ServerName+"/"+lazy.ToolName, compactInput(lazy.Arguments), lazy.Arguments
		var written string
		if json.Unmarshal(lazy.Arguments, &written) == nil {
			subject = written
		}
	}
	if slices.Contains(agyFileAlone, name) {
		given = nil
	}
	call := museCall{seq: d.seq, tool: tool}
	if d.calls.len() < maxPendingCalls {
		d.calls.put(index, call)
	}
	d.transcript.call(d.seq, tool, subject, given)
	return call
}

// result reads a `result`: the last one is how the run ended, unless the script's stop is
// ([agyEvents.over]). A TURN THE RUN'S OWN HOOK REFUSED ON [overWords] IS NO END OF ITS
// OWN: the answer before it stands. A refused tool's start with no step after it ran, but
// where the stop came between the two.
func (d *agyEvents) result(r *agyResult, line []byte) {
	d.results++
	if r.ConversationID != "" {
		d.sessionID = r.ConversationID
	}
	d.status, d.failure, d.limit = r.Status, "", ""
	d.unsaid = r.Finished == agyInterrupted || r.Error == overWords
	if !d.unsaid {
		d.denied = firstNonBlank(d.denied, d.starting)
	}
	switch {
	case r.Status == agySucceeded:
		d.unsaid = false
	case r.Error == overWords:
		d.status = agySucceeded
	case d.unsaid:
		d.failure = firstNonBlank(r.Error, "the run was stopped")
	default:
		d.fails(firstNonBlank(r.Error, "the run failed"), line)
	}
}

// agyQuotaSpent reports whether a failed result's words are a spent daily
// quota's ([agyLimitWords]): every word, so a per-minute limit is not one.
func agyQuotaSpent(words string) bool {
	for _, w := range agyLimitWords {
		if !strings.Contains(words, w) {
			return false
		}
	}
	return true
}

// spend adds u to the run's spend.
func (d *agyEvents) spend(u agyUsage) {
	d.spentLines = true
	d.spent.InputTokens += u.InputTokens
	d.spent.CacheRead += u.CacheRead
	d.spent.Output += u.Output
}

// runSpend is the run's own spend ([runSpender]): every response's and every
// checkpoint's own usage, which together are each request's once (measured on
// 1.5.30: a response is one main-loop request, a checkpoint the summary
// requests no response shows). A `result` states the whole conversation's, a
// continued session's earlier runs included, so it is never read.
func (d *agyEvents) runSpend() (runSpend, bool) {
	if !d.spentLines {
		return runSpend{}, false
	}
	return runSpend{input: d.spent.InputTokens, cacheRead: d.spent.CacheRead, output: d.spent.Output}, true
}

// spendGap implements [spendGapper]: unknown where the stream holds no event,
// so nothing states what the run spent; a figure short by a skipped line's
// tokens ([usageSkips]); one short by whatever was in flight where the
// stream ended with no result; and one
// short by what the run's web searches asked a model ([agyWebSearch]): cut, or
// unknown where the rest stated nothing. A request out as the run was stopped is its
// records' to say ([unansweredMark]).
func (d *agyEvents) spendGap() (types.SpendGap, types.SpendGapWhy) {
	spent, _ := d.runSpend()
	switch {
	case !d.sawEvent:
		return types.SpendUnknown, types.SpendWhyStreamMissing
	case d.skips.skipped:
		return d.skips.gap(spent)
	case d.results == 0:
		return shortBy(spent, types.SpendWhyEndedUnsaid)
	case d.searched:
		return shortBy(spent, types.SpendWhySearchUncounted)
	}
	return "", ""
}

// lostRequest implements [requestLoser] ([agyEvents.step]).
func (d *agyEvents) lostRequest() bool { return d.lost }

// subagentsOnRecord implements [subagentsOnRecord]: its stream shows a sub-agent's start and
// nothing of its end, and shows nothing past a call still running.
func (d *agyEvents) subagentsOnRecord() bool { return d.delegated || d.calls.len() > 0 }

// resent implements [resender] ([agyEvents.failed]).
func (d *agyEvents) resent() bool { return d.again }

// limitReport is the run's spent quota line ([limitReporter]).
func (d *agyEvents) limitReport() string { return d.limit }

// Ended implements [Decoder]: a `result`.
func (d *agyEvents) Ended() bool { return d.results > 0 }

// Requests implements [Decoder]: the run's agent steps, one for each
// `agent_response` step, its sub-agents' among them ([agyRecords]); never a checkpoint's
// summary requests, which are spend, charged off the checkpoint's usage, nor a web
// search's, which nothing states ([agyWebSearch]).
func (d *agyEvents) Requests() int { return d.requests - d.checkpoints }

// InFlight implements [Decoder]: none, as the cap's hook stops the run before
// a main-loop request past it is sent (internal/notehelper's agy-hook), and a
// checkpoint is no step.
func (d *agyEvents) InFlight() int { return 0 }

// Result implements [Decoder]: the answer, and how the run ended.
func (d *agyEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	// WORDS OF A RESPONSE THE RUN ENDED IN are the transcript's, never the answer.
	d.closes()
	text := d.answer
	res := sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text), Turns: d.requests}
	d.transcript.hand(&res)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	switch {
	case d.denied == agyWebSearch:
		res.Error = "the run used " + d.denied + ", though its model's entry denies the web, as the hook that refuses " +
			"it did not hold"
	case d.denied != "":
		res.Error = "the run used " + d.denied + ", a tool every run is refused, as the hook that refuses it " +
			"did not hold: its work may outlive the run, and the spend recorded may miss its model calls"
	case d.failure == agyCapWords:
		res.Error = "the run reached its turn cap before it answered"
		res.StoppedAtCap = true
	case d.failure != "":
		res.Error = d.failure
	case d.results == 0:
		res.Error = "the harness stopped before it reported how its run ended"
	case d.status != agySucceeded:
		res.Error = "the harness ended its run on " + firstNonBlank(d.status, "no status")
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	res.Limits = d.limit
	res.Scheduled, res.ScheduledMore = sandbox.BoundShells(d.scheduled)
	return res
}
