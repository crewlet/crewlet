package executor

import (
	"cmp"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// lostSaid is whether each registered runner's decoder says a lost request, off
// its stream, or only the line its script, driver or plugin writes does.
var lostSaid = map[string]bool{
	AntigravityCLIName: true, // and its log, one dropped before its reply ([agyLostLine])
	ClaudeCodeName:     true, // and its script, for a sub-agent's ([claudeLostLine])
	CodexName:          true, // and its server's log, for the rest ([codexLostLine])
	CopilotName:        true,
	GrokName:           false,
	HermesName:         false,
	KimiName:           false,
	MuseName:           false,
	OpenCodeName:       false,
	PiName:             true,
	QwenCodeName:       false,
}

// EVERY REGISTERED RUNNER DECLARES HOW A REQUEST ITS HARNESS LOST IS SAID, so a
// new one cannot land with its lost requests charged as none, on releases that
// hold the one its runner drives, so a move of that one measures them again.
//
// Mutation: register a runner with no row, drop a decoder's lostRequest, or move
// a runner's floor, and this goes red.
func TestEveryRegisteredRunnerSaysALostRequest(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		stream, ok := lostSaid[h.Name()]
		if !ok {
			t.Errorf("%s declares nothing of how a lost request is said: add its row to lostSaid", h.Name())
			continue
		}
		if _, loser := h.Events().(requestLoser); loser != stream {
			t.Errorf("%s's decoder says a lost request: %v, want %v", h.Name(), loser, stream)
		}
		measured := lostReleases[h.Name()]
		if formed := lostWords()[h.Name()].floor != ""; formed == (len(measured) != 0) {
			t.Errorf("%s's lost requests are read by their form %v, and on the releases %v: one of the two", h.Name(), formed, measured)
		} else if formed {
			continue
		}
		if len(measured) == 0 {
			t.Errorf("%s's lost requests are read on no release: measure them, then add it to lostReleases", h.Name())
		}
		worded := slices.Contains([]string{GrokName, HermesName}, h.Name())
		if got := lostOn(h.Name(), chargedOn("99.0.0"), true, lostSigns{}); (got == types.SpendWhyLostUnread) != worded || !worded && got != "" {
			t.Errorf("%s on a release not measured says %q of its lost requests, read by its words %v", h.Name(), got, worded)
		}
		if drives := runnerFloor(h.Name()); drives != "" && !slices.Contains(measured, drives) {
			t.Errorf("%s's runner drives %s, and what it says of a lost request was measured on %v: measure it there, then add it",
				h.Name(), drives, measured)
		}
	}
}

