package executor_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// refusedID is the session the runs below continue.
const refusedID = "22222222-2222-4222-8222-222222222222"

// collectContinued is what runner's collection makes of a job that continued
// refusedID or, continued `no`, began a session of its own, launched its harness, left
// stream and stderr and exited with exit.
func collectContinued(t *testing.T, runner *executor.Runner, output func(executor.Paths) executor.Output,
	continued, stream, stderr, exit string,
) sandbox.Result {
	t.Helper()
	return collectRecorded(t, runner, output, "id "+refusedID+"\ncontinued "+continued+"\nwhy \nrelease 1.6.0\n",
		stream, stderr, exit)
}

// collectRecorded is what runner's collection makes of a job that left record as its
// session's, launched its harness, left stream and stderr, and exited with exit.
func collectRecorded(t *testing.T, runner *executor.Runner, output func(executor.Paths) executor.Output,
	record, stream, stderr, exit string,
) sandbox.Result {
	t.Helper()
	b := box(t, runner)
	p := paths(b)
	b.Put(output(p).Stdout, stream)
	b.Put(p.Err(), stderr)
	b.Put(p.ExitCode(), exit)
	b.Put(p.SessionAsked(), "asked\n")
	b.Put(p.SessionRecord(), record)
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return res
}

// EVERY HARNESS THAT REFUSES A RESUME IS READ TO, in the lines its floor and
// its newest measured release print: the run failed having made no request, so
// its session is retired and its round carried on in a fresh one. The same
// lines of a run that started its own session, that exited 0, or inside
// another line, are no refusal, and nor is a refused key or a refusal that can
// pass, each as measured.
//
// Mutation: drop a harness's refusals or one line of them, the continued or
// the exit check, or match the words anywhere in a line, and a case goes red.
func TestAResumeItsHarnessRefusesIsARefusedResume(t *testing.T) {
	t.Parallel()
	const (
		id        = refusedID
		codexSaid = "notehelper: resuming the Codex session on this launch's model: codex refused thread " + id + ": "
		codexEnds = "\ncrewlet: the run does not start: Codex would not resume the session on this launch's model (above)\n"
	)
	dropped, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "stream-resume-refused.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	refusedKey := hermesRecorded(t, "0.23.3", "stream-refused.jsonl")
	// With the lines its script adds once Grok Build has exited, as measured.
	grokSays := func(message string) string {
		return `{"type":"crewlet.records_due"}` + "\n" + `{"type":"error","message":"` + message + `"}` + "\n" +
			`{"type":"crewlet.grok_usage"}` + "\n" + `{"type":"crewlet.records_read"}` + "\n"
	}
	hermesSays := func(message string) string {
		return `{"type": "result", "session_id": "", "exit_code": 1, "text": "", "tokens": {"input": 0, "output": 0, ` +
			`"total": 0, "cache_read": 0, "cache_write": 0}, "duration_ms": 7479, "error": "` + message + `"}` + "\n"
	}
	for name, tc := range map[string]struct {
		runner         *executor.Runner
		output         func(executor.Paths) executor.Output
		stream, stderr string
		want           bool
	}{
		"codex, an unknown id": {executor.NewCodex(), executor.Codex{}.Output, "",
			codexSaid + "-32600 no rollout found for thread id " + id + codexEnds, true},
		"codex, a rollout with no header": {executor.NewCodex(), executor.Codex{}.Output, "",
			codexSaid + "-32603 failed to read thread: thread-store internal error: failed to read session metadata " +
				"/w/r.jsonl: rollout /w/r.jsonl does not start with session metadata" + codexEnds, true},
		"codex, a rollout it reads nothing of": {executor.NewCodex(), executor.Codex{}.Output, "",
			"notehelper: resuming the Codex session on this launch's model: codex reads nothing of thread " + id + codexEnds, true},
		"codex, another error of its server": {executor.NewCodex(), executor.Codex{}.Output, "",
			codexSaid + "-32603 internal error" + codexEnds, false},
		"qwen code, an unknown id": {executor.NewQwenCode(), executor.QwenCode{}.Output,
			`{"type":"crewlet_qwen_end","error":{"message":"session/load: Resource not found: session:` + id + `"}}` + "\n",
			"Error handling request {\n  method: 'session/load',\n}\n", true},
		"qwen code, a session it reads nothing of": {executor.NewQwenCode(), executor.QwenCode{}.Output,
			`{"type":"crewlet_qwen_end","error":{"message":"session/load: Qwen Code reads nothing of session:` + id + `"}}` + "\n" +
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + id +
				`","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}}` + "\n",
			"", true},
		"opencode, a session of no messages": {executor.NewOpenCode(), executor.OpenCode{}.Output, "",
			"crewlet: OpenCode holds no message of the session this run continues: " + id + "\n", true},
		"pi, a session of no messages": {executor.NewPi(), executor.Pi{}.Output, `{"type":"crewlet.extension"}` + "\n",
			"crewlet: Pi holds no message of the session this run continues: " + id + "\n", true},
		"copilot, a file that is no session": {executor.NewCopilot(), executor.Copilot{}.Output, "",
			"Error: Session '" + id + "' was found but could not be loaded.\n" +
				"Error: Session file is corrupted (line 1: expected ident at column 2)\n", true},
		"grok build, an unknown id": {executor.NewGrok(), executor.Grok{}.Output,
			grokSays("No session found with ID: " + id + ". Sessions saved to the session registry weren't searched."),
			"", true},
		"grok build, a store that is no database": {executor.NewGrok(), executor.Grok{}.Output,
			grokSays("Couldn't create session: file is not a database"), "", true},
		"grok build, a root it cannot decode": {executor.NewGrok(), executor.Grok{}.Output,
			grokSays("Couldn't create session: Host session ID root blob does not decode as a conversation state " +
				"structure: illegal tag: field no 0 wire type 0"), "", true},
		"grok build, a background service that did not answer": {executor.NewGrok(), executor.Grok{}.Output,
			grokSays("Couldn't create session: could not load the checkpoint of session '" + id + "': a request to " +
				"Grok's background service failed: agent host request failed"), "", false},
		"claude code, an unknown id": {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, "",
			"No conversation found with session ID: " + id + "\n", true},
		"muse code, a line it cannot decode": {executor.NewMuse(), executor.Muse{}.Output, "",
			"retained session cannot be replayed: typed resume target is invalid: retained session log /w/session.jsonl " +
				"is corrupt at line 2: undecodable physical line\n", true},
		"muse code, a rules file it no longer knows it admitted": {executor.NewMuse(), executor.Muse{}.Output, "",
			"retained permission history is incomplete\n", true},
		"muse code, a dead login": {executor.NewMuse(), executor.Muse{}.Output, "",
			"your saved login is no longer valid\n", false},
		"antigravity cli, an unknown id": {executor.NewAntigravityCLI(), executor.AntigravityCLI{}.Output,
			`{"event":"result","result":{"conversation_id":"` + id + `","status":"ERROR","response":"","error":` +
				`"conversation \"` + id + `\" not found","num_turns":0,"finished_reason":"error"}}` + "\n",
			"error: conversation \"" + id + "\" not found\n", true},
		"hermes agent, an unknown id": {executor.NewHermes(), executor.Hermes{}.Output,
			hermesSays("No session found matching '" + id + "'. Use 'hermes sessions list' to see available sessions."),
			"", true},
		"hermes agent, a history its client dropped": {executor.NewHermes(), executor.Hermes{}.Output,
			string(dropped), "", true},
		"hermes agent, a refused key": {executor.NewHermes(), executor.Hermes{}.Output, refusedKey, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "1")
			if res.ResumeRefused != tc.want || res.Success || !res.Continued {
				t.Fatalf("resume refused %v, success %v, continued %v (%q); want refused %v of a failed run that continued",
					res.ResumeRefused, res.Success, res.Continued, res.Error, tc.want)
			}
			if asked := tc.stream == refusedKey; res.NotStarted == asked {
				t.Errorf("known not to have started %v of a run that made a request %v (gap %q, %q)", res.NotStarted, asked,
					res.SpendGapWhy, res.Error)
			}
			if !tc.want {
				return
			}
			if !strings.Contains(res.Error, "refused to resume the session") {
				t.Errorf("the failure says %q, want that its harness refused the resume", res.Error)
			}
			if res.Text != "" || res.ModelAnswered {
				t.Errorf("the refusal reads as an answer (%q, the model's %v)", res.Text, res.ModelAnswered)
			}
			began := `{"type":"an.event.no.release.has"}`
			if strings.HasPrefix(name, "qwen code") {
				began = `{"type":"crewlet_qwen_session","session_id":"` + id + `"}`
			}
			for what, other := range map[string]sandbox.Result{
				"a run that started its own session": collectContinued(t, tc.runner, tc.output, "no", tc.stream, tc.stderr, "1"),
				"a run that exited 0":                collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "0"),
				"a run killed from outside":          collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "137"),
				"a run whose turn may have begun": collectContinued(t, tc.runner, tc.output, "yes",
					began+"\n"+tc.stream, tc.stderr, "1"),
			} {
				if other.ResumeRefused {
					t.Errorf("%s reads as a refused resume (%q)", what, other.Error)
				}
			}
			if tc.stderr != "" && tc.stream == "" {
				quoted := collectContinued(t, tc.runner, tc.output, "yes", "", "a plugin said: "+tc.stderr, "1")
				if first, _, _ := strings.Cut(tc.stderr, "\n"); quoted.ResumeRefused && strings.Count(tc.stderr, first) == 1 {
					t.Errorf("the words inside another line read as a refused resume (%q)", quoted.Error)
				}
			}
		})
	}
}

