package harness

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// claudeResult is Claude Code's JSON document carrying said as its answer, on
// a run it did not report failed.
func claudeResult(said string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":` + strconv.Quote(said) + `}`
}

// spentInBerlin is Claude Code's spent-plan sentence, with a reset named in
// Europe/Berlin on the hour two to three hours from now. The cases run a
// harness on the real clock. A fixed hour ("resets 3pm") would pass by less
// than clockResetGrace for five minutes of each day, and a case run then
// would read no reset and find no sit-out.
func spentInBerlin(t *testing.T) string {
	t.Helper()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("the zone database has no Europe/Berlin: %v", err)
	}
	return "Usage limit reached · resets " + time.Now().In(berlin).Add(3*time.Hour).Format("3pm") + " (Europe/Berlin)"
}

// inJSON is s as a JSON string.
func inJSON(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// printedAnswers is how each shipped harness prints an answer, by its profile's
// name, with %s where its JSON says the words; one of plain text has no shape.
var printedAnswers = map[string]string{
	"antigravity-cli": `{"event":"result","result":{"status":"SUCCESS","response":%s}}`,
	"claude-code":     `{"type":"result","subtype":"success","is_error":false,"result":%s}`,
	"codex":           `{"type":"item.completed","item":{"type":"agent_message","text":%s}}`,
	"copilot":         "",
	"grok":            "",
	"hermes":          "",
	"kimi-code":       `{"role":"assistant","content":%s}`,
	"muse-code":       `{"payload_type":"run.terminal.completed","payload":{"terminal":"completed","text":%s}}`,
	"opencode":        `{"type":"text","part":{"type":"text","text":%s}}`,
	"pi":              "",
	"qwen-code":       `{"type":"result","subtype":"success","is_error":false,"result":%s}`,
}

// printedAnswer is said as the harness named agent prints it for an answer.
func printedAnswer(t *testing.T, agent, said string) string {
	t.Helper()
	shape, ok := printedAnswers[agent]
	if !ok {
		t.Fatalf("no shape of %s's answer: add the event it prints one in", agent)
	}
	if shape == "" {
		return said
	}
	return strings.Replace(shape, "%s", inJSON(t, said), 1)
}

// AN ANSWER IS NEVER A REPORT ON THE SIGN-IN, WHATEVER ITS WORDS, on any shipped
// profile. A model writes every phrase a vendor prints: asked for the text of a
// banner, or told by its harness that its limit is near, it opens with it, and its
// whole answer may be that sentence and a time of day. Nothing it says takes the
// answer from the caller, sits the entry out, is the sign-in's last failure or
// reaches the log, and neither does a refusal the harness wrote on stderr and went
// on past.
//
// NOT PARALLEL: it reads the process's log, which every parallel case writes to.
//
// Mutation: read a run that answered for a sentinel in classifyReport, and this is
// red.
func TestAnAnswerIsNeverAReportOnTheSignIn(t *testing.T) {
	logs := captureLogs(t)
	var sentinels []string
	for _, agent := range harnessprofile.BuiltinNames() {
		p, _ := harnessprofile.Builtin(agent)
		for _, m := range p.LimitMarkers {
			sentinels = append(sentinels, m.Sentinel)
		}
		for _, m := range p.AuthMarkers {
			sentinels = append(sentinels, m.Sentinel)
		}
	}
	for _, agent := range harnessprofile.BuiltinNames() {
		if agent == "custom" {
			continue // an operator's own harness, which ships neither a sentinel nor where its answer is
		}
		p := shipped(t, agent, "anthropic/claude-sonnet-5")
		p.now = func() time.Time { return reportedAt }
		for _, sentinel := range sentinels {
			for _, said := range []string{sentinel, sentinel + " · resets 4:30pm (America/Vancouver)"} {
				for _, stderr := range []string{"", "retrying: " + said + "\n"} {
					comp, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
						Stdout: printedAnswer(t, agent, said) + "\n", Stderr: stderr}}, "")
					if err != nil {
						t.Errorf("%s: the answer %q, with %q on stderr, was refused: %v", agent, said, stderr, err)
					} else if comp.Content != said {
						t.Errorf("%s: the answer %q came back as %q", agent, said, comp.Content)
					}
				}
			}
		}
		if err := p.SittingOut(); err != nil {
			t.Errorf("%s: an answer sat the entry out: %v", agent, err)
		}
		if failure := p.Plan().State(reportedAt).LastFailure; failure != nil {
			t.Errorf("%s: an answer is the sign-in's last failure: %+v", agent, failure)
		}
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if slices.ContainsFunc(sentinels, func(s string) bool { return strings.Contains(line, s) }) {
			t.Errorf("an answer's words were logged: %s", line)
		}
	}
}

