package executor_test

import (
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
// refusedID, left stream and stderr and exited with exit.
func collectContinued(t *testing.T, runner *executor.Runner, output func(executor.Paths) executor.Output,
	continued, stream, stderr, exit string,
) sandbox.Result {
	t.Helper()
	b := box(t, runner)
	p := paths(b)
	b.Put(output(p).Stdout, stream)
	b.Put(p.Err(), stderr)
	b.Put(p.ExitCode(), exit)
	b.Put(p.SessionRecord(), "id "+refusedID+"\ncontinued "+continued+"\nwhy \nrelease 1.6.0\n")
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
	refusedKey, err := os.ReadFile(filepath.Join("testdata", "hermes", "0.23.3", "stream-refused.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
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
		"codex, another error of its server": {executor.NewCodex(), executor.Codex{}.Output, "",
			codexSaid + "-32603 internal error" + codexEnds, false},
		"qwen code, an unknown id": {executor.NewQwenCode(), executor.QwenCode{}.Output,
			`{"type":"crewlet_qwen_end","error":{"message":"session/load: Resource not found: session:` + id + `"}}` + "\n",
			"Error handling request {\n  method: 'session/load',\n}\n", true},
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
		"hermes agent, a refused key": {executor.NewHermes(), executor.Hermes{}.Output, string(refusedKey), "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "1")
			if res.ResumeRefused != tc.want || res.Success || !res.Continued {
				t.Fatalf("resume refused %v, success %v, continued %v (%q); want refused %v of a failed run that continued",
					res.ResumeRefused, res.Success, res.Continued, res.Error, tc.want)
			}
			if asked := tc.stream == string(refusedKey); res.NoRequest == asked {
				t.Errorf("no request known %v of a run that made one %v (gap %q, %q)", res.NoRequest, asked,
					res.SpendGapWhy, res.Error)
			}
			if !tc.want {
				return
			}
			if !strings.Contains(res.Error, "refused to resume the session") {
				t.Errorf("the failure says %q, want that its harness refused the resume", res.Error)
			}
			for what, other := range map[string]sandbox.Result{
				"a run that started its own session": collectContinued(t, tc.runner, tc.output, "no", tc.stream, tc.stderr, "1"),
				"a run that exited 0":                collectContinued(t, tc.runner, tc.output, "yes", tc.stream, tc.stderr, "0"),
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
			if !res.ModelUnreached || !res.NoRequest || res.ResumeRefused || res.Success {
				t.Fatalf("model unreached %v, no request %v, resume refused %v, success %v (%q); want the first two alone",
					res.ModelUnreached, res.NoRequest, res.ResumeRefused, res.Success, res.Error)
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

// A RUN WHOSE RECORDS WERE NOT READ IS NOT KNOWN TO HAVE MADE NO REQUEST, whatever
// it counted: only a gap that a run ending before its first request leaves by
// itself is none.
//
// Mutation: ask no spend gap, or every one, and a case goes red.
func TestAnUnreadRecordIsNotAKnownCountOfNone(t *testing.T) {
	t.Parallel()
	const failed = `{"type":"error","message":"Something new went wrong"}` + "\n"
	for name, tc := range map[string]struct {
		stream string
		want   bool
	}{
		"every record read": {`{"type":"crewlet.records_due"}` + "\n" + failed + `{"type":"crewlet.grok_usage"}` + "\n" +
			`{"type":"crewlet.records_read"}` + "\n", true},
		"its records never read": {`{"type":"crewlet.records_due"}` + "\n" + failed, false},
	} {
		if res := collectContinued(t, executor.NewGrok(), executor.Grok{}.Output, "yes", tc.stream, "", "1"); res.NoRequest != tc.want {
			t.Errorf("%s: no request known %v (gap %q), want %v", name, res.NoRequest, res.SpendGapWhy, tc.want)
		}
	}
	if res := collectContinued(t, executor.NewClaudeCode(), executor.ClaudeCode{}.Output, "yes", "", "a new refusal\n", "1"); !res.NoRequest {
		t.Errorf("a run that printed nothing on its stream is not known to have made no request (gap %q)", res.SpendGapWhy)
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
