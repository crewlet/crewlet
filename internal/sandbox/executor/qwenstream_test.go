package executor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/activityline"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenFixture is one of testdata/qwen/<release>'s files, made from the build
// VM's captures of Qwen Code over ACP against a stub of an OpenAI-compatible
// API: each session/update line as Qwen Code sent it, verbatim, and the
// helper's lines as it writes them for that run, their values from the same
// capture; chat files as Qwen Code wrote them. The captures cut its long
// available_commands_update lines, which the stream leaves out and nothing
// reads.
func qwenFixture(t *testing.T, release, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", release, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A QWEN RUN'S RECORDED TURN ONCE ITS ANSWER STANDS LEAVES THAT ALONE
// (acp-notice-refused.jsonl, where Qwen Code tells the main agent of its sub-agent's
// end in a turn of its own, and answers a prompt of the client's): the helper said so, or
// ended the run, and the turn's words and calls touch no answer the run has; they answer a
// run that had said nothing. A turn that takes a person's note answers that, and so does
// one of a prompt of the run's own, here the engine's note it had sent by then.
//
// Mutations, each red: take the turn's words, or its call for the answer's end; go by a
// notice's name alone; leave the turn out whatever went into it, or where the run had
// said nothing; leave out a turn the run asked for; let the run's end leave its answer open.
func TestAQwenRunsRecordedTurnOnceItsAnswerStandsLeavesThatAlone(t *testing.T) {
	t.Parallel()
	const turnID = "notificationa5ba3ed1-b962-4496-aad8-f7a851005000"
	var brief, prompt, notice []string
	asked, prompted := false, false // for a turn on the sub-agent's end, which this run refused until its prompt
	for _, line := range strings.Split(strings.TrimSpace(string(qwenFixture(t, "0.28.4", "acp-notice-refused.jsonl"))), "\n") {
		asked = asked || strings.Contains(line, `"method":"_qwencode/start_turn"`)
		prompted = prompted || strings.Contains(line, "HOLDNOTE-1 a client prompt")
		switch {
		case !strings.Contains(line, `"method":"session/update"`):
		case strings.Contains(line, turnID):
			notice = append(notice, line)
		case prompted:
			prompt = append(prompt, line)
		case !asked:
			brief = append(brief, line)
		}
	}
	const (
		end  = `{"type":"crewlet_qwen_stands"}`
		over = `{"type":"crewlet_qwen_end","stop_reason":"end_turn","brief_reason":"end_turn"}`
		note = `{"type":"crewlet_qwen_note","id":"n-1","message":"ship it"}`
		said = `{"type":"crewlet_qwen_said","number":1,"message":"What becomes of it?"}`
		call = `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"call_x",` +
			`"title":"Shell","_meta":{"toolName":"run_shell_command"}}}}`
	)
	named := func(id string) []string {
		var out []string
		for _, line := range notice {
			out = append(out, strings.ReplaceAll(line, turnID, id))
		}
		return out
	}
	silent := slices.DeleteFunc(slices.Clone(brief), func(l string) bool { return strings.Contains(l, `"text":"MAIN-DONE"`) })
	for _, tc := range []struct {
		name   string
		stream [][]string
		want   string
	}{
		{"as recorded", [][]string{brief, notice}, "NOTIFY-HEARD"},
		{"ended by the engine", [][]string{brief, {end}, notice}, "MAIN-DONE"},
		{"past the run's own end", [][]string{brief, {over}, notice}, "MAIN-DONE"},
		{"a call in that turn", [][]string{brief, {end}, notice[:2], {call}, notice[2:]}, "MAIN-DONE"},
		{"a cron job's fire", [][]string{brief, {end}, named("cron1798483444122")}, "MAIN-DONE"},
		{"nothing said before", [][]string{silent, {end}, notice}, "NOTIFY-HEARD"},
		{"a person's note in that turn", [][]string{brief, {end}, notice[:2], {note}, notice[2:]}, "NOTIFY-HEARD"},
		{"the engine's note, sent before", [][]string{brief, {said, end}, prompt}, "NOTE-1-HEARD"},
	} {
		stream := slices.Concat(tc.stream...)
		if !slices.Contains(stream, over) {
			stream = append(stream, over)
		}
		if res := (executor.QwenCode{}).Parse([]byte(strings.Join(stream, "\n"))); res.Text != tc.want || !res.Success {
			t.Errorf("%s: the run answers %q, success %v (%s); want %q", tc.name, res.Text, res.Success, res.Error, tc.want)
		}
	}
}

// WHAT QWEN CODE SAYS FOR ITSELF IS NO PART OF A RUN'S ANSWER, though it comes in the frame
// of the agent's words: not that it compacted the conversation, said before the last reply
// (recorded), nor any other of its notices, before that reply or after it. The transcript
// has each. Words of the agent's that quote one are its own, and so are those a chunk's
// _meta says are, as it does in a turn Qwen Code opened.
//
// Mutations, each red: take any one of them for the agent's words; leave it out of the
// transcript, or out of its place there; know one by words inside a reply; know one
// whatever its chunk's _meta says.
func TestWhatQwenCodeSaysForItselfIsNoPartOfARunsAnswer(t *testing.T) {
	t.Parallel()
	recorded := strings.Split(strings.TrimSpace(string(qwenFixture(t, "0.28.4", "charge/compacted.stream.jsonl"))), "\n")
	reply := slices.IndexFunc(recorded, func(l string) bool { return strings.Contains(l, `"text":"PROBE-DONE"`) })
	parse := func(lines []string) sandbox.Result {
		return executor.QwenCode{}.Parse([]byte(strings.Join(lines, "\n")))
	}
	says := func(words string, meta map[string]any) string {
		chunk := map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": words}}
		if meta != nil {
			chunk["_meta"] = meta
		}
		return string(mustJSON(t, map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"update": chunk}}))
	}
	own := map[string]any{"source": "background_notification_response", "backgroundTask": map[string]any{"kind": "shell", "taskId": "bg_1"}}
	const compacted = "A compressed context will be sent for future messages (compressed from: ~20069 to ~1123 tokens)."
	if res := parse(recorded); res.Text != "PROBE-DONE" || !strings.Contains(res.Transcript, compacted) {
		t.Errorf("the recorded run answers %q, want its last reply alone, its transcript saying %q", res.Text, compacted)
	}
	const image = "Your image and prompt/context were sent to "
	for _, notice := range []string{
		"IMPORTANT: This conversation was automatically compacted because repeated tool calls made no progress. " + compacted,
		"Session token limit exceeded: 90000 tokens > 80000 limit. Please start a new session or increase the sessionTokenLimit.",
		"Cron jobs and loop wakeups disabled for the rest of this session due to token limit. Restart the session to re-enable.",
		"\u2717 **UserPromptSubmit blocked**: No reason provided",
		"\u2717 **PreToolUse blocked**: run_shell_command - Blocked by PreToolUse hook",
		"Routing this image turn to a-model (example.com); retries and tool continuations will stay on that model until the turn ends.",
		"Vision bridge (a-model) failed: the vision model request failed. " + image + "a-model. The image was not interpreted.",
		"Vision bridge cancelled. " + image + "a-model.",
		"Vision bridge failed unexpectedly. The image may have been sent to the configured vision model and was not interpreted.",
		"Converted 1 image(s) to text via a-model. " + image + "that model.",
		"Converted 1 audio file(s) to text via a-model. Your audio was sent to that model.",
		"Sent 1 audio file(s) to a-model for transcription, but no transcript was produced.",
		"[cron error] 503 the provider is down",
		"[loop error] 503 the provider is down",
		"Background result retained after repeated start failures. Send a message to retry.",
		"Session ending. 1 active loop cancelled:\n  - [a0a0a0a0] Every minute: tick",
		"Session ending. 2 active loops cancelled:\n  - [a0a0a0a0] Every minute: tick\n  - [w0w0w0w0] wakeup at noon: tock",
	} {
		for where, at := range map[string]int{"before": reply, "after": len(recorded) - 1} {
			res := parse(slices.Insert(slices.Clone(recorded), at, says(notice, nil)))
			first, _, _ := strings.Cut(notice, "\n")
			said, replied := strings.LastIndex(res.Transcript, first), strings.LastIndex(res.Transcript, "PROBE-DONE")
			if res.Text != "PROBE-DONE" || said < 0 || said > replied != (where == "after") {
				t.Errorf("%q %s the last reply: the run answers %q, its transcript saying the notice at %d and the reply at %d; "+
					"want that reply alone, and the notice in its place", notice, where, res.Text, said, replied)
			}
		}
		for words, meta := range map[string]map[string]any{"Qwen Code said: " + notice: nil, notice: own} {
			replied := slices.Clone(recorded)
			replied[reply] = says(words, meta)
			if res := parse(replied); res.Text != words {
				t.Errorf("a reply of the agent's reads %q, want %q whole", res.Text, words)
			}
		}
	}
}

