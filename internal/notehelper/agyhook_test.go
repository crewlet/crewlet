package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// THE CAP'S STOP ENDS THE TURN AT ITS CAP, counted off the hook's own
// invocationNum (from 0, carried across a Stop's continue, measured on
// 1.5.30): the request at the cap and every one after is answered with the
// error step and termination 1.5.30 ends a turn on, every one before with
// nothing, and a firing whose input does not read answers nothing either,
// since the engine's count is the bound behind it. A TURN agy OPENS ITSELF, on a
// command's end, counts from 0 again (measured on 1.5.30 and 1.6.4), so the requests
// recorded over the run's turns count too.
//
// Mutations, each red: stop past the cap rather than at it; read the input's
// count from another key; go by agy's own count alone.
func TestTheAgyCapStopsTheTurnAtItsCap(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "take.json")
	if err := os.WriteFile(config, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input string
		cap   int
		sent  int // the requests earlier turns recorded
		stop  bool
	}{
		{`{"hookEventName":"PreInvocation","invocationNum":0}`, 3, 0, false},
		{`{"hookEventName":"PreInvocation","invocationNum":2}`, 3, 2, false},
		{`{"hookEventName":"PreInvocation","invocationNum":3}`, 3, 3, true},
		{`{"hookEventName":"PreInvocation","invocationNum":9}`, 3, 0, true},
		{`{"hookEventName":"PreInvocation","invocationNum":0}`, 3, 2, false},
		{`{"hookEventName":"PreInvocation","invocationNum":0}`, 3, 3, true},
		{`{"hookEventName":"PreInvocation","invocationNum":9}`, 0, 9, false},
		{`{"hookEventName":"Stop","invocationNum":9}`, 3, 9, false},
		{`not json`, 3, 9, false},
	} {
		fired := filepath.Join(t.TempDir(), "fired")
		for range tc.sent {
			if err := agyFired(fired); err != nil {
				t.Fatal(err)
			}
		}
		var out, errs bytes.Buffer
		code := runAgyHook(context.Background(), flags{config: config, stepCap: tc.cap, fired: fired},
			strings.NewReader(tc.input), &out, &errs, os.Getenv)
		if code != exitDone || (out.String() == agyCapAnswer) != tc.stop || !tc.stop && out.Len() > 0 {
			t.Errorf("%s under cap %d, %d sent: exit %d, answered %q", tc.input, tc.cap, tc.sent, code, out.String())
		}
	}
	var answer struct {
		Steps []struct {
			Error struct {
				Message string `json:"userMessage"`
			} `json:"errorMessage"`
		} `json:"injectSteps"`
		Termination string `json:"terminationBehavior"`
	}
	if err := json.Unmarshal([]byte(agyCapAnswer), &answer); err != nil || answer.Termination != "terminate" ||
		len(answer.Steps) != 1 || answer.Steps[0].Error.Message != agyCapWords {
		t.Errorf("the cap's answer is %s (%v)", agyCapAnswer, err)
	}
}

