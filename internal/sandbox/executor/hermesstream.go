package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// hermesEvent is the part of one stream line this runner reads: Hermes's
// `--format stream-json` events (system, text, tool_use, tool_result, result)
// and the lines the run's script adds after them.
type hermesEvent struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	CallID    string          `json:"tool_call_id"`
	Input     json.RawMessage `json:"input"`
	Output    string          `json:"output"`
	IsError   bool            `json:"is_error"`
	SessionID string          `json:"session_id"`
	ExitCode  int             `json:"exit_code"`
	Error     string          `json:"error"`
	Line      json.RawMessage `json:"line"`
	Rounds    int             `json:"rounds"`
	Said      int             `json:"said"`
	Before    []int           `json:"before"`
	After     []int           `json:"after"`
}

// hermesRequest is one line of the plugin's record of a response
// ([hermesRequestEvent]): `input_tokens` without the cached part, as Hermes
// normalises a response (measured on 0.23.3: 67 + 40 cached of a 107-token
// prompt), and `output_tokens` with any reasoning in it. AuxTask names an
// auxiliary call's task (`compression`, `title_generation`), a request outside
// the loop that Hermes normalises the same way and reports to no other hook
// (measured on 0.23.3: a compression's summary, 80,004 tokens, only there).
type hermesRequest struct {
	AuxTask       string `json:"aux_task"`
	TurnID        string `json:"turn_id"`
	Model         string `json:"model"`
	FinishReason  string `json:"finish_reason"`
	ContextLength int64  `json:"context_length"`
	ToolCalls     int    `json:"tool_calls"`
	// Delegated is the calls of it that ran sub-agents.
	Delegated []string `json:"delegated"`
	// Command is, on a line that records no response, how a command ended whose
	// answer the stream cut.
	Command *hermesCommand `json:"command"`
	Usage   struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		CacheRead  int `json:"cache_read_tokens"`
		CacheWrite int `json:"cache_write_tokens"`
	} `json:"usage"`
}

// hermesEvents decodes a Hermes run's stream ([Decoder]): the model's words and
// tool calls for the transcript, the result event's answer and status, and,
// once the run is over, the plugin's record and the round cap's line.
type hermesEvents struct {
	// skips notes a usage line past the read bound ([spendGapper]).
	skips usageSkips

	undecidedLines
	subagentLedger

	transcript transcriptLines
	// seq numbers the run's tool calls, and calls is each started one.
	seq   int
	calls peakMap[string, hermesCall]
	// words is the model's text since its last call or answer, said as one
	// entry when the next call starts or the run ends.
	words strings.Builder
	// answer is the result event's text; done says a result event came.
	answer        string
	answerDropped int
	readBound     int
	exitCode      int
	failure       string
	done          bool
	sawLine       bool
	following     bool
	capped        int
	// limited is whether a sub-agent met its own step limit ([hermesEnded]).
	limited bool
	record  hermesRecord
	hermesNoteTurns
	// waitSaid is the last line on a wait that was read ([hermesEvents.waits]).
	waitSaid string
	// calledSince is whether the main agent called a tool with a delegation
	// yet to be heard, and recorded whether the plugin recorded a response of it.
	calledSince, recorded bool
}

// hermesRecord is what the plugin's records say together, one a response
// ([hermesRequest]), kept as running figures rather than each record, so
// what a reading holds and what its measure walks ([heldBytes]) stay the
// same however many responses the run made: their count, their usage summed,
// the least window any stated, and the main agent's last turn with how many of
// its responses called a tool, its sub-agents' among them in the record and not
// in the count.
type hermesRecord struct {
	requests int
	spend    runSpend
	window   int64
	turn     string
	rounds   int
	// unheard is the responses the session store booked and no hook was called
	// for, unheardSpent what they spent, and behind says the store could not be
	// held against the record.
	unheard      int
	unheardSpent runSpend
	behind       bool
}

