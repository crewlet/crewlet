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

// EVERY GESTURE OF A PERSON'S CONTROL IS SAID IN ITS RECORD'S SUMMARY, the
// Audit row's line: a take, a release and a revocation each in words of its
// own, naming the seat, and a phase this build does not know, a later
// build's, as no more than that they controlled it.
//
// Mutations, each red: word a release as a take; drop a phase's words.
func TestEveryGestureOfAPersonsControlIsSaid(t *testing.T) {
	t.Parallel()
	for phase, want := range map[ControlPhase]string{
		ControlPhaseTaken:    "jane took control of swe's browser",
		ControlPhaseReleased: "jane let go of swe's browser",
		ControlPhaseRevoked:  "jane lost control of swe's browser: they may no longer control it",
		"withdrawn":          "jane controlled swe's browser",
	} {
		if got := (ExecutorBrowserControlled{Phase: phase, AgentHandle: "swe"}).SummaryFor("jane"); got != want {
			t.Errorf("a %s record reads %q, want %q", phase, got, want)
		}
	}
	if len(ControlPhases()) != 3 {
		t.Errorf("this build records %d phases, and the summary words 3", len(ControlPhases()))
	}
}

// EVERY WAY A WATCH ENDS IS SAID IN ITS RECORD'S SUMMARY, and nothing else is:
// the Audit log reads the summary as what became of the watch.
//
// Mutation: drop superseded's words, and its end reads as nothing.
func TestEveryWayAWatchEndsIsSaid(t *testing.T) {
	t.Parallel()
	for _, e := range WatchEnds() {
		if watchEndWords[e] == "" {
			t.Errorf("a watch that ended %s is said in no words", e)
		}
	}
	if len(watchEndWords) != len(WatchEnds()) {
		t.Errorf("the summary words %d ends, and a watch ends %d ways", len(watchEndWords), len(WatchEnds()))
	}
	got := ExecutorBrowserWatched{Phase: WatchEnded, AgentHandle: "eng", EndedBy: WatchClosed,
		DurationMS: 252_400}.SummaryFor("jane-founder")
	if want := "jane-founder stopped watching eng's browser after 4m12s: they closed it"; got != want {
		t.Errorf("the end reads %q, want %q", got, want)
	}
}