// WORDS ARE READ ON A RELEASE MEASURED ALONE, FIELDS ON ANY: what a run's stream
// or its record says of a lost request by a field marks it wherever it ran, and
// what its record says in words marks it as not read where the release was not
// measured, but where its stream states each by a field.
//
// Mutation: take the words of a record on any release, gate a
// field, drop what a stream states, ask Hermes Agent's release and not its run,
// or name another reason first where several hold, and a row goes red.
func TestALostRequestsWordsAreReadOnAMeasuredReleaseAlone(t *testing.T) {
	t.Parallel()
	const lost, notRead, refused = types.SpendWhyRequestLost, types.SpendWhyLostUnread, types.SpendWhyRecordRefused
	const cut, noLog = types.SpendWhyInterrupted, types.SpendWhyRecallLogMissing
	streamed, recorded, unread := lostSigns{streamed: true}, lostSigns{recorded: true}, lostSigns{unread: true}
	unanswered, dropped := lostSigns{unanswered: true}, lostSigns{dropped: true}
	for _, c := range []struct {
		harness             string
		signs               lostSigns
		measured, elsewhere types.SpendGapWhy
	}{
		{AntigravityCLIName, streamed, lost, lost},
		{AntigravityCLIName, recorded, lost, lost},
		{AntigravityCLIName, lostSigns{}, "", ""},
		{AntigravityCLIName, lostSigns{resent: true}, notRead, notRead},
		{AntigravityCLIName, lostSigns{resent: true, heard: true}, "", ""},
		{ClaudeCodeName, lostSigns{streamed: true, stated: true}, lost, lost},
		{ClaudeCodeName, lostSigns{stated: true}, "", ""},
		{ClaudeCodeName, recorded, lost, lost},
		// Claude Code's log is read by its form too, and its stream is the log's witness.
		{ClaudeCodeName, lostSigns{}, "", ""},
		{ClaudeCodeName, lostSigns{unworded: true}, notRead, notRead},
		{ClaudeCodeName, lostSigns{unworded: true, stated: true}, "", ""},
		{ClaudeCodeName, lostSigns{resent: true}, notRead, notRead},
		{ClaudeCodeName, lostSigns{resent: true, stated: true}, "", ""},
		{ClaudeCodeName, lostSigns{resent: true, heard: true}, "", ""},
		{ClaudeCodeName, lostSigns{resent: true, unread: true}, refused, refused},
		{CodexName, streamed, lost, lost},
		{CodexName, recorded, lost, lost},
		{CodexName, unread, refused, refused},
		// Codex's log is read by its form, and one in no form known says so.
		{CodexName, lostSigns{}, "", ""},
		{CodexName, lostSigns{unworded: true}, notRead, notRead},
		{CodexName, lostSigns{unworded: true, unread: true, dropped: true}, notRead, notRead},
		{CodexName, lostSigns{unworded: true, recorded: true}, lost, lost},
		{CopilotName, streamed, lost, lost},
		{GrokName, recorded, lost, notRead},
		{HermesName, recorded, lost, lost},
		// Hermes Agent is asked in each run, so its release decides nothing.
		{HermesName, lostSigns{heard: true}, "", ""},
		{HermesName, lostSigns{}, notRead, notRead},
		{HermesName, lostSigns{unread: true}, notRead, notRead},
		{KimiName, recorded, lost, lost},
		{MuseName, recorded, lost, lost},
		{OpenCodeName, recorded, lost, lost},
		{PiName, streamed, lost, lost},
		{PiName, lostSigns{}, "", ""},
		{QwenCodeName, recorded, lost, lost},
		{QwenCodeName, unread, refused, refused},
		// A request unanswered, and a reply dropped.
		{CodexName, unanswered, cut, cut},
		{GrokName, unanswered, cut, notRead},
		{CodexName, dropped, types.SpendWhyReplyDropped, types.SpendWhyReplyDropped},
		{KimiName, dropped, types.SpendWhyReplyDropped, types.SpendWhyReplyDropped},
		// A side request given up, or not to be told.
		{GrokName, lostSigns{side: true}, types.SpendWhySideUnanswered, notRead},
		{QwenCodeName, lostSigns{side: true}, types.SpendWhySideUnanswered, types.SpendWhySideUnanswered},
		{QwenCodeName, lostSigns{sideUnread: true}, notRead, notRead},
		{QwenCodeName, lostSigns{recallLogMissing: true}, noLog, noLog},
		// The reason named where several hold.
		{KimiName, lostSigns{unanswered: true, recorded: true, dropped: true, unread: true}, lost, lost},
		{KimiName, lostSigns{unanswered: true, dropped: true, unread: true}, refused, refused},
		{CodexName, lostSigns{unanswered: true, subagentCut: true}, types.SpendWhySubagentCut, types.SpendWhySubagentCut},
		{CodexName, lostSigns{unanswered: true, subagentCut: true, recorded: true}, lost, lost},
		{KimiName, lostSigns{unanswered: true, dropped: true, side: true}, cut, cut},
		{KimiName, lostSigns{dropped: true, side: true}, types.SpendWhySideUnanswered, types.SpendWhySideUnanswered},
		{GrokName, lostSigns{side: true, unanswered: true}, cut, notRead},
		{QwenCodeName, lostSigns{side: true, recorded: true}, lost, lost},
		{QwenCodeName, lostSigns{side: true, unread: true}, refused, refused},
		{QwenCodeName, lostSigns{sideUnread: true, unanswered: true}, notRead, notRead},
		{QwenCodeName, lostSigns{recallLogMissing: true, unanswered: true}, noLog, noLog},
		{KimiName, lostSigns{unanswered: true, dropped: true}, cut, cut},
	} {
		if got := lostOn(c.harness, chargedOn(lostMeasured(c.harness)), true, c.signs); got != c.measured {
			t.Errorf("%s, %+v, on a release measured: %q, want %q", c.harness, c.signs, got, c.measured)
		}
		if got := lostOn(c.harness, chargedOn("99.0.0"), true, c.signs); got != c.elsewhere {
			t.Errorf("%s, %+v, on another release: %q, want %q", c.harness, c.signs, got, c.elsewhere)
		}
	}
}