// NOR IS ONE CUT SHORT. A run whose stdout something still held at its end is
// refused as unfinished, and the first words of its answer tell nothing of the
// sign-in, on the one harness whose stdout is read as text at all. Its harness's
// stderr does: no answer was handed back, so nothing shows that the run went on past
// what stands there.
//
// Mutation: read all that a plain-text run printed whether or not it was reported
// failed, and hermes's entry sits out; count a run that was not read whole as
// answered, and copilot's does not.
func TestAnAnswerCutShortIsNoReportEither(t *testing.T) {
	t.Parallel()
	for agent, tc := range map[string]struct {
		stdout, stderr string
		want           llm.ErrorKind
	}{
		"hermes": {stdout: allSentinels(t, "hermes"), want: llm.KindServer},
		"copilot": {stdout: "I read both files.", stderr: "Error: you have hit the rate limit for this model\n",
			want: llm.KindRateLimit},
	} {
		p := shipped(t, agent, "anthropic/claude-sonnet-5")
		_, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
			Stdout: tc.stdout, Stderr: tc.stderr, HeldStdout: true}}, "")
		if err == nil || llm.KindOf(err) != tc.want {
			t.Fatalf("%s: answered %v, want %v", agent, err, tc.want)
		}
		if sat := p.SittingOut() != nil; sat != (tc.want == llm.KindRateLimit) {
			t.Errorf("%s: the entry sits out: %v, want it only on its harness's word", agent, sat)
		}
	}
}

// NOR IS ONE THROUGH A REAL RUN: the harness started, its stdout and exit read, a
// text function's answer handed back and the entry left working.
//
// Mutation: read a run that answered for a sentinel, its located answer among the
// harness's words, and Claude Code's and Codex's are thrown away and sit the entry
// out.
func TestAnAnswerThatMentionsALimitIsAnAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent  string
		stdout string
		// want is what must come back in the answer.
		want string
	}{
		"copilot, on backing off the GitHub API": {
			agent:  "copilot",
			stdout: "We back off when we hit the GitHub rate limit, then retry with jitter.",
			want:   "rate limit",
		},
		"claude-code, on the words of a banner": {
			agent:  "claude-code",
			stdout: claudeResult(spentInBerlin(t)),
			want:   "Usage limit reached",
		},
		"codex, on what a vendor's error means": {
			agent: "codex",
			stdout: `{"type":"item.completed","item":{"type":"agent_message",` +
				`"text":"Quota exceeded. Check your plan and billing details. That line means a spent budget."}}`,
			want: "Quota exceeded",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fakeProvider(t, map[string]string{"FAKE_STDOUT": tc.stdout}, shippedShape(t, tc.agent))
			comp, err := ask(t, p, llm.Request{})
			if err != nil {
				t.Fatalf("the model's answer was taken for the vendor's report: %v", err)
			}
			if !strings.Contains(comp.Content, tc.want) {
				t.Errorf("came back %q, want the answer carrying %q", comp.Content, tc.want)
			}
			if err := p.SittingOut(); err != nil {
				t.Errorf("an answer sat the entry out: %v", err)
			}
		})
	}
}

