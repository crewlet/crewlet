package evals

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// A TURN IS WAITED FOR AS LONG AS THE SERVICE LETS IT RUN, a scripted one as
// much as a model's: the eval reports a stream that never ended only once the
// service has broken its own bound on a turn, never because the machine was
// slow. A scripted turn's tools do real work (the first docs search builds the
// docs index, measured past 10 s under -race on a loaded two-core runner), so
// any wait shorter than the turn's own timeout fails a turn that is working.
// Mutation: wait a scripted turn a fixed 10 s, or exactly the turn's timeout
// with no room for the records of its end, and this fails.
func TestATurnIsWaitedForAsLongAsTheServiceLetsItRun(t *testing.T) {
	t.Parallel()
	if turnPatience <= assistant.TurnTimeout {
		t.Fatalf("a turn's stream is waited for %s, no longer than the %s the service "+
			"lets the turn itself run", turnPatience, assistant.TurnTimeout)
	}
}

// inFlight is a model counting how many of its calls run at once.
type inFlight struct {
	inner     *Model
	now, most atomic.Int32
}

func (m *inFlight) Model() string { return m.inner.Model() }

func (m *inFlight) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	n := m.now.Add(1)
	defer m.now.Add(-1)
	for {
		most := m.most.Load()
		if n <= most || m.most.CompareAndSwap(most, n) {
			return m.inner.Complete(ctx, req)
		}
	}
}

// A MODEL'S RUN ASKS ONE TRIAL AT A TIME, and every run keeps its cases'
// order: a scripted run plays its trials at once, but each trial against a
// model has its round latency measured and the provider's rate limit to share.
//
// Mutation: run a model's trials at once too, and two of its calls overlap.
func TestAModelsRunAsksOneTrialAtATime(t *testing.T) {
	t.Parallel()
	var cases []Case
	for _, name := range []string{"first", "second", "third"} {
		cases = append(cases, Case{Name: name, Question: "Who spent the most?",
			Script: []CaseRound{{Say: "Nobody yet."}}, Expect: Expect{Says: []Phrase{{"nobody"}}}})
	}
	var rounds []Round
	for range 12 {
		rounds = append(rounds, Say("Nobody yet."))
	}
	live := &inFlight{inner: NewModel(rounds...)}
	for _, o := range []Options{{Trials: 2}, {Model: live, ModelKey: "live", Trials: 2}} {
		got, err := RunSuite(t.Context(), cases, o)
		if err != nil {
			t.Fatalf("RunSuite (scripted %v): %v", o.scripted(), err)
		}
		for i, r := range got {
			if r.Case != cases[i].Name || !r.Passed() || len(r.Trials) != 2 {
				t.Errorf("result %d of a run (scripted %v) is %+v, want %s passing both trials", i,
					o.scripted(), r, cases[i].Name)
			}
		}
	}
	if most := live.most.Load(); most != 1 {
		t.Errorf("a model's run had %d of its calls in flight at once, want one", most)
	}
}

// A STEP REFUSED ITS RUN IS JUDGED ON THE REFUSAL'S WORDS: a case expecting
// one passes only on a refusal naming each phrase and fails on a run the
// engine bound, and only a browser_step that plays no script and reports no
// browser call may expect one. Mutation: pass a case whose step was bound,
// judge the refusal by anything but its words, or let a refused run play a
// script, and this fails.
func TestAStepRefusedItsRunIsJudgedOnTheRefusalsWords(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("%w: \"Invite the agent\" is already done as Crewlet reads it",
		assistant.ErrBrowserStep)
	for _, c := range []struct {
		name    string
		want    []Phrase
		refused error
		ok      bool
	}{
		{"refused in the words expected", []Phrase{{"already done"}}, refused, true},
		{"refused in other words", []Phrase{{"on its way"}}, refused, false},
		{"bound", []Phrase{{"already done"}}, nil, false},
		{"nothing expected", nil, nil, true},
	} {
		var failures []string
		judgeUnbound(c.want, c.refused, func(format string, args ...any) {
			failures = append(failures, fmt.Sprintf(format, args...))
		})
		if passed := len(failures) == 0; passed != c.ok {
			t.Errorf("%s: passed %v, want %v: %v", c.name, passed, c.ok, failures)
		}
	}
	scripted := Case{BrowserStep: "invite", Script: []CaseRound{{Say: "Done."}},
		Expect: Expect{Unbound: []Phrase{{"already done"}}}}
	if err := scripted.Validate(); err == nil || !strings.Contains(err.Error(), "expect.unbound") {
		t.Errorf("a refused run that plays a script validated with %v, want refused", err)
	}
	if err := (Case{BrowserStep: "invite", Expect: scripted.Expect}).Validate(); err != nil &&
		strings.Contains(err.Error(), "expect.unbound") {
		t.Errorf("a refused run that plays nothing was refused: %v", err)
	}
}

// A REPORT CARRYING THE BROWSER'S CODE SETTLES ITS CALL FAILED, blocked, as
// the person's tab settles it, and one with none applied. Mutation: settle a
// coded report applied, or with no failure, and this fails.
func TestACodedReportSettlesItsCallFailedAsTheTabDoes(t *testing.T) {
	t.Parallel()
	state, failure := reportOutcome(wire.BrowserReport{Code: wire.BrowserCancelled})
	if state != wire.ProposalFailed || failure == nil || failure.Refusal.Code != string(wire.ActionBlocked) {
		t.Errorf("a cancelled report settles %s with %+v, want failed and blocked", state, failure)
	}
	if state, failure := reportOutcome(wire.BrowserReport{URL: "https://example.com"}); state != wire.ProposalApplied ||
		failure != nil {
		t.Errorf("a report with no code settles %s with %+v, want applied", state, failure)
	}
}
