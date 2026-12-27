package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// piLine is the part of one line of Pi's `--mode json` stream (1.6.0) that this
// runner reads, or of the script's own mark ([piExtensionMark]). DECODED
// LOOSELY: a field a release retyped reads as zero, and the rest still read.
type piLine struct {
	Type string `json:"type"`
	// ID is the session's, on the stream's `session` header line.
	ID string `json:"id"`
	// Message is a message_start/message_end's message.
	Message *piMessage `json:"message"`
	// A tool call's start and end.
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	IsError    bool            `json:"isError"`
	// Result is a tool's result on tool_execution_end and a compaction's on
	// compaction_end, each read on its own type.
	Result json.RawMessage `json:"result"`
	// Entry is an entry pi or an extension appended (entry_appended).
	Entry *piEntry `json:"entry"`
	// Aborted is agent_settled's and compaction_end's; Reason, ErrorMessage and
	// WillRetry a compaction's or a retry's.
	Aborted      bool   `json:"aborted"`
	Reason       string `json:"reason"`
	ErrorMessage string `json:"errorMessage"`
	Attempt      int    `json:"attempt"`
	MaxAttempts  int    `json:"maxAttempts"`
}

// piMessage is a message as the stream and the session record carry it: its
// role (`user`, `assistant`, `toolResult`, `system`, `custom`), its content (a
// string, or an array of text, thinking and toolCall blocks), and on an
// assistant message why it stopped (`stop`, `toolUse`, `length`, `error`,
// `aborted`), its error and its usage, which a tool's result may carry too.
type piMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Usage        *piUsage        `json:"usage"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	IsError      bool            `json:"isError"`
}

// piUsage is one request's usage: `input` the prompt NOT served from the
// cache, its cached shares beside it (measured on 1.6.0).
type piUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

// add adds o's usage to u.
func (u *piUsage) add(o piUsage) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
}

// piEntry is one session entry (session format 3), as the record holds it and
// entry_appended prints it: its tree place, its type, and each type's fields
// read here.
type piEntry struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	ParentID   string          `json:"parentId"`
	Timestamp  string          `json:"timestamp"`
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	// Details and Data are an extension's own, raw: another extension's of
	// another shape must not lose the entry its place on the branch.
	Details json.RawMessage `json:"details"`
	Data    json.RawMessage `json:"data"`
	Message *piMessage      `json:"message"`
	Summary string          `json:"summary"`
	// TargetID is a context_edit's: the entry it takes out of what the model
	// reads, or replaces.
	TargetID string `json:"targetId"`
	// Usage is a usage entry's, or a compaction's: what a request no message
	// carries spent.
	Usage *piUsage `json:"usage"`
}

// inbox is the inbox id a note's details carry, "" for none.
func (e piEntry) inbox() string {
	var d struct {
		Inbox string `json:"inbox"`
	}
	_ = json.Unmarshal(e.Details, &d)
	return d.Inbox
}

// data is the extension's own data of the entry, zero where it has none of
// this shape.
func (e piEntry) data() piEntryData {
	var d piEntryData
	_ = json.Unmarshal(e.Data, &d)
	return d
}

// piEntryData is the data of the extension's own entries: the cap that
// stopped the run, the servers that offered no tool or an mcp.json entry
// redefines, why pi leaves their tools out of its requests, the context pi
// reported, what a branch summary spent.
type piEntryData struct {
	Turns         int      `json:"turns"`
	Missing       []string `json:"missing"`
	Redefined     []string `json:"redefined"`
	Hidden        string   `json:"hidden"`
	Tokens        int64    `json:"tokens"`
	ContextWindow int64    `json:"contextWindow"`
	Usage         piUsage  `json:"usage"`
}

// piContent is a message's content as text blocks and tool calls: a string is
// one text block.
type piContent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// piBlocks is raw's blocks, a string read as one text block; none for content
// of no shape read.
func piBlocks(raw json.RawMessage) []piContent {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		return []piContent{{Type: "text", Text: s}}
	}
	var blocks []piContent
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

// piText is the text blocks of raw, joined.
func piText(raw json.RawMessage) string {
	var parts []string
	for _, b := range piBlocks(raw) {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// decodePiLine decodes one line, false where it is no JSON object of a type.
func decodePiLine(line []byte) (piLine, bool) {
	var ev piLine
	if err := json.Unmarshal(line, &ev); err != nil {
		var typed struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &typed) != nil || typed.Type == "" {
			return piLine{}, false
		}
		return piLine{Type: typed.Type}, true
	}
	return ev, ev.Type != ""
}

// piAnswered is whether an assistant message stopped as an answer the model
// gave: `stop`, `toolUse` or `length`, never `error` or `aborted`.
func piAnswered(stop string) bool { return stop == "stop" || stop == "toolUse" || stop == "length" }

// piEvents decodes a Pi run's stream ([Decoder]): its answer, the last
// assistant message's text; how it ended, off the last assistant message, the
// extension's entries and agent_settled; the calls for its transcript; and its
// own spend, the usage of every assistant message, compaction, tool result,
// usage entry and branch summary (the stream carries this process's messages alone, a resumed run's included).
type piEvents struct {
	// lost is whether pi sent again a request no status refused ([requestLoser]).
	lost bool
	// broke says the newest assistant message is a failed attempt no word of which says
	// it was refused or never sent ([piEvents.answered]).
	broke bool
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips

	undecidedLines

	sawLine, sawEvent bool
	sessionID         string

	// answer is the last assistant message's text, stop why it stopped, and
	// failure its error: the provider's status and words, which the entry's
	// limit and sign-in markers are matched against, alone, never the model's
	// prose beside them.
	answer, stop, failure string

	// marked is the script's mark ([piExtensionMark]); armed the extension's
	// word that it ran; capped the cap it says
	// stopped the run; missing the servers it says offered no tool,
	// redefined those an mcp.json entry stood in for; hidden why pi leaves
	// their tools out of its requests; settled and aborted agent_settled's.
	marked, armed    bool
	capped           int
	missing          []string
	redefined        []string
	hidden           string
	settled, aborted bool
	overflowFailed   string
	requests         int
	// asking is whether a model request is out ([piEvents.unanswered]).
	asking bool
	// retrying is whether the last request ended in a failed attempt, which
	// the next assistant message retries ([piEvents.counted]).
	retrying bool

	spent  piUsage
	last   int64
	window int64

	calls peakMap[string, int]
	seq   int

	// shells is what the agent left running, which ended with the run.
	shells shellsSeen

	transcript transcriptLines
	following  bool
}

var (
	_ runSpender     = (*piEvents)(nil)
	_ contextReader  = (*piEvents)(nil)
	_ windowReporter = (*piEvents)(nil)
)

// Entries implements [Decoder].
func (d *piEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	return d.transcript.take(end)
}

// Skipped implements [Decoder].
func (d *piEvents) Skipped(line LongLine) {
	d.transcript.skip(line.Size, line.Bound)
	// AN ASSISTANT MESSAGE'S STOP FOLLOWS ITS CONTENT, so the tail reads it, and
	// so does a tool result's usage.
	switch lineType(line) {
	case "message_end":
		d.asking = false
		role := windowField(line.Head, "role", false)
		stop := windowField(line.Tail, "stopReason", true)
		switch {
		case role == "assistant" && stop != "":
			d.counted(stop)
			d.answered(stop, windowField(line.Tail, "errorMessage", true))
			d.skips.skip()
		case role == "" || role == "assistant":
			d.undecided++
			if role == "assistant" {
				d.skips.skip()
			}
		case role == "toolResult" && bytes.Contains(line.Tail, []byte(`"usage":{`)):
			d.skips.skip()
		}
	case "compaction_end":
		d.asking = false
		d.skips.skip()
	case "":
		d.undecided++
	}
}

// Line implements [Decoder].
func (d *piEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	ev, ok := decodePiLine(line)
	if !ok {
		return
	}
	d.sawEvent = true
	switch ev.Type {
	case "session":
		d.sessionID = firstNonBlank(ev.ID, d.sessionID)
	case piExtensionMark:
		d.marked = true
	case piShellsEvent:
		d.shells.line(line)
	case "turn_start", "compaction_start":
		d.asking = true
		// A PROMPT TOO LONG IS REFUSED, whatever its words: pi compacts and asks again.
		d.broke = d.broke && ev.Reason != "overflow"
	case "message_end":
		switch m := ev.Message; {
		case m == nil:
		case m.Role == "assistant":
			d.asking = false
			d.assistant(*m)
		case m.Role == "toolResult" && m.Usage != nil:
			// A TOOL THAT ASKED A MODEL ITSELF (codemode's classifier and image
			// calls, an extension's) states what that spent on its result, and
			// nowhere else.
			d.spent.add(*m.Usage)
		}
	case "tool_execution_start":
		d.started(ev)
	case "tool_execution_end":
		d.completed(ev)
	case "entry_appended":
		if ev.Entry != nil {
			d.entry(*ev.Entry)
		}
	case "auto_retry_start":
		d.lost = d.lost || piBroke(ev.ErrorMessage)
		d.transcript.add(activityline.Words(activityline.TagError, fmt.Sprintf("retrying (attempt %d of %d): %s",
			ev.Attempt, ev.MaxAttempts, firstLine(ev.ErrorMessage, transcriptDetailLimit))))
	case "compaction_end":
		d.asking = false
		d.compacted(ev)
	case "agent_settled":
		d.settled, d.aborted = true, ev.Aborted
	}
}

// assistant reads one assistant message: its answer, its stop, its failure and
// its usage.
func (d *piEvents) assistant(m piMessage) {
	d.counted(m.StopReason)
	d.answered(m.StopReason, m.ErrorMessage)
	if m.Usage != nil {
		u := *m.Usage
		d.spent.add(u)
		if whole := int64(u.Input + u.CacheRead + u.CacheWrite); whole > 0 {
			d.last = whole
		}
	}
	d.stop = m.StopReason
	text := piText(m.Content)
	if !d.following {
		d.answer = text
	}
	if strings.TrimSpace(text) != "" {
		d.transcript.said(text)
	}
	d.failure = ""
	if m.StopReason == "error" {
		d.failure = firstNonBlank(m.ErrorMessage, "the model's request failed")
		d.transcript.add(activityline.Words(activityline.TagError, firstLine(d.failure, transcriptDetailLimit)))
	}
}

// entry reads one entry the run appended: the extension's own, a note it
// handed over, and the spend of a request no message carries. That is pi's own
// where it sends its last prompt again to keep the provider's cache warm
// (`cache_warm`, on by default), or another extension's (`pi.appendUsage`), and
// EVERY KIND IS SPEND: pi counts each in its session's totals and asks a reader
// to take one it does not know for ordinary usage. It is no turn of the
// agent's, so [piEvents.Requests] and the newest prompt leave it out.
func (d *piEvents) entry(e piEntry) {
	switch {
	case (e.Type == "usage" || e.Type == "compaction") && e.Usage != nil:
		// A COMPACTION AN EXTENSION APPENDS IS AN ENTRY ALONE: pi's own ends in
		// a `compaction_end` and appends no such line ([piEvents.compacted]).
		d.spent.add(*e.Usage)
	case e.Type == "custom" && e.CustomType == piBranchType:
		d.spent.add(e.data().Usage)
	case e.Type == "custom" && e.CustomType == piArmedType:
		d.armed = true
	case e.Type == "custom" && e.CustomType == piCapType:
		d.capped = max(e.data().Turns, 1)
	case e.Type == "custom" && e.CustomType == piBridgeType:
		d.missing, d.redefined, d.hidden = e.data().Missing, e.data().Redefined, e.data().Hidden
	case e.Type == "custom" && e.CustomType == piContextType:
		if w := e.data().ContextWindow; w > 0 && (d.window == 0 || w < d.window) {
			d.window = w
		}
	case e.Type == "custom_message" && (e.CustomType == piNoteType || e.CustomType == piHoldType):
		var text string
		if json.Unmarshal(e.Content, &text) != nil {
			text = piText(e.Content)
		}
		d.transcript.handed(text)
	}
}

// compacted reads a compaction's end: its own request's usage, and a failure
// recovering from a conversation past the model's window.
func (d *piEvents) compacted(ev piLine) {
	var result struct {
		Usage *piUsage `json:"usage"`
	}
	if json.Unmarshal(ev.Result, &result) == nil && result.Usage != nil {
		d.spent.add(*result.Usage)
	}
	if ev.ErrorMessage != "" && !ev.Aborted && ev.Reason == "overflow" {
		d.overflowFailed = ev.ErrorMessage
	}
	if len(ev.Result) > 0 && string(ev.Result) != "null" {
		d.transcript.add(activityline.Words(activityline.TagNote, "the conversation was compacted"))
	}
}

// started notes a call's start and adds its line.
func (d *piEvents) started(ev piLine) {
	d.seq++
	if d.calls.len() < maxPendingCalls {
		d.calls.put(ev.ToolCallID, d.seq)
	}
	d.transcript.call(d.seq, firstNonBlank(ev.ToolName, "tool"), piSubject(ev.Args), ev.Args)
}

// completed adds a call's end.
func (d *piEvents) completed(ev piLine) {
	seq, ok := d.calls.take(ev.ToolCallID)
	if !ok {
		d.seq++
		seq = d.seq
	}
	code, printed := piExit(ev)
	var result struct {
		Content json.RawMessage `json:"content"`
	}
	if !ev.IsError {
		d.transcript.exited(seq, code, printed, activityline.Took{})
		if meetToolOf(ev.ToolName).hears && json.Unmarshal(ev.Result, &result) == nil {
			d.transcript.answeredInMeet(piText(result.Content))
		}
		return
	}
	_ = json.Unmarshal(ev.Result, &result)
	d.transcript.failed(seq, firstNonBlank(exitFailure(code, printed), piText(result.Content), "failed"),
		activityline.Took{})
}

// piExit is what the command of a finished `bash` call exited with and printed,
// 0 for a call of any other tool, whose structured content is its server's.
func piExit(ev piLine) (code int, printed string) {
	var result struct {
		Shell struct {
			Output   string `json:"output"`
			ExitCode int    `json:"exit_code"`
		} `json:"structuredContent"`
	}
	if ev.ToolName != "bash" || json.Unmarshal(ev.Result, &result) != nil {
		return 0, ""
	}
	return result.Shell.ExitCode, result.Shell.Output
}

// piSubject is a call's input as a transcript names it: the field that says
// what it acts on, else the input as compact JSON.
func piSubject(raw json.RawMessage) string {
	var input struct {
		Command string `json:"command"`
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
		URL     string `json:"url"`
	}
	_ = json.Unmarshal(raw, &input)
	if subject := firstNonBlank(input.Command, input.Path, input.Pattern, input.URL); subject != "" {
		return subject
	}
	return compactInput(raw)
}

// runSpend is the run's own spend ([runSpender]): every request the stream
// shows this process making, the usage of each assistant message, compaction,
// tool result, usage entry and branch summary (the extension's record of it),
// stated wherever a request was read. They are the five pi's own session totals
// add up, each request on one of them.
func (d *piEvents) runSpend() (runSpend, bool) {
	if !d.sawEvent {
		return runSpend{}, false
	}
	u := d.spent
	return runSpend{input: u.Input, cacheRead: u.CacheRead, cacheWrite: u.CacheWrite, output: u.Output}, true
}

// request is the newest request's whole prompt ([contextReader]): the last
// assistant message whose usage states one.
func (d *piEvents) request() contextRead {
	if d.last > 0 {
		return contextRead{measure: sandbox.RequestMeasure{Tokens: d.last, Own: true}}
	}
	return contextRead{why: "the stream reports no request with a usage: the run made none"}
}

// reportedWindow is the least model window pi reported holding the run to
// ([windowReporter]): the extension's context entries, from pi's own
// getContextUsage().
func (d *piEvents) reportedWindow() int64 { return d.window }

// Ended implements [Decoder]: `agent_settled`, which pi prints as its run
// ends, aborted or not.
func (d *piEvents) Ended() bool { return d.settled }

// Requests implements [Decoder]: the assistant messages the stream holds, one
// a request, but for one aborted before it was made, and a failed attempt and
// the retries after it counted once, as the one request they are.
func (d *piEvents) Requests() int { return d.requests }

// InFlight implements [Decoder]: none, as the extension aborts the turn
// before its request (measured on 1.6.0: a cap of 3, 3 requests).
func (d *piEvents) InFlight() int { return 0 }

// piRefused matches the words of a failed attempt that state the status its
// vendor refused it with, which bills nothing: measured on 1.6.0, a 500's open
// with `500: ` where a connection dropped mid-reply says `terminated: …`. pi
// states a retry's cause in words alone, and a client that gives no status has
// the refusal's own: throttled, over a quota or a rate, or overloaded.
var piRefused = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)^[45][0-9][0-9]\b|\bstatus(?: code)?:? [45][0-9][0-9]\b` +
		`|throttl|rate.?limit|too many requests|quota|overloaded|service.?unavailable|internal.?server.?error`)
})

