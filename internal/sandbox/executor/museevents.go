package executor

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// museEnvelope is the part of one line of Muse Code's `exec --json` stream
// (1.4.25), or of a session's session.jsonl, that this runner reads:
// `{schema_version, id, stream{kind,id}, sequence, recorded_at, record_type,
// payload_type, payload}`. DECODED LOOSELY: a field a release retyped reads
// as zero, and the rest still read.
type museEnvelope struct {
	PayloadType string          `json:"payload_type"`
	Stream      museStream      `json:"stream"`
	RecordedAt  int64           `json:"recorded_at"`
	Payload     json.RawMessage `json:"payload"`
	// Line is the session's own line a script line wraps ([museTraceEvent]).
	Line json.RawMessage `json:"line"`
}

type museStream struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// musePayload is the payload fields the stream's events read, each named by
// its kind, the rest zero.
type musePayload struct {
	// Text is a delta's prose, a terminal's answer or a result's text;
	// Reason a failed terminal's words.
	Text   string `json:"text"`
	Reason string `json:"reason"`

	// Event is a task's lifecycle event.
	Event struct {
		Kind           string     `json:"kind"`
		TaskID         string     `json:"task_id"`
		TaskKind       string     `json:"task_kind"`
		IdempotencyKey string     `json:"idempotency_key"`
		Usage          *museUsage `json:"usage"`
		// Reason is a terminal's.
		Reason string `json:"reason"`
	} `json:"event"`

	// CallID and Facts are a tool result's.
	CallID string `json:"call_id"`
	Facts  struct {
		Outcome  string `json:"outcome"`
		ToolName string `json:"tool_name"`
	} `json:"correlation_facts"`

	// Models is the run's usage, once per run.
	Models []museUsage `json:"models"`

	// RunID is a session record's thread: a subagent's own.
	RunID string `json:"run_id"`
}

// museTraceEvent is the type of the lines a run's script adds to its stream
// once Muse has exited, on an end too: each a line of the main thread's
// session.jsonl that records a model request ([museTraceLine]) or a
// compaction's ([museCompactions]), wrapped as
// `{"payload_type":…,"line":<the session line>}`.
const museTraceEvent = "crewlet.muse_trace"

// museTraceKind is the session event Muse writes as it makes each model
// request: measured on 1.4.25 against a stand-in, one a request answered (13,
// 6 and 3 in three runs, as many as run.usage's calls answered or cut off),
// one for a request the run's end cut off (4, where run.usage, which an ended
// run never prints, said nothing), and none for an attempt a 429 or a 500
// failed. A subagent's record, a workflow agent's too, writes one as each of
// its requests is made (4, 7, 5 and 6 for as many answered). museTraceNeedle
// is how the script picks such lines out.
const (
	museTraceKind   = "model_input_trace_recorded"
	museTraceNeedle = `"kind":"` + museTraceKind + `"`
)

// museCompletedKind is the session event Muse writes as a request is answered,
// its usage in it, and museCompletedNeedle how the script picks it out: the spend
// of a subagent's thread, and of a main thread whose run never printed its
// `run.usage` ([museEvents.runSpend]).
const (
	museCompletedKind   = "model_completed"
	museCompletedNeedle = `"kind":"` + museCompletedKind + `"`
)

// museCandidateKind is the session event a compaction's summary writes,
// museCandidateNeedle how the script picks it out, and museSummaryMetrics the
// reason of its diagnostic stating the summary's requests ([museCompactions]).
const (
	museCandidateKind   = "context_compaction_candidate"
	museCandidateNeedle = `"kind":"` + museCandidateKind + `"`
	museSummaryMetrics  = "summary_call_metrics"
)

// museLost is the part of a run's script that reads the session records on its
// input for a model request that failed with no HTTP status that refused it and is
// sent again, the main thread's or a subagent's: measured on 1.4.25, an attempt's
// record for a request dropped mid-reply (`transport`), where a 500's names its
// `http_status`. Each key is matched on its own, wherever the record has it, and a
// record is one attempt's. Its own text escapes its quotes, so none matches. One
// whose connection was never made is told by a turn's request alone; the client's
// own retries of it read as those of one that broke, so they are marked.
const museLost = `awk '/` + unreadRecordERE + `/ { print } ` +
	`/"kind":"external_attempt"/ && /"error_kind":"/ && /"next_attempt":/ && !/"http_status":[45]/ && ` +
	`!/"error_kind":"transport_connect_unreachable"/ { print "lost" }' | crlost '^lost$'`