// THE VENDOR'S OWN REPORT CLASSIFIES AND SITS THE ENTRY OUT, anywhere in what the
// harness said of a run that failed and anywhere on its stderr. The rule above is
// only safe beside this half: a rule that stopped recognising a spent plan would
// leave every seat on the entry relaunching the harness to be refused again.
//
// Mutation: read a failed run's stderr alone, and all but copilot's stop
// classifying.
func TestTheVendorsOwnReportStillSitsTheEntryOut(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent string
		env   map[string]string
	}{
		"claude-code's sentence, in a run it reported failed": {
			agent: "claude-code",
			env: map[string]string{"FAKE_EXIT": "1", "FAKE_STDOUT": `{"type":"result","is_error":true,"result":` +
				strconv.Quote(spentInBerlin(t)) + `}`},
		},
		"claude-code's relayed API error, in a run it reported failed": {
			agent: "claude-code",
			env: map[string]string{"FAKE_EXIT": "1", "FAKE_STDOUT": `{"type":"result","is_error":true,` +
				`"result":"API Error: 429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",` +
				`\"message\":\"Number of request tokens has exceeded your per-minute rate limit\"}}"}`},
		},
		"hermes's report, printed where an answer would be": {
			agent: "hermes",
			env: map[string]string{"FAKE_EXIT": "2", "FAKE_STDOUT": "Billing or credits exhausted: HTTP 429: You exceeded " +
				"your current quota, please check your plan and billing details.\n"},
		},
		"copilot's report on stderr": {
			agent: "copilot",
			env:   map[string]string{"FAKE_EXIT": "1", "FAKE_STDERR": "Error: you have hit the rate limit for this model\n"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fakeProvider(t, tc.env, shippedShape(t, tc.agent))
			if _, err := ask(t, p, llm.Request{}); llm.KindOf(err) != llm.KindRateLimit {
				t.Fatalf("the vendor's report answered %v, want a rate limit", err)
			}
			if err := p.SittingOut(); err == nil {
				t.Error("the vendor's report did not sit the entry out")
			}
		})
	}
}

// A SIT-OUT SAYS WHERE THE VENDOR SAID IT. It takes the entry from every seat
// on the node, and the one question an operator who doubts one has is whether
// the vendor said it or the model did: the line names the channel the
// sentinel matched in beside the line it matched.
//
// NOT PARALLEL: it reads the process's log, which every parallel case writes
// to, and a sequential test runs with none of them.
//
// Mutation: drop the source from the line, and this is red.
func TestASitOutSaysWhereTheVendorSaidIt(t *testing.T) {
	logs := captureLogs(t)
	for name, tc := range map[string]struct {
		env    map[string]string
		source markerSource
	}{
		"in a failed run's result": {
			env: map[string]string{"FAKE_EXIT": "1", "FAKE_STDOUT": `{"type":"result","is_error":true,"result":` +
				strconv.Quote(spentInBerlin(t)) + `}`},
			source: sourceFailedRun,
		},
		"on stderr": {
			env:    map[string]string{"FAKE_EXIT": "1", "FAKE_STDERR": spentInBerlin(t) + "\n"},
			source: sourceStderr,
		},
	} {
		logs.Reset()
		p := fakeProvider(t, tc.env, shippedShape(t, "claude-code"))
		if _, err := ask(t, p, llm.Request{}); llm.KindOf(err) != llm.KindRateLimit {
			t.Fatalf("%s: answered %v, want a rate limit", name, err)
		}
		got := logs.String()
		for _, want := range []string{"harness_limit_reported", "source=" + string(tc.source), "Usage limit reached"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: the sit-out logged %q, want it to carry %q", name, got, want)
			}
		}
	}
}

// allSentinels is every sentinel of agent's shipped profile in one line, as a page
// its model read might spell them.
func allSentinels(t *testing.T, agent string) string {
	t.Helper()
	p, ok := harnessprofile.Builtin(agent)
	if !ok {
		t.Fatalf("no built-in %s profile", agent)
	}
	words := []string{"The page says:"}
	for _, m := range p.LimitMarkers {
		words = append(words, m.Sentinel)
	}
	for _, m := range p.AuthMarkers {
		words = append(words, m.Sentinel)
	}
	return strings.Join(words, " ")
}

// codexSpent is Codex's sentence for a spent plan (0.171.0), naming a time of day.
const codexSpent = "You've hit your usage limit. Visit https://chatgpt.com/codex/settings/usage to purchase " +
	"more credits or try again at 6:02 PM."

// codexFailed is how Codex 0.171.0 ends a run that failed, saying why.
func codexFailed(t *testing.T, why string) string {
	t.Helper()
	return `{"type":"error","message":` + inJSON(t, why) + `}` + "\n" +
		`{"type":"turn.failed","error":{"message":` + inJSON(t, why) + `}}` + "\n"
}

// codexRetries is what Codex 0.171.0 says in an `error` event of a request it is
// about to send again.
const codexRetries = "Reconnecting... 2/5 (unexpected status 401 Unauthorized: Incorrect API key provided: sk-...)"