// hold books what the session store says the run spent and the plugin never
// heard: before and after are what it held for the run's sessions as the
// launch began and once its gateway had gone (hermes_carry.py's spent). ONLY
// WHAT IS MISSING, since both count the same responses, and nothing where none
// is, whatever tokens the store counts for them. A store that holds
// fewer than were heard lost some of its own, as one whose gateway was killed
// did: the record stands, and the figure is marked short.
func (h *hermesRecord) hold(before, after []int) {
	const kinds = 5
	if len(before) != kinds || len(after) != kinds || after[0]-before[0] < h.requests {
		h.behind = true
		return
	}
	if h.unheard = after[0] - before[0] - h.requests; h.unheard == 0 {
		return
	}
	h.requests += h.unheard
	into := []*int{&h.unheardSpent.input, &h.unheardSpent.output, &h.unheardSpent.cacheRead, &h.unheardSpent.cacheWrite}
	for i, kind := range []*int{&h.spend.input, &h.spend.output, &h.spend.cacheRead, &h.spend.cacheWrite} {
		*into[i] = max(0, after[i+1]-before[i+1]-*kind)
		*kind += *into[i]
	}
}

// add counts r in h: an auxiliary call's spend and count alone, as it is no
// response of a turn's loop.
func (h *hermesRecord) add(r hermesRequest) {
	h.requests++
	h.spend.input += r.Usage.Input
	h.spend.cacheRead += r.Usage.CacheRead
	h.spend.cacheWrite += r.Usage.CacheWrite
	h.spend.output += r.Usage.Output
	if r.AuxTask != "" {
		return
	}
	if r.ContextLength > 0 && (h.window == 0 || r.ContextLength < h.window) {
		h.window = r.ContextLength
	}
	if hermesDelegated(r.TurnID) {
		return
	}
	if r.TurnID != h.turn {
		h.turn, h.rounds = r.TurnID, 0
	}
	if r.ToolCalls > 0 {
		h.rounds++
	}
}

// hermesDelegated reports whether a turn is a sub-agent's: a turn's id is its
// session, its task and a digest, and a sub-agent's task is `sa-` and its place
// in its delegation (measured on 0.23.3).
func hermesDelegated(turn string) bool { return strings.Contains(turn, ":sa-") }

// bound is [hermesEvents.readBound], or [sandbox.MaxFileBytes] where unset.
func (d *hermesEvents) bound() int {
	if d.readBound > 0 {
		return d.readBound
	}
	return sandbox.MaxFileBytes
}

// Entries implements [Decoder].
func (d *hermesEvents) Entries(end bool) []string {
	d.following = true
	d.answer = ""
	d.record = hermesRecord{}
	if end {
		d.sayWords()
	}
	return d.transcript.take(end)
}

