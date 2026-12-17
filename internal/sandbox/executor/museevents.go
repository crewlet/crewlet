package executor

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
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
	} `json:"event"`

	// CallID and Facts are a tool result's.
	CallID string `json:"call_id"`
	Facts  struct {
		Outcome  string `json:"outcome"`
		ToolName string `json:"tool_name"`
	} `json:"correlation_facts"`

	// Models is the run's usage, once per run.
	Models []museUsage `json:"models"`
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
// failed. museTraceNeedle is how the script picks such lines out.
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

// museCompactions is the compactions' summary requests a run's session
// records, which Muse makes outside the run's loop: no trace counts them and
// `run.usage` leaves them out (measured on 1.4.25 against a stand-in: 10
// requests, 7 traces, and run.usage short by the 3 summaries exactly). A
// candidate's [museSummaryMetrics] diagnostic states its requests and their
// usage, whole prompts with the cache inside; the installed event's
// summarizer_usage repeats the same request without its cache, so only
// candidates are read, one a compaction. unread says a candidate's metrics did
// not read, so its requests and usage are neither counted nor charged.
type museCompactions struct {
	calls  int
	spent  museUsage
	unread bool
}

// line reads line, a line of a session.jsonl: a compaction's candidate adds its
// summary's requests and usage, any other line nothing.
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
		var m struct {
			museUsage
			ProviderCalls int `json:"provider_calls"`
		}
		if d.Reason != museSummaryMetrics || d.Message == nil || json.Unmarshal([]byte(*d.Message), &m) != nil {
			continue
		}
		c.calls += m.ProviderCalls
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

// museChildMark is the type of the line a run's script adds to its stream
// once its harness exits, after which every line is a `model_completed`
// record of one of the session's subagents' threads written by this run
// ([museChildUsage]): Muse's `run.usage` is the main thread's alone
// (`children_included: false`), and its stream carries nothing of a child.
const museChildMark = "crewlet.child_usage"

// museEvents decodes a Muse Code run's stream ([Decoder]): its answer, off the
// last `run.terminal.completed` line; how it ended, off the last terminal and
// any run its cap stopped; the calls for its transcript; its usage, off every
// `run.usage` and, after the script's mark, its subagents' records. ONE EXEC
// MAY HOLD SEVERAL RUNS: Muse starts another once a subagent's result arrives
// after its run ended (measured on 1.4.25).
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

	// spent is what its children's records state,
	// stated whether `run.usage` was read, requests how many requests the
	// main thread made, off its session ([museTraceEvent]), and compactions
	// its sessions' summaries.
	spent  museUsage
	stated bool
	// own is what the main thread's `run.usage` states, and recorded what its
	// session's answered requests do ([museCompletedKind]).
	own, recorded museUsage
	completions   int
	requests      int
	marked        bool
	compactions   museCompactions

	transcript transcriptLines
	following  bool
}

// museCall is one call the stream started: its place and its tool.
type museCall struct {
	seq  int
	tool string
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
	case t == museTraceEvent && inEither(line, museTraceNeedle):
		d.requests++
	case t == "run.usage", t == "runtime.session" && d.marked && inEither(line, museCompletedNeedle),
		t == museTraceEvent && inEither(line, museCompletedNeedle):
		d.skips.skip()
	case t == museTraceEvent, t == "":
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
		} else {
			d.compactions.line(env.Line)
		}
	case museChildMark:
		d.marked = true
	case "runtime.session":
		// ONLY AFTER THE MARK: the script adds the run's subagents' requests
		// there, and the stream itself prints no record of a session.
		switch {
		case !d.marked:
		case p.Event.Kind == museCompletedKind && p.Event.Usage != nil:
			d.spend(*p.Event.Usage)
		case p.Event.Kind == museCandidateKind:
			d.compactions.line(line)
		}
	case "run.terminal.completed":
		d.flush()
		d.completed, d.failure, d.failureLine, d.limit = true, "", "", ""
		if !d.following {
			d.answer = p.Text
		}
	case "run.terminal.failed":
		d.flush()
		d.completed, d.limit, d.failureLine = false, "", ""
		d.failure = firstNonBlank(p.Reason, "the run failed")
		if strings.HasPrefix(p.Reason, museCapped) {
			d.capped = p.Reason
		}
		// WHOLE OR NOT AT ALL: past what a record keeps of an event, the
		// reason alone is said.
		d.failureLine = boundedEvent(line)
		if strings.Contains(p.Reason, museRateLimit) || strings.Contains(p.Reason, museBilling) {
			d.limit = d.failureLine
		}
		d.transcript.add(activityline.Words(activityline.TagError, d.failure))
	}
}

// flush adds the model's words since its last request began, if any.
func (d *museEvents) flush() {
	if text := strings.TrimSpace(d.prose.String()); text != "" {
		d.transcript.add(text)
	}
	d.prose.Reset()
}

// started notes a call's start and adds its line. The stream carries no
// call's input, so the line names the tool alone.
func (d *museEvents) started(task, tool string) {
	d.seq++
	if d.tasks.len() < maxPendingCalls {
		d.tasks.put(task, museCall{seq: d.seq, tool: tool})
	}
	for _, l := range activityline.Call(d.seq, tool, "") {
		d.transcript.add(l)
	}
}

// result adds a call's end: `tool.result`'s outcome, its text the reason of
// one that failed.
func (d *museEvents) result(p musePayload) {
	call, ok := d.calls.take(p.CallID)
	if !ok {
		d.seq++
		call = museCall{seq: d.seq, tool: firstNonBlank(p.Facts.ToolName, "tool")}
	}
	if p.Facts.Outcome == "" || p.Facts.Outcome == "success" {
		d.transcript.add(activityline.OK(call.seq, activityline.Took{}))
		return
	}
	d.transcript.add(activityline.Failed(call.seq, firstNonBlank(p.Text, p.Facts.Outcome), activityline.Took{}))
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

// limitReport is the run's rate limit or spent balance line ([limitReporter]):
// its failed terminal, only where Muse's own failure names one.
func (d *museEvents) limitReport() string { return d.limit }

// Ended implements [Decoder]: a terminal line, `run.terminal.completed` or
// `run.terminal.failed`.
func (d *museEvents) Ended() bool { return d.completed || d.failure != "" }

// Requests implements [Decoder]: the model requests the main thread's session
// records ([museTraceKind]), its every exec run's, and its sessions'
// summaries ([museCompactions]).
func (d *museEvents) Requests() int { return d.requests + d.compactions.calls }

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
	res := sandbox.Result{Text: text, SessionID: d.sessionID, DeliveredRefs: deliveredRefs(text), Turns: d.requests}
	res.Transcript, res.TranscriptElidedLines, res.TranscriptElidedBytes = d.transcript.result()
	if spent, stated := d.runSpend(); stated {
		res = spent.on(res)
	}
	switch {
	case d.capped != "":
		res.Error = d.capped
		res.RoundCapped = true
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