// lostMeasured is a release harness's lost requests are read on.
func lostMeasured(harness string) string {
	return cmp.Or(lostWords()[harness].floor, append(slices.Clone(lostReleases[harness]), "")[0])
}

// chargedOn is a run on release charged a token.
func chargedOn(release string) sandbox.Result {
	return sandbox.Result{HarnessVersion: release, InputTokens: 1}
}

// A REASON THAT MAY BE EXPECTED HIDES NONE THAT RAISES: a run that cut a
// sub-agent at work, and lost a request too, raises `spend_unread` stopped or
// finished, whatever else was still out. The cut is named before a request still
// out and a dropped reply, so a run its harness finished over one raises.
//
// Mutations, each red: let the cut stand over a lost request, a record refused
// or a release not read; name a request still out before a lost one; or let
// either name a cut sub-agent's gap.
func TestNoExpectedGapHidesOneThatRaises(t *testing.T) {
	t.Parallel()
	const cut, lost = types.SpendWhySubagentCut, types.SpendWhyRequestLost
	for _, harness := range []string{CodexName, ClaudeCodeName, CopilotName, GrokName, HermesName, KimiName, OpenCodeName, QwenCodeName} {
		for name, c := range map[string]struct {
			own     types.SpendGapWhy
			release string
			signs   lostSigns
			want    types.SpendGapWhy
			// stopped is whether it raises where the run was stopped; finished,
			// where it ended by itself.
			stopped, finished bool
		}{
			"cut, its request out":           {"", "", lostSigns{unanswered: true, subagentCut: true}, cut, false, true},
			"cut, a reply dropped":           {"", "", lostSigns{unanswered: true, subagentCut: true, dropped: true}, cut, false, true},
			"cut, a side request given up":   {"", "", lostSigns{unanswered: true, subagentCut: true, side: true}, cut, false, true},
			"cut, a request lost":            {"", "", lostSigns{unanswered: true, subagentCut: true, recorded: true}, lost, true, true},
			"cut, the recall's log missing":  {"", "", lostSigns{unanswered: true, subagentCut: true, recallLogMissing: true}, types.SpendWhyRecallLogMissing, true, true},
			"cut, the record refused":        {"", "", lostSigns{unanswered: true, subagentCut: true, unread: true}, types.SpendWhyRecordRefused, true, true},
			"its decoder's cut, one out":     {cut, "", lostSigns{unanswered: true}, cut, false, true},
			"its decoder's cut, and a loss":  {cut, "", lostSigns{recorded: true}, lost, true, true},
			"one lost and one out":           {"", "", lostSigns{recorded: true, unanswered: true}, lost, true, true},
			"its decoder's own, and a loss":  {types.SpendWhyInterrupted, "", lostSigns{recorded: true}, lost, true, true},
			"a gap that raises, and a loss":  {types.SpendWhySummaryUnstated, "", lostSigns{recorded: true}, types.SpendWhySummaryUnstated, true, true},
			"one out alone":                  {"", "", lostSigns{unanswered: true}, types.SpendWhyInterrupted, false, false},
			"cut, on a release not measured": {"", "99.0.0", lostSigns{unanswered: true, subagentCut: true}, types.SpendWhyLostUnread, true, true},
		} {
			if words, worded := lostWords()[harness]; c.release != "" && !worded {
				continue
			} else if c.release != "" && words.floor != "" {
				c.release = "2.1.142"
			}
			res := chargedOn(cmp.Or(c.release, lostMeasured(harness)))
			c.signs.heard = c.release == ""
			if c.own != "" {
				res.SpendGap, res.SpendGapWhy = types.SpendCut, c.own
			}
			got := lostShort(res, lostOn(harness, res, true, c.signs))
			if got.SpendGap != types.SpendCut || got.SpendGapWhy != c.want {
				t.Errorf("%s, %s: marked %q (%q), want %q", harness, name, got.SpendGap, got.SpendGapWhy, c.want)
			}
			if stopped, finished := !got.SpendGapWhy.Expected(true, false), !got.SpendGapWhy.Expected(false, true); stopped != c.stopped || finished != c.finished {
				t.Errorf("%s, %s: raises %v stopped and %v finished, want %v and %v", harness, name, stopped, finished, c.stopped, c.finished)
			}
		}
	}
}

