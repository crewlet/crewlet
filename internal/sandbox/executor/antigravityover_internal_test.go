package executor

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// agyOverStream is the stream 1.5.30 printed of a run whose script ended it over
// a loop its agent left running: its answer comes once the loop is gone.
func agyOverStream(result string, over bool, failed string) string {
	lines := []string{
		`{"event":"init","conversation_id":"c","init":{"cwd":"/run","tools":[]}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":69711,"output_tokens":430,"cache_read_tokens":300}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make watch"}}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"make watch"},"output":"Command was terminated by signal or canceled."}}}`,
		`{"event":"step_update","step_update":{"conversation_id":"c","step_index":3,"state":"DONE","step_type":"agent_response","text_delta":"MAIN-DONE\n","usage":{"input_tokens":70710,"output_tokens":441,"cache_read_tokens":301}}}`,
		result,
	}
	if over {
		lines = append(lines, `{"event":"`+agyOverEvent+`","error":"`+failed+`","shells":[{"id":"2","command":"make watch"}]}`)
	}
	return strings.Join(lines, "\n") + "\n"
}

// A RUN ENDED OVER ITS SHELLS SUCCEEDS WITH ITS ANSWER AND ALL IT SPENT, and
// names them, however agy was had to leave; one interrupted, which may leave a
// request out, says its spend is short. The same end unasked is a failure, and so is
// that of a run its cap had stopped, by the words the script names. A turn the run's own
// hook refused, its agent having answered, says nothing of how it went, on its stream or
// by the script's word.
//
// Mutations, each red: read the stop's words, or an interrupt, as the run's own;
// clear a failure of the run's own with them, or take them for it where the
// script names it; name no shell; drop the gap; read a refused turn as a failure, or
// write its words into the transcript.
func TestAnAntigravityRunEndedOverItsShellsKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	result := func(status, err, finished string) string {
		return `{"event":"result","result":{"conversation_id":"c","status":"` + status + `","error":"` + err + `","finished_reason":"` + finished + `"}}`
	}
	for name, tc := range map[string]struct {
		result  string
		failed  string
		over    bool
		success bool
		failure string
		gap     types.SpendGap
	}{
		"left by itself":                    {result("SUCCESS", "", ""), "", true, true, "", ""},
		"stopped at a request":              {result("ERROR", overWords, ""), "", true, true, "", ""},
		"interrupted":                       {result("ERROR", "interrupted", agyInterrupted), "", true, true, "", types.SpendCut},
		"failed, then interrupted":          {result("ERROR", "interrupted", agyInterrupted), "Error 400", true, false, "Error 400", types.SpendCut},
		"failed, then stopped at a request": {result("ERROR", overWords, ""), "Error 400", true, false, "Error 400", ""},
		"its own failure, interrupted":      {result("ERROR", "Error 500", agyInterrupted), "", true, false, "Error 500", types.SpendCut},
		"a failure of its own":              {result("ERROR", "Error 500", ""), "Error 500", true, false, "Error 500", ""},
		"at its cap, stopped at a request":  {result("ERROR", overWords, ""), agyCapWords, true, false, "turn cap", ""},
		"at its cap, then interrupted":      {result("ERROR", "interrupted", agyInterrupted), agyCapWords, true, false, "turn cap", types.SpendCut},
		"not ended by us":                   {result("ERROR", "interrupted", agyInterrupted), "", false, false, "interrupted", types.SpendCut},
		"its last turn refused":             {result("ERROR", overWords, ""), "", false, true, "", ""},
		"refused, then interrupted":         {result("ERROR", "interrupted", agyInterrupted), overWords, true, true, "", types.SpendCut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := agyOverStream(tc.result, tc.over, tc.failed)
			res := AntigravityCLI{}.Parse([]byte(out))
			if res.Success != tc.success || res.Text != "MAIN-DONE" || res.Turns != 2 || res.InputTokens != 69711+300+70710+301 {
				t.Errorf("success %v (%s), answer %q, %d requests, %d input tokens; want success %v, MAIN-DONE, both requests whole",
					res.Success, res.Error, res.Text, res.Turns, res.InputTokens, tc.success)
			}
			if strings.Contains(res.Transcript, overWords) {
				t.Errorf("the run's transcript holds the stop's words:\n%s", res.Transcript)
			}
			if tc.failure != "" && !strings.Contains(res.Error, tc.failure) || res.StoppedAtCap != (tc.failed == agyCapWords) {
				t.Errorf("the run failed with %q, at its cap %v, want %q", res.Error, res.StoppedAtCap, tc.failure)
			}
			dec := &agyEvents{}
			for line := range strings.Lines(out) {
				dec.Line([]byte(line))
			}
			if gap, _ := dec.spendGap(); gap != tc.gap {
				t.Errorf("the spend is %q, want %q", gap, tc.gap)
			}
			if got := dec.shellsStopped(); slices.Equal(got, []string{"make watch"}) != tc.over {
				t.Errorf("the run names the shells %q", got)
			}
		})
	}
}

// THE STOP'S ANSWER IS ONE agy READS, its words the ones the reader knows.
//
// Mutation: spell the words apart.
func TestAntigravitysOverAnswerCarriesTheWordsItsReaderKnows(t *testing.T) {
	t.Parallel()
	var got struct {
		Steps []struct {
			Error struct {
				Message string `json:"userMessage"`
			} `json:"errorMessage"`
		} `json:"injectSteps"`
		Behavior string `json:"terminationBehavior"`
	}
	if err := json.Unmarshal([]byte(agyOverAnswer), &got); err != nil || got.Behavior != "terminate" ||
		len(got.Steps) != 1 || got.Steps[0].Error.Message != overWords {
		t.Errorf("the answer is %s (%v)", agyOverAnswer, err)
	}
}

// EVERY LAUNCH ENDS ITS RUN OVER ITS SHELLS: its script watches for it and says
// it did, and both its agent's rest and its next request are heard, with the note
// helper in the box or without, fresh or resumed.
//
// Mutations, each red: leave out the watch, the line that says so, or either
// command.
func TestEveryAntigravityLaunchEndsOverItsShells(t *testing.T) {
	t.Parallel()
	paths := PathsFor(sandbox.NewFakeSandbox("b"))
	over, stop := agyOver(paths)
	watch, unwatch := overWatch(paths, over, stop)
	for name, s := range map[string]Session{"fresh": {ID: "s"}, "resumed": {ID: "s", Continues: true, Fresh: "f"}} {
		script := agyScript(sandbox.RunRequest{Brief: "Do it."}, s, paths)
		for what, part := range map[string]string{"defines its stop": agyLeft + agyShells, "watches": watch, "stops watching": unwatch,
			"says so": `[ -z "$over" ] || ` + agySaysOver(paths) + " >> "} {
			if !strings.Contains(script, part) {
				t.Errorf("the %s launch's script never %s", name, what)
			}
		}
	}
	raw, err := agyHooks(paths, "crewlet_ab12", false, 0, false, false)
	if err != nil {
		t.Fatal(err)
	}
	var hooks map[string]struct{ PreInvocation, Stop []struct{ Command string } }
	if err := json.Unmarshal(raw, &hooks); err != nil {
		t.Fatal(err)
	}
	h := hooks["crewlet_ab12"]
	if len(h.PreInvocation) == 0 || h.PreInvocation[0].Command != agyAsks(paths, "") ||
		len(h.Stop) != 1 || h.Stop[0].Command != agyRests(paths, "") {
		t.Errorf("the run's hooks are %s", raw)
	}
}
