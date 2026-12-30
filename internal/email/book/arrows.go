package book

import (
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/email"
)

// Verb is one of the calls that change the book.
type Verb string

// The verbs.
const (
	VerbTake   Verb = "take"
	VerbWrite  Verb = "write"
	VerbClose  Verb = "close"
	VerbClaim  Verb = "claim"
	VerbAhead  Verb = "ahead"
	VerbEnd    Verb = "end"
	VerbDelete Verb = "delete"
)

// Verbs is every [Verb].
var Verbs = []Verb{VerbTake, VerbWrite, VerbClose, VerbClaim, VerbAhead, VerbEnd, VerbDelete}

// Valid reports one of [Verbs].
func (v Verb) Valid() bool { return slices.Contains(Verbs, v) }

// Arrow is one step a row may take. There is no other one: every verb asks the table
// before it changes a row ([Arrows]).
type Arrow struct {
	// From is empty for a row that is new, and To for one that is deleted.
	From, To email.State
	By       Verb
	// Why is when the verb takes it.
	Why string
}

// Arrows is every step a row may take, with who takes it and when.
func Arrows() []Arrow { return slices.Clone(arrows) }

var arrows = []Arrow{
	// An email that comes in.
	{"", email.StateRefused, VerbTake, "a rule said no, or both models did"},
	{"", email.StateChecked, VerbTake, "it was checked and not taken: no word came, no room was left, or its sender was gone"},
	{"", email.StateAccepted, VerbTake, "the check let it through, and there is room"},
	{"", email.StateHeld, VerbTake, "it was stopped, and it is one that nobody refuses: to postmaster, or from a listed system or site"},
	{"", email.StateClosed, VerbTake, "a copy, an automatic reply or a notice of failure"},
	{email.StateChecked, email.StateChecked, VerbTake, "brought again, and still not taken"},
	{email.StateChecked, email.StateRefused, VerbTake, "brought again, and its word is a no"},
	{email.StateChecked, email.StateAccepted, VerbTake, "brought again, and now there is room"},
	{email.StateChecked, email.StateHeld, VerbTake, "brought again, and it is one that nobody refuses"},
	{email.StateChecked, email.StateClosed, VerbTake, "brought again, and another agent got it first"},

	{email.StateAccepted, email.StateHanded, VerbEnd, "its agent was woken"},
	{email.StateHanded, email.StateHanded, VerbEnd, "its agent was woken once more; or its day is over, and an answer that may leave is still here"},
	{email.StateHanded, email.StateHanded, VerbClaim, "the word about its answer is too old for the first try, and it waits for the next one"},
	{email.StateAccepted, email.StateHanded, VerbWrite, "its agent answers, which is faster than the word that it was woken"},
	{email.StateHanded, email.StateAnswered, VerbClaim, "the first claim of its answer"},
	{email.StateClosed, email.StateAnswered, VerbClaim, "its agent answered after all"},
	{email.StateAccepted, email.StateAccepted, VerbEnd, "a system's, for which the company has set another agent; or its wake was let go"},
	{email.StateAccepted, email.StateHeld, VerbEnd, "a system's or a site's that the company took off its list before its agent was woken"},
	{email.StateAccepted, email.StateClosed, VerbEnd, "a system's or a site's, once its agent was woken or took it; or the fixed sentence went, or a stray's day was over"},
	{email.StateClosed, email.StateAccepted, VerbEnd, "a system's or a site's whose wake was let go before its turn began"},
	{email.StateHanded, email.StateClosed, VerbEnd, "the fixed sentence went: after a day, or in place of a stopped answer; a stray ends without it"},
	{email.StateHanded, email.StateClosed, VerbClaim, "the fixed sentence went in place of an answer that no server lived to check; a stray ends without it"},
	{email.StateAccepted, email.StateClosed, VerbClose, "its agent says that it needs no answer"},
	{email.StateHanded, email.StateClosed, VerbClose, "its agent says that it needs no answer"},

	// An email that goes out.
	{"", email.StateChecking, VerbWrite, "an agent wrote it"},
	{"", email.StateWaiting, VerbTake, "the fixed sentence, for an email to postmaster that is held"},
	{"", email.StateWaiting, VerbEnd, "the fixed sentence"},
	{"", email.StateWaiting, VerbClaim, "the fixed sentence"},
	{email.StateChecking, email.StateChecking, VerbClaim, "a server checks it"},
	{email.StateChecking, email.StateChecking, VerbEnd, "the check gave no word"},
	{email.StateChecking, email.StateWaiting, VerbEnd, "the check says that it may go"},
	{email.StateChecking, email.StateRewrite, VerbEnd, "the check wants other words"},
	{email.StateChecking, email.StateStopped, VerbEnd, "the check stopped it, wanted other words a third time, or gave no word; or nobody can read it, or get it"},
	{email.StateChecking, email.StateStopped, VerbClaim, "it ended the server that checked it, each time"},
	{email.StateChecking, email.StateDropped, VerbEnd, "the fixed sentence was faster"},
	{email.StateRewrite, email.StateChecking, VerbWrite, "its agent wrote other words"},
	{email.StateRewrite, email.StateRewrite, VerbEnd, "its agent was told, or that wake was let go"},
	{email.StateRewrite, email.StateStopped, VerbEnd, "its agent was told, and wrote nothing for a day"},
	{email.StateRewrite, email.StateDropped, VerbEnd, "the fixed sentence was faster"},
	{email.StateRewrite, email.StateDropped, VerbClaim, "the fixed sentence was faster"},
	{email.StateRewrite, email.StateDropped, VerbClose, "its agent says that no answer is needed"},
	{email.StateWaiting, email.StateWaiting, VerbClaim, "a server tries to deliver it, or there is no room for it yet"},
	{email.StateWaiting, email.StateWaiting, VerbAhead, "its last bytes may go"},
	{email.StateWaiting, email.StateWaiting, VerbEnd, "it did not arrive, or nobody knows, and it is tried again"},
	{email.StateWaiting, email.StateChecking, VerbClaim, "its word is too old for the first try"},
	{email.StateWaiting, email.StateStopped, VerbEnd, "nobody can read it, or whoever it is for has left the company"},
	{email.StateWaiting, email.StateDelivered, VerbEnd, "the other mail server took it"},
	{email.StateWaiting, email.StateUndelivered, VerbEnd, "the other mail server said no, or it was tried too often"},
	{email.StateWaiting, email.StateUndelivered, VerbClaim, "it was tried too often"},
	{email.StateWaiting, email.StateUnsure, VerbEnd, "a copy may have arrived, and the next one was refused, or nobody sends another"},
	{email.StateWaiting, email.StateUnsure, VerbClaim, "a copy may have arrived, and nobody sends another"},
	{email.StateWaiting, email.StateUndelivered, VerbTake, "nobody had answered the only copy that left, and it was sent back"},
	{email.StateDelivered, email.StateUndelivered, VerbTake, "a mail server took it, could not deliver it and sent it back"},
	{email.StateDelivered, email.StateUnsure, VerbTake, "the copy that a mail server took was sent back, and an earlier one may have arrived"},
	{email.StateUnsure, email.StateUndelivered, VerbTake, "the only copy that may have arrived was sent back"},
	{email.StateUnsure, email.StateUnsure, VerbTake, "a copy of it was sent back, and another one may have arrived"},
	{email.StateWaiting, email.StateDropped, VerbClaim, "the company's mail domain is another one by now"},
	{email.StateStopped, email.StateStopped, VerbEnd, "its agent was told, or that wake was let go"},
	{email.StateUndelivered, email.StateUndelivered, VerbEnd, "its agent was told, or that wake was let go"},
	{email.StateUnsure, email.StateUnsure, VerbEnd, "its agent was told, or that wake was let go"},
	{email.StateDropped, email.StateDropped, VerbEnd, "its agent was told, or that wake was let go"},

	// An email whose agent has gone.
	{email.StateAccepted, email.StateAccepted, VerbDelete, "its agent has gone, and its writer still waits for a word"},
	{email.StateHanded, email.StateHanded, VerbDelete, "its agent has gone, and its writer still waits for a word"},
	{email.StateChecking, email.StateChecking, VerbDelete, "its agent has gone, and it goes on without it"},
	{email.StateWaiting, email.StateWaiting, VerbDelete, "its agent has gone, and it goes on without it"},
	{email.StateAccepted, "", VerbEnd, "it came to rest, and its agent has gone"},
	{email.StateHanded, "", VerbEnd, "it came to rest, and its agent has gone"},
	{email.StateHanded, "", VerbClaim, "it came to rest, and its agent has gone"},
	{email.StateChecking, "", VerbEnd, "it came to rest, and its agent has gone"},
	{email.StateChecking, "", VerbClaim, "it came to rest, and its agent has gone"},
	{email.StateWaiting, "", VerbEnd, "it came to rest, and its agent has gone"},
	{email.StateWaiting, "", VerbClaim, "it came to rest, and its agent has gone"},
	{email.StateWaiting, "", VerbTake, "the only copy that left was sent back, and its agent has gone"},

	// Whatever is deleted.
	{email.StateRefused, "", VerbDelete, deleted},
	{email.StateChecked, "", VerbDelete, deleted},
	{email.StateAccepted, "", VerbDelete, deleted},
	{email.StateHeld, "", VerbDelete, deleted},
	{email.StateHanded, "", VerbDelete, deleted},
	{email.StateAnswered, "", VerbDelete, deleted},
	{email.StateClosed, "", VerbDelete, deleted},
	{email.StateChecking, "", VerbDelete, deleted},
	{email.StateRewrite, "", VerbDelete, deleted},
	{email.StateStopped, "", VerbDelete, deleted},
	{email.StateWaiting, "", VerbDelete, deleted},
	{email.StateDelivered, "", VerbDelete, deleted},
	{email.StateUndelivered, "", VerbDelete, deleted},
	{email.StateUnsure, "", VerbDelete, deleted},
	{email.StateDropped, "", VerbDelete, deleted},
}

const deleted = "its time was over, or somebody erased it"

// leads refuses a step that is no arrow. No verb takes one unless it is wrong.
func leads(from, to email.State, by Verb) error {
	if slices.ContainsFunc(arrows, func(a Arrow) bool { return a.From == from && a.To == to && a.By == by }) {
		return nil
	}
	return fmt.Errorf("book: no step leads from %q to %q by %s", from, to, by)
}
