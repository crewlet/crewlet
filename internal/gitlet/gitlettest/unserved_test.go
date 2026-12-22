package gitlettest_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// scriptedWrites is a fleet that answers its engine writes from a script, its
// last answer from there on, and keeps the operation id each came under. It
// is asked nothing else.
type scriptedWrites struct {
	gitlettest.Fleet
	answers []writeAnswer
	ops     []string
	// asked, when set, is called with how many writes have been asked.
	asked func(n int)
}

type writeAnswer struct {
	res gitlet.EngineWriteResult
	err error
}

func (f *scriptedWrites) Write(_ context.Context, w gitlet.EngineWrite) (gitlet.EngineWriteResult, error) {
	f.ops = append(f.ops, w.OpID)
	if f.asked != nil {
		f.asked(len(f.ops))
	}
	a := f.answers[min(len(f.ops), len(f.answers))-1]
	return a.res, a.err
}

// notReady is what the router answers for a fleet whose one Gitlet node is
// still syncing the repository.
func notReady() error {
	return &estate.ErrUnserved{Git: true, Detail: "solo-a: solo-a is syncing repository r-1, which did not reach " +
		"the write's need within 2s; the sync goes on, and another Gitlet node builds it meanwhile"}
}

// A WRITE NO GITLET NODE COULD RUN YET IS SENT AGAIN, not failed: nothing ran,
// and the node is only syncing, as a loaded runner's does past the write's
// budget. It is the same write each time, so one that landed after all is
// answered from its row.
//
// Mutation: have Case.write ask the fleet once, or mint an operation id per
// ask, and this goes red.
func TestAWriteNoNodeServesYetIsSentAgain(t *testing.T) {
	t.Parallel()
	landed := gitlet.EngineWriteResult{Outcome: statelog.OutcomeApplied, Commit: "c1"}
	f := &scriptedWrites{answers: []writeAnswer{{err: notReady()}, {err: notReady()}, {res: landed}}}
	c := &gitlettest.Case{T: t, Fleet: f, Ctx: t.Context()}
	if got := c.MustLand(gitlet.EngineWrite{OpID: "op-1"}); got.Commit != landed.Commit {
		t.Errorf("the write answered %+v, want the one that landed", got)
	}
	if want := []string{"op-1", "op-1", "op-1"}; !slices.Equal(f.ops, want) {
		t.Errorf("the write was asked under %v, want %v", f.ops, want)
	}
}

// EVERY OTHER ANSWER IS THE WRITE'S, returned after one ask: a silent node may
// have run it, a data walk's refusal and any other error are failures, and a
// refusal is the outcome its case reads.
//
// Mutation: send again on any error, or on any estate.ErrUnserved, and this
// goes red.
func TestAnyOtherAnswerOfAWriteIsReturnedAtOnce(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]writeAnswer{
		"a node went silent":   {err: &estate.ErrUnserved{Git: true, NodeSilent: true}},
		"no data node serves":  {err: &estate.ErrUnserved{}},
		"an unknown outcome":   {err: estate.ErrOutcomeUnknown},
		"the write is refused": {res: gitlet.EngineWriteResult{Refusal: gitlet.WriteConflict}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &scriptedWrites{answers: []writeAnswer{want, {err: errors.New("asked again")}}}
			res, err := gitlettest.SendWrite(t.Context(), f.Write, gitlet.EngineWrite{OpID: "op-1"}, nil)
			if !errors.Is(err, want.err) || res.Refusal != want.res.Refusal || len(f.ops) != 1 {
				t.Errorf("answered %+v, %v after %d asks, want %+v after one", res, err, len(f.ops), want)
			}
		})
	}
}

// A WRITE NEVER SERVED ENDS WITH ITS CASE, saying what the fleet last answered,
// and one held at a fault's point is not sent again past it: the case judges
// that ask, and a second would run beside its checks.
//
// Mutation: read neither the context nor reached between two asks, and this
// never ends.
func TestAWriteIsSentAgainOnlyUntilItsCaseEndsOrItsPointIsReached(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := &scriptedWrites{answers: []writeAnswer{{err: notReady()}}, asked: func(n int) {
		if n == 2 {
			cancel()
		}
	}}
	_, err := gitlettest.SendWrite(ctx, f.Write, gitlet.EngineWrite{OpID: "op-1"}, nil)
	if !errors.Is(err, context.Canceled) || !errors.As(err, new(*estate.ErrUnserved)) {
		t.Errorf("a write never served answered %v, want its context's end and the fleet's last answer", err)
	}

	reached := make(chan struct{})
	held := &scriptedWrites{answers: []writeAnswer{{err: notReady()}}, asked: func(n int) {
		if n == 2 {
			close(reached)
		}
	}}
	if _, err := gitlettest.SendWrite(t.Context(), held.Write, gitlet.EngineWrite{OpID: "op-1"}, reached); !errors.As(err,
		new(*estate.ErrUnserved)) || len(held.ops) != 2 {
		t.Errorf("a write held at its point answered %v after %d asks, want that ask's answer, the second", err,
			len(held.ops))
	}
}
