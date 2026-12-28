package builtin_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PERSON'S "NOT YET" IS ONE ANSWER (ADR-0122). `later` resolves its date in
// the company's zone with the words `wait_until` takes, and answers the
// question with a deferral and the words its thread shows; the date bounds,
// one no person makes, and `later` beside a choice or a body are refused before
// anything is written. An agent's tool offers no `later` and refuses one.
//
// Mutation: drop the deferral from the comment and the engine sets no wait;
// offer an agent `later` and it parks a question it was asked.
func TestAPersonAnswersAQuestionNotYet(t *testing.T) {
	t.Parallel()
	now := time.Date(2031, 4, 16, 9, 0, 0, 0, time.UTC)
	registry := func(trk *fakeTracker, kind worklet.AuthorKind) *tools.Registry {
		t.Helper()
		deps := builtin.WorkDeps{
			Reader: trk, Writer: trk.as, Now: func() time.Time { return now },
			Fleet: fleettime.New(func() time.Time { return now }, nil),
			Actor: func(context.Context, *turnctx.Turn) (builtin.Actor, error) {
				return builtin.Actor{Handle: "jane", Kind: kind}, nil
			},
		}
		if kind == worklet.AuthorAgent {
			return workRegistry(t, deps)
		}
		return peoplesRegistry(t, deps)
	}
	later := func(until string, extra map[string]any) map[string]any {
		args := map[string]any{"item": "ENG-1", "answers": "c-ask",
			"later": map[string]any{"until": until, "reason": "the store review is still open"}}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	trk := newFakeTracker()
	got := callWork(t, registry(trk, worklet.AuthorHuman), builtin.CommentOnWorkTool, later("+2d", nil))
	if got.Failed {
		t.Fatalf("a person's not yet was refused: %s", got.Output)
	}
	comment := trk.patched[0].Comment
	want := time.Date(2031, 4, 18, 0, 0, 0, 0, time.UTC) // +2d is the start of that day
	switch {
	case comment.Deferral == nil || !comment.Deferral.Until.Equal(want):
		t.Errorf("the answer carries deferral %+v, want one until %s", comment.Deferral, want)
	case comment.Answers == nil || *comment.Answers != "c-ask":
		t.Errorf("the deferral answers %v, want c-ask", comment.Answers)
	case comment.Body != "Not yet, check back on Fri 18 Apr 2031: the store review is still open":
		t.Errorf("the deferral's words read %q", comment.Body)
	}

	defaulted := newFakeTracker()
	got = callWork(t, registry(defaulted, worklet.AuthorHuman), builtin.CommentOnWorkTool,
		map[string]any{"item": "ENG-1", "answers": "c-ask", "later": map[string]any{"until": "tomorrow"}})
	if got.Failed || defaulted.patched[0].Comment.Deferral.Reason != worklet.DefaultDeferralReason {
		t.Errorf("a not yet with no reason answered %s, want the default reason", got.Output)
	}

	for name, c := range map[string]struct {
		kind worklet.AuthorKind
		args map[string]any
		says string
	}{
		"an agent's not yet":      {worklet.AuthorAgent, later("+2d", nil), "takes no argument \"later\""},
		"a token's not yet":       {worklet.AuthorOperator, later("+2d", nil), "only a person"},
		"under an hour ahead":     {worklet.AuthorHuman, later(now.Add(30*time.Minute).Format(time.RFC3339), nil), "between an hour"},
		"over 90 days ahead":      {worklet.AuthorHuman, later("+91d", nil), "between an hour"},
		"beside a choice":         {worklet.AuthorHuman, later("+2d", map[string]any{"choice": "ship"}), "no `choice`"},
		"beside a body":           {worklet.AuthorHuman, later("+2d", map[string]any{"body": "soon"}), "no `choice`, `body`"},
		"a date that is no date":  {worklet.AuthorHuman, later("someday", nil), "could not read `later.until`"},
		"not an object":           {worklet.AuthorHuman, map[string]any{"item": "ENG-1", "later": "tomorrow"}, "is an object"},
		"a reason of three lines": {worklet.AuthorHuman, map[string]any{"item": "ENG-1", "later": map[string]any{"until": "+2d", "reason": "a\nb\nc"}}, "one line"},
	} {
		refused := newFakeTracker()
		got := callWork(t, registry(refused, c.kind), builtin.CommentOnWorkTool, c.args)
		switch {
		case !got.Failed:
			t.Errorf("%s was written", name)
		case !strings.Contains(got.Output, c.says):
			t.Errorf("%s was refused with %q, want it to say %q", name, got.Output, c.says)
		case len(refused.patched) != 0:
			t.Errorf("%s wrote %d patches", name, len(refused.patched))
		}
	}
}