// Line implements [Decoder].
func (d *hermesEvents) Line(line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	d.sawLine = true
	var ev hermesEvent
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	switch ev.Type {
	case "system":
		// A RELAUNCH after a discard starts its own stream ([hermesDiscard]):
		// the refused launch's ending is not the run's.
		d.restore(hermesEnding{})
	case "text":
		d.noteHeard()
		d.mainAnswered()
		d.words.WriteString(ev.Text)
	case "tool_use":
		d.noteHeard()
		// NO REPLY BY ITSELF: one beside a delegation, in the same response, runs
		// once the delegation is over ([hermesEvents.replied]).
		d.calledSince = d.calledSince || d.open.len() > 0
		if ev.Name == hermesDelegate {
			d.subagentStarted(ev.CallID)
		}
		d.sayWords()
		d.seq++
		var asks hermesRan
		_ = json.Unmarshal(ev.Input, &asks)
		d.calls.put(ev.CallID, hermesCall{seq: d.seq, process: asks.ID})
		d.transcript.call(d.seq, ev.Name, kimiSubject(ev.Input), ev.Input)
	case "tool_result":
		if d.subagentAtWork(ev.CallID) {
			interrupted, limited := hermesEnded(ev.Output)
			d.subagentEnds(ev.CallID, interrupted)
			d.limited = d.limited || limited
		}
		call, known := d.calls.take(ev.CallID)
		if !known {
			d.seq++
			call.seq = d.seq
			d.transcript.call(call.seq, ev.Name, "", nil)
		}
		if ev.Name == hermesProcesses {
			d.asked(call.process, ev.Output)
		}
		var said hermesAnswer
		whole := hermesSays(ev.Output, &said)
		switch {
		case ev.Name == hermesTerminal && !whole && strings.HasPrefix(ev.Output, "{"):
			why := ""
			if ev.IsError {
				why = cutShort(hermesShown(ev.Output, "output"))
			}
			d.transcript.unfinished(call.seq, ev.CallID, why)
		case ev.IsError || ev.Name == hermesTerminal && said.Code != 0:
			d.transcript.failed(call.seq, firstNonBlank(exitFailure(said.Code, firstNonBlank(said.Output, said.Error)),
				said.Error, ev.Output, "failed"), activityline.Took{})
		case ev.Name == hermesTerminal && said.Process != "":
			// ITS CODE IS THE START'S, 0 while the command runs on.
			d.transcript.left(call.seq, said.Process)
		default:
			d.transcript.ok(call.seq, activityline.Took{})
			if meetToolOf(ev.Name).hears {
				d.transcript.answeredInMeet(hermesServerSaid(ev.Output))
			}
		}
	case "result":
		if strings.TrimSpace(ev.Text) != "" {
			d.mainAnswered()
		}
		wrote, failure := d.words.String(), strings.TrimSpace(ev.Error)
		d.sayWords()
		d.done, d.exitCode = true, ev.ExitCode
		d.failure = hermesAccount(failure, ev.Text, wrote)
		if !d.following {
			d.keepAnswer(strings.TrimSpace(ev.Text))
		}
		if failure != "" {
			d.transcript.add(activityline.Words(activityline.TagError, failure))
		}
	case noteTurnEvent, noteTurnFailedEvent, holdLostEvent, hermesOwnTurnEvent, hermesOwnAnswerEvent:
		d.heldLine(ev)
	case hermesWaitEvent, hermesBackEvent:
		d.waits(ev.Type, ev.Line)
	case hermesRequestEvent:
		var r hermesRequest
		if json.Unmarshal(ev.Line, &r) != nil {
			return
		}
		if c := r.Command; c != nil {
			d.transcript.ended(c.CallID, exitFailure(c.Code, printedEnds{c.Start, c.End, c.Over}.String()))
			return
		}
		if !d.following {
			d.record.add(r)
		}
		if r.AuxTask == "" && !hermesDelegated(r.TurnID) {
			d.replied(r.Delegated)
		}
	case hermesSpentEvent:
		if !d.following {
			d.record.hold(ev.Before, ev.After)
		}
	case hermesCappedEvent:
		d.capped = max(ev.Rounds, 1)
	}
}

// replied says the main agent made a response, with the delegations it called:
// it heard those of its responses before, and the next one hears these.
func (d *hermesEvents) replied(delegated []string) {
	d.recorded = true
	d.mainAsksHanded()
	d.mainReplied()
	for _, id := range delegated {
		d.subagentHanded(id)
	}
}

// subagentGap implements [subagentGapper]: unknown where the main agent called a
// tool after a delegation's end and no record says whether in a new response.
func (d *hermesEvents) subagentGap() types.SubagentGap {
	gap := d.subagentLedger.subagentGap()
	if gap != "" && d.calledSince && !d.recorded && !d.subagentWorked() {
		return types.SubagentUnknown
	}
	return gap
}

// hermesDelegate is the tool that runs Hermes's sub-agents, its call returning
// once each ended.
const hermesDelegate = "delegate_task"

