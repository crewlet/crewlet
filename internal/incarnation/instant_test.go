package incarnation

import (
	"testing"
	"time"
)

// TWO INSTANTS ARE ORDERED ON ONE KNOWN CLOCK ALONE, and of two where one is kept
// the later stands, the next where they are not ordered, never one that is no time.
//
// Mutations: order by the time alone; take two unknown clocks for one; keep the
// first of two clocks'.
func TestInstantsAreOrderedOnOneClockAlone(t *testing.T) {
	t.Parallel()
	at := func(minute int, clock string) Instant {
		return Instant{At: time.Date(2026, 12, 22, 9, minute, 0, 0, time.UTC), Clock: clock}
	}
	for name, tc := range map[string]struct {
		a, b  Instant
		after bool
		kept  Instant
	}{
		"later on one clock":    {at(2, "n:1"), at(1, "n:1"), true, at(2, "n:1")},
		"earlier on one clock":  {at(1, "n:1"), at(2, "n:1"), false, at(2, "n:1")},
		"at one instant":        {at(1, "n:1"), at(1, "n:1"), false, at(1, "n:1")},
		"on two nodes":          {at(2, "n:1"), at(1, "m:1"), false, at(1, "m:1")},
		"across a restart":      {at(2, "n:1"), at(1, "n:2"), false, at(1, "n:2")},
		"on no known clock":     {at(2, ""), at(1, ""), false, at(1, "")},
		"past no time":          {at(2, "n:1"), Instant{Clock: "n:1"}, false, at(2, "n:1")},
		"no time, past another": {Instant{Clock: "n:1"}, at(1, "n:1"), false, at(1, "n:1")},
	} {
		if got := tc.a.After(tc.b); got != tc.after {
			t.Errorf("%s: %v past %v = %v, want %v", name, tc.a, tc.b, got, tc.after)
		}
		if got := tc.a.Latest(tc.b); got != tc.kept {
			t.Errorf("%s: %v and %v keep %v, want %v", name, tc.a, tc.b, got, tc.kept)
		}
	}
}
