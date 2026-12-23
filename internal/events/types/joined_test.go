package types

import "testing"

// A JOINED RECORD SAYS WHAT BECAME OF THE WAKE, AND NO MORE. Each outcome this
// build knows reads as what happened to the message, and an outcome a newer
// peer recorded reads as no more than the message having been handed over:
// claimed as read or as left, it would say what nobody recorded.
//
// Mutation: read an unknown outcome as delivered, and its row says the run read
// a message nobody says it read.
func TestAJoinedRecordSaysWhatBecameOfTheWakeAndNoMore(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[JoinOutcome]string{
		JoinDelivered:   "swe read a message from bob about its work",
		JoinUnconfirmed: "swe was handed a message from bob and never confirmed reading it",
		JoinUnread:      "swe ended its job before reading a message from bob",
		JoinHandedBack:  "swe handed a message from bob back to its own turn",
		JoinStopped:     "swe was stopped by bob before answering their message",
		"parked":        "swe was handed a message from bob",
	} {
		if got := (AgentTurnJoined{Outcome: outcome, WrittenBy: "bob"}).SummaryFor("swe"); got != want {
			t.Errorf("%s: %q, want %q", outcome, got, want)
		}
		if outcome.Valid() != (outcome != "parked") {
			t.Errorf("%s: Valid is %v", outcome, outcome.Valid())
		}
	}
}

// AN EVENT'S RECORD SAYS WHAT HAPPENED, NEVER THAT SOMEBODY WROTE: its sentence,
// and who did it where somebody did; and no record leaves a blank where nobody is
// named, a message's included.
//
// Mutation: read an event as a message, or name whoever did it unasked, and this
// goes red.
func TestAJoinedEventsRecordSaysWhatHappened(t *testing.T) {
	t.Parallel()
	const did = "An alarm cleared."
	for outcome, want := range map[JoinOutcome][3]string{
		JoinDelivered: {"swe read what bob did: " + did, "swe read news of its work: " + did,
			"swe read a message about its work"},
		JoinUnconfirmed: {"swe was handed what bob did and never confirmed reading it: " + did,
			"swe was handed news and never confirmed reading it: " + did,
			"swe was handed a message and never confirmed reading it"},
		JoinUnread: {"swe ended its job before reading what bob did: " + did,
			"swe ended its job before reading news: " + did, "swe ended its job before reading a message"},
		JoinHandedBack: {"swe handed what bob did back to its own turn: " + did,
			"swe handed news back to its own turn: " + did, "swe handed a message back to its own turn"},
		JoinStopped: {"swe was stopped by bob before dealing with what they did: " + did,
			"swe was stopped by somebody before dealing with what they did: " + did,
			"swe was stopped by somebody before answering their message"},
		"parked": {"swe was handed what bob did: " + did, "swe was handed news: " + did, "swe was handed a message"},
	} {
		for i, e := range []AgentTurnJoined{{Happened: did, WrittenBy: "bob"}, {Happened: did}, {}} {
			e.Outcome = outcome
			if got := e.SummaryFor("swe"); got != want[i] {
				t.Errorf("%s: %q, want %q", outcome, got, want[i])
			}
		}
	}
}