// A FAILURE EVENT OF A RUN THAT WENT ON IS NO REPORT: Codex names a refused request
// in one before it sends it again, and a run that then ends well was refused
// nothing, though its model said nothing at all.
//
// Mutation: read a stream's failure events whether or not the run was reported
// failed, and the entry's sign-in is refused.
func TestAFailureEventOfARunThatWentOnIsNoReport(t *testing.T) {
	t.Parallel()
	p := shipped(t, "codex", "gpt-5.5")
	_, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
		Stdout: `{"type":"error","message":` + inJSON(t, codexRetries) + `}` + "\n" +
			`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":0}}` + "\n"}}, "")
	if got := llm.KindOf(err); err == nil || got != llm.KindProfileDrift {
		t.Errorf("answered %v, want a run with no answer in it", err)
	}
}

// WHAT A MODEL MAY HAVE WRITTEN IS SHOWN BY THE SENTINEL ALONE, in the refusal, in
// why the entry sits out and in the log. A failed run of plain text says why where
// its answer would be, and a stream may print a line that is no event, so nothing
// tells whose words the rest of the line are. When the limit lifts and which it is
// are read off that line all the same.
//
// NOT PARALLEL: it reads the process's log, which every parallel case writes to.
//
// Mutation: show the line such a sentinel stands on, or read the reset or the window
// off the sentinel, and every case is red.
func TestWhatAModelMayHaveWrittenIsShownByTheSentinelAlone(t *testing.T) {
	logs := captureLogs(t)
	const sentinel, wrote = "Plan used up", "Here is the page you asked for"
	const line = wrote + ": " + sentinel + ", by the weekly limit, resets 4:30pm (America/Vancouver)"
	for name, run := range map[string]func(*testing.T) (*Provider, func() error){
		"a text function's plain text": func(t *testing.T) (*Provider, func() error) {
			p := shipped(t, "hermes", "anthropic/claude-sonnet-5")
			return p, func() error {
				_, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
					Stdout: line + "\n", ExitCode: 2}}, "")
				return err
			}
		},
		"a phase's plain text": func(t *testing.T) (*Provider, func() error) {
			p := fakeAs(t, "hermes", fakeScript{Exit: 2, Result: line}, nil)
			return p, func() error {
				_, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
				return err
			}
		},
		"a line of a stream that is no event": func(t *testing.T) (*Provider, func() error) {
			p := shipped(t, "codex", "gpt-5.5")
			return p, func() error {
				_, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
					Stdout: line + "\n", ExitCode: 1}}, "")
				return err
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			p, call := run(t)
			p.now = func() time.Time { return reportedAt }
			p.profile.LimitMarkers = []harnessprofile.LimitMarker{{Sentinel: sentinel,
				Reset: harnessprofile.ResetReading{Separator: "resets ", Unit: harnessprofile.ResetClock}}}
			p.profile.LimitWindows = []harnessprofile.LimitWindowWording{{Contains: "weekly limit", Window: llm.LimitWeekly}}
			err := call()
			var refused *llm.Error
			if !errors.As(err, &refused) || refused.Kind != llm.KindRateLimit {
				t.Fatalf("answered %v, want a rate limit", err)
			}
			if want := time.Date(2026, time.October, 27, 23, 30, 0, 0, time.UTC); !refused.ResetsAt.Equal(want) ||
				refused.Window != llm.LimitWeekly {
				t.Errorf("the limit is %q until %v, want the week's until %v", refused.Window, refused.ResetsAt, want)
			}
			for where, said := range map[string]string{"the refusal": err.Error(), "why the entry sits out": p.SittingOut().Error(),
				"the log": logs.String()} {
				if !strings.Contains(said, sentinel) || strings.Contains(said, wrote) {
					t.Errorf("%s says %q, want %q and nothing the model may have written", where, said, sentinel)
				}
			}
		})
	}
}

