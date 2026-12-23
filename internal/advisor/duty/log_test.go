package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// untold is the advisor log's writes where nobody can tell whether one landed, and the
// operation each was made under.
type untold struct {
	duty.LogWrites
	ops []string
}

func (w *untold) answer(c advisordomain.Call) (statelog.Result, error) {
	w.ops = append(w.ops, c.OpID)
	return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: c.OpID}, nil
}

func (w *untold) RecordRun(_ context.Context, c advisordomain.Call, _ advisordomain.RunRecord) (statelog.Result, error) {
	return w.answer(c)
}

func (w *untold) WriteReport(_ context.Context, c advisordomain.Call, _ advisordomain.Report) (statelog.Result, error) {
	return w.answer(c)
}

func (w *untold) BeginRun(_ context.Context, c advisordomain.Call, _ advisordomain.RunBegun) (statelog.Result, error) {
	return w.answer(c)
}

func (w *untold) Look(_ context.Context, c advisordomain.Call, _ string, _ advisordomain.Look) (statelog.Result, error) {
	return w.answer(c)
}

func (w *untold) Move(_ context.Context, c advisordomain.Call, _ string, _ advisordomain.Move, _ uint64) (statelog.Result, error) {
	return w.answer(c)
}

func (w *untold) Explain(_ context.Context, c advisordomain.Call, _ string, _ advisordomain.Explanation) (statelog.Result, error) {
	return w.answer(c)
}

// A WRITE NOBODY CAN TELL OF IS NOT TAKEN FOR DONE: a finding's step, its explanation, a run's
// record, a week's report, a look's begin and its answer each say so, so whoever wrote it
// writes it again rather than lose what may stand nowhere. Mutation: read the write's error
// alone, for any one of them.
func TestAWriteNobodyCanTellOfIsNotTakenForDone(t *testing.T) {
	t.Parallel()
	log := duty.LogOf(nil, &untold{}, func() time.Time { return start })
	closes := advisor.Transition{Step: advisor.StepClose, Stored: &advisor.Stored{ID: "f"}, State: advisor.StateResolved}
	for name, write := range map[string]func(context.Context) error{
		"a finding's step": func(ctx context.Context) error { return log.Record(ctx, closes, start) },
		"an explanation":   func(ctx context.Context) error { return log.Explain(ctx, advisor.Explained{ID: "f"}) },
		"a run's record":   func(ctx context.Context) error { return log.RecordRun(ctx, duty.Run{ID: "r"}) },
		"a week's report":  func(ctx context.Context) error { return log.WriteReport(ctx, advisor.Report{Week: "2030-W01"}) },
		"a look's begin":   func(ctx context.Context) error { return log.BeginLook(ctx, "r", []string{"f"}) },
		"a look's answer":  func(ctx context.Context) error { return log.KeepLook(ctx, start, advisor.Looked{ID: "f", Run: "r"}) },
	} {
		if err := write(t.Context()); err == nil {
			t.Errorf("%s nobody can tell of was taken for written", name)
		}
	}
}

// AN ANSWER IS ONE OPERATION HOWEVER OFTEN IT IS WRITTEN, so a write that landed and was never
// answered for does not stand on its finding twice; another finding's, another look's and one
// given at another time are their own. Mutations: mint an operation a write; leave any of the
// three out of it.
func TestAnAnswerIsOneOperationHoweverOftenItIsWritten(t *testing.T) {
	t.Parallel()
	w := &untold{}
	now := start
	log := duty.LogOf(nil, w, func() time.Time { return now })
	op := func(given time.Time, run, finding string) string {
		t.Helper()
		if err := log.KeepLook(t.Context(), given, advisor.Looked{ID: finding, Run: run}); err == nil {
			t.Fatal("premise: the write answered nothing certain")
		}
		return w.ops[len(w.ops)-1]
	}
	first := op(start, "r", "f")
	now = start.Add(time.Minute)
	if again := op(start, "r", "f"); again != first {
		t.Errorf("written again it is %s, first %s; want one operation", again, first)
	}
	for name, other := range map[string]string{"another finding's": op(start, "r", "g"),
		"another look's": op(start, "s", "f"), "one given later": op(start.Add(time.Minute), "r", "f")} {
		if other == first {
			t.Errorf("%s is the same operation, %s", name, other)
		}
	}
}
