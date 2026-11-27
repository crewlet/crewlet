package types

import "testing"

// A WATCH'S ENDS ARE ONE CLOSED SET: each of the eight ways a watch of a seat's
// browser ends is listed once and valid, so the stream's end record and the
// watch's audit read one vocabulary, and a word off the wire that is none of
// them is a value this build does not know rather than one it records.
//
// Mutation: leave superseded off the list, and a person's fifth stream would
// end in a word this build calls unknown.
func TestAWatchsEndsAreOneClosedSet(t *testing.T) {
	t.Parallel()
	listed := map[WatchEnd]int{}
	for _, e := range WatchEnds() {
		listed[e]++
	}
	for _, e := range []WatchEnd{WatchClosed, WatchNotRunning, WatchNoBrowser, WatchRefused, WatchDraining,
		WatchTooSlow, WatchFailed, WatchSuperseded} {
		if listed[e] != 1 || !e.Valid() {
			t.Errorf("end %q is listed %d times and valid %v, want once and valid", e, listed[e], e.Valid())
		}
	}
	if len(listed) != 8 {
		t.Errorf("WatchEnds lists %d ends, want the eight", len(listed))
	}
	for _, unknown := range []WatchEnd{"", "paused", "box_paused", "a_later_end"} {
		if unknown.Valid() {
			t.Errorf("end %q reads as valid", unknown)
		}
	}
}
