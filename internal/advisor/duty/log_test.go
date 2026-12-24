package duty_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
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

func (w *untold) Act(_ context.Context, c advisordomain.Call, _ string, _ advisordomain.Act) (statelog.Result, error) {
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
		"a look's act":     func(ctx context.Context) error { return log.KeepAct(ctx, advisor.Lookable{}, advisor.Act{N: 1}) },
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

// lookWrites keeps what a look writes on its findings.
type lookWrites struct {
	duty.LogWrites
	looks []advisordomain.Look
	acts  []advisordomain.Act
	keys  []string
}

func (w *lookWrites) Look(_ context.Context, _ advisordomain.Call, key string, l advisordomain.Look) (statelog.Result, error) {
	w.looks, w.keys = append(w.looks, l), append(w.keys, key)
	return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
}

func (w *lookWrites) Act(_ context.Context, _ advisordomain.Call, key string, a advisordomain.Act) (statelog.Result, error) {
	w.acts, w.keys = append(w.acts, a), append(w.keys, key)
	return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
}

// A LOOK THAT SAYS IT ENDED ITS FINDING IS WRITTEN AS A FIX TO CHECK, with when and how many
// have said so in a row, and no other outcome is: the log would apply a finding nobody ended.
// What the next look is told of it is what this one wrote. Mutations: write a fix with every
// outcome, or with none; drop the count, and a finding that keeps coming back is said to be
// ended for ever; drop the advice.
func TestALookThatEndedItsFindingIsWrittenAsAFixToCheck(t *testing.T) {
	t.Parallel()
	w := &lookWrites{}
	log := duty.LogOf(nil, w, func() time.Time { return start })
	due := advisor.EffectDueOn(fleettime.New(nil, nil), advisor.Finding{Class: advisor.ClassEngineAlarm})
	for _, outcome := range advisor.LookOutcomes() {
		if err := log.KeepLook(t.Context(), start, advisor.Looked{ID: "f", Key: "k", Run: "r", Outcome: outcome,
			Cause: "It had stopped.", Advice: "Give it more memory.", Fixes: 2, EffectDueAt: due}); err != nil {
			t.Fatalf("%s: %v", outcome, err)
		}
	}
	for i, outcome := range advisor.LookOutcomes() {
		got, want := w.looks[i], advisordomain.Look{Episode: "f", Run: "r", Outcome: advisordomain.LookOutcome(outcome),
			Cause: "It had stopped.", Advice: "Give it more memory.", For: advisor.LookStands}
		if outcome == advisor.LookFixed {
			want.FixDigest, want.EffectDueAt, want.Fixes = advisordomain.FixByLook, due, 2
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s is written as %+v, want %+v", outcome, got, want)
		}
	}
	stored, err := duty.StoredOf([]advisordomain.FindingRow{{ID: "f", Body: []byte("{}"), LookedAt: start,
		Look: &w.looks[0]}})
	if err != nil {
		t.Fatal(err)
	}
	if want := (advisor.PastLook{Outcome: advisor.LookFixed, Cause: "It had stopped.", Advice: "Give it more memory.",
		Fixes: 2, At: start}); *stored[0].Look != want {
		t.Errorf("the next look is told %+v, want %+v", *stored[0].Look, want)
	}
}

// WHAT A LOOK DOES BY ITSELF IS WRITTEN ON ITS FINDING WHOLE, before it is sent and as it
// ended. Mutation: leave any of it out of the record.
func TestWhatALookDoesIsWrittenOnItsFinding(t *testing.T) {
	t.Parallel()
	w := &lookWrites{}
	log := duty.LogOf(nil, w, func() time.Time { return start })
	f := advisor.Lookable{Explainable: advisor.Explainable{ID: "f", Key: "k"}}
	act := advisor.Act{Run: "r", N: 3, Did: "Tried the model again", Method: "POST", Path: "/llm/providers/m/retry"}
	refused := act
	refused.Status, refused.Code = 409, "not_sitting_out"
	for _, a := range []advisor.Act{act, refused} {
		if err := log.KeepAct(t.Context(), f, a); err != nil {
			t.Fatal(err)
		}
	}
	sent := advisordomain.Act{Episode: "f", Run: "r", N: 3, Did: "Tried the model again", Method: "POST",
		Path: "/llm/providers/m/retry"}
	ended := sent
	ended.Status, ended.Code = 409, "not_sitting_out"
	if want := []advisordomain.Act{sent, ended}; !slices.Equal(w.acts, want) || !slices.Equal(w.keys, []string{"k", "k"}) {
		t.Errorf("written as %+v on %q, want %+v on the finding's key", w.acts, w.keys, want)
	}
}