// A QWEN RUN'S ANSWER IS ITS LAST REPLY, AND ITS TRANSCRIPT SHOWS EACH CALL
// WITH ITS INPUT AND THE NOTE IT WAS HANDED. On 0.28.4's stream of a run
// that called two tools and was handed a note after the first: the
// answer is the text after the last call, never a thought; the run succeeded
// under the session its helper named; each call reads once, with the input
// Qwen Code states only once it starts the call, and reads OK by its
// provider's call id; the note is a steer line.
//
// Mutations, each red: keep thoughts in the answer; write a call's line at
// tool_call (no input); key a result by anything but toolCallId (no OK
// lines); drop the note line.
func TestAQwenRunsAnswerIsItsLastReplyAndItsTranscriptShowsItsCallsAndNote(t *testing.T) {
	t.Parallel()
	for release, session := range map[string]string{
		"0.28.4": "11111111-2222-4333-8444-000000000001",
	} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			res := executor.QwenCode{}.Parse(qwenFixture(t, release, "stream-note.jsonl"))
			if res.Text != "Final answer." || !res.Success {
				t.Fatalf("the run answered %q (success %v), want the last reply alone", res.Text, res.Success)
			}
			if res.SessionID != session {
				t.Errorf("the run's session reads %q, want the helper's %s", res.SessionID, session)
			}
			var calls, oks, steers []string
			for _, l := range strings.Split(res.Transcript, "\n") {
				switch activityline.Parse(l).Tag {
				case activityline.TagCall:
					calls = append(calls, l)
				case activityline.TagOK:
					oks = append(oks, l)
				case activityline.TagSteer:
					steers = append(steers, l)
				case activityline.TagError:
					t.Errorf("a run that succeeded shows an error line %q", l)
				}
			}
			if len(calls) != 2 || !strings.Contains(calls[0], `mcp__probe__slow: {"seconds":3}`) ||
				!strings.Contains(calls[1], `mcp__probe__echo: {"text":"hello echo"}`) {
				t.Errorf("the calls read %q, want each probe call once with its input", calls)
			}
			if len(oks) != 2 {
				t.Errorf("%d calls read OK, want 2:\n%s", len(oks), res.Transcript)
			}
			if len(steers) != 1 || !strings.Contains(steers[0], "drained note") {
				t.Errorf("the notes read %q, want the one handed", steers)
			}
			if strings.Contains(res.Transcript, "thinking") {
				t.Errorf("a thought reached the transcript:\n%s", res.Transcript)
			}
		})
	}
}