// hermesRecorded is a stream Hermes printed on release.
func hermesRecorded(t *testing.T, release, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "hermes", release, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// WHAT A HARNESS SAYS OF A TURN THAT NEVER BEGAN IS WHY ITS RUN FAILED, NEVER ITS
// ANSWER, where its script says that no request was sent: such a run did not start.
// One it does not say that of keeps them and says nothing of its session, since a
// provider that refused the request, or could not be reached, ends it the same way,
// and so does one that somebody ended, though it had sent none yet. A report the
// agent wrote is the run's in either case.
//
// Mutation: ask whether a run started only where it has no text, or whatever the
// script says or ended it, leave the text or the ref it names standing, or drop the
// words, and a case goes red.
func TestAHarnesssWordsBeforeItsTurnAreNoAnswer(t *testing.T) {
	t.Parallel()
	const words = "This chat cannot go on.\n\nDetails: another_reason. See https://github.com/acme/app/pull/7"
	const report = "Opened https://github.com/acme/app/pull/8"
	const none = executor.NoneSentMark + "\n"
	stream := func(said, text string) string {
		line, err := json.Marshal(map[string]any{"type": "result", "exit_code": 1, "text": text, "error": said})
		if err != nil {
			t.Fatal(err)
		}
		return `{"type":"system","subtype":"init"}` + "\n" + string(line) + "\n"
	}
	for name, tc := range map[string]struct {
		stream, report string
		code, ended    string // "1" and nobody where "", else what ended it
		started        bool
		text           string
	}{
		"killed before its request":      {stream: stream(words, words) + none, code: "137", started: true, text: words},
		"stopped before its request":     {stream: stream(words, words) + none, code: "143", started: true, text: words},
		"ended on request before it":     {stream: stream(words, words) + none, ended: string(sandbox.JobEndAsked), started: true, text: words},
		"ended by a kill before it":      {stream: stream(words, words) + none, ended: string(sandbox.JobEndKilled), started: true, text: words},
		"its words as both":              {stream: stream(words, words) + none},
		"its words as the text alone":    {stream: stream("", words) + none},
		"an error of its own beside":     {stream: stream("the turn failed", words) + none},
		"an error that opens the words":  {stream: stream("This chat cannot go on.", words) + none},
		"nothing said of a request":      {stream: stream(words, words), started: true, text: words},
		"a turn begun after all":         {stream: `{"type":"turn"}` + "\n" + stream(words, words) + none, started: true, text: words},
		"a report beside the same words": {stream: stream(words, words) + none, report: report, started: true, text: report},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewHermes()
			b := box(t, runner)
			p := paths(b)
			b.Put(executor.Hermes{}.Output(p).Stdout, tc.stream)
			b.Put(p.ExitCode(), cmp.Or(tc.code, "1"))
			b.Put(p.SessionAsked(), "asked\n")
			b.Put(p.SessionRecord(), "id "+refusedID+"\ncontinued yes\nwhy \nrelease 1.1.1\n")
			if tc.ended != "" {
				b.Put(p.JobEnded(), tc.ended)
			}
			if tc.report != "" {
				b.Put(p.Findings(), tc.report)
			}
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.NotStarted == tc.started || res.ResumeRefused || res.ResumeWithheld || res.Success || res.Text != tc.text ||
				(len(res.DeliveredRefs) > 0) != tc.started {
				t.Fatalf("not started %v, resume refused %v, success %v, text %q, refs %v; want started %v, the text %q",
					res.NotStarted, res.ResumeRefused, res.Success, res.Text, res.DeliveredRefs, tc.started, tc.text)
			}
			if tc.report == "" && strings.Count(res.Error, "another_reason") != 1 {
				t.Errorf("the failure says %q, want the harness's words in it once", res.Error)
			}
		})
	}
}