// A FAILED RUN IS READ BY ITS HARNESS'S WORDS, NOT ITS MODEL'S. A model may have
// spelled every sentinel its profile has before its run broke off, and a plan may
// run out after the first words of an answer: the harness's own failure event, or
// its stderr, says which it was. HERMES HAS NO CASE: it prints an answer and why it
// failed in one place, so a run it reported failed is read whole.
//
// Mutation: hand ownWords a failed run's located answer or the whole of its stdout,
// or drop copilot's or grok's stderr scope, and an outage sits its entry out.
func TestAFailedRunIsReadByItsHarnesssWordsNotItsModels(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent string
		// wrote is what its model wrote, every sentinel of the profile where empty.
		wrote string
		// partial is the event of an answer as it is written, where the
		// harness's answer is not one event it prints before it fails.
		partial string
		// why is what the harness wrote of its failure, on stdout or on stderr.
		why, stderr string
		want        llm.ErrorKind
	}{
		"antigravity-cli, an outage": {agent: "antigravity-cli",
			partial: `{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":%s}}`,
			why: `{"event":"result","result":{"status":"ERROR","response":"","error":"agent executor error: ` +
				`generating and executing: Error 500, Status: INTERNAL"}}`, want: llm.KindServer},
		"claude-code, an outage": {agent: "claude-code",
			partial: `{"type":"assistant","message":{"content":[{"type":"text","text":%s}]}}`,
			why:     claudeOverloaded, want: llm.KindServer},
		"codex, an outage": {agent: "codex",
			why: codexFailed(t, "stream disconnected before completion"), want: llm.KindServer},
		"codex, a plan spent after its first words": {agent: "codex", wrote: "I read both files.",
			why: codexFailed(t, codexSpent), want: llm.KindRateLimit},
		"copilot, an answer broken off": {agent: "copilot",
			stderr: "\nFailed to get response from the AI model; retried 5 times (total retry wait time: 5.00 " +
				"seconds) Last error: Failed native model HTTP request: unexpected EOF during chunk size line\n",
			want: llm.KindServer},
		"copilot, a limit after its first words": {agent: "copilot", wrote: "I read both files.",
			stderr: "\nYou have reached your plan's usage limit.\n", want: llm.KindRateLimit},
		"grok, an outage": {agent: "grok",
			stderr: "Error: Internal error: {\n  \"message\": \"API error (status 500 Internal Server Error): " +
				"try again\",\n  \"http_status\": 500\n}\n", want: llm.KindServer},
		"muse-code, an outage": {agent: "muse-code",
			partial: `{"payload_type":"run.output.delta","payload":{"text":%s}}`,
			why: `{"payload_type":"run.terminal.failed","payload":{"terminal":"failed","text":"",` +
				`"reason":"API error 500: try again (api_error) (after 3 provider attempts)"}}`, want: llm.KindServer},
		"muse-code, a limit after its first words": {agent: "muse-code", wrote: "I read both files.",
			partial: `{"payload_type":"run.output.delta","payload":{"text":%s}}`,
			why: `{"payload_type":"run.terminal.failed","payload":{"terminal":"failed","text":"",` +
				`"reason":"API error 429: rate limited (rate_limit_error) (after 3 provider attempts)"}}`, want: llm.KindRateLimit},
		"opencode, an outage": {agent: "opencode", why: openCodeUnknownEvent, want: llm.KindServer},
		"pi, an outage":       {agent: "pi", stderr: "500 try again\n", want: llm.KindServer},
		"qwen-code, an outage": {agent: "qwen-code",
			partial: `{"type":"assistant","message":{"content":[{"type":"text","text":%s}]}}`,
			why: `{"type":"result","subtype":"error_during_execution","is_error":true,` +
				`"error":{"message":"[API Error: 500 try again]"}}`, want: llm.KindServer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := shipped(t, tc.agent, "anthropic/claude-sonnet-5")
			p.now = func() time.Time { return reportedAt }
			wrote := nonEmpty(tc.wrote, allSentinels(t, tc.agent))
			stdout := printedAnswer(t, tc.agent, wrote)
			if tc.partial != "" {
				stdout = strings.Replace(tc.partial, "%s", inJSON(t, wrote), 1)
			}
			_, err := p.completion(t.Context(), "prompt", &rawResult{Result: childrun.Result{
				Stdout: stdout + "\n" + tc.why, Stderr: tc.stderr, ExitCode: 1}}, "")
			if got := llm.KindOf(err); err == nil || got != tc.want {
				t.Fatalf("answered %v, want %v", err, tc.want)
			}
			if sat := p.SittingOut() != nil; sat != (tc.want == llm.KindRateLimit) {
				t.Errorf("the entry sits out: %v, want it only on its harness's word", sat)
			}
		})
	}
}

