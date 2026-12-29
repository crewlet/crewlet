package coord_test

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ONE LOSS IS THE SAME ONE HOWEVER FAR A NODE HAD READ, and one that goes further, or that took what the log had kept
// the first time, is another. EACH KEEPS ITS OWN ANSWER, whichever came after it: the rows of a node that is gone stay in
// the register, and a loss that somebody has looked for and lifted would stop email again.
//
// Mutations: leave out After; take its own instant for one after it, or that of Upto for one before it; have With put the
// second run in the place of the first, give both the newer answer, join two that the log had kept something between, or
// leave two apart that it hadn't; let past the bound the oldest go.
func TestALossIsFoundInItsRun(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, time.December, 29, 10, minute, 0, 0, time.UTC) }
	none := func(after, upto int) coord.EmailLoss { return coord.EmailLoss{After: at(after), Upto: at(upto)} }
	stop := func(after, upto int) coord.EmailLoss {
		return coord.EmailLoss{After: at(after), Upto: at(upto), Stopped: true}
	}
	const (
		no      = "no"
		nobody  = "none to stop"
		stopped = "stopped"
	)
	for name, tc := range map[string]struct {
		told []coord.EmailLoss
		runs int
		says map[int]string // of the record stored at that minute
	}{
		"nothing": {nil, 0, map[int]string{15: no}},
		"one":     {[]coord.EmailLoss{stop(10, 20)}, 1, map[int]string{10: no, 11: stopped, 20: stopped, 21: no}},
		"a later one that had no email to stop": {[]coord.EmailLoss{stop(10, 20), none(30, 40)}, 2,
			map[int]string{20: stopped, 25: no, 30: no, 31: nobody, 40: nobody, 41: no}},
		"a stop for what had none before": {[]coord.EmailLoss{none(10, 20), stop(10, 20)}, 2, map[int]string{15: stopped}},
		"none for what was stopped":       {[]coord.EmailLoss{stop(10, 20), none(10, 25)}, 2, map[int]string{15: stopped, 25: nobody}},
		"one that goes further":           {[]coord.EmailLoss{stop(10, 20), stop(10, 30)}, 1, map[int]string{10: no, 11: stopped, 30: stopped}},
		"one of what was kept before":     {[]coord.EmailLoss{stop(10, 20), stop(5, 10)}, 1, map[int]string{5: no, 10: stopped, 20: stopped}},
		"one between two, which joins them": {[]coord.EmailLoss{stop(10, 20), stop(30, 40), stop(20, 30)}, 1,
			map[int]string{10: no, 25: stopped, 40: stopped}},
		"one of a log that kept nothing": {[]coord.EmailLoss{{Upto: at(20)}}, 1, map[int]string{0: nobody, 20: nobody, 21: no}},
	} {
		losses := coord.EmailLosses{Version: 7}
		for _, loss := range tc.told {
			losses = losses.With(loss)
		}
		if len(losses.Runs) != tc.runs || losses.Version != 7 {
			t.Errorf("%s: %+v, want %d runs at the version that was read", name, losses, tc.runs)
		}
		for minute, want := range tc.says {
			got := no
			switch answered, stops := losses.Answered(at(minute)); {
			case stops && answered:
				got = stopped
			case answered:
				got = nobody
			}
			if got != want {
				t.Errorf("%s: of the record of 10:%02d is said %q, want %q, in %+v", name, minute, got, want, losses.Runs)
			}
		}
	}

	// PAST THE BOUND none is forgotten: the two oldest are one.
	var losses coord.EmailLosses
	for i := range coord.MaxEmailLosses + 1 {
		if losses = losses.With(coord.EmailLoss{After: at(2 * i), Upto: at(2*i + 1), Stopped: i%2 == 0}); losses.Validate() != nil {
			t.Fatalf("with %d losses it is refused: %v", i+1, losses.Validate())
		}
	}
	for i := range coord.MaxEmailLosses + 1 {
		if answered, _ := losses.Answered(at(2*i + 1)); !answered {
			t.Errorf("of %d losses, number %d is forgotten", coord.MaxEmailLosses+1, i+1)
		}
	}
	if answered, _ := losses.Answered(at(6)); answered {
		t.Error("what the log had kept between two of the newer ones passes for answered")
	}
}

// WHOEVER HAS FOUND THE LOSS THAT A STOP IS FOR says no more than it does, and one that goes further on either side does.
//
// Mutation: leave out either end.
func TestALossThatGoesFurtherIsNotTheSame(t *testing.T) {
	t.Parallel()
	at := func(minute int) time.Time { return time.Date(2026, time.December, 29, 10, minute, 0, 0, time.UTC) }
	loss := coord.EmailLoss{After: at(10), Upto: at(20)}
	for name, tc := range map[string]struct {
		more coord.EmailLoss
		want bool
	}{
		"the same":              {loss, true},
		"of a node behind":      {coord.EmailLoss{After: at(10), Upto: at(15)}, true},
		"further":               {coord.EmailLoss{After: at(10), Upto: at(21)}, false},
		"of what was kept":      {coord.EmailLoss{After: at(9), Upto: at(20)}, false},
		"of a log made anew":    {coord.EmailLoss{Upto: at(20)}, false},
		"with another's answer": {coord.EmailLoss{After: at(10), Upto: at(20), Stopped: true}, true},
	} {
		if got := loss.Holds(tc.more); got != tc.want {
			t.Errorf("%s: %+v holds %+v = %t, want %t", name, loss, tc.more, got, tc.want)
		}
	}
}