// A STREAM THAT SAYS A REQUEST WAS LOST MARKS ITS RUN, the main agent's or a
// sub-agent's, dropped or never answered; one a status refused marks nothing.
// Each line is its harness's own, measured.
//
// Mutation: take a status's retry as lost, or one of the causes alone, or for pi hear
// its announced retries alone, a compaction's asking again as one, or a failure no
// message follows, and a row goes red.
func TestAStreamThatSaysARequestWasLostMarksItsRun(t *testing.T) {
	t.Parallel()
	codex := func(said string) string { return `{"type":"error","message":"Reconnecting... ` + said + `"}` }
	copilot := func(data string) string { return `{"type":"model.call_failure","data":{` + data + `},"agentId":"a"}` }
	claude := func(status string) string {
		return `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":507,"error_status":` + status + `,"error":"unknown"}`
	}
	pi := func(words string) string {
		return `{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"` + words + `"}`
	}
	piSaid := func(stop, words string) string {
		return `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"` + stop + `","errorMessage":"` + words + `"}}`
	}
	for _, c := range []struct {
		name string
		dec  Decoder
		line string
		lost bool
	}{
		{"claude, no status", ClaudeCode{}.Events(), claude("null"), true},
		{"claude, a 500", ClaudeCode{}.Events(), claude("500"), false},
		{"codex, a dropped reply", Codex{}.Events(), codex("1/5 (stream disconnected before completion: Transport error: network error: error decoding response body)"), true},
		{"codex, a reply gone quiet", Codex{}.Events(), codex("1/5 (stream disconnected before completion: idle timeout waiting for SSE)"), true},
		{"codex, a 500", Codex{}.Events(), codex("1/5 (We’re currently experiencing high demand, which may cause temporary errors.)"), false},
		{"codex, no connection", Codex{}.Events(), codex("waiting for network (Connection failed: error sending request)"), false},
		{"copilot, a dropped reply", Copilot{}.Events(), copilot(`"failureKind":"transport","errorMessage":"\"Failed native model HTTP request: error decoding response body: error reading a body from connection: end of file before message length reached\""`), true},
		{"copilot, no connection", Copilot{}.Events(), copilot(`"failureKind":"transport","errorMessage":"\"Failed native model HTTP request: error sending request for url (http://127.0.0.1:1/v1/chat/completions): client error (Connect): tcp connect error: Connection refused (os error 111) [ECONNREFUSED]\""`), false},
		{"copilot, a connection reset", Copilot{}.Events(), copilot(`"failureKind":"transport","errorMessage":"\"Failed native model HTTP request: error sending request for url (http://127.0.0.1:42821/v1/chat/completions): client error (SendRequest): connection error: Connection reset by peer (os error 104) [ECONNRESET]\""`), true},
		{"copilot, a 500", Copilot{}.Events(), copilot(`"failureKind":"api","statusCode":500`), false},
		{"pi, a dropped reply", Pi{}.Events(), pi("terminated: other side closed (UND_ERR_SOCKET)"), true},
		{"pi, no answer", Pi{}.Events(), pi("Request timed out.: This operation was aborted (20)"), true},
		{"pi, a throttle naming no status", Pi{}.Events(), pi("ThrottlingException: Rate exceeded"), false},
		{"pi, an overload naming no status", Pi{}.Events(), pi("Overloaded"), false},
		{"pi, a status word in capitals", Pi{}.Events(), pi("Status code: 503 no body"), false},
		{"pi, no connection", Pi{}.Events(), pi("Connection error.: connect ECONNREFUSED 127.0.0.1:9425"), false},
		{"pi, a dropped reply no retry is said of", Pi{}.Events(), piSaid("error", "terminated: other side closed (UND_ERR_SOCKET)") + "\n" + piSaid("stop", ""), true},
		{"pi, a failure in words of next year", Pi{}.Events(), piSaid("error", "the reply went away") + "\n" + piSaid("stop", ""), true},
		{"pi, a dropped reply not sent again", Pi{}.Events(), piSaid("error", "terminated: other side closed (UND_ERR_SOCKET)"), false},
		{"pi, a 429 no retry is said of", Pi{}.Events(), piSaid("error", "429 too many requests") + "\n" + piSaid("stop", ""), false},
		{"pi, a prompt too long", Pi{}.Events(), piSaid("error", "the prompt is too long") + "\n" + `{"type":"compaction_start","reason":"overflow"}` + "\n" + piSaid("stop", ""), false},
		{"pi, a dropped reply and a compaction at its threshold", Pi{}.Events(), piSaid("error", "terminated: other side closed (UND_ERR_SOCKET)") + "\n" + `{"type":"compaction_start","reason":"threshold"}` + "\n" + piSaid("stop", ""), true},
		{"pi, a 500", Pi{}.Events(), pi(`500: {\"message\":\"terminated\"}`), false},
		{"agy, a reply cut off", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":3,"state":"ERROR","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":0}}}`, true},
		{"agy, a 500", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"error_message"}}`, false},
		{"agy, a reply cut off with no usage stated", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","step_type":"agent_response"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"error_message"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":90}}}`, true},
		{"agy, an empty reply", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"error_message"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":90}}}`, true},
		{"agy, a word on a reply that came whole", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":90}}}` + "\n" + `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"error_message"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":90}}}`, false},
		{"agy, a reply still being written", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","step_type":"agent_response"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"error_message"}}`, false},
		{"agy, no reply at all", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":1,"state":"DONE","step_type":"error_message"}}` + "\n" + `{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":90}}}`, false},
	} {
		decodeAll(c.dec, []byte(c.line))
		if got := c.dec.(requestLoser).lostRequest(); got != c.lost {
			t.Errorf("%s: lost %v, want %v", c.name, got, c.lost)
		}
	}
}

// ANTIGRAVITY CLI'S STREAM SAYS WHERE A REQUEST WAS SENT AGAIN, whatever ended the
// first, so a log with no line of one is in a form not known. What failed for good, or
// was about a reply that came whole, was not sent again.
//
// Mutation: take any `error_message` step for one, or leave the reply after it out,
// and a row goes red.
func TestAntigravitysStreamIsItsLogsWitness(t *testing.T) {
	t.Parallel()
	step := func(kind, state, usage string) string {
		return `{"event":"step_update","step_update":{"state":"` + state + `","step_type":"` + kind + `"` + usage + `}}` + "\n"
	}
	const usage = `,"usage":{"input_tokens":5002,"output_tokens":90}`
	failed, reply := step("error_message", "DONE", ""), step("agent_response", "DONE", usage)
	for name, c := range map[string]struct {
		lines string
		again bool
	}{
		"no failure":                    {reply + reply, false},
		"sent again":                    {failed + reply, true},
		"sent again after a tool":       {reply + step("tool", "DONE", "") + failed + reply, true},
		"its answer begun":              {failed + step("agent_response", "ACTIVE", ""), true},
		"failed for good":               {reply + step("tool", "DONE", "") + failed, false},
		"about a reply that came whole": {reply + failed + reply, false},
		"a reply that never ended":      {step("agent_response", "ACTIVE", "") + failed + reply, true},
		"a reply that broke off":        {step("agent_response", "ERROR", "") + failed + reply, false},
	} {
		dec := &agyEvents{}
		decodeAll(dec, []byte(c.lines))
		if got := dec.resent(); got != c.again {
			t.Errorf("%s: sent again %v, want %v", name, got, c.again)
		}
	}
}

// A LINE TOO LONG TO READ WHOLE SAYS A LOST REQUEST BY ITS ENDS: a failed message of
// pi's by the error in its tail, and one of Antigravity CLI's by being a reply, the
// answer to a request sent again and none lost itself.
//
// Mutation: read neither end of one, or take it for a reply that came empty, and it
// goes red.
func TestALineTooLongToReadWholeStillTellsOfALostRequest(t *testing.T) {
	t.Parallel()
	long := func(head, tail string) LongLine {
		return LongLine{Size: 1 << 30, Bound: maxLineBytes, Head: []byte(head), Tail: []byte(tail)}
	}
	piLong := func(stop, words string) LongLine {
		return long(`{"type":"message_end","message":{"role":"assistant","content":[`,
			`],"stopReason":"`+stop+`","errorMessage":"`+words+`"}}`)
	}
	for words, lost := range map[string]bool{"terminated: other side closed (UND_ERR_SOCKET)": true, "429 too many requests": false} {
		dec := &piEvents{}
		dec.Skipped(piLong("error", words))
		dec.Skipped(piLong("stop", ""))
		if dec.lost != lost {
			t.Errorf("pi, %q: lost %v, want %v", words, dec.lost, lost)
		}
	}
	failed := []byte(`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"error_message"}}`)
	reply := long(`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"`, `"}}`)
	about, answer := &agyEvents{}, &agyEvents{}
	about.Skipped(reply)
	about.Line(failed)
	about.Skipped(reply)
	if about.lost || about.again {
		t.Errorf("Antigravity CLI, about a long reply: lost %v and sent again %v, want neither", about.lost, about.again)
	}
	answer.Line(failed)
	answer.Skipped(reply)
	if answer.lost || !answer.again {
		t.Errorf("Antigravity CLI, a long answer: lost %v and sent again %v, want it sent again alone", answer.lost, answer.again)
	}
}

// A REPLY ANTIGRAVITY CLI LOST CHARGES THE PROMPT IT STATES OF IT, and adds no
// request of its own to the count, which the answer asked for again is.
//
// Mutation: charge nothing, or count it, and it goes red.
func TestAReplyAntigravityLostIsChargedItsPrompt(t *testing.T) {
	t.Parallel()
	step := func(index, state, usage string) string {
		return `{"event":"step_update","step_update":{"step_index":` + index + `,"state":"` + state +
			`","step_type":"agent_response","usage":{` + usage + `}}}`
	}
	dec := &agyEvents{}
	decodeAll(dec, []byte(step("3", "ERROR", `"input_tokens":5002,"output_tokens":0`)+"\n"+step("5", "DONE", `"input_tokens":5003,"output_tokens":100`)))
	spent, ok := dec.runSpend()
	if !ok || spent.input != 10005 || spent.output != 100 || dec.Requests() != 1 {
		t.Errorf("charged %+v (%v) over %d requests, want 10005 in and 100 out over 1", spent, ok, dec.Requests())
	}
}