// museUnanswered reads one thread's session records for a request with no answer
// when they end ([openRequestRead]): its trace or an attempt opened, with neither
// its `model_completed` after it, nor an attempt a status refused, nor the end of
// a run but a cancelled one (measured on 1.4.25: a run stopped in its request and
// one stopped in a tool both end `cancelled`, told apart by words alone).
var museUnanswered = openRequestRead(
	`/"kind":"`+museTraceKind+`"/ || /"kind":"external_attempt"/ && /"phase":"opening_stream"/`,
	`/"kind":"`+museCompletedKind+`"/ || /"kind":"external_attempt"/ && /"http_status":[45]/ || `+
		`/"kind":"terminal"/ && /"terminal":"/ && !/"terminal":"cancelled"/`)

// museCompactions is the spend of the compactions' summary requests a run's
// session records, which Muse makes outside the run's loop: no trace counts
// them and `run.usage` leaves them out (measured on 1.4.25 against a
// stand-in: 10 requests, 7 traces, and run.usage short by the 3 summaries
// exactly). They are no agent steps, so the cap counts none. A candidate's
// [museSummaryMetrics] diagnostic states their usage, whole prompts with the
// cache inside; the installed event's summarizer_usage repeats the same
// request without its cache, so only candidates are read, one a compaction.
// unread says a candidate's metrics did not read, so its usage is not charged.
type museCompactions struct {
	spent  museUsage
	unread bool
}