// piUnsent matches those of one whose connection was never made, so that no
// vendor was sent it: Node's codes for a refused port (measured on 1.6.0) and an
// unknown host.
var piUnsent = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b(?:ECONNREFUSED|ENOTFOUND|EAI_AGAIN)\b`)
})

// piBroke is whether a failed attempt's words say neither, so that its vendor may have
// answered and charged it. Words this build doesn't know are taken for that.
func piBroke(words string) bool {
	return !piRefused().MatchString(words) && !piUnsent().MatchString(words)
}

// answered takes one assistant message's stop, and its error's words. A failed attempt
// followed by another message was sent again, whether or not a release still announces
// its retries as this build reads them (`auto_retry_start`).
func (d *piEvents) answered(stop, words string) {
	d.lost = d.lost || d.broke && stop != "aborted"
	d.broke = stop == "error" && piBroke(words)
}

// lostRequest implements [requestLoser]: pi runs no sub-agent of its own.
func (d *piEvents) lostRequest() bool { return d.lost }

// unanswered implements [unanswerer]: pi dies on its end's signal and says
// nothing more, so a turn or a compaction begun with no message ended after it
// is a request cut off. One refused ended in an error's message, and pi waits to
// try again before it begins the next turn (measured on 1.6.0).
func (d *piEvents) unanswered() bool { return d.asking }

// counted counts the request one assistant message ended. PI WRITES EVERY
// FAILED ATTEMPT AS A MESSAGE OF ITS OWN (`stopReason: "error"`), then retries
// it: measured on 1.6.0, a 429 and a 500 each retried once wrote 8 messages
// for 6 requests, and a 429 retried until pi gave up wrote 4 for none answered.
// An attempt the vendor refused bills nothing, so the attempts and the answer
// that ends them are one request, counted at the first.
func (d *piEvents) counted(stop string) {
	switch {
	case stop == "aborted":
	case stop == "error":
		if !d.retrying {
			d.requests++
		}
		d.retrying = true
	case d.retrying:
		d.retrying = false
	default:
		d.requests++
	}
}

// unheld implements [enforcerReporter]: a run its script marked as loading the
// extension, whose extension never said it ran.
func (d *piEvents) unheld() string {
	if !d.marked || d.armed {
		return ""
	}
	return "the run's extension never ran, so the seat's tools, its notes and its turn cap were not there: " +
		(Pi{}).notesOffWhy()
}

// Result implements [Decoder]: the answer, and how the run ended.
//
// A RUN WHOSE EXTENSION NEVER RAN fails whatever it answered: its script printed
// the mark ([piExtensionMark]) and its stream lacks the extension's word, so the
// seat's tools, its notes and its cap were never there. So does one whose
// requests number more than its cap. PI EXITS 0 ON A MODEL'S ERROR in JSON mode,
// so the stream, never the exit code, says a request failed: its last assistant
// message's `error`.
func (d *piEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	text := strings.TrimSpace(d.answer)
	res := d.shells.on(sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text), Turns: d.requests})
	d.transcript.hand(&res)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	switch {
	case d.unheld() != "":
		res.Error = d.unheld()
	case len(d.redefined) > 0:
		res.Error = fmt.Sprintf("the seat's tools never reached this run: %s, which pi uses in place of the "+
			"server the run registers under that name; rename that entry", strings.Join(d.redefined, "; "))
	case len(d.missing) > 0:
		res.Error = fmt.Sprintf("the seat's tools never reached this run: no tool of %s was offered, so its "+
			"MCP server was unreachable or refused the run's token", strings.Join(d.missing, ", "))
	case d.hidden != "":
		res.Error = "the seat's tools never reached the model: " + d.hidden
	case d.capped > 0 && d.aborted:
		res.Error = fmt.Sprintf("this run reached its turn cap of %d model turns and was stopped", d.capped)
		res.StoppedAtCap = true
	case d.overflowFailed != "":
		res.Error = "the conversation outgrew the model's context and pi could not compact it: " + d.overflowFailed
		res.ContextExhausted = true
	case d.failure != "":
		res.Error = d.failure
	case !d.settled:
		res.Error = "the harness stopped before it reported how its run ended"
	case d.aborted || d.stop == "aborted":
		res.Error = "the run was aborted before it finished"
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	return res
}