// A LOST REQUEST LEAVES A RUN'S FIGURE SHORT, AND ONLY WHERE NOTHING ELSE SAYS
// MORE: cut beside a spend stated, unknown beside none, the run's own gap
// standing where it has one; what could not be read of it is a record refused.
//
// Mutation: mark over the run's own gap, or drop the unread line, and a row goes
// red.
func TestALostRequestLeavesTheSpendShort(t *testing.T) {
	t.Parallel()
	const lost, unread = types.SpendWhyRequestLost, types.SpendWhyRecordRefused
	for _, c := range []struct {
		name  string
		lines []string
		res   sandbox.Result
		gap   types.SpendGap
		why   types.SpendGapWhy
	}{
		{"none", nil, sandbox.Result{InputTokens: 5}, "", ""},
		{"beside a spend", []string{lostRequestMark}, sandbox.Result{InputTokens: 5}, types.SpendCut, lost},
		{"beside none", []string{lostRequestMark}, sandbox.Result{}, types.SpendUnknown, lost},
		{"beside another gap", []string{lostRequestMark}, sandbox.Result{SpendGap: types.SpendUnknown,
			SpendGapWhy: types.SpendWhyNoResult}, types.SpendUnknown, types.SpendWhyNoResult},
		{"unread", []string{lostUnreadMark}, sandbox.Result{OutputTokens: 5}, types.SpendCut, unread},
		{"unread and lost", []string{lostUnreadMark, lostRequestMark}, sandbox.Result{OutputTokens: 5}, types.SpendCut, lost},
	} {
		var marks recordMarks
		for _, line := range c.lines {
			if !marks.take([]byte(line)) {
				t.Errorf("%s: %s is handed to the decoder", c.name, line)
			}
		}
		if unread, _ := marks.short(); unread != "" {
			t.Errorf("%s: the run's cap is not held (%s), which no request is counted off", c.name, unread)
		}
		c.res.HarnessVersion = lostReleases[CodexName][0]
		got := lostShort(c.res, lostOn(CodexName, c.res, true, lostSigns{recorded: marks.lost, unread: marks.lostUnread}))
		if got.SpendGap != c.gap || got.SpendGapWhy != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, got.SpendGap, got.SpendGapWhy, c.gap, c.why)
		}
	}
	// On a release not measured, a run charged nothing is none short, but where
	// its only request was still out.
	none := sandbox.Result{HarnessVersion: "99.0.0"}
	if got := lostOn(CodexName, none, true, lostSigns{}); got != "" {
		t.Errorf("a run charged nothing, its lost requests not read, is marked %q", got)
	}
	if got := lostOn(CodexName, none, true, lostSigns{unanswered: true}); got != types.SpendWhyInterrupted {
		t.Errorf("a run stopped in its first request is marked %q, want %q", got, types.SpendWhyInterrupted)
	}
}

