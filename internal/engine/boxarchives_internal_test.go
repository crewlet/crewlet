package engine

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// answeringLog is an executor log that answers each act on a sealed box with one outcome and
// no error, as the writer does for one it could not see land.
type answeringLog struct{ outcome statelog.Outcome }

func (l answeringLog) NameBoxArchive(context.Context, executordomain.Call, executordomain.NewBoxArchive) (
	statelog.Result, error) {

	return statelog.Result{Outcome: l.outcome}, nil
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

// AN ACT ON A SEALED BOX IS DONE ONLY ONCE IT IS SEEN APPLIED: a take, a return or a release
// the log answered `pending` or `unknown` is an error, so no launch restores a box it may not
// hold, and what gives one back or lets it go asks again.
//
// Mutation: read any of the three without its outcome, and its case goes red.
func TestAnActOnASealedBoxIsDoneOnlyOnceItIsSeenApplied(t *testing.T) {
	t.Parallel()
	row := executorkeep.BoxArchiveRow{Handle: "swe", Turn: "t2"}
	for name, act := range map[string]func(boxArchives) error{
		"take":    func(a boxArchives) error { return a.Take(t.Context(), row, "t3") },
		"return":  func(a boxArchives) error { return a.Return(t.Context(), row, "t3", 1) },
		"release": func(a boxArchives) error { return a.Release(t.Context(), row, executorkeep.BoxReleaseAged) },
	} {
		for outcome, done := range map[statelog.Outcome]bool{statelog.OutcomeApplied: true,
			statelog.OutcomePending: false, statelog.OutcomeUnknown: false} {
			if err := act(boxArchives{log: answeringLog{outcome}}); (err == nil) != done {
				t.Errorf("a %s answered %q = %v, want it done: %v", name, outcome, err, done)
			}
		}
	}
}
