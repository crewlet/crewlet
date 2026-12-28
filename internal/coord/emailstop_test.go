package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ONE LOSS IS THE SAME ONE HOWEVER FAR A NODE HAD READ, and one that goes further, or that took what the log had kept
// the first time, is another. A run that a second loss was added to still holds the first, whose rows stay in the
// register: told apart, the two would take turns at stopping email.
//
// Mutations: leave out After; take its own instant for one after it, or that of Upto for one before it; have With put the
// second run in the place of the first, keep the later After, or keep how the first was answered.
func TestALossIsFoundInItsRun(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, time.December, 29, 10, minute, 0, 0, time.UTC) }
	first := coord.EmailLoss{After: at(10), Upto: at(20), Version: 7}
	both := first.With(coord.EmailLoss{After: at(30), Upto: at(40), Version: 9})
	older := first.With(coord.EmailLoss{After: at(5), Upto: at(10)})
	for name, tc := range map[string]struct {
		run    coord.EmailLoss
		stored int
		want   bool
	}{
		"nothing answered yet":              {coord.EmailLoss{}, 15, false},
		"the furthest record":               {first, 20, true},
		"one a node behind had read":        {first, 11, true},
		"one further":                       {first, 21, false},
		"the record the log had kept":       {first, 10, false},
		"the first run of two":              {both, 11, true},
		"the second of two":                 {both, 40, true},
		"further than both":                 {both, 41, false},
		"a later loss that goes back more":  {older, 10, true},
		"the furthest record of the first":  {older, 20, true},
		"what the log kept both times":      {older, 5, false},
		"a run of a log that kept nothing":  {coord.EmailLoss{}.With(coord.EmailLoss{Upto: at(20)}), 0, true},
		"the first of all, by its own runs": {coord.EmailLoss{}.With(first), 10, false},
	} {
		if got := tc.run.Covers(at(tc.stored)); got != tc.want {
			t.Errorf("%s: a record of 10:%02d is in %+v = %t, want %t", name, tc.stored, tc.run, got, tc.want)
		}
	}
	if both.Version != first.Version {
		t.Errorf("a run with more in it is of version %d, want the %d it was read at", both.Version, first.Version)
	}
	// THE NEWEST ANSWER COUNTS: a stop has somebody look at every email there is, and no email to stop says nothing of
	// the ones that were stopped before.
	stopped := first.With(coord.EmailLoss{After: at(30), Upto: at(40), Stopped: true})
	if !stopped.Stopped || stopped.With(coord.EmailLoss{After: at(50), Upto: at(60)}).Stopped {
		t.Errorf("a run whose last answer was a stop, and one whose last was none, read %+v and its opposite", stopped)
	}
}