// A SESSION REFUSED FOR A KEY SINCE REPLACED IS WITHHELD, NOT REFUSED FOR GOOD, on
// both releases it was recorded on: put back, the key opens it again. The failure
// says so in Hermes's words, and the run has no answer.
//
// Mutation: list the refusal as one nobody can undo, or not at all, and it goes red.
func TestASessionRefusedForAReplacedKeyIsWithheld(t *testing.T) {
	t.Parallel()
	for _, release := range []string{"0.23.3", "1.1.1"} {
		stream := hermesRecorded(t, release, "stream-key-gone.jsonl") + executor.NoneSentMark + "\n"
		res := collectContinued(t, executor.NewHermes(), executor.Hermes{}.Output, "yes", stream, "", "1")
		if !res.ResumeWithheld || res.ResumeRefused || !res.NotStarted || res.Text != "" ||
			!strings.Contains(res.Error, "refused to resume the session") || !strings.Contains(res.Error, "launch_credentials_unavailable") {
			t.Errorf("%s: withheld %v, refused for good %v, not started %v, answered %q, failed as %q; want it withheld alone, "+
				"and why", release, res.ResumeWithheld, res.ResumeRefused, res.NotStarted, res.Text, res.Error)
		}
	}
}

// A MODEL THAT WAS NOT REACHED IS READ AS THAT, in the line each harness that
// gives up by itself was measured to print, and never as a refused resume: such
// a run says nothing of the session it continued. The same words inside another
// line are not it.
//
// Mutation: drop a harness's line, or match the words anywhere in a line, and a
// case goes red.
func TestAModelNotReachedIsNoFaultOfTheSession(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		runner *executor.Runner
		output func(executor.Paths) executor.Output
		stream string
		stderr string
	}{
		"Qwen Code": {executor.NewQwenCode(), executor.QwenCode{}.Output, `{"type":"crewlet_qwen_end","error":` +
			`{"code":-32603,"message":"Connection error. (cause: fetch failed)"}}` + "\n", ""},
		"Copilot": {executor.NewCopilot(), executor.Copilot{}.Output, "",
			"Could not connect to local model provider at http://127.0.0.1:9/v1.\n  Check that the service is running and the port is correct.\n"},
		"Kimi Code": {executor.NewKimi(), executor.Kimi{}.Output, "", "fetch failed\n"},
		"Muse Code": {executor.NewMuse(), executor.Muse{}.Output, "",
			"failed to fetch model catalog: transport error: error sending request for url (http://127.0.0.1:9/muse-code/models)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "1")
			if !res.ModelUnreached || !res.NotStarted || res.ResumeRefused || res.Success {
				t.Fatalf("model unreached %v, not started %v, resume refused %v, success %v (%q); want the first two alone",
					res.ModelUnreached, res.NotStarted, res.ResumeRefused, res.Success, res.Error)
			}
			if tc.stderr == "" {
				return
			}
			if quoted := collectContinued(t, tc.runner, tc.output, "yes", "", "a plugin said: "+tc.stderr, "1"); quoted.ModelUnreached {
				t.Errorf("the words inside another line read as a model not reached (%q)", quoted.Error)
			}
		})
	}
}