// hermesEnded is how a delegation's sub-agents ended, as its result says:
// whether any was stopped at work, as Hermes ends them where it is asked to end
// (`status: interrupted`), and whether any met its own step limit
// (`exit_reason: max_iterations`; both measured on 0.23.3).
func hermesEnded(output string) (interrupted, limited bool) {
	var delegated struct {
		Results []struct {
			Status string `json:"status"`
			Reason string `json:"exit_reason"`
		} `json:"results"`
	}
	if json.Unmarshal([]byte(output), &delegated) != nil {
		// CUT SHORT, by a box's own plugin say, it is read by its words: a quote
		// inside a summary is escaped, so a bare one is a key's.
		return strings.Contains(output, `"status": "interrupted"`), strings.Contains(output, `"exit_reason": "max_iterations"`)
	}
	for _, r := range delegated.Results {
		interrupted = interrupted || r.Status == "interrupted"
		limited = limited || r.Reason == "max_iterations"
	}
	return interrupted, limited
}

// hermesTerminal is the tool that runs a command, and hermesAnswer the one line
// of JSON Hermes answers every tool's call with (measured on 0.23.3): what it
// printed, a command's exit code, the error it names, and the process a command
// was left running as.
const hermesTerminal = "terminal"

type hermesAnswer struct {
	Output  string `json:"output"`
	Code    int    `json:"exit_code"`
	Error   string `json:"error"`
	Process string `json:"session_id"`
}

// hermesSays reads into said the JSON answer opens on, and reports whether the
// stream shows it all: Hermes cuts an answer past 5,000 characters, and adds
// words of its own after one, as that a call failed again (measured on 0.23.3).
func hermesSays(answer string, said any) (whole bool) {
	return json.NewDecoder(strings.NewReader(answer)).Decode(said) == nil
}

// hermesShown is the text under key as far as a cut answer goes, which opens on
// it, as on what a command printed: up to the last whole escape before the `...`
// Hermes ends on.
func hermesShown(cut, key string) string {
	shown, _ := strings.CutPrefix(strings.TrimSuffix(cut, "..."), `{"`+key+`": "`)
	for range len(`\u001b`) {
		var said string
		if json.Unmarshal([]byte(`"`+shown+`"`), &said) == nil {
			return said
		}
		shown = shown[:max(len(shown)-1, 0)]
	}
	return cut
}

// hermesServerSaid is what a tool server answered, which Hermes hands on as text
// under `result` (tools/mcp/handlers.py on 1.1.0), as far as the stream shows it.
func hermesServerSaid(answer string) string {
	var said struct {
		Result string `json:"result"`
	}
	if hermesSays(answer, &said) {
		return said.Result
	}
	return hermesShown(answer, "result")
}