// WHAT WOULD TELL OF A LOST REQUEST AND CANNOT BE READ IS SAID SO, and never as
// a record the run's cap is counted off: a link where Claude Code's log, Codex's,
// Antigravity CLI's, Muse Code's session or Qwen Code's chat file is, or one to
// nothing where Antigravity CLI keeps its logs.
//
// Mutation: drop crlost's unread line, or leave a runner's check of its log out
// of the pipe, and a row goes red.
func TestALostRequestsLogThatCannotBeReadIsSaid(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir()}
	agyBefore, agyAfter := agyLost(p)
	for name, c := range map[string]struct{ link, script string }{
		"claude":     {p.ClaudeDebugLog(), "dl=1\n" + claudeLostRead(p)},
		"codex":      {p.CodexServerLog(), lostRequestRead(p.CodexServerLog(), codexLostLine, codexRefusedLine)},
		"agy, a log": {p.AgyLogs() + "/cli-1.log", agyBefore + "ln -s /dev/null " + shellword.Quote(p.AgyLogs()+"/cli-1.log") + "\n" + agyAfter},
		"qwen":       {p.WorkDir() + "/chat.jsonl", "cf=" + shellword.Quote(p.WorkDir()+"/chat.jsonl") + " n=0\n" + qwenLost()},
		"muse": {p.WorkDir() + "/session.jsonl", unreadRecordShell + lostRequestShell + "{ ! crrecord " + shellword.Quote(p.WorkDir()+"/session.jsonl") +
			" || crpast 0 " + shellword.Quote(p.WorkDir()+"/session.jsonl") + "; } | " + museLost},
		"agy, its logs": {p.AgyHome() + "/log", agyBefore + agyAfter},
	} {
		if err := os.RemoveAll(p.AgyHome()); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{p.WorkDir(), filepath.Dir(c.link)} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if name != "agy, a log" { // its script makes the link once the run has begun
			target := t.TempDir()
			if name == "agy, its logs" { // a directory of its own may be a person's link
				target += "/gone"
			}
			if err := os.Symlink(target, c.link); err != nil {
				t.Fatal(err)
			}
		}
		out, err := exec.Command("sh", "-c", c.script).CombinedOutput() //nolint:gosec // the script under test
		if got := strings.TrimSpace(string(out)); err != nil || got != lostUnreadMark {
			t.Errorf("%s: the script says %q (%v), want %s alone", name, got, err, lostUnreadMark)
		}
	}
}

