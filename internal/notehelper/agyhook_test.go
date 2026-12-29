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