// line reads line, a line of a session.jsonl: a compaction's candidate adds its
// summary's usage, any other line nothing.
func (c *museCompactions) line(line []byte) {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Event struct {
				Kind        string `json:"kind"`
				Diagnostics []struct {
					Message *string `json:"message"`
					Reason  string  `json:"reason"`
				} `json:"diagnostics"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.PayloadType != "runtime.session" ||
		rec.Payload.Event.Kind != museCandidateKind {
		return
	}
	for _, d := range rec.Payload.Event.Diagnostics {
		var m struct{ museUsage }
		if d.Reason != museSummaryMetrics || d.Message == nil || json.Unmarshal([]byte(*d.Message), &m) != nil {
			continue
		}
		c.spent.add(m.museUsage)
		return
	}
	c.unread = true
}

// museTraceLine reports whether line, a line of a session's session.jsonl,
// records one model request ([museTraceKind]).
func museTraceLine(line []byte) bool {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Event struct {
				Kind string `json:"kind"`
			} `json:"event"`
		} `json:"payload"`
	}
	return json.Unmarshal(line, &rec) == nil && rec.PayloadType == "runtime.session" &&
		rec.Payload.Event.Kind == museTraceKind
}

// museCompletedLine is the usage line, a line of the main thread's session.jsonl,
// states of one answered request, and whether it is one.
func museCompletedLine(line []byte) (museUsage, bool) {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Event struct {
				Kind  string     `json:"kind"`
				Usage *museUsage `json:"usage"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.PayloadType != "runtime.session" ||
		rec.Payload.Event.Kind != museCompletedKind || rec.Payload.Event.Usage == nil {
		return museUsage{}, false
	}
	return *rec.Payload.Event.Usage, true
}

// museUsage is one model's usage on `run.usage` (`models[]`), or one request's
// on a session record's `model_completed`: InputTokens is the whole prompt,
// its cached share inside it, and OutputTokens the reply, its reasoning inside
// it (measured on 1.4.25: 1000 input with 400 cached read as 1000 and 400).
type museUsage struct {
	InputTokens      int `json:"input_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
	OutputTokens     int `json:"output_tokens"`
}

// add adds u to m.
func (m *museUsage) add(u museUsage) {
	m.InputTokens += u.InputTokens
	m.CachedTokens += u.CachedTokens
	m.CacheWriteTokens += u.CacheWriteTokens
	m.OutputTokens += u.OutputTokens
}

// decodeMuseEnvelope decodes one line, false where it is no JSON object of a
// payload type.
func decodeMuseEnvelope(line []byte) (museEnvelope, bool) {
	var env museEnvelope
	if json.Unmarshal(line, &env) != nil || env.PayloadType == "" {
		return museEnvelope{}, false
	}
	return env, true
}

// The failure reasons of a run Muse Code ended on a rate limit or a spent
// balance (`run.terminal.failed`'s reason: "API error 429: rate limited
// (rate_limit_error) (after 3 provider attempts)", "API error 402: Billing
// verification failed (billing_error)", measured against a stand-in model),
// and the opening of a run its turn cap stopped ("model did not reach a
// terminal state within 2 step(s)", `--max-model-steps 2`, measured).
const (
	museRateLimit = "(rate_limit_error)"
	museBilling   = "(billing_error)"
	museCapped    = "model did not reach a terminal state within "
)

// museTerminalNeedle picks out the session record of a thread's run ending,
// `terminal` completed or failed, which a subagent's record writes as its
// last (measured on 1.4.25: every one of 7, a child failed by its own step
// limit's included): a subagent the script added requests of and no
// terminal was still working as the run ended ([museEvents.subagentGap]).
const museTerminalNeedle = `"kind":"terminal"`

// museChildMark is the type of the line a run's script adds to its stream
// once its harness exits, after which every line is a `model_completed`
// record of one of the session's subagents' threads written by this run
// ([museChildUsage]): Muse's `run.usage` is the main thread's alone
// (`children_included: false`), and its stream carries nothing of a child.
const museChildMark = "crewlet.child_usage"

// museEvents decodes a Muse Code run's stream ([Decoder]): its answer and how
// it ended, off the terminal of the run the engine ended ([museEndedEvent]),
// else the last, none where a run started after it, and any run its cap
// stopped; the calls for its transcript; its usage, off every `run.usage` and,
// after the script's mark, its subagents' records. ONE EXEC MAY HOLD SEVERAL
// RUNS: Muse starts another once a subagent's result arrives after its run
// ended (measured on 1.4.25).
type museEvents struct {
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips

	undecidedLines

	sawLine, sawEvent bool
	sessionID         string

	// prose is the model's words since its last request began, a delta at a
	// time.
	prose strings.Builder

	// answer is the last terminal's text, completed whether it said the run
	// completed, failure a failed last terminal's reason and its line, limit
	// its line where it names a rate limit or a spent balance; capped the
	// reason of any run its cap stopped.
	answer      string
	completed   bool
	failure     string
	failureLine string
	limit       string
	capped      string

	// calls is each running call's place in the transcript, by its call id.
	calls peakMap[string, museCall]
	tasks peakMap[string, museCall]
	seq   int

	// spent is what its children's records state, stated whether `run.usage`
	// was read, requests how many requests every thread made, off its record's
	// traces ([museTraceEvent], and a child's after the mark), and compactions
	// its sessions' summaries' spend.
	spent  museUsage
	stated bool
	// own is what the main thread's `run.usage` states, and recorded what its
	// session's answered requests do ([museCompletedKind]).
	own, recorded museUsage
	completions   int
	requests      int
	marked        bool
	compactions   museCompactions

	// children is each subagent thread the script added records of, by its
	// last ([museChild]); lastRequest is the instant of the main thread's last
	// request (its trace).
	children    map[string]museChild
	lastRequest int64
	// sessionOf is each subagent's session (its records' run_id) by its
	// subagent id, and stopped each subagent the main thread stopped itself.
	sessionOf map[string]string
	stopped   map[string]bool
	// shells is the shells that ended with the run ([museShellsEvent]).
	shells shellsSeen

	transcript transcriptLines
	following  bool
}

// museCall is one call the stream started: its place, its tool, and for a call of
// Muse Code's the task it runs as.
type museCall struct {
	seq  int
	tool string
	task string
}

var (
	_ runSpender    = (*museEvents)(nil)
	_ limitReporter = (*museEvents)(nil)
)

// Entries implements [Decoder].
func (d *museEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	return d.transcript.take(end)
}

// Skipped implements [Decoder].
func (d *museEvents) Skipped(line LongLine) {
	d.transcript.skip(line.Size, line.Bound)
	switch t := windowField(line.Head, "payload_type", false); {
	case t == museTraceEvent && inEither(line, museTraceNeedle),
		t == "runtime.session" && d.marked && inEither(line, museTraceNeedle):
		d.requests++
	case t == "run.usage", t == "runtime.session" && d.marked && inEither(line, museCompletedNeedle),
		t == museTraceEvent && inEither(line, museCompletedNeedle):
		d.skips.skip()
	case t == museTraceEvent, t == "", t == "runtime.session" && d.marked:
		// THE SCRIPT ADDS ONLY A TRACE: one whose kind neither end shows may
		// be a request this count cannot read.
		d.undecided++
	}
}

// Line implements [Decoder].
func (d *museEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	env, ok := decodeMuseEnvelope(line)
	if !ok {
		return
	}
	d.sawEvent = true
	if env.Stream.Kind == "session" && d.sessionID == "" {
		d.sessionID = env.Stream.ID
	}
	var p musePayload
	_ = json.Unmarshal(env.Payload, &p)
	switch env.PayloadType {
	case "run.output.delta":
		d.prose.WriteString(p.Text)
	case "task.lifecycle.proposed":
		d.flush()
		if tool, isTool := strings.CutPrefix(p.Event.TaskKind, "tool."); isTool {
			d.started(p.Event.TaskID, tool)
		}
	case "task.lifecycle.side_effect_intent":
		// THE CALL'S ID, `tool:<call id>`, which its result names.
		if id, isCall := strings.CutPrefix(p.Event.IdempotencyKey, "tool:"); isCall {
			if call, ok := d.tasks.take(p.Event.TaskID); ok {
				if d.calls.len() < maxPendingCalls {
					d.calls.put(id, call)
				}
			}
		}
	case "task.lifecycle.completed":
		d.flush()
	case "tool.result":
		d.result(p)
	case "run.usage":
		// ONCE PER RUN, the main thread's: whole prompts, cache inside.
		d.stated = true
		for _, m := range p.Models {
			d.own.add(m)
		}
	case museTraceEvent:
		if usage, ok := museCompletedLine(env.Line); ok {
			d.completions++
			d.recorded.add(usage)
		} else if museTraceLine(env.Line) {
			d.requests++
			var at struct {
				RecordedAt int64 `json:"recorded_at"`
			}
			_ = json.Unmarshal(env.Line, &at)
			d.lastRequest = max(d.lastRequest, at.RecordedAt)
		} else {
			d.compactions.line(env.Line)
			d.control(env.Line)
		}
	case museChildMark:
		d.marked = true
	case museShellEndedEvent:
		d.commandEnded(env.Line)
	case museShellsEvent:
		d.shells.line(line)
	case "runtime.session":
		// ONLY AFTER THE MARK: the script adds the run's subagents' requests
		// there, and the stream itself prints no record of a session. A trace
		// counts a request as the main thread's does, a completion charges it.
		if d.marked && p.RunID != "" {
			if d.children == nil {
				d.children = map[string]museChild{}
			}
			// ITS LAST RECORD SAYS: a child woken again after a terminal works anew.
			d.children[p.RunID] = museChild{}
			if p.Event.Kind == "terminal" {
				d.children[p.RunID] = museChild{ended: env.RecordedAt, midRequest: p.Event.Reason == museCutMidRequest}
			}
		}
		switch {
		case !d.marked:
		case p.Event.Kind == museTraceKind:
			d.requests++
		case p.Event.Kind == museCompletedKind && p.Event.Usage != nil:
			d.spend(*p.Event.Usage)
		case p.Event.Kind == museCandidateKind:
			d.compactions.line(line)
		}
	case "run.lifecycle.started":
		// A RUN STARTED SINCE THE LAST TERMINAL ENDS ON ITS OWN: an earlier
		// run's answer or failure is none of its, and one it never reports
		// reads as such. Capped stays: the exec's cap stopped a run of it.
		d.unended()
	case "run.terminal.completed", "run.terminal.failed":
		d.flush()
		d.ending(env.PayloadType, p, line)
		if d.failure != "" && d.failure != overWords {
			d.transcript.add(activityline.Words(activityline.TagError, d.failure))
		}
	case museEndedEvent:
		// THE RUN THE ENGINE ENDED ENDS THE EXEC: a run started after its
		// report is one the end never chose, whose requests and spend count
		// and whose ending is not the exec's ([museEndedReport]).
		inner, _ := decodeMuseEnvelope(env.Line)
		if inner.PayloadType == "run.terminal.completed" || inner.PayloadType == "run.terminal.failed" {
			var ended musePayload
			_ = json.Unmarshal(inner.Payload, &ended)
			d.unended()
			d.ending(inner.PayloadType, ended, env.Line)
		}
	}
}

// unended forgets how a run ended, its answer with it, the cap aside.
func (d *museEvents) unended() {
	d.answer, d.completed, d.failure, d.failureLine, d.limit = "", false, "", "", ""
}

// ending reads line, a run's terminal record of type kind, its payload p: how
// the run ended, and its answer where it completed.
func (d *museEvents) ending(kind string, p musePayload, line []byte) {
	if kind == "run.terminal.completed" {
		d.completed, d.failure, d.failureLine, d.limit = true, "", "", ""
		if !d.following {
			d.answer = p.Text
		}
		return
	}
	d.completed, d.limit = false, ""
	d.failure = firstNonBlank(p.Reason, "the run failed")
	if strings.HasPrefix(p.Reason, museCapped) {
		d.capped = p.Reason
	}
	// WHOLE OR NOT AT ALL: past what a record keeps of an event, the reason
	// alone is said.
	d.failureLine = boundedEvent(line)
	if strings.Contains(p.Reason, museRateLimit) || strings.Contains(p.Reason, museBilling) {
		d.limit = d.failureLine
	}
}

// flush adds the model's words since its last request began, if any.
func (d *museEvents) flush() {
	if text := strings.TrimSpace(d.prose.String()); text != "" {
		d.transcript.said(text)
	}
	d.prose.Reset()
}

// started notes a call's start and adds its line, which names the tool alone:
// the stream says what a command was with its result ([museCommand]), and what
// any other call was given nowhere.
func (d *museEvents) started(task, tool string) {
	d.seq++
	if d.tasks.len() < maxPendingCalls {
		d.tasks.put(task, museCall{seq: d.seq, tool: tool, task: task})
	}
	d.transcript.call(d.seq, tool, "", nil)
}

// result adds a call's end: `tool.result`'s outcome, its text the reason of
// one that failed.
func (d *museEvents) result(p musePayload) {
	call, ok := d.calls.take(p.CallID)
	if !ok {
		d.seq++
		call = museCall{seq: d.seq, tool: firstNonBlank(p.Facts.ToolName, "tool")}
	}
	var ran museCommand
	isCommand := (call.tool == museShell || call.tool == museShellInput) &&
		json.Unmarshal([]byte(p.Text), &ran) == nil && ran.Command != ""
	if call.tool == museShell && isCommand {
		d.transcript.given(call.seq, call.tool, ran.Command, []byte(ran.Command))
	}
	switch {
	case call.tool == museShellInput && isCommand:
		// IT WROTE TO THE COMMAND OR STOPPED IT, whose own call tells how that
		// ended: Muse calls one it stopped cancelled.
		d.transcript.ok(call.seq, activityline.Took{})
	case ran.State == "background_running":
		d.transcript.left(call.seq, call.task)
	case p.Facts.Outcome == "" || p.Facts.Outcome == "success":
		d.transcript.exited(call.seq, ran.ExitCode, ran.printed(), activityline.Took{})
		if meetToolOf(call.tool).hears {
			d.transcript.answeredInMeet(p.Text)
		}
	default:
		d.transcript.failed(call.seq, firstNonBlank(ran.failure(), p.Text, p.Facts.Outcome), activityline.Took{})
	}
}

// commandEnded reads the session's record of how a command left running ended
// ([museShellEndedEvent]), under the task of the call that left it so.
func (d *museEvents) commandEnded(record json.RawMessage) {
	var r struct {
		Payload struct {
			Event struct {
				TaskID string `json:"task_id"`
				Chunk  string `json:"chunk"`
			} `json:"event"`
		} `json:"payload"`
	}
	var ran museCommand
	if json.Unmarshal(record, &r) != nil || json.Unmarshal([]byte(r.Payload.Event.Chunk), &ran) != nil {
		return
	}
	switch task := r.Payload.Event.TaskID; ran.Status {
	case "completed":
		d.transcript.ended(task, exitFailure(ran.ExitCode, ran.printed()))
	case "cancelled":
		d.transcript.cut(task)
	default:
		d.transcript.ended(task, firstNonBlank(ran.failure(), "failed"))
	}
}

// museShell is the tool that runs a command and museShellInput the one that
// writes to a command left running, or stops it. museCommand is the text of
// either's result, and of the session's record of a command: that it still runs,
// or its exit code, none where a signal ended it, with how it ended and what it
// printed (measured on 1.4.25).
const (
	museShell      = "bash"
	museShellInput = "bash_input"
)

type museCommand struct {
	Command  string `json:"command"`
	State    string `json:"execution_state"`
	ExitCode int    `json:"exit_code"`
	Status   string `json:"terminal_status"`
	Reason   string `json:"terminal_reason"`
	Output   string `json:"output"`
}

// failure is why a command failed: its code and what it first printed, or how
// Muse says it ended where it has no code.
func (c museCommand) failure() string {
	return firstNonBlank(exitFailure(c.ExitCode, c.printed()), c.Reason)
}

// printed is what the command printed. Of an output past some 40,000 characters
// Muse keeps the start alone, inside words of its own (measured on 1.4.25).
func (c museCommand) printed() string {
	own, kept := strings.CutPrefix(c.Output, "<persisted-output>\n")
	_, own, _ = strings.Cut(own, "\n\nPreview (first ")
	_, start, shown := strings.Cut(own, "):\n")
	if !kept || !shown {
		return c.Output
	}
	return cutShort(strings.TrimSuffix(start, "\n...\n</persisted-output>"))
}

// spend adds u to the run's spend.
func (d *museEvents) spend(u museUsage) { d.spent.add(u) }

// runSpend is the run's own spend ([runSpender]): its main thread's, its
// subagents' records and its sessions' summaries ([museCompactions]), the prompt not
// served from the cache being the whole less its cached share.
//
// THE MAIN THREAD'S IS ITS `run.usage`, or what its answered requests record where
// that is more: Muse prints one as each run ends and none for a run stopped
// (measured on 1.4.25), whose answered requests are charged all the same.
func (d *museEvents) runSpend() (runSpend, bool) {
	if !d.stated && d.completions == 0 {
		return runSpend{}, false
	}
	u := d.own
	if d.recorded.InputTokens+d.recorded.OutputTokens > u.InputTokens+u.OutputTokens {
		u = d.recorded
	}
	u.add(d.spent)
	u.add(d.compactions.spent)
	return runSpend{input: u.InputTokens - u.CachedTokens - u.CacheWriteTokens, cacheRead: u.CachedTokens,
		cacheWrite: u.CacheWriteTokens, output: u.OutputTokens}, true
}

// subagentGap is the run's subagents' end ([sandbox.Result.SubagentGap]): cut
// where a subagent's answer cannot have reached the main thread, its records
// ending on no terminal or on one after the main thread's last request, which
// Muse hands a finished child's result in (measured on 1.4.25: every child's
// terminal before it, 5 of 5), but one the main agent stopped itself
// ([museEvents.control]); unknown where the script added none at all.
func (d *museEvents) subagentGap() types.SubagentGap {
	if !d.marked {
		return types.SubagentUnknown
	}
	for run, c := range d.children {
		if (c.ended == 0 || c.ended > d.lastRequest) && !d.stoppedByMain(run) {
			return types.SubagentCut
		}
	}
	return ""
}

// museBoundNeedle and museStopNeedle pick out of the main thread's session the
// record binding a subagent to its own session, and the main agent's own stop
// of one ([museEvents.control]).
const (
	museBoundNeedle = `"kind":"child_session_bound"`
	museStopNeedle  = `"command_kind":"stop"`
)

// control reads line, a line of the main thread's session, for a subagent's
// session and for the main agent's own stop of one: subagent_cancel records
// `owner_command_recorded` of kind stop by its parent agent (measured on
// 1.4.25), where an end, the deadline or a kill records none, though either
// leaves the child the same `cancelled` terminal.
func (d *museEvents) control(line []byte) {
	var rec struct {
		PayloadType string `json:"payload_type"`
		Payload     struct {
			Record struct {
				Kind        string `json:"kind"`
				Child       string `json:"child_session_id"`
				Subagent    string `json:"subagent_id"`
				CommandKind string `json:"command_kind"`
				Actor       struct {
					Kind string `json:"kind"`
				} `json:"actor"`
			} `json:"record"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Payload.Record.Subagent == "" {
		return
	}
	r := rec.Payload.Record
	switch {
	case rec.PayloadType == "subagent.control.child_session_bound" && r.Child != "":
		if d.sessionOf == nil {
			d.sessionOf = map[string]string{}
		}
		d.sessionOf[r.Subagent] = r.Child
	case rec.PayloadType == "subagent.control.owner_command_recorded" && r.CommandKind == "stop" &&
		r.Actor.Kind == "parent_agent":
		if d.stopped == nil {
			d.stopped = map[string]bool{}
		}
		d.stopped[r.Subagent] = true
	}
}

// stoppedByMain reports whether the subagent whose session is run the main
// agent stopped itself.
func (d *museEvents) stoppedByMain(run string) bool {
	for subagent := range d.stopped {
		if d.sessionOf[subagent] == run {
			return true
		}
	}
	return false
}

// museChild is how a subagent's records the script added end: ended, the
// instant of its run's terminal where the last of them was one, else 0; and
// midRequest, a terminal that cut a model request in flight.
type museChild struct {
	ended      int64
	midRequest bool
}

// museCutMidRequest is the reason of a subagent's terminal that cut its model
// request in flight, an end's and its own parent's stop alike (measured on
// 1.4.25), where one between requests says otherwise.
const museCutMidRequest = "cancelled during model step"

// childCutMidRequest reports whether a subagent's request was in flight as it
// ended, or as the run did: no record answers it, so its spend is short.
func (d *museEvents) childCutMidRequest() bool {
	for _, c := range d.children {
		if c.ended == 0 || c.midRequest {
			return true
		}
	}
	return false
}

// noneAnswered implements [noneAnswerer]: ONE request traced and no answer
// recorded. With two, the first was answered, and its record is missing.
func (d *museEvents) noneAnswered() bool {
	return d.Requests() == 1 && d.completions == 0 && !d.stated && d.spent == museUsage{}
}

// limitReport is the run's rate limit or spent balance line ([limitReporter]):
// its failed terminal, only where Muse's own failure names one.
func (d *museEvents) limitReport() string { return d.limit }

// Ended implements [Decoder]: a terminal line, `run.terminal.completed` or
// `run.terminal.failed`.
func (d *museEvents) Ended() bool { return d.completed || d.failure != "" }

// Requests implements [Decoder]: the agent steps the session's records trace
// ([museTraceKind]), the main thread's every exec run's and each subagent's,
// a workflow's agents among them, as the live count counts them
// ([Muse.threadsCount]); never its sessions' summaries, which are spend
// ([museCompactions]).
func (d *museEvents) Requests() int { return d.requests }

// InFlight implements [Decoder]: none, as Muse's own --max-model-steps stops
// before the next request (measured on 1.4.25: a cap of 3, 3 requests).
func (d *museEvents) InFlight() int { return 0 }

// Result implements [Decoder]: the answer, and how the run ended.
func (d *museEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	if !d.sawEvent {
		return sandbox.Result{Error: "the harness's output is not its event stream, so it never reported how its run ended"}
	}
	d.flush()
	text := strings.TrimSpace(d.answer)
	res := sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text), Turns: d.requests,
		SubagentGap: d.subagentGap()}
	res = d.shells.on(res)
	d.transcript.hand(&res)
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	switch {
	case d.capped != "":
		res.Error = d.capped
		res.StoppedAtCap = true
	case d.failure != "":
		res.Error = d.failure
		res.Event = d.failureLine
	case !d.completed:
		res.Error = "the harness stopped before it reported how its run ended"
	case text == "":
		res.Error = "the harness produced no answer"
	default:
		res.Success = true
	}
	res.Limits = d.limit
	return res
}