// A SEAT'S PHASE IS READ THE SAME WAY: what its model said, in a phase that ended
// well or in one that failed, tells nothing of its sign-in, and what its harness
// wrote of a failure does: in an event or on stderr, or, of a harness that prints
// no stream, where the phase's answer would be.
//
// Mutation: hand the classification the phase's answer in toolCompletion, and the
// outage sits its entry out; leave out whether it answered, and the answer whose
// stderr names a limit does; read the failure events of a phase that did not fail,
// and one that said nothing is refused; leave out what a phase of plain text
// printed, and neither of hermes's refusals is recognised.
func TestAPhaseIsReadByItsHarnesssWordsNotItsModels(t *testing.T) {
	t.Parallel()
	claude := func(t *testing.T, script fakeScript) *Provider { return fakeClaude(t, script, nil) }
	codex := func(t *testing.T, script fakeScript) *Provider { return fakeAs(t, "codex", script, nil) }
	hermes := func(t *testing.T, script fakeScript) *Provider { return fakeAs(t, "hermes", script, nil) }
	const banner = "Usage limit reached"
	const spent = "Quota exceeded. Check your plan and billing details."
	const exhausted = "Billing or credits exhausted: HTTP 429: You exceeded your current quota, please check your plan " +
		"and billing details."
	for name, tc := range map[string]struct {
		run    func(*testing.T, fakeScript) *Provider
		script fakeScript
		want   llm.ErrorKind
		fails  bool
	}{
		"claude-code, an answer": {run: claude, script: fakeScript{
			Responses: []fakeResponse{{Text: banner}}, Result: banner, Stderr: "retrying: " + banner + "\n"}},
		"codex, an answer": {run: codex, script: fakeScript{
			Responses: []fakeResponse{{Text: spent}}, Stderr: "retrying: " + spent + "\n"}},
		"codex, an outage after such words": {run: codex, script: fakeScript{
			Responses: []fakeResponse{{Text: spent}}, Exit: 1, Result: "unexpected status 500: the vendor is overloaded"},
			fails: true, want: llm.KindServer},
		"codex, a budget spent after its first words": {run: codex, script: fakeScript{
			Responses: []fakeResponse{{Text: "I read both files."}}, Exit: 1, Result: spent},
			fails: true, want: llm.KindRateLimit},
		"codex, nothing said after a request it sent again": {run: codex, script: fakeScript{
			Responses: []fakeResponse{{Calls: []fakeCall{{Name: "search"}}}}, Result: codexRetries}},
		"hermes, an answer": {run: hermes, script: fakeScript{Responses: []fakeResponse{{Text: exhausted}}}},
		"hermes, a spent account": {run: hermes, script: fakeScript{Exit: 2, Result: exhausted},
			fails: true, want: llm.KindRateLimit},
		"hermes, a refused key": {run: hermes, script: fakeScript{Exit: 2, Result: "OpenRouter rejected your API key, so " +
			"the model can't be reached. Update it in Settings → Providers, or run `hermes setup` in a terminal."},
			fails: true, want: llm.KindAuth},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := tc.run(t, tc.script)
			comp, err := p.Complete(t.Context(), phase(newTestHost(t, "search")))
			switch {
			case tc.fails && (err == nil || llm.KindOf(err) != tc.want):
				t.Fatalf("answered %v, want %v", err, tc.want)
			case !tc.fails && err != nil:
				t.Fatalf("the phase's answer was refused: %v", err)
			case !tc.fails && comp.Content != tc.script.Responses[0].Text:
				t.Errorf("the phase's answer came back as %q", comp.Content)
			}
			if sat := p.SittingOut() != nil; sat != (tc.fails && tc.want == llm.KindRateLimit) {
				t.Errorf("the entry sits out: %v, want it only on its harness's word", sat)
			}
		})
	}
}

// A PHASE'S RESET IS READ IN THE ZONE ITS RUN WAS HANDED, as a text function's
// is: Codex names a time of day and no zone.
//
// Mutation: hand toolCompletion's classification no zone, and the time is read in
// UTC, hours from the vendor's.
func TestAPhasesResetIsReadInItsRunsZone(t *testing.T) {
	t.Parallel()
	vancouver, err := time.LoadLocation("America/Vancouver")
	if err != nil {
		t.Fatal(err)
	}
	p := fakeAs(t, "codex", fakeScript{Exit: 1, Result: codexSpent}, nil)
	p.now, p.zone = func() time.Time { return reportedAt }, vancouver
	_, err = p.Complete(t.Context(), phase(newTestHost(t, "search")))
	var refused *llm.Error
	if !errors.As(err, &refused) || refused.Kind != llm.KindRateLimit {
		t.Fatalf("answered %v, want a rate limit", err)
	}
	if want := time.Date(2026, time.October, 28, 1, 2, 0, 0, time.UTC); !refused.ResetsAt.Equal(want) {
		t.Errorf("reset %v, want %v (6:02 PM in the run's zone)", refused.ResetsAt, want)
	}
}
