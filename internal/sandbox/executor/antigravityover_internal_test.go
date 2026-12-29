package executor

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// agyStoppedStream is the stream of a run that left `make watch` running, as Antigravity CLI
// prints it (nothing past the command's start) and [agyRecords] ends it: the steps held
// back, a sub-agent's among them, then over, the line of how it ended, "" for none.
func agyStoppedStream(result, over string) string {
	lines := []string{
		`{"event":"init","conversation_id":"c","init":{"cwd":"/run","tools":[]}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":69711,"output_tokens":430,"cache_read_tokens":300}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make watch"}}}}`,
		result,
		`{"event":"crewlet.step","step_update":{"conversation_id":"c","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"MAIN-DONE\n","usage":{"input_tokens":70710,"output_tokens":441,"cache_read_tokens":301}}}`,
		`{"event":"crewlet.step","step_update":{"conversation_id":"sub","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":71709,"output_tokens":452,"cache_read_tokens":302}}}`,
		over,
	}
	return strings.Join(slices.DeleteFunc(lines, func(l string) bool { return l == "" }), "\n") + "\n"
}

// agyStoppedOver is the line of a run its script stopped, on the failure why, "" for none.
func agyStoppedOver(why string) string {
	return `{"event":"crewlet.over","stopped":true,"error":"` + why + `","shells":[{"id":"c/task-2","command":"make watch"}],` +
		`"scheduled":["in 5m0s (once): later"]}`
}

// A RUN ITS SCRIPT STOPPED IS JUDGED BY WHAT THE STOP FOUND, and never by the stop: it
// succeeds with its answer, or fails on what its agent came to rest on, or at its cap. A
// failure of its own that agy did say stands. The same end unasked is a failure, and a
// run that ended by itself is only told what it left. A turn the run's own hook refused,
// its agent having answered, says nothing of how the run went, whoever ends it then; one
// something else killed before it said how it ended is a failure whatever it left.
//
// Mutations, each red: read the stop's words, or an interrupt, as the run's own; clear a
// failure of the run's own with them; take a run at its cap for one that failed otherwise;
// name no command, or no job; leave the steps held back uncounted; read a refused turn as a
// failure, or write its words into the transcript; take what was left for the word of a stop.
func TestAnAntigravityRunItsScriptStoppedIsJudgedByWhatWasFound(t *testing.T) {
	t.Parallel()
	result := func(status, err, finished string) string {
		return `{"event":"result","result":{"conversation_id":"c","status":"` + status + `","error":"` + err + `","finished_reason":"` + finished + `"}}`
	}
	interrupted, atRequest := result("ERROR", "interrupted", agyInterrupted), result("ERROR", overWords, "")
	for name, tc := range map[string]struct {
		result, over string
		failure      string
	}{
		"interrupted":                       {result: interrupted, over: agyStoppedOver("")},
		"stopped at a request":              {result: atRequest, over: agyStoppedOver("")},
		"killed, saying nothing":            {over: agyStoppedOver("")},
		"failed, then interrupted":          {result: interrupted, over: agyStoppedOver("Error 400"), failure: "Error 400"},
		"failed, then stopped at a request": {result: atRequest, over: agyStoppedOver("Error 400"), failure: "Error 400"},
		"its own failure said":              {result: result("ERROR", "Error 500", ""), over: agyStoppedOver(""), failure: "Error 500"},
		"at its cap":                        {result: interrupted, over: agyStoppedOver(agyCapWords), failure: "turn cap"},
		"by itself, a daemon left": {result: result("SUCCESS", "", ""),
			over: strings.Replace(agyStoppedOver(""), `"stopped":true,`, "", 1)},
		"not ended by us":           {result: interrupted, failure: "interrupted"},
		"its last turn refused":     {result: atRequest},
		"refused, then interrupted": {result: interrupted, over: agyStoppedOver("")},
		"killed by something else": {over: strings.Replace(agyStoppedOver(""), `"stopped":true,`, "", 1),
			failure: "the harness stopped before it reported how its run ended"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := agyStoppedStream(tc.result, tc.over)
			res := AntigravityCLI{}.Parse([]byte(out))
			if res.Success != (tc.failure == "") || !strings.Contains(res.Error, tc.failure) || res.StoppedAtCap != (tc.failure == "turn cap") {
				t.Errorf("success %v, at its cap %v: %q; want %q", res.Success, res.StoppedAtCap, res.Error, tc.failure)
			}
			if strings.Contains(res.Transcript, overWords) {
				t.Errorf("the run's transcript holds the stop's words:\n%s", res.Transcript)
			}
			if in := 69711 + 300 + 70710 + 301 + 71709 + 302; res.Text != "MAIN-DONE" || res.Turns != 3 || res.InputTokens != in {
				t.Errorf("answer %q, %d requests, %d input tokens; want MAIN-DONE, 3 and %d", res.Text, res.Turns, res.InputTokens, in)
			}
			dec := &agyEvents{}
			decodeAll(dec, []byte(out))
			shells, jobs := []string{"make watch"}, []string{"in 5m0s (once): later"}
			if tc.over == "" {
				shells, jobs = nil, nil
			}
			if got := dec.shellsStopped(); !slices.Equal(got, shells) || !slices.Equal(res.Scheduled, jobs) {
				t.Errorf("it left %q and %q, want %q and %q", got, res.Scheduled, shells, jobs)
			}
		})
	}
}

