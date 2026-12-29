package coord

import (
	"context"
	"errors"
	"slices"
	"time"
)

// OutsidersRuns are the runs of each seat that came with the words of somebody outside the company
// and are over (ADR-0109): what an app tells late of something an agent wrote is judged by them,
// since a run's own record goes as it ends. Kept in the completion ledger's bucket and aged with
// it, apart from the runs' own, which nothing ages: they only matter to a late delivery, which the
// ledger outlives.
type OutsidersRuns interface {
	// RunsOver are those of the seat handle, none where it has had none.
	RunsOver(ctx context.Context, handle string) (RunsOver, error)
	// AddRunOver adds run to handle's ([RunsOver.With]).
	AddRunOver(ctx context.Context, handle string, run RunOver) error
}

// RunOver is one run that is over.
type RunOver struct {
	// WordsOf is whose words it came with, as internal/events/types' WorkingFor.WordsOf spells them.
	WordsOf string `json:"words_of"`
	// Began and Ended are between when it may have done something.
	Began time.Time `json:"began"`
	Ended time.Time `json:"ended"`
}

// RunsOver is what one seat's record holds.
type RunsOver struct {
	// Runs are the last of them to end, at most [MaxRunsOver], the first to end first.
	Runs []RunOver `json:"runs"`
	// Dropped is when the last one ended that there is no more room for, zero while there was room for all.
	Dropped time.Time `json:"dropped,omitzero"`
}

// MaxRunsOver is how many runs one seat's record names: THIRTY-TWO, an hour of an agent that answers somebody
// outside every two minutes, where an app tells of a message within seconds. What there is no room for is still
// known by when it ended.
const MaxRunsOver = 32

// MaxRunOverWordsBytes is the most a run's words are spelled in: an email conversation's key, which is a word and
// a UUID.
const MaxRunOverWordsBytes = 64

// With is o and run, ONCE however often it is added, since an ending that is tried again adds it again.
func (o RunsOver) With(run RunOver) RunsOver {
	if slices.ContainsFunc(o.Runs, func(r RunOver) bool {
		return r.WordsOf == run.WordsOf && r.Began.Equal(run.Began) && r.Ended.Equal(run.Ended)
	}) {
		return o
	}
	o.Runs = append(slices.Clone(o.Runs), run)
	slices.SortStableFunc(o.Runs, func(a, b RunOver) int { return a.Ended.Compare(b.Ended) })
	if over := len(o.Runs) - MaxRunsOver; over > 0 {
		if last := o.Runs[over-1].Ended; last.After(o.Dropped) {
			o.Dropped = last
		}
		o.Runs = o.Runs[over:]
	}
	return o
}

// CheckRunOver refuses a run over that no seat had, that says no words or no time, or that spells its words past
// [MaxRunOverWordsBytes].
func CheckRunOver(handle string, run RunOver) error {
	if handle == "" || run.WordsOf == "" || run.Began.IsZero() || run.Ended.IsZero() {
		return errors.New("coord: a run that is over names its seat, whose words it came with, and when it began and ended")
	}
	return holdField("a run that is over", "words", run.WordsOf, MaxRunOverWordsBytes)
}