// THE DRIVER SUBSCRIBES TO EACH SUBAGENT ITS PARENT'S EVENTS NAME, and writes a
// lost request of either's as the mark alone: no event of a subagent's reaches
// the stream, where it would read as the run's own, and a retry a status caused
// marks nothing.
//
// Mutation: subscribe to the main agent alone, ask twice under one request_id,
// print a subagent's events, or mark a refused retry, and it goes red.
func TestTheKimiDriverMarksALostRequestOfAnyAgent(t *testing.T) {
	retry := func(agent, failure string) string {
		return `{"type":"turn.updated","turn_id":"t_` + agent + `","retry":{"attempt":1,"next_attempt":2,"error":{` + failure +
			`}},"agent_id":"` + agent + `"}`
	}
	spawn := kimiSpawned("agent-0")
	for _, c := range []struct {
		name   string
		events []string
		marks  int
	}{
		{"a subagent's, dropped", []string{spawn, retry("agent-0", `"name":"connection","message":"terminated"`)}, 1},
		{"the main agent's, no answer", []string{retry("main", `"name":"timeout","message":"Request timed out."`)}, 1},
		{"a 500", []string{spawn, retry("agent-0", `"name":"status","status_code":500`), retry("main", `"name":"status","status_code":500`)}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			denied := `{"type":"item.ended","item":{"type":"tool_call","name":"mcp__crewlet__report","outcome":"failed",` +
				`"error":"Tool \"mcp__crewlet__report\" was denied by permission rule."},"agent_id":"main"}`
			probe := &kimiProbe{t: t, idle: make(chan struct{}), servers: []string{"crewlet"},
				listed: []map[string]any{{"name": "crewlet", "origin": kimiMCPHome}},
				events: append(c.events, denied)} // the last ends the run
			cmd, stdout := kimiDriverRun(t, probe, "")
			kimiDriverEnds(t, cmd)
			probe.mu.Lock()
			defer probe.mu.Unlock()
			if got := strings.Count(stdout.String(), lostRequestMark+"\n"); got != c.marks {
				t.Errorf("the stream holds the mark %d times, want %d:\n%s", got, c.marks, stdout)
			}
			ids := map[string]bool{}
			for _, frame := range probe.asked {
				var ask struct {
					ID string `json:"request_id"`
				}
				if err := json.Unmarshal([]byte(frame), &ask); err != nil || ids[ask.ID] {
					t.Errorf("a subscription's request_id is another's (%v): %s", err, frame)
				}
				ids[ask.ID] = true
			}
			if strings.Contains(stdout.String(), `"agent_id":"agent-0"}`) {
				t.Errorf("a subagent's event is on the run's stream:\n%s", stdout)
			}
			asked := strings.Join(probe.asked, "\n")
			if !strings.Contains(asked, `"agent_ids":["main"]`) ||
				(c.events[0] == spawn) != strings.Contains(asked, `"agent_ids":["agent-0"]`) {
				t.Errorf("the driver subscribed by\n%s", asked)
			}
		})
	}
}