// A RUN WHOSE RECORDS WERE NOT READ IS NOT KNOWN NOT TO HAVE STARTED, whatever it
// counted, nor to have been refused its session, whatever it said: only a gap that
// a run ending before its turn began leaves by itself is none.
//
// Mutation: ask no spend gap, or every one, or let a refusal ask none, and a case
// goes red.
func TestAnUnreadRecordIsNotAKnownCountOfNone(t *testing.T) {
	t.Parallel()
	const failed = `{"type":"error","message":"No session found with ID: ` + refusedID + `."}` + "\n"
	for name, tc := range map[string]struct {
		stream string
		want   bool
	}{
		"every record read": {`{"type":"crewlet.records_due"}` + "\n" + failed + `{"type":"crewlet.grok_usage"}` + "\n" +
			`{"type":"crewlet.records_read"}` + "\n", true},
		"its records never read": {`{"type":"crewlet.records_due"}` + "\n" + failed, false},
	} {
		if res := collectContinued(t, executor.NewGrok(), executor.Grok{}.Output, "yes", tc.stream, "", "1"); res.NotStarted != tc.want || res.ResumeRefused != tc.want {
			t.Errorf("%s: known not to have started %v, resume refused %v (gap %q), want both %v", name, res.NotStarted,
				res.ResumeRefused, res.SpendGapWhy, tc.want)
		}
	}
	if res := collectContinued(t, executor.NewClaudeCode(), executor.ClaudeCode{}.Output, "yes", "", "a new refusal\n", "1"); !res.NotStarted {
		t.Errorf("a run that printed nothing on its stream is not known not to have started (gap %q)", res.SpendGapWhy)
	}
}

