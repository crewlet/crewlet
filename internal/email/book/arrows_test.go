package book_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// The states of the two ways an email can go, each with the verbs that lead into it. This
// is the life of an email as it was designed, and the table of steps is held to it.
var (
	comesIn = map[email.State][]book.Verb{
		email.StateRefused:  {book.VerbTake},                                               // a rule or both models
		email.StateChecked:  {book.VerbTake},                                               // no room, no word, or nobody waits
		email.StateAccepted: {book.VerbTake, book.VerbEnd},                                 // the word "fine", or its wake was let go
		email.StateHeld:     {book.VerbTake, book.VerbEnd},                                 // to postmaster, from a system, or of one no longer listed
		email.StateHanded:   {book.VerbEnd, book.VerbWrite, book.VerbClaim},                // its agent was woken, or answers; or its answer is checked once more
		email.StateAnswered: {book.VerbClaim},                                              // the first try to deliver an answer
		email.StateClosed:   {book.VerbTake, book.VerbEnd, book.VerbClaim, book.VerbClose}, // born so, the sentence, or none needed
	}
	goesOut = map[email.State][]book.Verb{
		email.StateChecking:    {book.VerbWrite, book.VerbClaim, book.VerbEnd},
		email.StateRewrite:     {book.VerbEnd},
		email.StateStopped:     {book.VerbEnd, book.VerbClaim},
		email.StateWaiting:     {book.VerbTake, book.VerbEnd, book.VerbClaim, book.VerbAhead},
		email.StateDelivered:   {book.VerbEnd},
		email.StateUndelivered: {book.VerbEnd, book.VerbClaim, book.VerbTake}, // the last one with a notice that it came back
		email.StateUnsure:      {book.VerbEnd, book.VerbClaim, book.VerbTake}, // the same, while another copy may have arrived
		email.StateDropped:     {book.VerbEnd, book.VerbClaim, book.VerbClose},
	}
)

// EVERY STEP IS IN THE TABLE AND NONE IS IN IT THAT NOBODY MEANT: each state is reached by
// the verbs it is meant to be reached by, and by no other.
func TestTheTableIsTheLifeOfAnEmail(t *testing.T) {
	t.Parallel()
	into := map[email.State]map[book.Verb]bool{}
	twice := map[book.Arrow]bool{}
	for _, a := range book.Arrows() {
		if a.Why == "" {
			t.Errorf("nothing says when %q goes to %q by %q", a.From, a.To, a.By)
		}
		if a.Why = ""; twice[a] {
			t.Errorf("%q to %q by %q is in the table twice", a.From, a.To, a.By)
		}
		twice[a] = true
		if a.By == book.VerbDelete {
			continue // which leads out of every state, below
		}
		if into[a.To] == nil {
			into[a.To] = map[book.Verb]bool{}
		}
		into[a.To][a.By] = true
	}
	for _, way := range []map[email.State][]book.Verb{comesIn, goesOut} {
		for state, verbs := range way {
			got := slices.Sorted(maps.Keys(into[state]))
			if want := slices.Sorted(slices.Values(verbs)); !slices.Equal(got, want) {
				t.Errorf("%q is reached by %q, want %q", state, got, want)
			}
		}
	}
	for _, state := range email.States {
		if _, in := comesIn[state]; !in && goesOut[state] == nil {
			t.Errorf("%q is a state of neither way", state)
		}
		if !twice[book.Arrow{From: state, By: book.VerbDelete}] {
			t.Errorf("an email that is %q can't be erased", state)
		}
	}
}

// AN EMAIL THAT CAME IN NEVER LEAVES AS IT IS: no step leads from one way to the other. The
// only one that goes out without its check is the fixed sentence, which is new then, and
// what the check let through has been checked in the same state it stands in.
func TestNothingChangesSidesOrPassesItsCheck(t *testing.T) {
	t.Parallel()
	for _, a := range book.Arrows() {
		_, from := comesIn[a.From]
		_, to := comesIn[a.To]
		if a.From != "" && a.To != "" && from != to {
			t.Errorf("%q goes to %q", a.From, a.To)
		}
		if a.To == email.StateWaiting && a.From != "" && a.From != email.StateWaiting && (a.From != email.StateChecking || a.By != book.VerbEnd) {
			t.Errorf("an email may leave that was %q, by %q", a.From, a.By)
		}
		if a.To == email.StateDelivered && a.From != email.StateWaiting {
			t.Errorf("an email is delivered that was %q", a.From)
		}
		if a.To == email.StateHanded && a.From != email.StateAccepted && a.From != email.StateHanded {
			t.Errorf("an agent is handed an email that was %q", a.From)
		}
	}
}

// What is at rest stays there until it is deleted. Five exceptions: an agent that changes
// its mind and answers, what comes again and is judged again, a state whose agent is told of
// it, an email that the book hands over once, whose wake was let go, and one that a mail
// server took and sends back.
func TestWhatIsAtRestStaysThere(t *testing.T) {
	t.Parallel()
	for _, a := range book.Arrows() {
		if a.By == book.VerbTake && (a.To == email.StateUndelivered || a.To == email.StateUnsure) {
			if a.From != email.StateDelivered && a.From != email.StateUnsure && a.From != email.StateWaiting {
				t.Errorf("one that is %q comes back, and no copy of it has left", a.From)
			}
			continue
		}
		switch a.From {
		case email.StateRefused, email.StateHeld, email.StateAnswered, email.StateDelivered:
			if a.By != book.VerbDelete {
				t.Errorf("%q goes to %q by %q", a.From, a.To, a.By)
			}
		case email.StateClosed:
			if a.By != book.VerbDelete && a.To != email.StateAnswered && (a.To != email.StateAccepted || a.By != book.VerbEnd) {
				t.Errorf("%q goes to %q by %q", a.From, a.To, a.By)
			}
		case email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped:
			if a.By != book.VerbDelete && a.To != a.From {
				t.Errorf("%q goes to %q by %q", a.From, a.To, a.By)
			}
		}
	}
}
