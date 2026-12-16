package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// lostSaid is how each registered runner's lost requests are said: by its own
// decoder, off its stream, or by the line its script, driver or plugin writes.
var lostSaid = map[string]struct {
	Stream bool
	None   string
}{
	AntigravityCLIName: {Stream: true},
	ClaudeCodeName:     {Stream: true}, // and its script, for a sub-agent's ([claudeLostLine])
	CodexName:          {},
	CopilotName:        {Stream: true},
	GeminiCLIName:      {None: "because its support is being removed, and what it says of a lost request was not measured"},
	GrokName:           {},
	HermesName:         {},
	KimiName:           {},
	MuseName:           {},
	OpenCodeName:       {},
	PiName:             {Stream: true},
	QwenCodeName:       {},
}

// EVERY REGISTERED RUNNER DECLARES HOW A REQUEST ITS HARNESS LOST IS SAID, so a
// new one cannot land with its lost requests charged as none.
//
// Mutation: register a runner with no row, or drop a decoder's lostRequest, and
// this goes red.
func TestEveryRegisteredRunnerSaysALostRequest(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		row, ok := lostSaid[h.Name()]
		if !ok {
			t.Errorf("%s declares nothing of how a lost request is said: add its row to lostSaid", h.Name())
			continue
		}
		if _, loser := h.Events().(requestLoser); loser != row.Stream {
			t.Errorf("%s's decoder says a lost request: %v, want %v", h.Name(), loser, row.Stream)
		}
	}
}

// A STREAM THAT SAYS A REQUEST WAS LOST MARKS ITS RUN, the main agent's or a
// sub-agent's, dropped or never answered; one a status refused marks nothing.
// Each line is its harness's own, measured.
//
// Mutation: take a status's retry as lost, or one of the causes alone, and a row
// goes red.
func TestAStreamThatSaysARequestWasLostMarksItsRun(t *testing.T) {
	t.Parallel()
	copilot := func(data string) string { return `{"type":"model.call_failure","data":{` + data + `},"agentId":"a"}` }
	claude := func(status string) string {
		return `{"type":"system","subtype":"api_retry","attempt":1,"max_retries":10,"retry_delay_ms":507,"error_status":` + status + `,"error":"unknown"}`
	}
	pi := func(words string) string {
		return `{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000,"errorMessage":"` + words + `"}`
	}
	for _, c := range []struct {
		name string
		dec  Decoder
		line string
		lost bool
	}{
		{"claude, no status", ClaudeCode{}.Events(), claude("null"), true},
		{"claude, a 500", ClaudeCode{}.Events(), claude("500"), false},
		{"copilot, a dropped reply", Copilot{}.Events(), copilot(`"failureKind":"transport","errorMessage":"unexpected EOF"`), true},
		{"copilot, a 500", Copilot{}.Events(), copilot(`"failureKind":"api","statusCode":500`), false},
		{"pi, a dropped reply", Pi{}.Events(), pi("terminated: other side closed (UND_ERR_SOCKET)"), true},
		{"pi, no answer", Pi{}.Events(), pi("Request timed out.: This operation was aborted (20)"), true},
		{"pi, a 500", Pi{}.Events(), pi(`500: {\"message\":\"terminated\"}`), false},
		{"agy, a reply cut off", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":3,"state":"ERROR","step_type":"agent_response","usage":{"input_tokens":5002,"output_tokens":0}}}`, true},
		{"agy, a 500", AntigravityCLI{}.Events(), `{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"error_message"}}`, false},
	} {
		decodeAll(c.dec, []byte(c.line))
		if got := c.dec.(requestLoser).lostRequest(); got != c.lost {
			t.Errorf("%s: lost %v, want %v", c.name, got, c.lost)
		}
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
		got := lostShort(c.res, marks.lostWhy(false))
		if got.SpendGap != c.gap || got.SpendGapWhy != c.why {
			t.Errorf("%s: marked %q (%q), want %q (%q)", c.name, got.SpendGap, got.SpendGapWhy, c.gap, c.why)
		}
	}
}

// THE DRIVER SUBSCRIBES TO EACH SUBAGENT ITS PARENT'S EVENTS NAME, and writes a
// lost request of either's as the mark alone: no event of a subagent's reaches
// the stream, where it would read as the run's own, and a retry a status caused
// marks nothing.
//
// Mutation: subscribe to the main agent alone, print a subagent's events, or
// mark a refused retry, and it goes red.
func TestTheKimiDriverMarksALostRequestOfAnyAgent(t *testing.T) {
	retry := func(agent, failure string) string {
		return `{"type":"turn.updated","turn_id":"t_` + agent + `","retry":{"attempt":1,"next_attempt":2,"error":{` + failure +
			`}},"agent_id":"` + agent + `"}`
	}
	spawn := `{"type":"item.updated","item_id":"c1","set":{"agent_refs":[{"agent_id":"agent-0","role":"child"}]},"agent_id":"main"}`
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
