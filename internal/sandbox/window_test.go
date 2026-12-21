package sandbox

import (
	"testing"
)

// A WINDOW CARRIES A SESSION WHOSE FIRST REQUEST (its context plus the brief
// continuing it) FITS BENEATH ITS REPLY RESERVE.
//
// Mutation: compare the context alone, or against the whole window, and a row
// goes red.
func TestAWindowCarriesWhatFitsBeneathItsReplyReserve(t *testing.T) {
	t.Parallel()
	w := ExecutorWindow{Tokens: 200_000, Known: true, Reserve: 20_000}
	for name, c := range map[string]struct {
		context int64
		brief   int
		carries bool
	}{
		"well within":            {context: 150_000, brief: 5_000, carries: true},
		"at the reserve":         {context: 175_000, brief: 5_000, carries: true},
		"past it with the brief": {context: 178_000, brief: 5_000},
		"past the whole window":  {context: 210_000, brief: 1_000},
	} {
		if got := w.Carries(c.context, c.brief); got != c.carries {
			t.Errorf("%s: Carries(%d, %d) = %v, want %v", name, c.context, c.brief, got, c.carries)
		}
	}
}

// THE LEAST OF TWO WINDOWS TELLS MORE: the lower window, Known only where both
// are, the larger headroom and the heavier charge, and an unknown window's
// fallback never lowers a known one's.
//
// Mutation: take the larger window, keep Known from either, or take the lighter
// charge, and a case goes red.
func TestTheLeastOfTwoWindowsTellsMore(t *testing.T) {
	t.Parallel()
	wide := ExecutorWindow{Tokens: 1_000_000, Known: true, Reserve: 20_000, Buffer: 13_000, Charge: 4}
	narrow := ExecutorWindow{Tokens: 200_000, Known: true, Reserve: 30_000, Buffer: 10_000, Charge: 2}
	got := wide.Least(narrow)
	want := ExecutorWindow{Tokens: 200_000, Known: true, Reserve: 30_000, Buffer: 13_000, Charge: 2}
	if got != want {
		t.Errorf("the least of %+v and %+v is %+v, want %+v", wide, narrow, got, want)
	}
	unknown := ExecutorWindow{Tokens: 100_000}
	if got := wide.Least(unknown); got.Known || got.Tokens != wide.Tokens {
		t.Errorf("an unknown window lowered the window or kept Known: %+v", got)
	}
}

// A HARNESS HELD TO A WINDOW SENDS WHOLE STRICTLY BELOW ITS POINT: the count's
// bound and the brief's charge below the window less its reserve and buffer.
// The window the run that left the copy reported decides where it is the
// lesser, and never raises it. No bound, and a model this build does not know,
// may compact whatever the figures.
//
// Mutation: compare with <=, drop the reserve, the buffer or the brief's
// charge, take the reported window where it is the larger, or read an unknown
// window's fallback, and a case goes red.
func TestAWindowSendsWholeStrictlyBelowItsPoint(t *testing.T) {
	t.Parallel()
	w := ExecutorWindow{Tokens: 272_000, Known: true, Reserve: 13_600, Buffer: 13_600, Charge: 4}
	unknown := w
	unknown.Known = false
	const brief = 8_001 // 2,001 tokens at four bytes a token
	for name, tc := range map[string]struct {
		window ExecutorWindow
		count  *ResumedCount
		whole  bool
	}{
		"a token under its point":    {window: w, count: &ResumedCount{Tokens: 244_800 - 2_001 - 1}, whole: true},
		"at its point":               {window: w, count: &ResumedCount{Tokens: 244_800 - 2_001}},
		"a lesser window reported":   {window: w, count: &ResumedCount{Tokens: 200_000, Window: 200_000}},
		"a larger window reported":   {window: w, count: &ResumedCount{Tokens: 244_800, Window: 1_000_000}},
		"a count with no bound":      {window: w, count: &ResumedCount{Tokens: 1_000, Mark: CountUnread}},
		"nothing counted":            {window: w},
		"a model nothing here lists": {window: unknown, count: &ResumedCount{Tokens: 1_000}},
	} {
		if got := tc.window.SendsWhole(tc.count, briefOf(brief)); got != tc.whole {
			t.Errorf("%s: SendsWhole = %v, want %v", name, got, tc.whole)
		}
	}
}

// A CHARGE ROUNDS UP and counts nothing of nothing.
//
// Mutation: round down, or charge a negative size, and a case goes red.
func TestAChargeRoundsUp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		charge Charge
		n      int64
		want   int64
	}{{2, 10, 5}, {2, 11, 6}, {4, 1, 1}, {4, 0, 0}, {4, -3, 0}, {0, 10, 0}} {
		if got := c.charge.Tokens(c.n); got != c.want {
			t.Errorf("%d bytes at %d a token is %d, want %d", c.n, c.charge, got, c.want)
		}
	}
}
