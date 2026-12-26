package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// answeringLog is an executor log that answers each act on a sealed box with one outcome and
// no error, as the writer does for one it could not see land.
type answeringLog struct {
	outcome statelog.Outcome
	// refuses is the name's error, nil for none.
	refuses error
}

func (l answeringLog) NameBoxArchive(context.Context, executordomain.Call, executordomain.NewBoxArchive) (
	statelog.Result, error) {

	return statelog.Result{Outcome: l.outcome}, l.refuses
}

func (l answeringLog) TakeBoxArchive(context.Context, executordomain.Call, executordomain.BoxTaker) (
	statelog.Result, error) {

	return statelog.Result{Outcome: l.outcome}, nil
}

func (l answeringLog) ReturnBoxArchive(context.Context, executordomain.Call, executordomain.BoxTaker) (
	statelog.Result, error) {

	return statelog.Result{Outcome: l.outcome}, nil
}

func (l answeringLog) ReleaseBoxArchive(context.Context, executordomain.Call, string, string, string, string,
	objstore.Key, executorkeep.BoxRelease) (statelog.Result, error) {

	return statelog.Result{Outcome: l.outcome}, nil
}

// AN ACT ON A SEALED BOX IS DONE ONLY ONCE IT IS SEEN APPLIED: a name, a take, a return or a
// release the log answered `pending` or `unknown` is an error, so no box is deleted for an
// archive nobody may find, no launch restores one it may not hold, and what gives one back or
// lets it go asks again.
//
// Mutation: read any of the four without its outcome, and its case goes red.
func TestAnActOnASealedBoxIsDoneOnlyOnceItIsSeenApplied(t *testing.T) {
	t.Parallel()
	row := executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t2"}
	for name, act := range map[string]func(boxArchives) error{
		"name":    func(a boxArchives) error { return a.Name(t.Context(), row, 1) },
		"take":    func(a boxArchives) error { return a.Take(t.Context(), row, "t3") },
		"return":  func(a boxArchives) error { return a.Return(t.Context(), row, "t3", 1) },
		"release": func(a boxArchives) error { return a.Release(t.Context(), row, executorkeep.BoxReleaseAged) },
	} {
		for outcome, done := range map[statelog.Outcome]bool{statelog.OutcomeApplied: true,
			statelog.OutcomePending: false, statelog.OutcomeUnknown: false} {
			if err := act(boxArchives{log: answeringLog{outcome: outcome}}); (err == nil) != done {
				t.Errorf("a %s answered %q = %v, want it done: %v", name, outcome, err, done)
			}
		}
	}
}

// A NAME IS REFUSED FOR GOOD ONLY WHERE THE DOMAIN HOLDS IT INVALID. A box named already is
// invalid to it too, and that may be this very name, landed; every other refusal may come of a
// node behind the log. The sandbox reads those off the log instead of deleting the box.
//
// Mutation: call every refusal one for good, or a box named already.
func TestANameIsRefusedForGoodOnlyWhereItIsInvalid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		good bool
	}{
		"invalid":                 {err: fmt.Errorf("%w: no base", executordomain.ErrInvalid), good: true},
		"named already":           {err: fmt.Errorf("%w: %w", executordomain.ErrInvalid, executordomain.ErrBoxArchiveNamed)},
		"landed, its row gone":    {err: executordomain.ErrBoxArchivePassed},
		"its turn's session gone": {err: executordomain.ErrNotFound},
	} {
		a := boxArchives{log: answeringLog{refuses: tc.err}}
		err := a.Name(t.Context(), executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t2"}, 1)
		if err == nil || errors.Is(err, sandbox.ErrBoxNameRefused) != tc.good {
			t.Errorf("%s: the name = %v, want it refused for good: %v", name, err, tc.good)
		}
	}
}