// hermesCommand is how a command ended, as the plugin records it: its exit code
// and, of one that failed, the first and last of what it printed, Over where
// that leaves any out.
type hermesCommand struct {
	CallID string `json:"tool_call_id"`
	Code   int    `json:"exit_code"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Over   bool   `json:"over"`
}

// hermesProcesses is the tool that asks after, waits for or stops the commands
// left running, and hermesRan what its answers say of one: how it ended, `exited`
// or `killed`, with its code (-15 for a killed one, which chose none) and what
// it printed. A `list` answers with every one of them, and a `log` with no code.
const hermesProcesses = "process_manage"

type hermesRan struct {
	ID      string `json:"session_id"`
	Ended   string `json:"completion_reason"`
	Code    *int   `json:"exit_code"`
	Output  string `json:"output"`
	Preview string `json:"output_preview"`
}

// hermesCall is a call in flight: its number in the run, and the process it asks
// after, which a `wait`'s answer leaves out.
type hermesCall struct {
	seq     int
	process string
}

// asked reads what the main agent was told of the commands it left running. The
// stream says nowhere else how one ended (measured on 0.23.3), so the call of one
// it never asks after has no result.
func (d *hermesEvents) asked(process, output string) {
	var said struct {
		hermesRan
		Processes []hermesRan `json:"processes"`
	}
	if !hermesSays(output, &said) {
		return
	}
	said.ID = firstNonBlank(said.ID, process)
	for _, p := range append(said.Processes, said.hermesRan) {
		switch {
		case p.Ended == "killed":
			d.transcript.cut(p.ID)
		case p.Ended != "" && p.Code != nil:
			d.transcript.ended(p.ID, exitFailure(*p.Code, firstNonBlank(p.Output, p.Preview)))
		}
	}
}

// sayWords adds the model's words since its last call as one entry.
func (d *hermesEvents) sayWords() {
	if text := strings.TrimSpace(d.words.String()); text != "" {
		d.transcript.said(text)
	}
	d.words.Reset()
}

// keepAnswer holds text as the run's answer, within [hermesEvents.bound].
func (d *hermesEvents) keepAnswer(text string) {
	d.answer, d.answerDropped = text, 0
	if len(text) > d.bound() {
		kept, _ := settledHead(text[:d.bound()])
		d.answer = strings.TrimSpace(kept)
		d.answerDropped = len(text) - len(d.answer)
	}
}

// Skipped implements [Decoder].
func (d *hermesEvents) Skipped(line LongLine) {
	d.sawLine = true
	d.transcript.skip(line.Size, line.Bound)
	switch lineType(line) {
	case hermesRequestEvent:
		if !d.following {
			d.record.add(hermesRequest{})
			d.skips.skip()
		}
	case "":
		d.undecided++
	}
}

// runSpend implements [runSpender]: the responses the plugin recorded, every
// one this run's own, since the script empties the record before Hermes starts.
func (d *hermesEvents) runSpend() (runSpend, bool) {
	return d.record.spend, d.record.requests > 0
}

// unheardSpend implements [unheardSpender].
func (d *hermesEvents) unheardSpend() (int, runSpend, bool) {
	return d.record.unheard, d.record.unheardSpent, d.record.behind
}

// reportedWindow implements [windowReporter]: the least window Hermes held the
// run's model to, as each response's record states it.
func (d *hermesEvents) reportedWindow() int64 { return d.record.window }

// roundCapped reports that the run ended on its round cap: Hermes said so as
// it exited 1 ([hermesCappedEvent]) AND the last turn's record holds the cap's
// tool rounds, each a response that called a tool, one nobody heard counted as
// one. Either alone keeps the run's own cause.
func (d *hermesEvents) roundCapped() bool {
	return d.capped > 0 && d.record.requests > 0 && d.record.rounds+d.record.unheard >= d.capped
}

// Ended implements [Decoder]: the stream-json `result` event, which the client
// prints as its run ends. Measured on 0.23.3: a finished run (exit 0), a
// refused one (exit 1, its error) and one whose client took SIGINT or whose
// gateway took SIGTERM (exit 130) each end on one; a client killed, by
// SIGTERM or SIGKILL, prints none. A relaunch after a discard is read on its
// own result ([hermesEvents.Line]'s `system`).
func (d *hermesEvents) Ended() bool { return d.done }

// Requests implements [Decoder]: the responses the run's plugin recorded,
// which the script appends after Hermes exits ([hermesRequestEvent]): its loop's
// (measured on 0.23.3: 31 for 31, 6 with a 429 and a 500 retried, and not the
// summary a run its round cap stopped asks for) and its auxiliary calls'. NOT THE TURN CAP'S COUNT,
// which the session store holds, that summary included ([Hermes.storeRequests]).
func (d *hermesEvents) Requests() int { return d.record.requests }

// InFlight implements [Decoder]: one, the summary Hermes asks for once its own
// --max-turns stops its loop (measured on 0.23.3: a cap of 3, the loop's 3
// requests and the summary's 1, all 4 in the session store the cap's count
// reads, [Hermes.storeRequests]), so an honest capped run is left to that stop.
func (d *hermesEvents) InFlight() int { return 1 }

// Result implements [Decoder].
func (d *hermesEvents) Result() sandbox.Result {
	if !d.sawLine {
		return sandbox.Result{Error: "the harness produced no output"}
	}
	d.sayWords()
	res := sandbox.Result{Text: d.answer, DeliveredRefs: deliveredRefs(d.answer), Turns: d.record.requests, HoldSaid: d.holdSaid}
	if d.noteFailed {
		res.Text = withNote(res.Text, noteTurnFailedWords)
	}
	if d.answerDropped > 0 {
		res.Text = withNote(res.Text, fmt.Sprintf("(%s more of the answer not kept: past the %s a run's "+
			"answer is read to)", humanSize(int64(d.answerDropped)), humanSize(int64(d.bound()))))
	}
	res.Success = d.done && d.exitCode == 0 && d.failure == "" && d.answer != "" && !d.roundCapped() && !d.holdLost
	d.transcript.hand(&res)
	if !res.Success {
		switch {
		case d.roundCapped():
			res.Error, res.StoppedAtCap = fmt.Sprintf("the run reached its round cap of %d tool rounds before "+
				"it finished", d.capped), true
		case d.holdLost:
			res.Error = hermesHoldLostWords
		case !d.done:
			res.Error = "the harness ended before it gave a result"
		default:
			res.Error = firstNonBlank(d.failure, d.exitWords(), "the harness produced no answer")
		}
	}
	return res
}

// hermesDisconnected is the error Hermes 0.23.3's client ends a run with where
// it lost the gateway with the turn's outcome unknown (DISCONNECTED,
// hermes_cli/gateway_client.py:52). Before any model request it is a resume the
// harness refused: the gateway's `session.resume` answer carries the whole
// history in one frame, and the client drops one past its 8 MiB bound
// (gateway_client.py:330), so the session fails so on every launch (measured:
// exit 1, no request, [Hermes.resumeRefusals]).
const hermesDisconnected = "Gateway disconnected; turn outcome is unknown. Resume the printed session ID " +
	"to check whether it completed or was interrupted; do not resend the work."

// hermesQuotes opens the paragraph Hermes quotes a failed call's error in, after
// the one that says what it means (agent/turn_failure_copy.py, 0.23.3 and 1.1.1).
const hermesQuotes = "Provider said: "

// hermesAccount is why a run failed as Hermes says it: failure, its result's
// error, with the words that lead to it in the result's text, where alone Hermes
// says that a plan is spent or a key refused. ONLY WHERE THE TEXT QUOTES failure,
// and never what the stream showed the model writing (wrote): that text opens on
// what the model had written when the call failed, and of a reply cut short it is
// nothing else (agent/turn_recovery.py and agent/turn_truncation.py, on both).
func hermesAccount(failure, text, wrote string) string {
	at := strings.LastIndex(text, failure)
	if failure == "" || at < 0 {
		return failure
	}
	before := strings.Split(text[:at], "\n\n")
	account := before[len(before)-1] + failure
	if len(before) > 1 && account == hermesQuotes+failure {
		account = before[len(before)-2] + "\n\n" + account
	}
	if strings.Contains(wrote, account) {
		return failure
	}
	return account
}

// exitWords is why a run failed whose result names no error: Hermes's own sentence
// for its step limit, or its exit status. NEVER THE REST OF ITS TEXT, which is then
// its model's, as the summary Hermes asks for at that limit is.
func (d *hermesEvents) exitWords() string {
	if d.exitCode == 0 {
		return ""
	}
	for _, said := range []string{hermesCapSentence, hermesCapNoSummary} {
		if strings.Contains(d.answer, said) {
			return said
		}
	}
	return fmt.Sprintf("hermes exited %d", d.exitCode)
}