// WHAT THE STREAM SHOWS TWICE IS SHOWN ONCE in a run's transcript, and what it holds back
// once told: a command started in agy's own stream is not started again by its record, a
// run stopped by its script says no failure, and one interrupted by anything else does.
//
// Mutations, each red: write the stop as a failure as it is read; write a sub-agent's words
// or calls.
func TestAnAntigravityRunsTranscriptTellsItsStopAsNoFailure(t *testing.T) {
	t.Parallel()
	const interrupted = `{"event":"result","result":{"conversation_id":"c","status":"ERROR","error":"interrupted","finished_reason":"interrupted"}}`
	told := func(over string) string {
		return AntigravityCLI{}.Parse([]byte(agyStoppedStream(interrupted, over))).Transcript
	}
	if got := told(agyStoppedOver("")); strings.Contains(got, "interrupted") || strings.Count(got, "make watch") != 1 ||
		strings.Count(got, "MAIN-DONE") != 1 {
		t.Errorf("a run its script stopped is told as\n%s", got)
	}
	if got := told(""); !strings.Contains(got, "interrupted") {
		t.Errorf("a run something else interrupted is told as\n%s\nwant its end", got)
	}
}

// A SUB-AGENT WHOSE END THE MAIN AGENT NEVER READ OF LEAVES ITS ANSWER SHORT, and one at
// work still may leave its spend so too: the run's records say which, and nothing else in
// the stream does.
//
// Mutations, each red: read no line of them; take one at work for one that ended, or one
// that ended for one at work.
func TestAnAntigravityRunSaysWhichSubAgentsItNeverHeard(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agents string
		gap    types.SubagentGap
		worked bool
	}{
		"none":           {},
		"one at work":    {`{"event":"crewlet.agents","agents":[{"id":"sub","working":true}]}`, types.SubagentCut, true},
		"one that ended": {`{"event":"crewlet.agents","agents":[{"id":"sub"}]}`, types.SubagentCut, false},
	} {
		dec := &agyEvents{}
		decodeAll(dec, []byte(agyStoppedStream("", tc.agents)+agyStoppedOver("")+"\n"))
		if gap, worked := dec.subagentGap(), dec.subagentWorked(); gap != tc.gap || worked != tc.worked {
			t.Errorf("%s: the run falls short by %q, one at work %v; want %q and %v", name, gap, worked, tc.gap, tc.worked)
		}
	}
}

// EVERY LAUNCH ENDS ITS RUN ONCE IT IS OVER, and reads what its stream left out: its script
// empties what its hooks keep before agy starts, watches for the end and ends the commands
// left, and ends the stream with the records, fresh or resumed.
//
// Mutations, each red: leave out any of them, or read the records before agy is gone.
func TestEveryAntigravityLaunchEndsOnceItsRunIsOver(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	functions, over, stop := agyOver(paths)
	watch, unwatch := overWatch(paths, over, stop)
	for name, s := range map[string]Session{"fresh": {ID: "s"}, "resumed": {ID: "s", Continues: true, Fresh: "f"}} {
		script, at := agyScript(sandbox.RunRequest{Brief: "Do it."}, s, paths), 0
		for _, part := range []struct{ what, text string }{
			{"empties what its hooks keep", agyLaunched(paths)}, {"defines its stop", functions}, {"watches", watch},
			{"stops watching", unwatch}, {"ends the commands left", agyEnds(paths)}, {"reads its records", agyRecords(paths)},
		} {
			i := strings.Index(script[at:], part.text)
			if i < 0 {
				t.Fatalf("the %s launch's script never %s, or not in its turn", name, part.what)
			}
			at += i + len(part.text)
		}
	}
}