// AN AGENT THAT HAS ANSWERED IS REFUSED A REQUEST IT HAS NO STEPS TO ACT ON.
// Antigravity CLI hands it the end of a command it left in the turn still under way, or
// in one it opens itself: with fewer than two steps left the run would end at its cap,
// the answer lost. The refusal is no request of the run's, and its words say nothing of
// how the run went. An agent that has not answered goes on to its cap, and so does one
// handed a person's word: a note that waits, while a step is left to read it in, or the
// reason its Stop hook went on with, in words Antigravity CLI frames (1.5.30, 1.6.4).
//
// Mutations, each red: refuse with two steps left, or only at the cap; take a call, its
// result or a reply that broke off for an answer, or a note or a failed turn for agy's own
// word; record the refusal as a request, or the note's not; hand over no note; refuse a run
// its first request.
func TestAnAgyAgentThatAnsweredIsRefusedARequestItsCapLeavesNoStepsFor(t *testing.T) {
	t.Parallel()
	const (
		answered, told, calls = 7, 8, 5 // the recorded transcript's lines
		note                  = `{"injectSteps":[{"systemMessage":{"systemMessage":"NOTE"}}]}`
	)
	said := func(words string) string {
		return `{"step_index":8,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"The following is a ` +
			`<SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n` + words + `\n</SYSTEM_MESSAGE>"}` + "\n"
	}
	reply := func(status, more string) string {
		return `{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"` + status + `","content":"words"` + more + `}` + "\n"
	}
	for name, tc := range map[string]struct {
		steps     int    // the recorded transcript's lines
		more      string // and what follows them
		cap, made int
		waits     bool // a person's note
		want      string
		counted   bool
	}{
		"answered, none left":             {steps: answered, cap: 3, made: 3, want: agyOverAnswer},
		"told of an end, none left":       {steps: told, cap: 3, made: 3, want: agyOverAnswer},
		"told of an end, one left":        {steps: told, cap: 4, made: 3, want: agyOverAnswer},
		"told of an end, two left":        {steps: told, cap: 5, made: 3, counted: true},
		"told of an end, no cap":          {steps: told, made: 3, counted: true},
		"not answered, none left":         {steps: calls, cap: 3, made: 3, want: agyCapAnswer},
		"not answered, one left":          {steps: calls, cap: 4, made: 3, counted: true},
		"refused before":                  {steps: told, more: `{"step_index":8,"source":"SYSTEM_SDK","type":"ERROR_MESSAGE","status":"DONE","error":"` + overWords + `"}` + "\n", cap: 4, made: 3, want: agyOverAnswer},
		"summarised since":                {steps: answered, more: `{"step_index":7,"source":"MODEL","type":"CHECKPOINT","status":"DONE"}` + "\n", cap: 4, made: 3, want: agyOverAnswer},
		"a note waits, one left":          {steps: told, cap: 4, made: 3, waits: true, want: note, counted: true},
		"a note waits, none left":         {steps: told, cap: 3, made: 3, waits: true, want: agyOverAnswer},
		"a note at its finish":            {steps: answered, more: said(agyStopFrame + "NOTE"), cap: 4, made: 3, counted: true},
		"a note, then an end":             {steps: answered, more: said(agyStopFrame+"NOTE") + said("[Message] an end"), cap: 4, made: 3, counted: true},
		"an end whose words quote a note": {steps: answered, more: said("[Message] " + agyStopFrame + "NOTE"), cap: 4, made: 3, want: agyOverAnswer},
		"words beside a call":             {steps: answered, more: reply("DONE", `,"tool_calls":[{"name":"run_command"}]`), cap: 4, made: 3, counted: true},
		"a reply that broke off":          {steps: answered, more: reply("ERROR", ""), cap: 4, made: 3, counted: true},
		"a turn that failed since":        {steps: answered, more: `{"step_index":7,"source":"SYSTEM_SDK","type":"ERROR_MESSAGE","status":"DONE","error":"no answer"}` + "\n", cap: 4, made: 3, counted: true},
		"a resumed run's first request":   {steps: answered, cap: 1, counted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newAgyBox(t)
			b.steps(t, tc.steps)
			recorded, err := os.ReadFile(b.transcript)
			if err != nil {
				t.Fatal(err)
			}
			write(t, b.transcript, string(recorded)+tc.more)
			b.capped(t, tc.cap, tc.made)
			if tc.waits {
				write(t, b.f.config, `{"endpoint":"http://127.0.0.1:1"}`)
			}
			ask := stopAsk{take: func(_ context.Context, _ takeConfig, boundary string) (string, string, error) {
				if boundary != boundaryBatch {
					t.Errorf("a note was taken at %q", boundary)
				}
				return note, "t1", nil
			}}
			input, err := json.Marshal(map[string]any{"hookEventName": "PreInvocation", "invocationNum": 0, "transcriptPath": b.transcript})
			if err != nil {
				t.Fatal(err)
			}
			var out, errs bytes.Buffer
			if code := agyHook(t.Context(), b.f, bytes.NewReader(input), &out, &errs, hookEnv, ask); code != exitDone || out.String() != tc.want {
				t.Errorf("exit %d, answered %q, want %q (%s)", code, out.String(), tc.want, errs.String())
			}
			want := tc.made
			if tc.counted {
				want++
			}
			if made, err := agyFirings(b.f.fired); err != nil || made != want {
				t.Errorf("%d requests are recorded (%v), want %d", made, err, want)
			}
		})
	}
}

