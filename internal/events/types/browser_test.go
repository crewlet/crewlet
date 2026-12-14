package types

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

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
// Audit row's line: a take, a release, a revocation and a hand-back each in
// words of its own, naming the seat, the hand-back saying what the person
// said they did and whether they left a note, and a phase or a result this
// build does not know, a later build's, as no more than what it does know.
//
// Mutations, each red: word a release as a take; drop a phase's words; say a
// hand-back's note was left where it was not.
func TestEveryGestureOfAPersonsControlIsSaid(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		record ExecutorBrowserControlled
		want   string
	}{
		{ExecutorBrowserControlled{Phase: ControlPhaseTaken}, "jane took control of swe's browser"},
		{ExecutorBrowserControlled{Phase: ControlPhaseReleased}, "jane let go of swe's browser"},
		{ExecutorBrowserControlled{Phase: ControlPhaseRevoked},
			"jane lost control of swe's browser: they may no longer control it"},
		{ExecutorBrowserControlled{Phase: ControlPhaseHandedBack, Result: browser.HandBackDone, Noted: true},
			"jane handed swe's browser back with a note, saying they did what they took it for"},
		{ExecutorBrowserControlled{Phase: ControlPhaseHandedBack, Result: browser.HandBackCouldnt},
			"jane handed swe's browser back, saying they could not do what they took it for"},
		{ExecutorBrowserControlled{Phase: ControlPhaseHandedBack, Result: "half"},
			"jane handed swe's browser back"},
		{ExecutorBrowserControlled{Phase: "withdrawn"}, "jane controlled swe's browser"},
	} {
		c.record.AgentHandle = "swe"
		if got := c.record.SummaryFor("jane"); got != c.want {
			t.Errorf("a %s record reads %q, want %q", c.record.Phase, got, c.want)
		}
	}
	if len(ControlPhases()) != 4 {
		t.Errorf("this build records %d phases, and the summary words 4", len(ControlPhases()))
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

// EVERY WAY A HOLD OF A SEAT'S BROWSER ENDS IS SAID IN ITS RECORD'S SUMMARY,
// each in words of its own: a lapse as Crewlet no longer hearing from the
// person, whatever they took it through, and an end this build does not know,
// a later build's, as no more than that it ended.
//
// Mutations, each red: drop an end's words; word two ends alike; word a
// lapse as anything but Crewlet no longer hearing from them.
func TestEveryWayAHoldEndsIsSaid(t *testing.T) {
	t.Parallel()
	said := map[string]coord.BrowserControlEnd{}
	for _, e := range coord.BrowserControlEnds {
		words := heldEndWords[e]
		if other, twice := said[words]; words == "" || twice {
			t.Errorf("a hold that ended %s is said %q, as %q is", e, words, other)
		}
		said[words] = e
	}
	if len(heldEndWords) != len(coord.BrowserControlEnds) {
		t.Errorf("the summary words %d ends, and a hold ends %d ways", len(heldEndWords),
			len(coord.BrowserControlEnds))
	}
	held := AgentTurnBrowserHeld{AgentHandle: "swe", Person: "jane", EndedBy: coord.ControlLapsed,
		From: time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC), To: time.Date(2026, 12, 5, 14, 12, 0, 0, time.UTC)}
	for by, want := range map[coord.BrowserControlEnd]string{
		coord.ControlLapsed: "swe had its browser held by jane from 14:05 to 14:12 UTC: Crewlet stopped hearing from them",
		"withdrawn":         "swe had its browser held by jane from 14:05 to 14:12 UTC: it ended",
	} {
		held.EndedBy = by
		if got := held.SummaryFor("swe"); got != want {
			t.Errorf("a hold that ended %s reads %q, want %q", by, got, want)
		}
	}
}

// A HAND-BACK IS SUMMARISED AS THE PERSON SAID IT, NEVER WITH THEIR NOTE: the
// trace's line says what they said they did with the browser, and a result
// this build does not know, a later build's, as no more than that they handed
// it back; the note, their words at length, is in the record's note alone.
//
// Mutations, each red: leave the result out of the summary; put the note in
// it; word a later build's result as one of this build's.
func TestAHandBackIsSummarisedAsThePersonSaidItNeverWithTheirNote(t *testing.T) {
	t.Parallel()
	held := AgentTurnBrowserHeld{AgentHandle: "swe", Person: "jane", EndedBy: coord.ControlHandedBack,
		From: time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC), To: time.Date(2026, 12, 5, 14, 12, 0, 0, time.UTC),
		Note: "signed in to the vendor console"}
	const lead = "swe had its browser held by jane from 14:05 to 14:12 UTC: they handed it back"
	for result, want := range map[browser.HandBackResult]string{
		browser.HandBackDone:    lead + ", saying they did what they took it for",
		browser.HandBackCouldnt: lead + ", saying they could not do what they took it for",
		"":                      lead,
		"half_done":             lead,
	} {
		held.Result = result
		got := held.SummaryFor("swe")
		if got != want || strings.Contains(got, held.Note) {
			t.Errorf("a hand-back saying %q reads %q, want %q", result, got, want)
		}
	}
	held.EndedBy, held.Result = coord.ControlReleased, browser.HandBackDone
	if got, want := held.SummaryFor("swe"), "swe had its browser held by jane from 14:05 to 14:12 UTC: they let "+
		"it go"; got != want {
		t.Errorf("a release carrying a result reads %q, want %q", got, want)
	}
}