// A RUN WHOSE TURN BEGAN DID NOT FAIL TO START, though no request of it was
// answered: an outage, a spent quota and a refused key, as each harness was
// recorded to end on them, never count against the session it continued, and are
// no answer of its model's. Nor does a stream of events this build does not know,
// as a later release may print, or a run something outside it killed.
//
// Mutation: judge by the requests alone, name one of these streams' events as one
// that comes before a turn, take Qwen Code's open session for one of the script's
// own lines, or drop the exit check, and a case goes red.
func TestARunWhoseTurnBeganDidNotFailToStart(t *testing.T) {
	t.Parallel()
	recorded := func(parts ...string) string {
		raw, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	outage := strings.NewReplacer("429", "503", "rate_limit", "overloaded")
	for name, tc := range map[string]struct {
		runner *executor.Runner
		output func(executor.Paths) executor.Output
		stream string
	}{
		"codex, a failed request": {executor.NewCodex(), executor.Codex{}.Output, recorded("codex", "0.171.0", "stream-failed.jsonl")},
		"codex, a refused key":    {executor.NewCodex(), executor.Codex{}.Output, recorded("codex", "0.171.0", "stream-401.jsonl")},
		"antigravity cli, a rate limit": {executor.NewAntigravityCLI(), executor.AntigravityCLI{}.Output,
			recorded("agy", "1.5.30", "perminute.stream.jsonl")},
		"antigravity cli, a refused key": {executor.NewAntigravityCLI(), executor.AntigravityCLI{}.Output,
			recorded("agy", "1.5.30", "badkey.stream.jsonl")},
		"copilot, a rate limit": {executor.NewCopilot(), executor.Copilot{}.Output, recorded("copilot", "1.0.129", "ratelimit.stream.jsonl")},
		"copilot, an outage": {executor.NewCopilot(), executor.Copilot{}.Output,
			outage.Replace(recorded("copilot", "1.0.129", "ratelimit.stream.jsonl"))},
		"muse code, a rate limit": {executor.NewMuse(), executor.Muse{}.Output, recorded("muse", "1.4.25", "ratelimit.stream.jsonl")},
		"muse code, an outage": {executor.NewMuse(), executor.Muse{}.Output,
			outage.Replace(recorded("muse", "1.4.25", "ratelimit.stream.jsonl"))},
		"hermes agent, a refused key": {executor.NewHermes(), executor.Hermes{}.Output,
			hermesRecorded(t, "0.23.3", "stream-refused.jsonl")},
		"hermes agent, a rate limit": {executor.NewHermes(), executor.Hermes{}.Output,
			hermesRecorded(t, "1.1.1", "stream-ratelimit.jsonl")},
		"qwen code, a spent quota": {executor.NewQwenCode(), executor.QwenCode{}.Output, recorded("qwen", "0.28.4", "stream-quota.jsonl")},
		"qwen code, a rate limit":  {executor.NewQwenCode(), executor.QwenCode{}.Output, recorded("qwen", "0.28.4", "stream-rate.jsonl")},
		"qwen code, its session open and nothing after": {executor.NewQwenCode(), executor.QwenCode{}.Output,
			`{"type":"crewlet_qwen_session","session_id":"` + refusedID + `"}` + "\n" +
				`{"type":"crewlet_qwen_end","error":{"message":"Internal error"}}` + "\n"},
		"pi, a dead bridge":       {executor.NewPi(), executor.Pi{}.Output, recorded("pi", "1.6.0", "deadbridge.stream.jsonl")},
		"pi, a rate limit":        {executor.NewPi(), executor.Pi{}.Output, recorded("pi", "1.6.0", "ratelimit.stream.jsonl")},
		"kimi code, a rate limit": {executor.NewKimi(), executor.Kimi{}.Output, recorded("kimi", "2.7.2", "ratelimit.stream.jsonl")},
		"kimi code, a used-up quota": {executor.NewKimi(), executor.Kimi{}.Output,
			recorded("kimi", "2.10.2", "quota.stream.jsonl")},
		"grok build, a spent quota": {executor.NewGrok(), executor.Grok{}.Output,
			recorded("grok", "2.0.15", "err-quota.stream.jsonl")},
		"grok build, a refused key": {executor.NewGrok(), executor.Grok{}.Output,
			recorded("grok", "2.0.15", "err-e401.stream.jsonl")},
		"grok build, a rate limit": {executor.NewGrok(), executor.Grok{}.Output,
			recorded("grok", "2.0.15", "err-rate.stream.jsonl")},
		"opencode, a refused request": {executor.NewOpenCode(), executor.OpenCode{}.Output,
			recorded("opencode", "2.3.2", "ends", "refused.stream.jsonl")},
		"opencode, a used-up quota": {executor.NewOpenCode(), executor.OpenCode{}.Output,
			recorded("opencode", "2.6.7", "quota.stream.jsonl")},
		"events no release has": {executor.NewCodex(), executor.Codex{}.Output,
			`{"type":"thread.started","thread_id":"` + refusedID + `"}` + "\n" + `{"type":"turn.renamed"}` + "\n"},
		"an event cut short": {executor.NewCodex(), executor.Codex{}.Output, `{"type":"turn.sta`},
	} {
		if res := collectContinued(t, tc.runner, tc.output, "yes", tc.stream, "", "1"); res.NotStarted || res.ResumeRefused || res.Success ||
			res.ModelAnswered {
			t.Errorf("%s: known not to have started %v, resume refused %v, success %v, its model answered %v (%q); want "+
				"none of them", name, res.NotStarted, res.ResumeRefused, res.Success,
				res.ModelAnswered, res.Error)
		}
	}
	for exit, want := range map[string]bool{"1": true, "134": true, "137": false, "143": false, "0": false} {
		if res := collectContinued(t, executor.NewCodex(), executor.Codex{}.Output, "yes", "", "", exit); res.NotStarted != want {
			t.Errorf("exit %s: known not to have started %v (%q), want %v", exit, res.NotStarted, res.Error, want)
		}
	}
}

// WHAT WORKED BESIDE A RUN DID NOT START IT: a session OpenCode refused is retired, whatever
// one that a plugin of the box's opened asked a model meanwhile, answered or cut as the run
// ended, and counted toward its cap. One request of the run's own is a start, and may be
// missing among as many sessions as are kept.
//
// Mutations, each red: go by the requests counted, or by the spend's gap, whatever the run's
// plugin says; take its line of the run's own session for one beside it, or a full set of
// lines for all there were.
func TestWhatWorkedBesideAnOpenCodeRunDidNotStartIt(t *testing.T) {
	t.Parallel()
	const counted = `{"started":true,"requests":2,"undecided":0}`
	line := func(id, more string) string { return spentLine(id, 0.25, 100, 20, 3, 0, 0, more) }
	beside := line("ses_plugin", besideIt)
	var full strings.Builder
	for i := range executor.OpenCodeTreeSessions {
		full.WriteString(line(fmt.Sprintf("ses_plugin%d", i), besideIt))
	}
	for name, tc := range map[string]struct {
		lines, count string
		input        int
		started      bool
	}{
		"nothing beside it":              {},
		"one beside it, answered":        {lines: beside, input: 100},
		"one beside it, cut":             {lines: line("ses_plugin", besideIt+`,"unsaid":true`), input: 100},
		"a text beside it, cut":          {lines: line("ses_plugin", besideIt+`,"side":true`), input: 100},
		"one beside it, counted":         {lines: beside, count: counted, input: 100},
		"counted, and nobody said of it": {count: counted, started: true},
		"its own, cut":                   {lines: beside + line(refusedID, `,"unsaid":true`), input: 200, started: true},
		"its own, counted":               {lines: beside + line(refusedID, ""), count: counted, input: 200, started: true},
		"as many beside it as are kept":  {lines: full.String(), input: 100 * executor.OpenCodeTreeSessions, started: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewOpenCode()
			b := box(t, runner)
			p := paths(b)
			b.Put(executor.OpenCode{}.Output(p).Stdout, tc.lines)
			b.Put(p.Err(), "crewlet: OpenCode holds no message of the session this run continues: "+refusedID+"\n")
			b.Put(p.ExitCode(), "1")
			b.Put(p.SessionAsked(), "asked\n")
			b.Put(p.SessionRecord(), "id "+refusedID+"\ncontinued yes\nwhy \nrelease opencode v2.3.2\n")
			if tc.count != "" {
				b.Put(p.OpenCodeCount(), tc.count)
			}
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.NotStarted == tc.started || res.ResumeRefused == tc.started || res.InputTokens != tc.input {
				t.Errorf("not started %v, its resume refused %v, charged %d (gap %q, %q); want started %v, charged %d",
					res.NotStarted, res.ResumeRefused, res.InputTokens, res.SpendGap, res.SpendGapWhy, tc.started, tc.input)
			}
		})
	}
}