// AN AGY FIRING HANDS ONLY A CHECKOUT CLONED SINCE THE RUN STARTED, its
// AGENTS.md, GEMINI.md and always-on rules in that order, each framed as
// 1.5.30 frames a root's rule (measured): every checkout the run started
// with is a root it loads itself, recorded by the launch, and a clone loads
// nothing until the next start (measured).
//
// Mutations, each red: hand a started checkout; frame a file otherwise.
func TestAnAgyFiringHandsOnlyACloneItsInstructions(t *testing.T) {
	t.Parallel()
	r := newRepoRun(t, map[string]string{"early/.git/": "", "early/AGENTS.md": "EARLY"})
	spec := checkoutSpec{Instructions: append(names([]string{"AGENTS.md"}, []string{"GEMINI.md"}),
		instructionSlot{Tree: &instructionTree{Tree: ".agents/rules", Suffix: ".md", Form: formAgy}})}
	r.launchWith(t, spec, false)
	config := filepath.Join(r.state, "nested.json")
	r.add(t, map[string]string{"late/.git/": "", "late/AGENTS.md": "LATE-AGENTS", "late/GEMINI.md": "LATE-GEMINI",
		"late/.agents/rules/a.md": "---\ntrigger: always_on\n---\nLATE-RULE\n",
		"late/.agents/rules/b.md": "---\ntrigger: model_decision\n---\nNOT-LOADED\n"})
	var out, errs bytes.Buffer
	if code := runAgyNested(context.Background(), flags{config: config},
		strings.NewReader(`{"hookEventName":"PreInvocation","invocationNum":2}`), &out, &errs, os.Getenv); code != exitDone {
		t.Fatalf("the firing exited %d: %s", code, errs.String())
	}
	var answer struct {
		Steps []struct {
			System struct {
				Message string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal(out.Bytes(), &answer); err != nil || len(answer.Steps) != 1 {
		t.Fatalf("the firing answered %q (%v)", out.String(), err)
	}
	late := filepath.Join(r.workdir(t), "late")
	frame := func(file, text string) string {
		return "<RULE[" + filepath.Join(late, file) + "]>\n" + text + "\n</RULE[" + filepath.Join(late, file) + "]>"
	}
	want := strings.Join([]string{"Instructions of " + late + ", cloned during this turn:",
		frame("AGENTS.md", "LATE-AGENTS"), frame("GEMINI.md", "LATE-GEMINI"), frame(".agents/rules/a.md", "LATE-RULE\n")},
		"\n\n")
	if got := answer.Steps[0].System.Message; got != want {
		t.Errorf("the firing handed\n%q\nwant\n%q", got, want)
	}
}

// AN AGY RULE LOADS AS 1.5.30 LOADS ONE (measured, each row a file of the
// rules walk): always_on alone, read as YAML, its body as written.
//
// Mutation: read the trigger case-blind, or by line.
func TestAnAgyRuleLoadsAsAntigravityLoadsOne(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"---\ntrigger: always_on\n---\nA\n":                                  "A\n",
		"---\ntrigger: \"always_on\"\n---\nG\n":                              "G\n",
		"---\ndescription: x\ntrigger: always_on\nglobs: \"*.go\"\n---\nL\n": "L\n",
		"---\ntrigger: always_on  \n---\nM\n":                                "M\n",
		"---\r\ntrigger: always_on\r\n---\r\nQ\r\n":                          "Q\r\n",
		"B\n":                                    "",
		"---\ntrigger: model_decision\n---\nH\n": "",
		"---\nTrigger: always_on\n---\nI\n":      "",
		"---\ntrigger:always_on\n---\nK\n":       "",
		"---\ntrigger: glob\n---\nR\n":           "",
	} {
		got, ok := agyRule([]byte(raw), nil)
		if ok != (want != "") || string(got) != want {
			t.Errorf("%q loads %q (%v), want %q", raw, got, ok, want)
		}
	}
}