// A QWEN RUN IS CHARGED ITS REQUESTS, THE CACHE INSIDE THEIR INPUT AND THE
// THOUGHTS INSIDE THEIR OUTPUT. The 0.28.4 run's three requests each state
// 1,001 to 1,003 in, 600 of it cached, and 50 out with 20 of it reasoning
// (Qwen Code's session stats: 3,006 prompt, 1,800 cached, 150 out).
//
// Mutations, each red: add the cached share to the input (4,806); add the
// thoughts to the output (210); count a request per chunk rather than per
// usage (Turns past 3).
func TestAQwenRunIsChargedItsRequestsCacheInsideInputThoughtsInsideOutput(t *testing.T) {
	t.Parallel()
	res := executor.QwenCode{}.Parse(qwenFixture(t, "0.28.4", "stream-note.jsonl"))
	if res.InputTokens != 3006 || res.CacheReadTokens != 1800 || res.OutputTokens != 150 || res.Turns != 3 {
		t.Fatalf("the run is charged in %d (cached %d), out %d over %d requests, want 3006 (1800), 150 over 3",
			res.InputTokens, res.CacheReadTokens, res.OutputTokens, res.Turns)
	}
}

// A QWEN RUN THAT FAILED SAYS HOW, IN FIELDS AND WORDS: its error is the end
// line's, the provider's details where Qwen Code relayed them; its Event is
// the helper's limit line where there is one, else the end line; only the
// providers' own sentence for a prompt past the window marks the context
// exhausted; a cancelled turn and a stream with no end line say so. On
// 0.28.4's own runs of a spent quota and a rate limit (each after seven
// attempts), a prompt past the window, and a turn cancelled mid-call.
//
// Mutations, each red: read the error off Qwen Code's message over the
// details; leave Event empty, or the end line where a limit line stands; mark
// every failure ContextExhausted; read a cancelled turn as a success.
func TestAFailedQwenRunSaysHow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fixture, said, event string
		exhausted            bool
	}{
		"a spent quota": {fixture: "stream-quota.jsonl", said: "Rate limit exceeded",
			event: "429 You exceeded your current quota"},
		"a rate limit": {fixture: "stream-rate.jsonl", said: "Rate limit exceeded",
			event: "429 Rate limit reached"},
		"a prompt past the window": {fixture: "stream-context.jsonl",
			said: "maximum context length is 128000 tokens", event: `"type":"crewlet_qwen_end"`, exhausted: true},
		"a cancelled turn": {fixture: "stream-cancel.jsonl", said: "cancelled",
			event: `"stop_reason":"cancelled"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := executor.QwenCode{}.Parse(qwenFixture(t, "0.28.4", tc.fixture))
			if res.Success || !strings.Contains(res.Error, tc.said) {
				t.Fatalf("the run ended %q (success %v), want a failure saying %q", res.Error, res.Success, tc.said)
			}
			if !strings.Contains(res.Event, tc.event) {
				t.Errorf("the run's Event is %q, want it holding %q", res.Event, tc.event)
			}
			if res.ContextExhausted != tc.exhausted {
				t.Errorf("ContextExhausted is %v, want %v", res.ContextExhausted, tc.exhausted)
			}
			if res.Text != "" {
				t.Errorf("a failed run answered %q", res.Text)
			}
		})
	}
	cut := strings.SplitN(string(qwenFixture(t, "0.28.4", "stream-note.jsonl")), "\n", 5)
	if res := (executor.QwenCode{}).Parse([]byte(strings.Join(cut[:4], "\n") + "\n")); res.Success ||
		!strings.Contains(res.Error, "no end line") {
		t.Errorf("a stream cut before its end reads %q (success %v), want it said", res.Error, res.Success)
	}
}

// A QWEN RUN'S ROUND CAP IS QWEN CODE'S SESSION TURN CAP, AND A RUN THAT
// REACHES IT READS AS CAPPED. The run's settings carry the cap as
// model.maxSessionTurns, and none where the run is uncapped; on 0.28.4's own
// stream of a run capped at 2, whose turn ended max_turn_requests after its
// second request's call, the run failed as one that reached its cap, which
// the engine records as ExecutorErrorMaxTurns.
//
// Mutations, each red: leave the cap out of the settings; write it at 0;
// read max_turn_requests as any other stop (not StoppedAtCap).
func TestAQwenRunsRoundCapIsItsSessionTurnCapAndReadsAsCapped(t *testing.T) {
	t.Parallel()
	capped := sandbox.RunRequest{System: "SYSTEM", Brief: "x", Limits: sandbox.Limits{MaxTurns: 2}}
	settings, _, _, _ := writtenQwen(t, capped)
	if got := settings["model"].(map[string]any)["maxSessionTurns"]; got != float64(2) {
		t.Errorf("a run capped at 2 writes model.maxSessionTurns %v, want 2", got)
	}
	settings, _, _, _ = writtenQwen(t, sandbox.RunRequest{System: "SYSTEM", Brief: "x"})
	if got, ok := settings["model"].(map[string]any)["maxSessionTurns"]; ok {
		t.Errorf("an uncapped run writes model.maxSessionTurns %v, want none", got)
	}
	res := executor.QwenCode{}.Parse(qwenFixture(t, "0.28.4", "stream-cap.jsonl"))
	if res.Success || !res.StoppedAtCap || !strings.Contains(res.Error, "turn cap") {
		t.Errorf("a run ended at its cap reads %q (success %v, capped %v), want it failed at its turn cap",
			res.Error, res.Success, res.StoppedAtCap)
	}
	if res.Turns != 2 {
		t.Errorf("the capped run made %d requests, want the 2 its cap allowed", res.Turns)
	}
}

// qwenBox is a direct box whose `node`, the helper's runtime, is a stand-in
// running run: the run's script starts `node <helper> run ...`, so the
// stand-in plays the helper's whole run. Its `qwen` prints the release the
// suite's captures were made on when the script reads it.
func qwenBox(t *testing.T, run string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	return qwenBoxAt(t, qwenCapturedRelease, run)
}

// qwenCapturedRelease is the Qwen Code release whose output the suite's
// fixtures were captured from (testdata/qwen/0.28.4).
const qwenCapturedRelease = "0.28.4"

// qwenBoxAt is [qwenBox] whose Qwen Code prints release to `--version`, as
// the run's script reads it before its gate, and does nothing else: the
// helper's stand-in plays the harness.
func qwenBoxAt(t *testing.T, release, run string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	b, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { b.Close(t.Context()) })
	runner := executor.NewQwenCode()
	if err = runner.Install(t.Context(), b); err != nil {
		t.Fatalf("Install: %v", err)
	}
	// The guard ([executor.QwenCode]'s script) finds nothing switched off, and
	// no extension is lacking: the stand-in plays the helper whole
	// (guards_test.go and qwenextensions_test.go run the real one), but for its
	// `checkouts` mode, which the real node runs.
	writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/node", "#!/bin/sh\ncase \"$2\" in guard|extensions) exit 0;; "+
		"checkouts) exec "+shellword.Quote(nodeForQwen(t))+` "$@";; esac`+"\n"+run)
	writeBoxStandIn(t, b, executor.PathsFor(b).BinDir()+"/qwen",
		"#!/bin/sh\ncase \"$1\" in --version) echo "+shellword.Quote(release)+"; exit 0;; esac\nexit 2\n")
	return runner, b
}

// ONLY THE MATCHING QUOTA TEXT AFTER QWEN CODE'S OWN 429 FAILURE SITS A QWEN
// ENTRY OUT. A whole run in a real box, its helper's stand-in printing a
// 0.28.4 run's stream and exiting as the helper would, read by the shipped
// profile as the engine reads an executor's ending
// (harness.Provider.EndedKind). A spent quota's record after the 429's exit
// (173) is a limit; the same stream at exit 0 is none (any process of the box
// could have written it); a rate limit after a 429 failure is none, being
// transient; a prompt past the window is none. The window is the helper's.
//
// Mutations, each red: drop the exit gate in Collect (QwenCode's limitGate);
// match a rate limit's text in the profile; leave the limit line out of
// Event.
func TestOnlyTheMatchingQuotaAfterAReal429SitsAQwenEntryOut(t *testing.T) {
	t.Parallel()
	p, err := harness.New(harness.Config{Key: "qwen", Model: "qwen3-coder-plus", Harness: executor.QwenCodeName,
		StateDir: t.TempDir(), Timeout: time.Minute, MaxConcurrent: 1,
		Auth: harness.Auth{Mode: harness.AuthAPIKey, APIKey: "key-placeholder"}})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	for name, tc := range map[string]struct {
		fixture string
		exit    int
		limit   bool
	}{
		"a spent quota after the 429":    {"stream-quota.jsonl", 173, true},
		"a quota record, nothing failed": {"stream-quota.jsonl", 0, false},
		"a rate limit after the 429":     {"stream-rate.jsonl", 173, false},
		"a prompt past the window":       {"stream-context.jsonl", 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4", tc.fixture))
			if err != nil {
				t.Fatal(err)
			}
			runner, b := qwenBox(t, "cat "+shellword.Quote(fixture)+"\nexit "+strconv.Itoa(tc.exit)+"\n")
			_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "x"})
			kind, ok := p.EndedKind(harness.RunEnd{Error: res.Error, Failed: !res.Success,
				Event: res.Event, Limits: res.Limits, NoLimit: res.NoLimitExit,
				At: time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)})
			if got := ok && kind == llm.KindRateLimit; got != tc.limit {
				t.Errorf("the ending reads as a limit: %v (kind %v, classified %v), want %v; the run: %q, event %q",
					got, kind, ok, tc.limit, res.Error, res.Event)
			}
			if tc.fixture != "stream-context.jsonl" && res.ReportedWindow != 200000 {
				t.Errorf("the run reported a window of %d, want Qwen Code's 200000", res.ReportedWindow)
			}
		})
	}
}

// A QWEN RUN STARTS ITS HARNESS WITH THE RUN'S ENVIRONMENT AND NO BRIDGE
// VARIABLE: the script starts the helper, and with it Qwen Code, with no
// variable carrying the bridge's address or token, which its settings and
// helper configuration hold; the key, the Gitlet names and an operator's own
// exporter settings stay. The helper's stand-in records the environment it
// starts with.
//
// Mutations, each red: hand the bridge's address through a variable; unset
// any OTEL_ variable; drop the key or the Gitlet names.
func TestAQwenRunStartsItsHarnessWithTheRunsEnvironmentAndNoBridgeVariable(t *testing.T) {
	t.Parallel()
	runner, b := qwenBox(t, `env > "$HOME/helper-env"
echo '{"type":"crewlet_qwen_end","stop_reason":"end_turn"}'
`)
	const bridge = "http://127.0.0.1:7/mcp/bridge-token-placeholder"
	_, res := runToEnd(t, runner, b, sandbox.RunRequest{Brief: "begin",
		MCPServers: map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP,
			URL: bridge}},
		Steer: sandbox.SteerWiring{Server: "crewlet", Tool: "steer_take", URL: bridge + "/steer"},
		Env: map[string]string{
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "https://collector.example.com/v1/logs",
			"OTEL_SERVICE_NAME":                "seat-own",
			"OPENAI_API_KEY":                   "key-placeholder",
			sandbox.GitURLVar:                  "https://git.example.com/box/git",
			sandbox.GitAccessFileVar:           "/home/box/.crewlet/git-access",
		}})
	if !res.Success {
		t.Fatalf("the run failed: %q / %q", res.Error, res.Transcript)
	}
	env := boxFile(t, b, b.Home()+"/helper-env")
	for _, line := range strings.Split(env, "\n") {
		if strings.Contains(line, "bridge-token-placeholder") {
			t.Errorf("Qwen Code starts with %q, want it absent", line)
		}
	}
	for _, kept := range []string{sandbox.GitURLVar + "=", sandbox.GitAccessFileVar + "=", "OPENAI_API_KEY=",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=", "OTEL_SERVICE_NAME="} {
		if !strings.Contains(env, "\n"+kept) && !strings.HasPrefix(env, kept) {
			t.Errorf("Qwen Code starts without %s, which the run was handed", strings.TrimSuffix(kept, "="))
		}
	}
}

// A QWEN SUBAGENT'S REQUEST IS THE RUN'S, as measured on 0.28.4 (fixture
// subagent/, its measured.txt): the stream states each request of an inline
// subagent under the call that started it, the chat file records every one, and
// the run is charged what the stand-in model was asked, while the subagent's
// words stay out of the run's answer. A run killed with a subagent working in
// the background streams none of the subagent's: its chat file holds those steps,
// and the run is marked for the usage line its kill left unwritten.
//
// Mutation: count a memory pass's request as a step, or not a background
// subagent's; pass a subagent's update over before its usage is counted, take its
// words for the answer, or charge the stream alone, and a case goes red.
func TestAQwenSubagentsRequestIsTheRuns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                        string
		streamed, requests, in, out int
		steps                       int
		text, exit                  string
		gap                         types.SpendGap
		why                         types.SpendGapWhy
	}{
		{name: "inline", streamed: 7, requests: 8, steps: 7, in: 404036, out: 428, text: "MAIN-DONE", exit: "0"},
		{name: "killed", streamed: 2, requests: 4, steps: 4, in: 202010, out: 214, gap: types.SpendCut,
			why: types.SpendWhyUsageLineMissing},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			chat, stream := qwenRunFixture(t, "subagent", c.name)
			if requests, in, _, out := qwenLineSums(t, chat); requests != c.requests || in != c.in || out != c.out {
				t.Fatalf("the chat file records %d requests, %d in, %d out; want the model's %d, %d, %d", requests, in,
					out, c.requests, c.in, c.out)
			}
			dec := executor.QwenCode{}.Events()
			for _, l := range strings.Split(strings.TrimSpace(stream), "\n") {
				dec.Line([]byte(l))
			}
			if res := dec.Result(); dec.Requests() != c.streamed || res.Text != c.text {
				t.Errorf("the stream shows %d requests and answers %q; want %d and the main thread's %q", dec.Requests(),
					res.Text, c.streamed, c.text)
			}
			runner := executor.New(executor.QwenCode{})
			b := qwenChargeBox(t, runner, chat, 0, stream, c.exit)
			p := executor.PathsFor(b)
			b.Put(p.QwenUsageBefore(), "0\n")
			if line, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "subagent", c.name+".usage.jsonl")); err == nil {
				b.Put(p.QwenUsageRecord(), string(line))
			}
			res := qwenCharged(t, runner, b)
			if res.InputTokens != c.in || res.OutputTokens != c.out || res.SpendGap != c.gap || res.SpendGapWhy != c.why {
				t.Errorf("the run is charged %d in, %d out, marked %q (%q); want %d, %d, %q (%q)", res.InputTokens,
					res.OutputTokens, res.SpendGap, res.SpendGapWhy, c.in, c.out, c.gap, c.why)
			}
			for turnCap, past := range map[int]bool{c.steps: false, c.steps - 1: true} {
				got, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
				if err != nil || got.TurnCapExceeded != past {
					t.Errorf("a run of %d steps under a cap of %d reads as past it %v (%v), want %v", c.steps, turnCap,
						got.TurnCapExceeded, err, past)
				}
			}
		})
	}
}