// A SESSION FILE PI REFUSES IS A REFUSED RESUME, and nothing else is: pi exited
// on its own words for it having made no request, and the failure says so rather
// than blame the extension that never loaded. The refusal is what 1.6.0 and
// 1.11.0 print; a missing key, a refused one, a rate limit and an unreachable
// provider are told apart from it, as is a run that made a request or exited 0.
//
// Mutation: drop the exit or the request check, or match the words anywhere in
// a line, and a case goes red.
func TestAPiSessionFileItsHarnessRefusesIsARefusedResume(t *testing.T) {
	t.Parallel()
	const (
		id      = refusedID
		mark    = `{"type":"crewlet.extension"}` + "\n"
		opened  = mark + `{"type":"session","version":3,"id":"` + id + `","timestamp":"t","cwd":"/w"}` + "\n"
		refusal = "Error: Session file is not a valid pi session: /home/user/.pi/sessions/" + id + ".jsonl\n"
	)
	limited, err := os.ReadFile(filepath.Join("testdata", "pi", "1.6.0", "ratelimit.stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	refusedKey := strings.NewReplacer("429 ", "401 ", "rate_limit_error", "authentication_error").Replace(string(limited))
	for name, tc := range map[string]struct {
		stream, stderr, exit string
		want                 bool
	}{
		"the refusal":                   {mark, refusal, "1", true},
		"the refusal after a warning":   {mark, "a warning\n" + refusal, "1", true},
		"no key":                        {opened, "No API key found for stub.\n", "1", false},
		"a refused key":                 {mark + refusedKey, "", "0", false},
		"a rate limit":                  {mark + string(limited), "", "0", false},
		"an unreachable provider":       {mark + strings.ReplaceAll(string(limited), "429 ", "Connection error.: bad port "), "", "0", false},
		"the words after a request":     {mark + string(limited), refusal, "1", false},
		"the words of a run that ended": {mark, refusal, "0", false},
		"the words inside a line":       {mark, "an extension said: " + refusal, "1", false},
		"another session's absence":     {mark, "No session found matching '" + id + "'\n", "1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := collectContinued(t, executor.NewPi(), executor.Pi{}.Output, "yes", tc.stream, tc.stderr, tc.exit)
			if res.ResumeRefused != tc.want || res.Success || !res.Continued {
				t.Fatalf("resume refused %v, success %v, continued %v (%q); want refused %v of a failed run that continued",
					res.ResumeRefused, res.Success, res.Continued, res.Error, tc.want)
			}
			if tc.want && (!strings.Contains(res.Error, "refused to resume the session") ||
				strings.Contains(res.Error, "extension never ran")) {
				t.Errorf("the failure says %q, want pi's refusal and no word of the extension", res.Error)
			}
		})
	}
}

// A RUN KILLED AT ITS WORK SHOWS ITS MODEL ANSWERED, on every harness, though most
// state no tokens before their end: each one's recorded stream, cut after its last
// tool line, with no script's record after it. What its harness says of itself is
// no answer: a stream that only opened, and Claude Code's own message for a request
// refused.
//
// Mutation: drop the words or the call from the transcript's hand-over, or from the
// result that replaces the stream's, add one harness's words as its own, or count
// Claude Code's own message, and a case goes red.
func TestAKilledRunShowsItsModelAnswered(t *testing.T) {
	t.Parallel()
	const (
		began = `{"type":"system","subtype":"init","session_id":"` + refusedID + `"}` + "\n"
		words = `{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5-5","role":"assistant","content":[` +
			`{"type":"text","text":"I will look."}]},"session_id":"` + refusedID + `"}` + "\n"
		call = `{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5-5","role":"assistant","content":[` +
			`{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make test"}}]},"session_id":"` + refusedID + `"}` + "\n"
		refused = `{"type":"assistant","message":{"id":"msg_1","model":"<synthetic>","role":"assistant","content":[` +
			`{"type":"text","text":"API Error: 529 Overloaded"}]},"session_id":"` + refusedID + `"}` + "\n"
		failed = `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":1,"session_id":"` +
			refusedID + `"}` + "\n"
	)
	for name, tc := range map[string]struct {
		runner   *executor.Runner
		output   func(executor.Paths) executor.Output
		stream   string
		answered bool
	}{
		"claude code, killed in its call":        {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, began + call, true},
		"claude code, killed after its words":    {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, began + words, true},
		"claude code, killed before either":      {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, began, false},
		"claude code, a refused request":         {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, began + refused, false},
		"claude code, failed with a result line": {executor.NewClaudeCode(), executor.ClaudeCode{}.Output, began + call + failed, true},
		"codex":                                  {executor.NewCodex(), executor.Codex{}.Output, cutAtItsLastTool(t, "codex/0.171.0/stream-shell.jsonl"), true},
		"copilot": {executor.NewCopilot(), executor.Copilot{}.Output,
			cutAtItsLastTool(t, "copilot/1.0.129/tool.stream.jsonl"), true},
		"grok build": {executor.NewGrok(), executor.Grok{}.Output, cutAtItsLastTool(t, "grok/2.0.15/plain.stream.jsonl"), true},
		"hermes agent": {executor.NewHermes(), executor.Hermes{}.Output,
			cutAtItsLastTool(t, "hermes/0.23.3/stream-steered.jsonl"), true},
		"kimi code": {executor.NewKimi(), executor.Kimi{}.Output, cutAtItsLastTool(t, "kimi/2.7.2/steered.stream.jsonl"), true},
		"muse code": {executor.NewMuse(), executor.Muse{}.Output, cutAtItsLastTool(t, "muse/1.4.25/tools.stream.jsonl"), true},
		"opencode": {executor.NewOpenCode(), executor.OpenCode{}.Output,
			cutAtItsLastTool(t, "opencode/2.3.2/ended/tool-call.stream.jsonl"), true},
		"antigravity cli": {executor.NewAntigravityCLI(), executor.AntigravityCLI{}.Output,
			cutAtItsLastTool(t, "agy/1.5.30/plain.stream.jsonl"), true},
		"pi": {executor.NewPi(), executor.Pi{}.Output, cutAtItsLastTool(t, "pi/1.6.0/tool.stream.jsonl"), true},
		"qwen code": {executor.NewQwenCode(), executor.QwenCode{}.Output,
			cutAtItsLastTool(t, "qwen/0.28.4/stream-note.jsonl"), true},
	} {
		if res := collectContinued(t, tc.runner, tc.output, "no", tc.stream, "", "137"); res.ModelAnswered != tc.answered || res.Success {
			t.Errorf("%s: its model answered %v, success %v (%d bytes of transcript); want %v and a failure", name,
				res.ModelAnswered, res.Success, len(res.Transcript), tc.answered)
		}
	}
}

// cutAtItsLastTool is a recorded stream up to its last line of a tool, as a run
// killed at its work leaves it: nothing its script adds once the harness is gone.
func cutAtItsLastTool(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	last := 0
	for line := range strings.Lines(string(raw)) {
		if strings.Contains(line, `"type":"crewlet`) {
			continue
		}
		kept = append(kept, line)
		if strings.Contains(line, "tool") && !strings.Contains(line, "available_commands") || strings.Contains(line, "command_execution") {
			last = len(kept)
		}
	}
	if last == 0 {
		t.Fatalf("%s tells of no tool, so nothing of it is a run at work", name)
	}
	return strings.Join(kept[:last], "")
}
