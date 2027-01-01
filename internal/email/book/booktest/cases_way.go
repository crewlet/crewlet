package booktest

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the zone of a case, on a machine that knows none

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
)

// wayCases are about the way of an email: its thread, who answers it, and what is due.
var wayCases = []suiteCase{
	{"AThreadGoesOnWhereItsWriterNamesOneOfItsEmails", aThreadGoesOn},
	{"TwoWritersNeverShareAThread", twoWritersNeverShareAThread},
	{"AFormerColleagueGoesOnInNoOldThread", aFormerColleagueGoesOnInNoOldThread},
	{"AColleaguesEmailIsTheirsBesideACopyOfIt", aColleaguesEmailIsTheirsBesideACopy},
	{"OnlyTheFirstAgentOfAnEmailAnswers", onlyTheFirstAgentAnswers},
	{"WhatAColleagueWroteToTheFirstAgentWakesNoOther", aColleaguesEmailWakesNoOther},
	{"WhoeverGetsAnEmailFirstAnswersIt", whoeverGetsItFirstAnswers},
	{"EveryRowNotAtRestIsDue", everyRowNotAtRestIsDue},
	{"TheSameWakeIsSentAgainUntilTheSentence", theSameWakeIsSentAgain},
	{"AStrayEndsWithoutAWord", aStrayEndsWithoutAWord},
	{"AStrayIsAConversationOfItsOwn", aStrayIsAConversationOfItsOwn},
	{"WhatMustWaitHidesNothingBehindIt", whatMustWaitHidesNothing},
	{"WhatIsBegunHidesNothingBehindIt", whatIsBegunHidesNothing},
	{"AClockThatRanAheadStrandsNoEmail", aClockThatRanAhead},
	{"AClockThatRanAheadClosesNothing", aClockThatRanAheadClosesNothing},
	{"ADayIsUsedUpOnce", aDayIsUsedUpOnce},
	{"AStepBelongsToOneClaim", aStepBelongsToOneClaim},
	{"AClaimIsForTheStepThatItsServerSaw", aClaimIsForTheStepSeen},
	{"AnAnswerThatWaitsIsHeard", anAnswerThatWaitsIsHeard},
	{"ASystemWaitsForNoAnswer", aSystemWaitsForNoAnswer},
	{"ASitesEmailWaitsForWhoSignedUp", aSitesEmailWaitsForWhoSignedUp},
	{"WhatIsUnlistedWakesNobody", whatIsUnlistedWakesNobody},
	{"ASystemsEmailIsTheAgentsThatIsSetNow", aSystemsEmailIsTheAgentsThatIsSetNow},
	{"AWakeThatWasLetGoIsSentOnceMore", aWakeThatWasLetGoIsSentOnceMore},
	{"OneEmailToTwoPrivateAddressesIsTwo", oneEmailToTwoPrivateAddressesIsTwo},
	{"NobodyGoesOnWhereAnEmailIsHeld", nobodyGoesOnWhereAnEmailIsHeld},
	{"NobodyIsToldOfTheSentence", nobodyIsToldOfTheSentence},
	{"OfAStrangersNameAndSubjectALineIsKept", aLineOfTheirsIsKept},
	{"AnAutomaticReplyIsALineAndNothingElse", anAutomaticReplyIsALine},
	{"AnEmailThatComesBackSaysWhy", anEmailThatComesBackSaysWhy},
	{"ANoticeEndsOnlyWhatMayHaveArrived", aNoticeEndsOnlyWhatMayHaveArrived},
	{"ANoticeEndsWhatWaitsToGoOnceMore", aNoticeEndsWhatWaitsToGoOnceMore},
	{"ANoticeTakesBackOneCopy", aNoticeTakesBackOneCopy},
	{"ANoticeCanBeFasterThanTheWordThatItWasTaken", aNoticeCanBeFaster},
	{"WhoeverWroteInItsThreadHasTheEmailThatBeganIt", whoeverWroteInItsThreadHasIt},
	{"AnEmailSaysHowTheTryWentThatDeliveredIt", anEmailSaysHowItWent},
	{"AnEmailIsTriedForFiveDays", anEmailIsTriedForFiveDays},
	{"AnEmailFromAnOldDomainNeverLeaves", anEmailFromAnOldDomainNeverLeaves},
	{"TheDomainHasOneSpelling", theDomainHasOneSpelling},
	{"WhatHasHappenedStandsWhateverTheSettingsAre", whatHasHappenedStands},
	{"OnlyAnEmailOfOursNeedsTheDomain", onlyAnEmailOfOursNeedsTheDomain},
}

var tom, tim, eve = outsider("tom@customer.example"), outsider("tim@customer.example"), outsider("eve@other.example")

// An email of the writer's joins the thread of the one it names, whichever of the two that
// is: his own, or our answer to it.
func aThreadGoesOn(w *world) {
	first := w.taken(tom, "maya")
	ours := w.answered(first)
	if ours.Thread != first.Thread || ours.Party.Address != tom.Address {
		w.Fatalf("the answer is in another thread, or to somebody else")
	}
	if got := ours.Refers; !slices.Equal(got, []string{first.MessageID}) {
		w.Errorf("the answer names %q, want the email it answers", got)
	}
	byOurs := w.accepted(w.take(fine(answers(w.mail(tom, "maya"), ours))))
	own := w.mail(tom, "maya")
	own.Refers = []string{"nobody@knows.example", first.MessageID}
	byOwn := w.accepted(w.take(fine(own)))
	if byOurs.Thread != first.Thread || byOwn.Thread != first.Thread {
		w.Error("an email that names one of the thread's is in another thread")
	}
	if stranger := w.taken(tom, "maya"); stranger.Thread == first.Thread {
		w.Error("an email that names none is in an old thread")
	}
	w.pass(24 * time.Hour)
	// Another agent has a thread of its own, since each works for itself.
	other := answers(w.mail(tom, "ben"), ours)
	if m := w.accepted(w.take(fine(other))); m.Thread == first.Thread {
		w.Error("two agents share a thread")
	}
	// What the answer to a long thread names: the first email and the last ones.
	long := w.mail(tom, "maya")
	for range 100 {
		long.Refers = append(long.Refers, uuid.NewSHA1(uuid.Nil, []byte{byte(w.next())}).String()+"@long.example")
	}
	in := w.accepted(w.take(fine(long)))
	refers := w.answered(in).Refers
	if refers[0] != long.Refers[0] || refers[len(refers)-1] != in.MessageID || refers[len(refers)-2] != long.Refers[99] || len(refers) > 25 {
		w.Errorf("the answer names %d emails: %q", len(refers), refers)
	}
}

// AN ANSWER GOES ONLY TO THE ADDRESS THAT WROTE, and an agent's session goes on by its
// thread. So whoever names an email of somebody else's, as one that was forwarded to him,
// begins a thread of his own.
func twoWritersNeverShareAThread(w *world) {
	first := w.taken(tom, "maya")
	ours := w.answered(first)
	for name, from := range map[string]email.Party{
		"another writer":                            eve,
		"another address of one writer":             outsider("tom+x@customer.example"),
		"a person of the company at the same place": {Who: email.WhoPerson, Address: tom.Address, Seat: "tom"},
	} {
		m := w.accepted(w.take(fine(answers(w.mail(from, "maya"), ours))))
		if m.Thread == first.Thread {
			w.Errorf("%s is in Tom's thread", name)
		}
		if answer := w.message(w.written(w.draft(m))); answer.Party.Address != from.Address || answer.Thread != m.Thread {
			w.Errorf("%s: the answer goes to somebody else, or into another thread", name)
		}
	}
}

// Somebody who left the company writes from the address he had. He is an outsider now, and
// the agent must not go on as it did with a colleague. The same goes for whoever gets his
// address and his seat.
func aFormerColleagueGoesOnInNoOldThread(w *world) {
	ada := person("ada")
	first := w.taken(ada, "maya")
	ours := w.answered(first)
	if m := w.accepted(w.take(fine(answers(w.mail(ada, "maya"), ours)))); m.Thread != first.Thread {
		w.Fatal("a colleague's own answer is in another thread, so this shows nothing")
	}
	left := outsider(ada.Address.String())
	successor := ada
	successor.Seat = "ada-2"
	for name, from := range map[string]email.Party{"a former colleague": left, "his successor": successor} {
		if m := w.accepted(w.take(fine(answers(w.mail(from, "maya"), ours)))); m.Thread == first.Thread {
			w.Errorf("%s goes on in the thread of the colleague", name)
		}
	}
}

// WHICHEVER COMES FIRST DOESN'T SAY WHOSE ORDER IT IS. A colleague writes to an agent and to a list
// that it is on, so their email comes in twice: as they sent it, and as the list sent it on, which
// is an outsider's. Behind the copy theirs is another email, with a thread and an answer of its own.
// Behind theirs the copy is the same one again, and asks for nothing more.
func aColleaguesEmailIsTheirsBesideACopy(w *world) {
	ada := person("ada")
	sentOn := func(a email.Arrival) email.Arrival {
		a = again(a)
		a.Own, a.Writer = false, outsider(ada.Address.String())
		a.Writer.Doubt = email.DoubtReturn
		return a
	}
	for _, to := range [][]string{{"maya"}, {"ben", "maya"}} {
		letter := w.mail(ada, to...)
		copied := w.accepted(w.take(fine(sentOn(letter))))
		if s := w.look(again(letter)); s.State != "" || s.Room.May != email.MayYes {
			w.Fatalf("behind a copy theirs stands %s", words(s))
		}
		theirs := w.accepted(w.take(fine(letter)))
		if theirs.ID == copied.ID || theirs.Thread == copied.Thread || theirs.Party.Who != email.WhoPerson || theirs.AnswerBy.IsZero() {
			w.Errorf("behind a copy theirs is %+v", theirs)
		}
		if m := w.message(copied.ID); m.Party.Who != email.WhoOutsider || m.Party.Doubt != email.DoubtReturn || m.State != email.StateAccepted {
			w.Errorf("since theirs came the copy is %+v", m)
		}
		if one, two := w.take(fine(again(letter))), w.take(fine(sentOn(letter))); one.ID != theirs.ID || two.State != email.StateAccepted {
			w.Errorf("each brought again is %s and %s", words(one), words(two))
		}

		letter = w.mail(ada, to...)
		theirs = w.accepted(w.take(fine(letter)))
		if s := w.take(fine(sentOn(letter))); s.ID != theirs.ID {
			w.Errorf("behind theirs a copy is another email: %s", words(s))
		}
	}
	if n := len(w.list(email.Filter{})); n != 9 { // three rows for the one agent, and six for the two
		w.Errorf("the book has %d rows", n)
	}
}

// ONE EMAIL HAS ONE ANSWER. The first agent it was written to gives it, the others keep a
// copy that wakes nobody. Where a server brings it once for each of them, the first to
// arrive answers.
func onlyTheFirstAgentAnswers(w *world) {
	both := w.taken(tom, "maya", "ben", "maya")
	if both.Agent != "maya" {
		w.Fatalf("%s answers, and maya was named first", both.Agent)
	}
	split := w.mail(tom, "ben")
	first := w.accepted(w.take(fine(split)))
	split.To = []email.Target{{Agent: "carl"}, {Agent: "maya"}}
	if s := w.take(fine(again(split))); s.State != email.StateClosed || s.Reason != book.ReasonCopy {
		w.Errorf("brought to two more agents, it is %s, want a copy", words(s))
	}
	for _, m := range w.list(email.Filter{}) {
		if m.ID == both.ID || m.ID == first.ID {
			continue
		}
		if m.State != email.StateClosed || m.Reason != book.ReasonCopy || !m.Due.IsZero() || !m.AnswerBy.IsZero() {
			w.Errorf("the copy for %s is %q for %q, due %s", m.Agent, m.State, m.Reason, m.Due)
		}
		if b, err := w.book.Body(w.Context(), m.ID); err != nil || b.Text == "" {
			w.Errorf("the copy for %s has no text: %v", m.Agent, err)
		}
		if s := w.write(w.draft(m)); s.State != "" || s.Reason != book.ReasonNotYours {
			w.Errorf("%s answers a copy: %s", m.Agent, words(s))
		}
	}
	if n := len(w.list(email.Filter{})); n != 5 {
		w.Errorf("two emails for five agents are %d rows", n)
	}
	// The others can't answer it as theirs either.
	d := w.draft(both)
	d.Agent = "ben"
	if s := w.write(d); s.State != "" || s.Reason != book.ReasonNotYours {
		w.Errorf("ben answers maya's email: %s", words(s))
	}
}

// A COLLEAGUE'S EMAIL IS THEIRS TO THE FIRST AGENT, since whoever takes it asks for no other one
// whether they wrote to it. So it wakes nobody else, also where the check stopped it for the first
// one and nobody remembers why by now. An outsider's then is the next one's to answer.
func aColleaguesEmailWakesNoOther(w *world) {
	for _, c := range []struct {
		from email.Party
		want email.State
	}{{person("ada"), email.StateClosed}, {tom, email.StateAccepted}} {
		letter := w.mail(c.from, "ben")
		w.take(says(letter, email.WordAttack))
		w.pass(5*24*time.Hour + time.Minute)
		both := again(letter)
		both.To = []email.Target{{Agent: "ben"}, {Agent: "maya"}}
		if s := w.take(fine(both)); s.State != c.want || w.message(s.ID).Agent != "maya" {
			w.Errorf("stopped for ben, what %s wrote to him is %s for maya", c.from.Address, words(s))
		}
	}
}

// An email could not be taken for one agent, and was then taken for another, which their
// server brought it for in a talk of its own. Brought again for the first, it is a copy.
func whoeverGetsItFirstAnswers(w *world) {
	a := w.mail(tom, "maya")
	left := fine(a)
	left.Gone = true
	before := w.take(left)
	bens := again(a)
	bens.To = []email.Target{{Agent: "ben"}}
	w.accepted(w.take(bens))
	if s := w.take(again(a)); s.State != email.StateClosed || s.Reason != book.ReasonCopy || s.ID != before.ID {
		w.Errorf("ben has it to answer, and brought for maya it is %s", words(s))
	}
}

// NOTHING IS STUCK: an email that is not at rest says when somebody has to look at it
// again, and no more than a day from now, wherever it is on its way.
func everyRowNotAtRestIsDue(w *world) {
	atRest := []email.State{email.StateRefused, email.StateChecked, email.StateHeld, email.StateAnswered, email.StateClosed, email.StateDelivered}
	seen := map[email.State]bool{}
	look := func() {
		w.Helper()
		for _, m := range w.list(email.Filter{}) {
			seen[m.State] = true
			left := m.Due.Sub(w.time()) //fixedwait:stated the clock of the book, which the case sets
			switch {
			case slices.Contains(atRest, m.State):
				if !m.Due.IsZero() {
					w.Errorf("an email that is %s is due", m.State)
				}
			case m.Due.IsZero() && !slices.Contains([]email.State{email.StateStopped, email.StateUndelivered, email.StateUnsure, email.StateDropped}, m.State):
				w.Errorf("an email that is %s is never due", m.State)
			case left > 24*time.Hour:
				w.Errorf("an email that is %s is due only in %s", m.State, left)
			}
		}
	}
	in := w.taken(tom, "maya")
	look()
	w.hand(in.ID)
	look()
	id := w.written(w.draft(in))
	look()
	w.check(id, email.WordRewriteSecret)
	look()
	d := w.draft(in)
	w.written(d)
	_, by := w.claim(id)
	look()
	w.end(id, by, email.Outcome{Word: email.WordSend})
	look()
	_, by = w.claim(id)
	look()
	w.end(id, by, email.Outcome{Reason: "busy"})
	look()
	w.pass(time.Hour)
	_, by = w.claim(id)
	w.end(id, by, email.Outcome{State: email.StateUndelivered, Reason: "no"})
	look()
	w.end(id, "", email.Outcome{State: email.StateUndelivered})
	look()
	for _, word := range []email.Word{email.WordSpam, email.WordFine} {
		w.take(says(w.mail(eve, "ben"), word))
	}
	held := w.mail(eve, "ben")
	held.Postmaster = true
	w.take(says(held, email.WordSpam))
	w.take(silent(w.mail(eve, "ben")))
	w.take(fine(w.mail(system("bills"), "ben")))
	look()
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateAccepted}}) {
		w.hand(m.ID)
	}
	w.pass(25 * time.Hour)
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateHanded}}) {
		w.end(m.ID, "", email.Outcome{State: email.StateClosed})
	}
	look()
	for _, s := range []email.State{email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed, email.StateHeld,
		email.StateRefused, email.StateChecked, email.StateChecking, email.StateRewrite, email.StateWaiting, email.StateUndelivered} {
		if !seen[s] {
			w.Errorf("no email was %s, so nothing is shown about it", s)
		}
	}
}

// A wake may be lost, so the same one is sent once more after 1, 4 and 12 hours. After a
// day the fixed sentence is due and no wake any longer.
func theSameWakeIsSentAgain(w *world) {
	in := w.taken(tom, "maya")
	if m := w.due(email.Ripe{}); len(m) != 1 || m[0].ID != in.ID || m[0].Late {
		w.Fatalf("a new email is not due at once: %v", m)
	}
	at := time.Duration(0)
	w.hand(in.ID)
	for _, next := range []time.Duration{time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour} {
		w.pass(next - at - time.Second)
		if w.isDue(in.ID) {
			w.Errorf("it is due before %s", next)
		}
		w.pass(time.Second)
		at = next
		due := w.due(email.Ripe{})
		if len(due) != 1 || due[0].Late != (next == 24*time.Hour) {
			w.Fatalf("after %s: %d are due", next, len(due))
		}
		if next < 24*time.Hour {
			w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateClosed}), "the sentence before a day is over")
			w.hand(in.ID)
		}
	}
	w.end(in.ID, "", email.Outcome{State: email.StateClosed})
	if m := w.message(in.ID); m.State != email.StateClosed || m.Reason != book.ReasonSentence || !m.AnswerBy.IsZero() {
		w.Errorf("after a day it is %q for %q", m.State, m.Reason)
	}
	said := w.sentences(in.ID)
	if len(said) != 1 {
		w.Fatalf("%d fixed sentences were written", len(said))
	}
	if s := said[0]; s.State != email.StateWaiting || s.Party != in.Party || s.Thread != in.Thread || !s.Return.IsZero() ||
		!slices.Equal(s.Refers, []string{in.MessageID}) {
		w.Errorf("the sentence is not one that can be delivered: %+v", s)
	}
	w.deliver(said[0].ID)
	if due := w.due(email.Ripe{}); len(due) != 0 {
		w.Errorf("something is due after the sentence has arrived: %d", len(due))
	}
}

// NOTHING SHOWS THAT THE WRITER OF A STRAY WROTE HERE, so he hears nothing but what an agent answers
// him: no fixed sentence, neither once its day is over nor in place of an answer that is stopped. Its
// place goes back then, and its agent may still answer it.
func aStrayEndsWithoutAWord(w *world) {
	unsaid := func(in email.Message, sent, held int) {
		w.Helper()
		if m := w.message(in.ID); m.State != email.StateClosed || m.Reason != book.ReasonStray || !m.AnswerBy.IsZero() || !m.Due.IsZero() {
			w.Errorf("the stray is %q for %q", m.State, m.Reason)
		}
		if n := len(w.sentences(in.ID)); n != 0 {
			w.Errorf("its writer hears %d fixed sentences", n)
		}
		if u := w.used("", book.CounterSent, "day"); u.Used != sent || u.Held != held {
			w.Errorf("%d emails count as sent and %d places are held, want %d and %d", u.Used, u.Held, sent, held)
		}
	}
	copied := w.stray(tom, "maya")
	in, own := w.accepted(w.take(fine(copied))), w.taken(tom, "ben")
	if !in.Stray || own.Stray || in.AnswerBy.IsZero() {
		w.Fatalf("what the book was told of both is lost: %+v and %+v", in, own)
	}
	begun := w.accepted(w.take(fine(w.stray(eve, "maya"))))
	draft := w.written(w.draft(begun))
	w.pass(book.AnswerWithin)
	for _, m := range []email.Message{in, own, begun} {
		w.end(m.ID, "", email.Outcome{State: email.StateClosed})
	}
	unsaid(in, 1, 0)
	unsaid(begun, 1, 0)
	if len(w.sentences(own.ID)) != 1 {
		w.Error("whoever did write here hears nothing")
	}
	if s := w.take(fine(again(copied))); s.ID != in.ID || s.State != email.StateClosed {
		w.Errorf("brought again it is %s", words(s))
	}
	// What its agent had written by then goes, and so does what it writes later.
	w.check(draft, email.WordSend)
	w.deliver(draft)
	w.is(begun.ID, email.StateAnswered)
	w.answered(in)
	w.is(in.ID, email.StateAnswered)

	// The agent of a stopped answer is told, since nobody hears a word in its place.
	in = w.accepted(w.take(fine(w.stray(eve, "maya"))))
	stopped := w.written(w.draft(in))
	w.check(stopped, email.WordStop)
	unsaid(in, 3, 0)
	if m := w.message(stopped); m.State != email.StateStopped || !w.isDue(stopped) {
		w.Errorf("its agent isn't told of an answer that is %q", m.State)
	}
	w.answered(in)
	w.is(in.ID, email.StateAnswered)

	// But where another one is on its way it waits for that, and keeps its place.
	in = w.accepted(w.take(fine(w.stray(eve, "maya"))))
	stopped, other := w.written(w.draft(in)), w.another(in)
	w.check(stopped, email.WordStop)
	if m, u := w.message(in.ID), w.used("", book.CounterSent, "day"); m.AnswerBy.IsZero() || u.Held != 1 {
		w.Errorf("with an answer on its way the stray is %q for %q, and %d places are held", m.State, m.Reason, u.Held)
	}
	w.check(other.ID, email.WordSend)
	w.deliver(other.ID)
	w.is(in.ID, email.StateAnswered)

	// So does one whose day is over while its answer may leave and can't yet.
	in = w.accepted(w.take(fine(w.stray(eve, "maya"))))
	ready := w.written(w.draft(in))
	w.check(ready, email.WordSend)
	w.pass(book.AnswerWithin)
	w.end(in.ID, "", email.Outcome{State: email.StateClosed})
	if m, u := w.message(in.ID), w.used("", book.CounterSent, "day"); m.AnswerBy.IsZero() || u.Held != 1 {
		w.Errorf("with an answer that may leave the stray is %q for %q, and %d places are held", m.State, m.Reason, u.Held)
	}
}

// NOTHING THAT BECOMES OF A STRAY IS FOR WHAT ITS WRITER SENT HERE, nor for another stray. So it goes on
// in no conversation of his, and only what he answers to ours goes on in its one.
func aStrayIsAConversationOfItsOwn(w *world) {
	own := w.taken(tom, "maya")
	w.hand(own.ID)
	var in []email.Message
	for range 4 { // which makes as many with his own as one conversation gets answers in a day
		m := w.accepted(w.take(fine(named(w.stray(tom, "maya"), own))))
		w.hand(m.ID)
		in = append(in, m)
	}
	for what, a := range map[string]email.Arrival{"a stray that names his": named(w.stray(tom, "maya"), own),
		"his that names a stray": named(w.mail(tom, "maya"), in[1])} {
		if s := w.look(a); len(s.Joins.Emails) != 0 {
			w.Errorf("the check reads %s behind %d emails, and its agent behind none", what, len(s.Joins.Emails))
		}
	}
	next := w.accepted(w.take(fine(named(w.mail(tom, "maya"), own))))
	after := w.accepted(w.take(fine(named(w.mail(tom, "maya"), in[1]))))
	alone := map[uuid.UUID]bool{}
	for _, m := range append(in, own, after) {
		alone[m.Thread] = true
	}
	if len(alone) != 6 || next.Thread != own.Thread {
		w.Errorf("four strays, what he sent here and what names a stray are %d conversations, want 6", len(alone))
	}

	w.must(w.book.Close(w.Context(), in[0].ID, true), "no answer, and no email any more")
	if s := w.write(w.unasked("ben", tom)); s.State == "" {
		w.Errorf("because of a stray no agent writes to its writer first: %s", words(s))
	}
	w.hand(after.ID)
	ours := w.answered(in[1])
	for _, m := range []email.Message{own, next, after, in[2], in[3]} {
		if w.message(m.ID).AnswerBy.IsZero() {
			w.Errorf("with one stray that needs no answer and one that has its own, %q is %s", m.Subject, w.message(m.ID).State)
		}
	}
	w.answered(after)
	if m := w.message(in[1].ID); m.State != email.StateAnswered || w.message(in[0].ID).State != email.StateClosed {
		w.Errorf("a stray that was answered is %s", m.State)
	}
	if m := w.accepted(w.take(fine(answers(w.mail(tom, "maya"), ours)))); m.Thread != in[1].Thread {
		w.Error("his answer to ours goes on in another conversation")
	}

	// While what she sent here waits for a word, a copy brings none for it: the check read that alone.
	before := w.taken(eve, "maya")
	sent := named(w.mail(eve, "maya"), before)
	w.take(silent(sent))
	copied := again(sent)
	copied.SPF, copied.Own, copied.Stray = false, false, true
	if m := w.accepted(w.take(fine(copied))); !m.Stray || m.Thread == before.Thread {
		w.Errorf("a copy of what waits for a word is a stray: %v, and goes on in the conversation of that", m.Stray)
	}
	if s := w.look(again(sent)); s.State != email.StateChecked || s.Word != "" || len(s.Joins.Emails) != 1 {
		w.Errorf("behind a copy of it, what she sent here is %s, read with %d emails", words(s), len(s.Joins.Emails))
	}
	if m := w.accepted(w.take(fine(again(sent)))); m.Stray || m.Thread != before.Thread {
		w.Errorf("behind a copy of it, what she sent here is a stray: %v, and goes on in another conversation", m.Stray)
	}
}

// WHAT CAN'T GO NOW HIDES NOTHING BEHIND IT: the emails of a paused agent, those to a
// domain that rests, and a new writer's fourth. But whoever has waited too long gets the
// sentence also from a paused agent.
func whatMustWaitHidesNothing(w *world) {
	for i := range 150 { // more than are read at once
		w.taken(system(fmt.Sprintf("system%d", i)), "maya")
	}
	late := w.taken(person("ada"), "maya")
	w.pass(time.Second)
	behind := w.taken(person("ada"), "ben")
	paused := email.Ripe{States: []email.State{email.StateAccepted, email.StateHanded}, Agents: []string{"maya"}, Most: 1}
	if due := w.due(paused); len(due) != 1 || due[0].ID != behind.ID {
		w.Fatalf("150 emails of a paused agent hide the one behind them: %v", due)
	}
	w.hand(behind.ID)
	if due := w.due(paused); len(due) != 0 {
		w.Errorf("%d emails of a paused agent can be worked", len(due))
	}
	w.pass(24 * time.Hour)
	paused.Most = 1000
	if due := w.due(paused); len(due) != 2 || !slices.ContainsFunc(due, func(m email.Message) bool { return m.ID == late.ID && m.Late }) {
		w.Errorf("after a day %d writers get their word, want the two that wait, the paused agent's too", len(due))
	}

	w.newDay()
	w.answered(w.taken(tom, "ben"))
	for _, from := range []email.Party{tom, eve} {
		w.pass(time.Second)
		w.check(w.written(w.draft(w.taken(from, "ben"))), email.WordSend)
	}
	out := func(r email.Ripe) (to []string) {
		r.States = []email.State{email.StateWaiting}
		for _, m := range w.due(r) {
			to = append(to, m.Party.Address.String())
		}
		return to
	}
	if to := out(email.Ripe{}); !slices.Equal(to, []string{"tom@customer.example", "eve@other.example"}) {
		w.Fatalf("what waits goes to %q", to)
	}
	if to := out(email.Ripe{Domains: []string{"mail.customer.example"}}); !slices.Equal(to, []string{"eve@other.example"}) {
		w.Errorf("while one domain rests, what can go goes to %q", to)
	}
	if to := out(email.Ripe{Known: true}); !slices.Equal(to, []string{"tom@customer.example"}) {
		w.Errorf("to domains that took an email of ours before, what can go goes to %q", to)
	}
}

// WHAT IS BEGUN HIDES NOTHING BEHIND IT. Whoever asks names the emails that it took a step on,
// and each is left out as long as it stands as it did, also one that has waited a day. Three
// new writers' emails that nobody can read then keep no other new writer from an agent, though
// it is handed three of them at a time. One whose step went well is on its way to its agent and
// takes its place there, since the rows can be a moment behind.
func whatIsBegunHidesNothing(w *world) {
	wakes := []email.State{email.StateAccepted, email.StateHanded}
	due := func(begun ...email.Begun) (ids []uuid.UUID) {
		for _, m := range w.due(email.Ripe{States: wakes, Begun: begun}) {
			ids = append(ids, m.ID)
		}
		return ids
	}
	begun := func(id uuid.UUID) email.Begun {
		m := w.message(id)
		return email.Begun{ID: id, State: m.State, Due: m.Due}
	}
	failed := func(id uuid.UUID) email.Begun {
		b := begun(id)
		b.Failed = true
		return b
	}
	var in []uuid.UUID
	for i := range 4 {
		in = append(in, w.taken(outsider(fmt.Sprintf("s%d@domain%d.example", i, i)), "maya").ID)
		w.pass(time.Second)
	}
	if got := due(); !slices.Equal(got, in[:3]) {
		w.Fatalf("of four new writers' emails %v are due, want the first three", got)
	}
	if got := due(failed(in[0]), failed(in[1]), failed(in[2])); !slices.Equal(got, in[3:]) {
		w.Errorf("behind three that failed %v are due, want the fourth", got)
	}
	if got := due(begun(in[0]), begun(in[1]), failed(in[2])); !slices.Equal(got, in[3:]) {
		w.Errorf("with two on their way and one that failed %v are due, want the fourth in the last place", got)
	}
	if got := due(begun(in[0]), begun(in[1]), begun(in[2])); len(got) > 0 {
		w.Errorf("with three on their way %v are due, want none", got)
	}

	// Once an email stands elsewhere it is one like any other, except while its step goes on.
	before := failed(in[0])
	w.hand(in[0])
	w.pass(time.Hour)
	if got := due(before); !slices.Contains(got, in[0]) {
		w.Errorf("an email that was handed since the step on it is not due an hour later: %v", got)
	}
	if got := due(email.Begun{ID: in[0], UnderWay: true}); slices.Contains(got, in[0]) {
		w.Errorf("an email that a step is under way on is due: %v", got)
	}

	w.pass(24 * time.Hour)
	late := failed(in[0])
	if got := due(late); slices.Contains(got, in[0]) || len(got) != 3 {
		w.Errorf("a day later, where the step on the first one failed, %v are due, want the other three", got)
	}
}

// newDay begins another day with nothing left to do.
func (w *world) newDay() {
	w.Helper()
	_, err := w.book.Delete(w.Context(), email.Filter{Before: w.time().Add(time.Second)})
	w.must(err, "delete everything")
	w.pass(24 * time.Hour)
}

// The clock of a log may run ahead, and what it wrote is then due years from now. NO STEP
// WAITS LONGER THAN IT WAS MEANT TO, so whatever is due later than that is due now.
func aClockThatRanAhead(w *world) {
	const ahead = 40 * 24 * time.Hour
	w.pass(ahead)
	in, handed := w.taken(tom, "maya"), w.taken(tom, "maya")
	w.hand(handed.ID)
	draft := w.written(w.draft(w.taken(eve, "ben")))
	tried := w.written(w.draft(w.taken(eve, "ben")))
	w.check(tried, email.WordSend)
	w.claim(tried)
	paused, removed := w.taken(person("ada"), "carl"), w.taken(person("bob"), "ben")
	w.pass(-ahead)
	for _, id := range []uuid.UUID{in.ID, handed.ID, draft, tried} {
		if !w.isDue(id) {
			w.Errorf("an email that is %s waits for forty days", w.message(id).State)
		}
	}
	// Whoever wrote hears something within a day of now, and not of that clock.
	w.hand(in.ID)
	w.pass(24 * time.Hour)
	if due := w.due(email.Ripe{States: []email.State{email.StateHanded}}); !slices.ContainsFunc(due, func(m email.Message) bool {
		return m.ID == in.ID && m.Late
	}) {
		w.Error("the promise of a clock that ran ahead is not over after a day")
	}
	// The claim of that clock is over, and another server goes on.
	if _, by := w.claim(tried); by == "" {
		w.Error("nobody can claim it")
	}
	w.check(draft, email.WordSend)
	w.deliver(draft)

	// What it dated came before anything that comes now, so an answer to the newest email of
	// a thread is one to that as well.
	next := w.accepted(w.take(fine(named(w.mail(tom, "maya"), handed))))
	w.hand(handed.ID)
	answer := w.written(w.draft(next))
	w.check(answer, email.WordSend)
	w.deliver(answer)
	w.is(handed.ID, email.StateAnswered)

	// Where nobody can be woken there is only the sentence left, and nobody knows when a day
	// is over that such a clock began.
	if _, err := w.book.Delete(w.Context(), email.Filter{Agent: "ben"}); err != nil {
		w.Fatal(err)
	}
	for _, id := range []uuid.UUID{paused.ID, removed.ID} {
		due := w.due(email.Ripe{States: []email.State{email.StateAccepted}, Agents: []string{"carl"}})
		if !slices.ContainsFunc(due, func(m email.Message) bool { return m.ID == id && m.Late }) {
			w.Fatal("whoever wrote to an agent that nobody can wake waits for forty days")
		}
		w.end(id, "", email.Outcome{State: email.StateClosed})
		if n := len(w.sentences(id)); n != 1 {
			w.Errorf("he hears %d sentences", n)
		}
	}

	// It comes first among all that is due, since each step puts it right.
	w.newDay()
	w.pass(ahead)
	wrong := w.taken(eve, "maya")
	w.pass(-ahead)
	w.taken(tom, "maya")
	w.pass(time.Hour)
	if due := w.due(email.Ripe{Most: 1}); len(due) != 1 || due[0].ID != wrong.ID {
		w.Error("what a wrong clock dated waits until nothing else is due")
	}

	// A clock that is wrong by an hour or two, as after a start with another time zone.
	w.pass(3 * time.Hour)
	soon := w.taken(eve, "maya")
	w.pass(-3 * time.Hour)
	if !w.isDue(soon.ID) {
		w.Error("a new email waits for three hours")
	}
}

// What a clock that ran ahead has counted is counted in days that are still to come. It
// must hold back nobody until then: no budget, no writer, and no domain that begins to
// send.
func aClockThatRanAheadClosesNothing(w *world) {
	w.set(func(l *book.Limits) { l.Received, l.Sent = nil, day(60) })
	const ahead = 40 * 24 * time.Hour
	w.pass(ahead)
	for range 5 {
		w.taken(tom, "ben")
	}
	w.answered(w.list(email.Filter{Agent: "ben"})[0])
	shut := outsider("shut@out.example")
	for range 3 {
		w.take(says(w.mail(shut, "ben"), email.WordSpam))
	}
	w.set(func(l *book.Limits) { l.Received = coord.Caps{period.Day: 5, period.Month: 5} })
	for _, from := range []email.Party{tom, eve, shut} {
		if s := w.look(w.mail(from, "ben")); s.Room.May == email.MayYes {
			w.Fatal("nothing is used up, so this shows nothing")
		}
	}
	w.pass(-ahead)
	for _, from := range []email.Party{tom, eve, shut} {
		if s := w.look(w.mail(from, "ben")); s.Room.May != email.MayYes {
			w.Errorf("what was counted forty days from now holds somebody back: %s", words(s))
		}
	}
	for _, p := range []period.Period{period.Day, period.Month} {
		if u := w.used("", book.CounterReceived, p); u.Used != 0 {
			w.Errorf("in this %s %d emails are used up", p, u.Used)
		}
	}
	// One day has been counted by that clock. Two more, and the domain may send more.
	for range 2 {
		w.answered(w.taken(person("ada"), "ben"))
		w.pass(24 * time.Hour)
	}
	if u := w.used("", book.CounterSent, period.Day); u.Ceiling != 60 {
		w.Errorf("after three days on which it sent, the domain may send %d", u.Ceiling)
	}
}

// A DAY'S BUDGET IS THERE ONCE, whatever a clock does around midnight. What one that is some
// seconds ahead has counted in the new day counts in it, and a day of 25 hours that is used up
// is no longer than a day.
func aDayIsUsedUpOnce(w *world) {
	w.set(func(l *book.Limits) { l.Received = day(3) })
	w.pass(15*time.Hour + 10*time.Second) // ten seconds into Tuesday
	for range 3 {
		w.taken(person("ada"), "maya")
	}
	w.pass(-30 * time.Second)
	for _, moment := range []string{"before midnight, by another clock", "after it"} {
		if s := w.look(w.mail(person("ada"), "maya")); s.Room.May != email.MayLater || s.Room.Limit != book.LimitReceived {
			w.Errorf("%s the new day's budget is there again: %s", moment, words(s))
		}
		w.pass(30 * time.Second)
	}

	berlin, err := time.LoadLocation("Europe/Berlin")
	w.must(err, "a zone in which clocks are set back")
	w.at(time.Date(2027, time.October, 31, 0, 10, 0, 0, berlin))
	for range 3 {
		w.taken(person("ada"), "maya")
	}
	if s := w.look(w.mail(person("ada"), "maya")); s.Room.May != email.MayLater || s.Room.Until.IsZero() {
		w.Errorf("at the beginning of a day of 25 hours that is used up: %s", words(s))
	}
}

// Whoever wrote what is held is an attacker or a spammer, and no agent is shown it. So his next
// email, which names that one, goes on nowhere.
func nobodyGoesOnWhereAnEmailIsHeld(w *world) {
	a := w.mail(eve, "maya")
	a.Postmaster = true
	held := w.take(says(a, email.WordSpam))
	next := w.mail(eve, "maya")
	next.Refers = []string{a.MessageID}
	if m := w.accepted(w.take(fine(next))); m.Thread == w.message(held.ID).Thread {
		w.Error("an email goes on in the thread of one that is held")
	}
}

// No agent wrote the fixed sentence, so none is told that it did not arrive.
func nobodyIsToldOfTheSentence(w *world) {
	in := w.taken(tom, "maya")
	w.check(w.written(w.draft(in)), email.WordStop)
	said := w.sentences(in.ID)[0]
	_, by := w.claim(said.ID)
	w.end(said.ID, by, email.Outcome{State: email.StateUndelivered, Reason: "no"})
	if m := w.message(said.ID); m.State != email.StateUndelivered || !m.Due.IsZero() {
		w.Errorf("a sentence that came back is %q, and due %s", m.State, m.Due)
	}
}

// Whoever writes chooses how long his name and his subject are, and his mail server how long
// it says no.
func aLineOfTheirsIsKept(w *world) {
	long := w.mail(eve, "maya")
	long.Subject, long.Writer.Name = strings.Repeat("s", 2000), strings.Repeat("n", 2000)
	if m := w.accepted(w.take(fine(long))); len(m.Subject) != 255 || len(m.Party.Name) != 255 {
		w.Errorf("of a subject and a name of 2,000 bytes %d and %d are kept", len(m.Subject), len(m.Party.Name))
	}
	id := w.written(w.draft(w.taken(eve, "maya")))
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{State: email.StateUndelivered, Reason: strings.Repeat("no ", 1000)})
	if m := w.message(id); !strings.HasPrefix(m.Reason, "no no ") || len(m.Reason) != 512 {
		w.Errorf("of why an email did not arrive %d bytes are kept", len(m.Reason))
	}
}

// TWO SERVERS NEVER WORK AT ONE EMAIL AT A TIME. The claim says when another may try, and
// whoever comes with an old one changes nothing.
func aStepBelongsToOneClaim(w *world) {
	id := w.written(w.draft(w.taken(tom, "maya")))
	ctx := w.Context()
	claim := func(by string) error {
		_, err := w.book.Claim(w.Context(), w.message(id), by)
		return err
	}
	w.must(claim("one"), "the first claim")
	w.lost(claim("two"), "a second claim")
	w.lost(claim("one"), "the same claim again")
	w.lost(w.book.End(ctx, id, "two", email.Outcome{Word: email.WordSend}), "a word of somebody else's")
	w.lost(w.book.End(ctx, id, "", email.Outcome{Word: email.WordSend}), "a word of nobody's")
	w.pass(5 * time.Minute)
	w.must(claim("two"), "a claim after the first is over")
	w.lost(w.book.End(ctx, id, "one", email.Outcome{Word: email.WordStop}), "a word that comes too late")
	w.end(id, "two", email.Outcome{Word: email.WordSend})
	w.lost(w.book.End(ctx, id, "two", email.Outcome{Word: email.WordStop}), "a second word")

	w.must(claim("three"), "the claim of a delivery")
	w.lost(w.book.Ahead(ctx, id, "two"), "the last bytes of somebody else's try")
	w.pass(20 * time.Minute)
	w.lost(w.book.Ahead(ctx, id, "three"), "the last bytes after the claim is over")
	w.must(claim("four"), "a claim of the next try")
	w.must(w.book.Ahead(ctx, id, "four"), "the last bytes")
	w.lost(w.book.Ahead(ctx, id, "four"), "the last bytes a second time")
	w.lost(w.book.End(ctx, id, "three", email.Outcome{State: email.StateUndelivered}), "a no of the try before")
	// What the other mail server took it took, whoever brought it.
	w.end(id, "three", email.Outcome{State: email.StateDelivered})
	w.lost(w.book.End(ctx, id, "four", email.Outcome{State: email.StateUndelivered}), "a no after it was taken")
	w.is(id, email.StateDelivered)
	for name, err := range map[string]error{
		"a claim of what has arrived": claim("five"),
		"a claim of nothing":          errOf(w.book.Claim(ctx, email.Message{ID: uuid.Max, State: email.StateChecking}, "five")),
		"the end of nothing":          w.book.End(ctx, uuid.Max, "five", email.Outcome{Word: email.WordSend}),
		"the last bytes of nothing":   w.book.Ahead(ctx, uuid.Max, "five"),
		"closing nothing":             w.book.Close(ctx, uuid.Max, false),
		"waiting for nothing":         errOf(w.book.Await(ctx, uuid.Max)),
		"the text of nothing":         errOf(w.book.Body(ctx, uuid.Max)),
	} {
		w.lost(err, name)
	}
}

// A CLAIM IS FOR THE STEP THAT ITS SERVER SAW, AND FOR THE WORDS IT READ. A second server may
// have done that step before the first one claims, or the agent may have written other words. The
// first one has asked nobody whether it may take the next step, so its claim changes nothing: no
// answer counts as sent, and whoever waits is still owed one.
func aClaimIsForTheStepSeen(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	seen := []email.Message{w.message(id)}
	late := func(what string) {
		w.Helper()
		now := w.message(id)
		for _, old := range seen {
			w.lost(errOf(w.book.Claim(w.Context(), old, "late")), "a claim of an email as it was before "+what)
		}
		if m := w.message(id); !reflect.DeepEqual(m, now) {
			w.Errorf("%s: a claim that came too late made of it %+v, and it was %+v", what, m, now)
		}
		if w.message(in.ID).AnswerBy.IsZero() {
			w.Errorf("%s: nobody owes its writer an answer any more", what)
		}
	}
	w.check(id, email.WordRewriteSecret)
	late("its check wanted other words")
	w.written(w.draft(in))
	late("its agent wrote them")
	seen = append(seen, w.message(id))
	w.check(id, email.WordSend)
	late("its check let it through")
	tried := w.message(id)
	w.pass(24 * time.Hour)
	w.lost(errOf(w.book.Claim(w.Context(), tried, "a day later")), "a first try with a word of yesterday")
	seen = []email.Message{tried}
	late("its word became too old")
	w.check(id, email.WordSend)
	w.deliver(id)
}

func errOf[T any](_ T, err error) error { return err }

// The tool that saved an email waits until its check has said something, or until it has
// waited long enough.
func anAnswerThatWaitsIsHeard(w *world) {
	id := w.written(w.draft(w.taken(tom, "maya")))
	said := make(chan email.Standing)
	go func() {
		s, err := w.book.Await(w.Context(), id)
		if err != nil {
			w.Errorf("await: %v", err)
		}
		said <- s
	}()
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{}) // no word yet
	w.pass(5 * time.Minute)
	w.check(id, email.WordRewriteSecret)
	if s := <-said; s.State != email.StateRewrite || s.Reason != string(email.WordRewriteSecret) || s.ID != id {
		w.Errorf("it was told %s", words(s))
	}
}

// A system's email is a job, and nobody reads an answer to it. Its agent is woken once, it
// holds no place, and nobody is told anything after a day.
func aSystemWaitsForNoAnswer(w *world) {
	in := w.taken(system("bills"), "maya")
	if u := w.used("", book.CounterSent, "day"); u.Held != 0 {
		w.Errorf("a system holds %d places", u.Held)
	}
	if s := w.write(w.draft(in)); s.State != "" || s.Reason != book.ReasonNotYours {
		w.Errorf("an answer to a system: %s", words(s))
	}
	w.hand(in.ID)
	if m := w.message(in.ID); m.State != email.StateClosed || m.Reason != book.ReasonSystem {
		w.Errorf("once its agent was woken it is %q for %q", m.State, m.Reason)
	}
	w.pass(25 * time.Hour)
	if due := w.due(email.Ripe{}); len(due) != 0 {
		w.Errorf("%d emails are due", len(due))
	}
}

// A SITE'S EMAIL WAITS FOR THE RUN THAT SIGNED UP THERE, and wakes the agent only once nobody has
// taken it within five minutes. Taken it wakes nobody, and nobody takes it twice.
func aSitesEmailWaitsForWhoSignedUp(w *world) {
	taken := w.accepted(w.take(fine(w.private(site("shop.example"), "maya"))))
	if w.isDue(taken.ID) || !taken.AnswerBy.IsZero() {
		w.Errorf("one that just came is due, or owes an answer: %+v", taken)
	}
	w.end(taken.ID, "", email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken})
	if m := w.message(taken.ID); m.State != email.StateClosed || m.Reason != book.ReasonTaken || !m.Due.IsZero() {
		w.Errorf("taken it is %q for %q, due %s", m.State, m.Reason, m.Due)
	}
	w.lost(w.book.End(w.Context(), taken.ID, "", email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken}), "take it again")
	w.lost(w.book.End(w.Context(), taken.ID, "", email.Outcome{State: email.StateHanded}), "wake its agent after that")

	left := w.accepted(w.take(fine(w.private(site("shop.example"), "maya"))))
	w.pass(book.TakenWithin - time.Second)
	if w.isDue(left.ID) {
		w.Error("it wakes its agent before five minutes are over")
	}
	w.pass(time.Second)
	if !w.isDue(left.ID) {
		w.Error("after five minutes it wakes nobody")
	}
	w.hand(left.ID)
	if m := w.message(left.ID); m.State != email.StateClosed || m.Reason != book.ReasonSystem {
		w.Errorf("once its agent was woken it is %q for %q", m.State, m.Reason)
	}
	w.lost(w.book.End(w.Context(), left.ID, "", email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken}), "take it after the wake")
	if s := w.write(w.draft(left)); s.State != "" || s.Reason != book.ReasonNotYours {
		w.Errorf("an answer to a site: %s", words(s))
	}
}

// One whose writer the company took off its list wakes nobody. IT REACHED NO AGENT, so it is held,
// as what a rule stops is. What somebody waits for an answer to ends by nothing of the kind.
func whatIsUnlistedWakesNobody(w *world) {
	unlisted := email.Outcome{State: email.StateHeld, Reason: book.ReasonUnlisted}
	for _, from := range []email.Party{system("bills"), site("shop.example")} {
		a := fine(w.private(from, "maya"))
		in := w.accepted(w.take(a))
		w.end(in.ID, "", unlisted)
		if m := w.message(in.ID); m.State != email.StateHeld || m.Reason != book.ReasonUnlisted || !m.Due.IsZero() {
			w.Errorf("it is %q for %q, due %s", m.State, m.Reason, m.Due)
		}
		w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateHanded}), "wake its agent after that")
		next := w.private(from, "maya")
		next.Refers = []string{a.MessageID}
		if m := w.accepted(w.take(fine(next))); m.Thread != m.ID {
			w.Error("another one goes on where no agent saw the first")
		}
	}
	waits := w.taken(tom, "maya")
	w.wrong(w.book.End(w.Context(), waits.ID, "", unlisted), "hold what somebody waits for")
	for _, reason := range []string{book.ReasonUnlisted, book.ReasonTaken, book.ReasonSystem, ""} {
		w.lost(w.book.End(w.Context(), waits.ID, "", email.Outcome{State: email.StateClosed, Reason: reason}), "close what somebody waits for")
	}
	other := w.accepted(w.take(fine(w.private(system("bills"), "maya"))))
	for _, state := range []email.State{email.StateClosed, email.StateHeld} {
		w.wrong(w.book.End(w.Context(), other.ID, "", email.Outcome{State: state, Reason: "because"}), "end it for a reason nobody knows")
	}
}

// THE COMPANY MAY SET ANOTHER AGENT FOR A SYSTEM while an email of it waits. It is that one's by
// then: due as soon as that one can be woken, however long the first one is away, and in no thread
// of the first one's. Brought once more to the new agent it is the same email, and no second job.
func aSystemsEmailIsTheAgentsThatIsSetNow(w *world) {
	bills := system("bills")
	first := w.accepted(w.take(fine(w.private(bills, "maya"))))
	a := w.private(bills, "maya")
	a.Refers = []string{first.MessageID}
	in := w.accepted(w.take(fine(a)))
	if in.Thread != first.Thread {
		w.Fatal("a system's second email goes on in no thread")
	}
	isDue := func(away string, systems map[string]string) bool {
		return slices.ContainsFunc(w.due(email.Ripe{Agents: []string{away}, Systems: systems}), func(m email.Message) bool { return m.ID == in.ID })
	}
	now := map[string]string{"bills": "ben"}
	for _, c := range []struct {
		away    string
		systems map[string]string
		want    bool
	}{{"maya", nil, false}, {"maya", map[string]string{"orders": "ben"}, false}, {"maya", now, true}, {"ben", now, false}, {"ben", nil, true}} {
		if got := isDue(c.away, c.systems); got != c.want {
			w.Errorf("with %s away and %v set it is due: %t", c.away, c.systems, got)
		}
	}
	w.end(in.ID, "", email.Outcome{State: email.StateAccepted, Agent: "ben"})
	if m := w.message(in.ID); m.State != email.StateAccepted || m.Agent != "ben" || !w.isDue(in.ID) {
		w.Errorf("it is %q of %s, due %s", m.State, m.Agent, m.Due)
	}
	for agent, m := range map[string]email.Message{"maya": first, "ben": in} {
		of := w.list(email.Filter{Agent: agent})
		if len(of) != 1 || of[0].ID != m.ID || len(w.list(email.Filter{Thread: of[0].Thread})) != 1 {
			w.Errorf("%d emails are %s's, or in a thread with the other one's", len(of), agent)
		}
	}
	b := again(a)
	b.To = privately(bills, "ben")
	if s := w.take(b); s.ID != in.ID || len(w.list(email.Filter{})) != 2 {
		w.Errorf("brought again it is %s", words(s))
	}
	w.hand(in.ID)
	w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateAccepted, Agent: "maya"}), "move it after its agent was woken")

	other := w.accepted(w.take(fine(w.private(site("shop.example"), "maya"))))
	w.wrong(w.book.End(w.Context(), other.ID, "", email.Outcome{State: email.StateAccepted, Agent: "ben"}), "move a site's")
	waits := w.taken(tom, "maya")
	w.wrong(w.book.End(w.Context(), waits.ID, "", email.Outcome{State: email.StateAccepted, Agent: "ben"}), "move what somebody waits for")
}

// A WAKE CAN BE LET GO BEFORE ITS TURN BEGINS: email is off, and the agent's inbox keeps no more
// of what waits. The book sends most of them once, so it sends this one once more, five minutes
// later. That holds for a system's and a site's email, and for what became of one of ours.
func aWakeThatWasLetGoIsSentOnceMore(w *world) {
	comesAgain := func(id uuid.UUID, state email.State, what string) {
		w.Helper()
		w.end(id, "", email.Outcome{State: state, Again: true})
		if m := w.message(id); m.State != state || w.isDue(id) || !m.Due.Equal(w.time().Add(book.SentAgainAfter)) {
			w.Errorf("%s: it is %q for %q, due %s", what, m.State, m.Reason, m.Due)
		}
		w.pass(book.SentAgainAfter)
		if !w.isDue(id) {
			w.Errorf("%s: it is never due again", what)
		}
	}
	for _, from := range []email.Party{system("bills"), site("shop.example")} {
		in := w.accepted(w.take(fine(w.private(from, "maya"))))
		w.pass(book.TakenWithin)
		w.hand(in.ID)
		comesAgain(in.ID, email.StateAccepted, string(from.Who))
		// It can be let go before the book has heard that it was sent, and that word is no wake.
		w.end(in.ID, "", email.Outcome{State: email.StateAccepted, Again: true})
		w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateHanded}), "end the step that sent the first one")
		w.pass(book.SentAgainAfter)
		w.hand(in.ID)
		if m := w.message(in.ID); m.State != email.StateClosed || m.Reason != book.ReasonSystem {
			w.Errorf("once its agent was woken it is %q for %q", m.State, m.Reason)
		}
	}
	taken := w.accepted(w.take(fine(w.private(site("shop.example"), "maya"))))
	w.end(taken.ID, "", email.Outcome{State: email.StateClosed, Reason: book.ReasonTaken})
	w.lost(w.book.End(w.Context(), taken.ID, "", email.Outcome{State: email.StateAccepted, Again: true}), "wake with what a run has taken")

	stopped := w.written(w.unasked("maya", person("ada"))) // or its writer gets the sentence, and the agent hears nothing
	w.check(stopped, email.WordStop)
	other := w.written(w.draft(w.taken(tom, "maya")))
	w.check(other, email.WordRewriteSecret)
	w.pass(15 * time.Minute)
	for id, state := range map[uuid.UUID]email.State{stopped: email.StateStopped, other: email.StateRewrite} {
		w.end(id, "", email.Outcome{State: state})
		if w.isDue(id) {
			w.Errorf("its agent is told of one that is %s, and it is still due", state)
		}
		comesAgain(id, state, string(state))
		w.end(id, "", email.Outcome{State: state})
	}
	w.lost(w.book.End(w.Context(), other, "", email.Outcome{State: email.StateStopped, Again: true}), "tell what is not so any more")
	if w.pass(24 * time.Hour); !w.isDue(other) { // for other words that its agent never wrote
		w.Error("behind that the day for other words never ends")
	}

	waits := w.taken(tom, "maya")
	w.hand(waits.ID)
	w.wrong(w.book.End(w.Context(), waits.ID, "", email.Outcome{State: email.StateAccepted, Again: true}), "bring back what is sent again anyway")
}

// EACH PRIVATE ADDRESS HAS A JOB OF ITS OWN, so one email that a program sends to two of them is
// an email at each, and none is the other's copy. The models are asked about it once.
func oneEmailToTwoPrivateAddressesIsTwo(w *world) {
	a := fine(w.private(site("shop.example"), "maya"))
	first := w.accepted(w.take(a))
	b := again(a)
	b.To = privately(a.Writer, "ben")
	if s := w.look(b); s.State != "" || s.Word != email.WordFine {
		w.Errorf("at the second address it is %s", words(s))
	}
	second := w.accepted(w.take(b))
	if first.Agent != "maya" || second.Agent != "ben" || first.ID == second.ID {
		w.Errorf("they are %+v and %+v", first, second)
	}
	c := again(a)
	c.Writer.Who, c.Writer.Seat, c.To = email.WhoSystem, "bills", privately(system("bills"), "maya")
	if s := w.take(fine(c)); s.State != email.StateAccepted || s.ID == first.ID {
		w.Errorf("at the address of a system it is %s", words(s))
	}
	if s := w.take(again(a)); s.ID != first.ID {
		w.Errorf("brought again to the first address it is %s", words(s))
	}
}

// NOBODY ANSWERS A PROGRAM, and no agent is shown its words, since no model has read them:
// an automatic reply and a notice of failure are kept as their kind, their time and their
// thread.
func anAutomaticReplyIsALine(w *world) {
	first := w.taken(tom, "maya")
	ours := w.answered(first)
	id, err := w.book.Returned(w.Context(), ours.Return)
	w.must(err, "find the email that came back")
	if id != ours.ID {
		w.Fatalf("the return address is %s's, want %s's", id, ours.ID)
	}
	if other := w.answered(w.taken(tom, "maya")); other.Return == ours.Return || other.Return.Domain() != domain {
		w.Errorf("two emails have the return address %q", ours.Return)
	}
	if _, err := w.book.Returned(w.Context(), address("engine.aaaaaaaaaaaaaaaaaaaaaaaaaa@"+domain)); !errors.Is(err, email.ErrNobody) {
		w.Errorf("an invented return address: %v, want nobody", err)
	}

	received := w.used("", book.CounterReceived, "day").Used
	notice, away := w.mail(email.Party{Who: email.WhoOutsider}), answers(w.mail(tom, "maya"), ours)
	notice.Kind, notice.To, notice.With = email.KindReturned, []email.Target{{Returned: ours.ID}}, ""
	away.Kind = email.KindAutomatic
	for _, a := range []email.Arrival{away, notice} {
		w.is(ours.ID, email.StateDelivered)
		s := w.take(a)
		m := w.message(s.ID)
		if s.State != email.StateClosed || m.Kind != a.Kind || m.Thread != first.Thread || m.Agent != "maya" {
			w.Errorf("%s: %s, kind %q", a.Kind, words(s), m.Kind)
		}
		if m.Subject != "" || !m.Party.Address.IsZero() || m.Party.Name != "" || m.MessageID != "" || !m.Due.IsZero() {
			w.Errorf("%s: words of it are kept: %+v", a.Kind, m)
		}
		if b, err := w.book.Body(w.Context(), m.ID); err != nil || b.Text != "" {
			w.Errorf("%s: its text is kept: %v", a.Kind, err)
		}
		if answer := w.write(w.draft(m)); answer.State != "" || answer.Reason != book.ReasonNotYours {
			w.Errorf("%s is answered: %s", a.Kind, words(answer))
		}
		if twice := w.take(again(a)); twice.ID != s.ID {
			w.Errorf("%s: brought again it is another row", a.Kind)
		}
	}
	if now := w.used("", book.CounterReceived, "day").Used; now != received {
		w.Errorf("they were counted as received: %d", now-received)
	}

	// A notice about an email that somebody erased meanwhile has nobody left to tell. Its
	// server hears yes, or it would bring it for days.
	if _, err := w.book.Delete(w.Context(), email.Filter{Address: tom.Address}); err != nil {
		w.Fatal(err)
	}
	late := w.mail(email.Party{Who: email.WhoOutsider})
	late.Kind, late.To, late.With = email.KindReturned, []email.Target{{Returned: ours.ID}}, ""
	rows := len(w.list(email.Filter{}))
	if s := w.take(late); s.State != email.StateClosed || len(w.list(email.Filter{})) != rows {
		w.Errorf("a notice about an erased email is %s", words(s))
	}
}

// notice is what a mail server sends to the return address of an email of ours.
func (w *world) notice(ours uuid.UUID, says email.Notice) email.Arrival {
	a := w.mail(email.Party{Who: email.WhoOutsider})
	a.Kind, a.To, a.With, a.Notice = email.KindReturned, []email.Target{{Returned: ours}}, "", says
	return a
}

// ONE THAT A MAIL SERVER TOOK AND SENT BACK DID NOT ARRIVE. Its agent is told so once, with the
// reason where the codes of the notice say one, and may write another answer. Only an address
// that is itself said not to exist is given up.
func anEmailThatComesBackSaysWhy(w *world) {
	for i, c := range []struct {
		why    mailtext.Failure
		to     string // whom the notice is about: %s stands for whoever it went to
		want   string
		blocks bool
	}{
		{mailtext.NoSuchAddress, "%s@far.example", book.ReasonGone, true},
		{mailtext.NoSuchAddress, "%S@Far.example", book.ReasonGone, true},
		{mailtext.InboxFull, "%s@far.example", book.ReasonFull, false},
		{mailtext.RefusedAsSpam, "%s@far.example", book.ReasonSpam, false},
		{mailtext.Unsaid, "%s@far.example", book.ReasonUnsaid, false},
		{mailtext.NoSuchAddress, "elsewhere@far.example", book.ReasonUnsaid, false}, // to which theirs leads
		{mailtext.NoSuchAddress, "", book.ReasonUnsaid, false},
		{"of_a_newer_build", "%s@far.example", book.ReasonUnsaid, false},
	} {
		name, agents := fmt.Sprintf("r%d", i), []string{"maya", "ben", "maya"}[i%2:]
		to := outsider(name + "@far.example")
		in := w.taken(to, agents[0])
		ours := w.answered(in)
		says := email.Notice{Why: c.why}
		if c.to != "" {
			says.To = address(strings.NewReplacer("%s", name, "%S", strings.ToUpper(name)).Replace(c.to))
		}
		notice := w.notice(ours.ID, says)
		s := w.take(notice)
		m := w.message(ours.ID)
		if s.State != email.StateClosed || m.State != email.StateUndelivered || m.Reason != c.want || !w.isDue(ours.ID) {
			w.Fatalf("%s of %q: the notice is %s, and the email %q for %q, due %v", c.why, c.to, words(s), m.State, m.Reason, m.Due)
		}
		w.end(ours.ID, "", email.Outcome{State: email.StateUndelivered}) // its agent was told
		if twice := w.take(again(notice)); twice.ID != s.ID {
			w.Errorf("%s: brought again the notice is another row", c.why)
		}
		if s := w.take(w.notice(ours.ID, email.Notice{Why: mailtext.InboxFull})); s.State != email.StateClosed {
			w.Errorf("%s: a second notice is %s", c.why, words(s))
		}
		if m := w.message(ours.ID); m.Reason != c.want || w.isDue(ours.ID) {
			w.Errorf("%s: its agent is told a second time, for %q", c.why, m.Reason)
		}
		first := w.write(w.unasked(agents[1], to))
		if c.blocks && (first.State != "" || first.Reason != book.ReasonGone) || !c.blocks && first.State != email.StateChecking {
			w.Errorf("%s of %q: somebody writes there again: %s", c.why, c.to, words(first))
		}
		w.written(w.draft(in))
	}
}

// A FORGED NOTICE ENDS NO EMAIL THAT NOBODY OUTSIDE HAD: one that was never tried, or whose only copy their server
// refused, waits for its next try as before.
func aNoticeEndsOnlyWhatMayHaveArrived(w *world) {
	says := email.Notice{Why: mailtext.NoSuchAddress, To: tom.Address}
	stands := func(id uuid.UUID, state email.State) {
		w.Helper()
		before := w.message(id)
		if s := w.take(w.notice(id, says)); s.State != email.StateClosed {
			w.Errorf("a notice about an email that is %s is %s", state, words(s))
		}
		if m := w.message(id); m.State != state || m.Reason != before.Reason || !m.Due.Equal(before.Due) {
			w.Errorf("one that was %s is %s for %q", state, m.State, m.Reason)
		}
	}
	id := w.written(w.draft(w.taken(tom, "maya")))
	stands(id, email.StateChecking)
	w.check(id, email.WordRewriteSecret)
	stands(id, email.StateRewrite)
	stopped := w.written(w.draft(w.taken(eve, "maya")))
	w.check(stopped, email.WordStop)
	stands(stopped, email.StateStopped)

	id = w.written(w.draft(w.taken(tom, "ben")))
	w.check(id, email.WordSend)
	stands(id, email.StateWaiting)
	w.leaves(id, email.Outcome{Reason: "busy"})
	stands(id, email.StateWaiting)
	w.pass(5 * time.Minute)
	w.leaves(id, email.Outcome{Unsure: true})
	w.pass(15 * time.Minute)
	w.leaves(id, email.Outcome{State: email.StateUndelivered, Reason: "550 no"})
	w.is(id, email.StateUnsure)
	w.end(id, "", email.Outcome{State: email.StateUnsure}) // its agent was told that nobody knows
	if s := w.take(w.notice(id, says)); s.State != email.StateClosed || w.message(id).State != email.StateUndelivered || !w.isDue(id) {
		w.Errorf("one of which one copy may have arrived came back, and is %s", w.message(id).State)
	}
}

// A NOTICE ABOUT THE ONLY COPY THAT LEFT IS THEIR SERVER'S NO, also where nobody had answered that copy and the
// email waits to go once more. It has not arrived, so its agent is told why, and no second copy goes: not from a
// server that is at it by then either, and what that one says of its try takes nothing back and tells the agent nothing.
//
// Mutation: leave one alone that waits, or whose agent has gone, or take the end of a try for the word that its
// agent was told.
func aNoticeEndsWhatWaitsToGoOnceMore(w *world) {
	for _, why := range mailtext.Failures {
		for at, atIt := range []bool{false, true} {
			to := outsider(fmt.Sprintf("r%d@%s.example", at, strings.ReplaceAll(string(why), "_", "-")))
			id := w.written(w.draft(w.taken(to, "maya")))
			w.check(id, email.WordSend)
			w.leaves(id, email.Outcome{Unsure: true})
			by := ""
			if w.pass(5 * time.Minute); atIt {
				_, by = w.claim(id)
			}
			notice := w.notice(id, email.Notice{Why: why, To: to.Address})
			for range 2 { // which its server brings again
				if s := w.take(notice); s.State != email.StateClosed {
					w.Errorf("%s: the notice is %s", why, words(s))
				}
				notice = again(notice)
			}
			if atIt {
				w.lost(w.book.Ahead(w.Context(), id, by), "the last bytes of a second copy")
				w.lost(w.book.End(w.Context(), id, by, email.Outcome{State: email.StateUndelivered, Reason: "550 no"}), "the end of its try")
			}
			if m := w.message(id); m.State != email.StateUndelivered || m.Reason != string(why) || !w.isDue(id) {
				w.Fatalf("%s, a server at it: %v: the email is %q for %q, and its agent hears of it: %v", why, atIt, m.State, m.Reason, w.isDue(id))
			}
			w.end(id, "", email.Outcome{State: email.StateUndelivered}) // it was told
			first := w.write(w.unasked("ben", to))
			if blocked := first.Reason == book.ReasonGone; blocked != (why == mailtext.NoSuchAddress) {
				w.Errorf("%s: an email to the same address is %s", why, words(first))
			}
		}
		w.newDayKeeping()
	}

	// The same where its agent has gone since, though nobody is left to be told: neither it nor a line stays.
	to := outsider("r@left.example")
	id := w.written(w.draft(w.taken(to, "ben")))
	w.check(id, email.WordSend)
	w.leaves(id, email.Outcome{Unsure: true})
	w.must(errOf(w.book.Delete(w.Context(), email.Filter{Agent: "ben"})), "remove its agent")
	other := w.mail(system("bills"))
	other.To, other.Rule = []email.Target{{Returned: id}}, "bulk"
	if s := w.take(other); s.State != email.StateClosed {
		w.Errorf("what is no notice, and comes to the return address of one whose agent has gone, is %s", words(s))
	}
	notice := w.notice(id, email.Notice{Why: mailtext.NoSuchAddress, To: to.Address})
	if s := w.look(notice); s.State != "" || s.Room.May != email.MayYes {
		w.Errorf("the notice of one whose agent has gone is %s before it is taken", words(s))
	}
	for range 2 {
		s := w.take(notice)
		kept := slices.ContainsFunc(w.list(email.Filter{}), func(m email.Message) bool { return m.Agent == "" })
		if _, goesOn := w.find(id); s.State != email.StateClosed || goesOn || kept {
			w.Errorf("the notice of one whose agent has gone is %s, that one goes on: %v, and a line is kept: %v", words(s), goesOn, kept)
		}
		notice = again(notice)
	}
	if first := w.write(w.unasked("maya", to)); first.Reason != book.ReasonGone {
		w.Errorf("an email to the address that the notice named is %s", words(first))
	}
}

// leaves has the last bytes of a copy go, and the try end so.
func (w *world) leaves(id uuid.UUID, o email.Outcome) {
	w.Helper()
	_, by := w.claim(id)
	w.must(w.book.Ahead(w.Context(), id, by), "ahead")
	w.end(id, by, o)
}

// A NOTICE TAKES BACK ONE COPY. Nobody answered the first of two here, and one notice leaves one that may have
// arrived, whatever became of the second. So nobody says that the email did not arrive, or its agent would write
// the same again: it hears once that nobody can tell. The next notice takes back the other copy.
//
// Mutation: end the email with the first notice, or tell its agent again what it knows.
func aNoticeTakesBackOneCopy(w *world) {
	for _, why := range mailtext.Failures {
		for second, o := range map[string]email.Outcome{
			"taken": {State: email.StateDelivered}, "not answered": {Unsure: true}, "not answered, which its agent isn't told yet": {Unsure: true},
		} {
			to := outsider(fmt.Sprintf("r@far%d.example", w.next()))
			id := w.written(w.draft(w.taken(to, "maya")))
			w.check(id, email.WordSend)
			w.leaves(id, email.Outcome{Unsure: true})
			w.pass(5 * time.Minute)
			w.leaves(id, o)
			told := func(state email.State) {
				w.Helper()
				if m := w.message(id); m.State != state || !w.isDue(id) {
					w.Fatalf("%s, the second copy %s: the email is %q for %q, and its agent hears of it: %v; want it to hear %q",
						why, second, m.State, m.Reason, w.isDue(id), state)
				}
				w.end(id, "", email.Outcome{State: state})
			}
			if second == "not answered" {
				told(email.StateUnsure)
			}

			notice := w.notice(id, email.Notice{Why: why, To: to.Address})
			for range 2 { // which its server brings again
				if s := w.take(notice); s.State != email.StateClosed {
					w.Errorf("%s, the second copy %s: the notice is %s", why, second, words(s))
				}
				notice = again(notice)
			}
			if m := w.message(id); m.State != email.StateUnsure || m.Reason != string(why) {
				w.Errorf("%s, the second copy %s: behind one notice the email is %q for %q", why, second, m.State, m.Reason)
			}
			if second != "not answered" {
				told(email.StateUnsure)
			}
			if w.isDue(id) {
				w.Errorf("%s, the second copy %s: its agent is told twice that nobody can tell", why, second)
			}
			first := w.write(w.unasked("ben", to))
			if blocked := first.Reason == book.ReasonGone; blocked != (why == mailtext.NoSuchAddress) {
				w.Errorf("%s, the second copy %s: an email to the same address is %s", why, second, words(first))
			}

			w.take(w.notice(id, email.Notice{Why: why, To: to.Address}))
			told(email.StateUndelivered)
			w.take(w.notice(id, email.Notice{Why: why, To: to.Address}))
			if w.is(id, email.StateUndelivered); w.isDue(id) {
				w.Errorf("%s, the second copy %s: a third notice, and its agent is told once more", why, second)
			}
			w.newDayKeeping()
		}
	}
}

// SOME MAIL SERVERS SEND A NOTICE BACK WITHIN THE SECOND, before the book knows that they took
// the email. Whoever brings it then hears "later", or the email would stand as delivered for good.
func aNoticeCanBeFaster(w *world) {
	id := w.written(w.draft(w.taken(tom, "maya")))
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.must(w.book.Ahead(w.Context(), id, by), "ahead")
	notice, rows := w.notice(id, email.Notice{Why: mailtext.InboxFull}), len(w.list(email.Filter{}))
	for what, s := range map[string]email.Standing{"look": w.look(notice), "take": w.take(notice)} {
		if s.State != "" || s.Room.May != email.MayLater || s.Room.Limit != book.LimitLeaving {
			w.Errorf("%s: a notice that is faster than the word is %s", what, words(s))
		}
	}
	if w.is(id, email.StateWaiting); len(w.list(email.Filter{})) != rows {
		w.Error("a notice that is to come again is kept")
	}
	w.end(id, by, email.Outcome{State: email.StateDelivered})
	if s := w.take(again(notice)); s.State != email.StateClosed || w.message(id).Reason != book.ReasonFull {
		w.Errorf("brought again it is %s, and the email %s", words(s), w.message(id).State)
	}
}

// WHOEVER HAS WRITTEN IN THE THREAD THAT AN AGENT BEGAN HAS ITS EMAIL, whatever a mail server says of a
// copy: it didn't come back, its agent is told nothing, and the address stays one to write to. Anybody can
// send a notice, and its news is for whoever asked for the email, in the session where the receiver's words
// stand. An automatic reply is no word of theirs.
func whoeverWroteInItsThreadHasIt(w *world) {
	arrived := func(id uuid.UUID, what string) {
		w.Helper()
		if m := w.message(id); m.State != email.StateDelivered || m.Reason != "" || w.isDue(id) {
			w.Errorf("%s: the email is %q for %q, and its agent hears of it: %v", what, m.State, m.Reason, w.isDue(id))
		}
	}
	for _, to := range []email.Party{tom, person("dana")} {
		id := w.written(w.unasked("maya", to))
		w.check(id, email.WordSend)
		w.deliver(id)
		w.pass(time.Minute)
		first := w.message(id)
		away := answers(w.mail(to, "maya"), first)
		away.Kind = email.KindAutomatic
		w.take(away)
		in := w.accepted(w.take(fine(answers(w.mail(to, "maya"), first))))
		s := w.take(w.notice(id, email.Notice{Why: mailtext.NoSuchAddress, To: to.Address}))
		if line := w.message(s.ID); in.Thread != id || s.State != email.StateClosed || line.Kind != email.KindReturned || line.Thread != id {
			w.Fatalf("theirs is in thread %s, and the notice is %s, a %q in thread %s", in.Thread, words(s), line.Kind, line.Thread)
		}
		arrived(id, "a notice after they had written")
		w.written(w.unasked("ben", to))
	}

	// Their server took the first copy without a word, and says no to the second.
	id := w.written(w.unasked("maya", eve))
	w.check(id, email.WordSend)
	w.leaves(id, email.Outcome{Unsure: true})
	w.pass(5 * time.Minute)
	theirs := w.accepted(w.take(fine(answers(w.mail(eve, "maya"), w.message(id)))))
	w.leaves(id, email.Outcome{State: email.StateUndelivered, Dead: true, Reason: "550 no such user"})
	arrived(id, "a no to the second copy after they had written")
	w.written(w.unasked("ben", eve))

	// Once theirs is erased a notice counts, and it takes back the one copy that may have arrived.
	if _, err := w.book.Delete(w.Context(), email.Filter{ID: theirs.ID}); err != nil {
		w.Fatal(err)
	}
	w.take(w.notice(id, email.Notice{Why: mailtext.InboxFull}))
	w.is(id, email.StateUndelivered)

	id = w.written(w.unasked("maya", outsider("away@far.example")))
	w.check(id, email.WordSend)
	w.deliver(id)
	away := answers(w.mail(outsider("away@far.example"), "maya"), w.message(id))
	away.Kind = email.KindAutomatic
	w.take(away)
	w.take(w.notice(id, email.Notice{Why: mailtext.InboxFull}))
	if w.is(id, email.StateUndelivered); !w.isDue(id) {
		w.Error("nobody has written, and its agent hears nothing of one that came back")
	}
}

// AN EMAIL SAYS HOW THE TRY WENT THAT DELIVERED IT, encrypted or not, and still does once it came back. The
// tries before it may have gone another way. Of a copy that they have although nobody heard their yes, nobody
// can tell how it went.
//
// Mutation: keep it of every try; keep it of a yes only while the claim runs that it belongs to; or take a no's
// for that of the copy which they have already.
func anEmailSaysHowItWent(w *world) {
	says := func(id uuid.UUID, when string, state email.State, want email.Encryption) {
		w.Helper()
		if m := w.message(id); m.State != state || m.Encryption != want {
			w.Errorf("%s the email is %s, and its way says %q; want %s and %q", when, m.State, m.Encryption, state, want)
		}
	}
	for i, before := range email.Encryptions {
		then := email.Encryptions[(i+1)%len(email.Encryptions)]
		id := w.written(w.draft(w.taken(outsider(fmt.Sprintf("e%d@far.example", i)), "maya")))
		w.check(id, email.WordSend)
		w.leaves(id, email.Outcome{Reason: "busy", Encryption: before})
		says(id, "put off", email.StateWaiting, "")
		w.pass(5 * time.Minute)
		w.leaves(id, email.Outcome{Unsure: true, Encryption: before})
		says(id, "without an answer", email.StateWaiting, "")
		w.pass(15 * time.Minute)
		w.leaves(id, email.Outcome{State: email.StateDelivered, Encryption: then})
		says(id, "delivered", email.StateDelivered, then)
		for _, state := range []email.State{email.StateUnsure, email.StateUndelivered} { // two copies left
			w.take(w.notice(id, email.Notice{Why: mailtext.InboxFull}))
			says(id, "sent back", state, then)
		}
	}

	// THE YES IS OF ITS OWN TRY, also where it comes when another server is at the next one.
	id := w.written(w.draft(w.taken(tom, "maya")))
	w.check(id, email.WordSend)
	_, slow := w.claim(id)
	w.must(w.book.Ahead(w.Context(), id, slow), "ahead")
	w.pass(20 * time.Minute)
	_, next := w.claim(id)
	w.end(id, slow, email.Outcome{State: email.StateDelivered, Encryption: email.EncryptionNone})
	w.lost(w.book.End(w.Context(), id, next, email.Outcome{State: email.StateDelivered, Encryption: email.EncryptionToServer}), "a second yes")
	says(id, "delivered by the slower server", email.StateDelivered, email.EncryptionNone)

	// They have the first copy, which nobody answered, and say no to the second.
	id = w.written(w.unasked("maya", eve))
	w.check(id, email.WordSend)
	w.leaves(id, email.Outcome{Unsure: true, Encryption: email.EncryptionToServer})
	w.pass(5 * time.Minute)
	w.accepted(w.take(fine(answers(w.mail(eve, "maya"), w.message(id)))))
	w.leaves(id, email.Outcome{State: email.StateUndelivered, Reason: "550 no", Encryption: email.EncryptionNone})
	says(id, "with one copy there", email.StateDelivered, "")
}

// An email is tried after 5, 15 and 30 minutes, 1 and 2 hours, and then every three, 44
// times in all, which is five days. The claim says when the next try is, and an answer
// brings it forward.
func anEmailIsTriedForFiveDays(w *world) {
	id := w.written(w.draft(w.taken(tom, "maya")))
	w.check(id, email.WordSend)
	begun := w.time()
	waits := []time.Duration{5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}
	for try := 1; ; try++ {
		m, by := w.claim(id)
		if m.Tries != try {
			w.Fatalf("try %d is counted as %d", try, m.Tries)
		}
		wait := 3 * time.Hour
		if try <= len(waits) {
			wait = waits[try-1]
		}
		if claim := max(wait, 20*time.Minute); !m.Due.Equal(w.time().Add(claim)) {
			w.Fatalf("claim %d lasts until %s", try, m.Due)
		}
		w.end(id, by, email.Outcome{Reason: "busy"})
		if m = w.message(id); m.State != email.StateWaiting {
			if m.State != email.StateUndelivered || m.Reason != book.ReasonTries || try != 44 {
				w.Errorf("after %d tries it is %q for %q", try, m.State, m.Reason)
			}
			break
		}
		if !m.Due.Equal(w.time().Add(wait)) {
			w.Fatalf("after try %d the next one is at %s, want in %s", try, m.Due, wait)
		}
		w.pass(wait)
	}
	if tried := w.time().Sub(begun); tried < 4*24*time.Hour+12*time.Hour || tried > 5*24*time.Hour { //fixedwait:stated the clock of the book
		w.Errorf("it was given up after %s", tried)
	}
	if !w.isDue(id) {
		w.Error("its agent is not told")
	}
	w.end(id, "", email.Outcome{State: email.StateUndelivered})
	if w.isDue(id) {
		w.Error("its agent is told twice")
	}

	// A server that dies at each try ends none of them, and whoever comes next finds that
	// there were enough. If a copy may have arrived, nobody says that none did.
	for state, leaves := range map[email.State]bool{email.StateUndelivered: false, email.StateUnsure: true} {
		ends := w.written(w.draft(w.taken(tom, "maya")))
		w.check(ends, email.WordSend)
		for try := range 44 {
			_, by := w.claim(ends)
			if leaves && try == 7 {
				w.must(w.book.Ahead(w.Context(), ends, by), "the last bytes")
			}
			w.pass(3 * time.Hour)
		}
		w.lost(errOf(w.book.Claim(w.Context(), w.message(ends), "one more")), "a 45th try")
		if m := w.message(ends); m.State != state || !w.isDue(ends) {
			w.Errorf("after 44 tries that nobody ended it is %q, want %q, and its agent is told: %v", m.State, state, w.isDue(ends))
		}
	}

	// Email was turned off in the middle: the next try is at once when it is on again.
	id = w.written(w.draft(w.taken(tom, "maya")))
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{Due: w.time().Add(-time.Minute)})
	if !w.isDue(id) {
		w.Error("a delivery that was broken off waits")
	}
	_, by = w.claim(id)
	w.end(id, by, email.Outcome{Due: w.time().Add(24 * time.Hour)})
	if m := w.message(id); !m.Due.Equal(w.time().Add(15 * time.Minute)) {
		w.Errorf("a step put the next one off until %s", m.Due)
	}
}

// The company moves its agents to another mail domain. What waits is signed for the old
// one and says so in its From line, so it goes nowhere, and its agent is told. Whoever
// waits for it still gets a word.
func anEmailFromAnOldDomainNeverLeaves(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	w.check(id, email.WordSend)
	tried := w.written(w.draft(w.taken(tom, "maya")))
	w.check(tried, email.WordSend)
	_, by := w.claim(tried)
	w.end(tried, by, email.Outcome{Reason: "busy"})
	rewrite := w.taken(eve, "maya")
	again := w.written(w.draft(rewrite))
	w.check(again, email.WordRewriteSecret)
	w.set(func(l *book.Limits) { l.Domain = "new.example.com" })
	w.pass(time.Hour)
	for _, id := range []uuid.UUID{id, tried} {
		w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "late")), "a claim of an email from the old domain")
		if m := w.message(id); m.State != email.StateDropped || m.Reason != book.ReasonDomain || !w.isDue(id) {
			w.Errorf("it is %q for %q, and its agent is told: %v", m.State, m.Reason, w.isDue(id))
		}
		if w.end(id, "", email.Outcome{State: email.StateDropped}); w.isDue(id) {
			w.Error("its agent is told twice")
		}
	}
	if m := w.message(in.ID); m.AnswerBy.IsZero() {
		w.Error("nobody owes Tom an answer any more, and none was sent")
	}
	if s := w.write(w.draft(in)); s.State != email.StateChecking {
		w.Errorf("its agent can't write it again: %s", words(s))
	} else if m := w.message(s.ID); m.Return.Domain() != "new.example.com" {
		w.Errorf("the new one is from %q", m.Return)
	}
	// Its agent wrote other words since. Those are of the new domain, and they go.
	if got := w.written(w.draft(rewrite)); got != again {
		w.Fatal("the new words are another draft")
	}
	if m := w.message(again); m.Return.Domain() != "new.example.com" || !strings.HasSuffix(m.MessageID, "@new.example.com") {
		w.Errorf("the new words are from %q, with the id %q", m.Return, m.MessageID)
	}
	w.check(again, email.WordSend)
	w.deliver(again)
}

// THE COMPANY'S DOMAIN HAS ONE SPELLING, the one that every address is read in, since the two are
// compared letter for letter. In another it is refused by its name at the first question, whatever that
// is but the end of a step, and nothing changes.
func theDomainHasOneSpelling(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	w.check(id, email.WordSend)
	ready, ctx := w.message(id), w.Context()
	w.set(func(l *book.Limits) { l.Domain = "Agents.Example.com" })
	for what, err := range map[string]error{
		"the claim of an answer": errOf(w.book.Claim(ctx, ready, "one")), "an answer": errOf(w.book.Write(ctx, w.draft(in))),
		"an email": errOf(w.book.Take(ctx, fine(w.mail(eve, "maya")))), "the end of a promise": w.book.Close(ctx, in.ID, false),
	} {
		if err == nil || !strings.Contains(err.Error(), "Limits.Domain") {
			w.Errorf("%s with the domain in capitals: %v, want that refused by its name", what, err)
		}
	}
	if m := w.message(id); !reflect.DeepEqual(m, ready) || len(w.list(email.Filter{})) != 2 {
		w.Errorf("a domain in capitals changed %+v to %+v", ready, m)
	}
	w.set(func(l *book.Limits) { l.Domain = domain })
	w.deliver(id)
}

// WHAT HAS HAPPENED IS WRITTEN DOWN, WHATEVER THE SETTINGS ARE BY THEN: that an answer arrived, so it
// never leaves again, that the check lets one leave, and that an agent was woken. Email may have been
// taken out of them in the middle of the step, nobody may be able to say how much room there is, and
// a newer server may have let in a domain or a ceiling that is none.
func whatHasHappenedStands(w *world) {
	whole, ctx := w.current(), w.Context()
	for when, set := range map[string]func(l *book.Limits){
		"without a domain and a space": func(l *book.Limits) { l.Domain, l.Space = "", 0 },
		"with a domain that is none":   func(l *book.Limits) { l.Domain = domain + "." },
		"with ceilings that are none":  func(l *book.Limits) { l.Received, l.Sent = day(0), day(0) },
	} {
		arrived, checked := w.written(w.draft(w.taken(tom, "maya"))), w.written(w.draft(w.taken(eve, "maya")))
		in := w.taken(person("ada"), "ben")
		w.check(arrived, email.WordSend)
		_, out := w.claim(arrived)
		w.must(w.book.Ahead(ctx, arrived, out), "the last bytes")
		_, look := w.claim(checked)
		w.set(set)
		for what, err := range map[string]error{
			"that an answer arrived": w.book.End(ctx, arrived, out, email.Outcome{State: email.StateDelivered}),
			"the word of a check":    w.book.End(ctx, checked, look, email.Outcome{Word: email.WordSend}),
			"a wake":                 w.book.End(ctx, in.ID, "", email.Outcome{State: email.StateHanded}),
		} {
			if err != nil {
				w.Errorf("%s %s isn't written down: %v", when, what, err)
			}
		}
		w.set(func(l *book.Limits) { *l = whole })
		w.is(checked, email.StateWaiting)
		w.is(in.ID, email.StateHanded)
		w.lost(errOf(w.book.Claim(ctx, w.message(arrived), "again")), "a second copy of an answer that arrived")
	}
}

// ONLY AN EMAIL OF OURS NEEDS THE DOMAIN, which a company has none of that took email out of its settings.
// Everything else goes on: a claimed answer leaves, an agent ends a promise, what is due is found, and what
// is used up is said. The fixed sentence is an email of ours and counts as sent, so what ends with it waits
// until there are a domain in its one spelling and the windows to count it in.
func onlyAnEmailOfOursNeedsTheDomain(w *world) {
	whole, ctx, leaves := w.current(), w.Context(), w.written(w.draft(w.taken(tom, "maya")))
	w.check(leaves, email.WordSend)
	_, out := w.claim(leaves)
	in, late, quiet := w.taken(eve, "ben"), w.taken(tom, "ben"), w.taken(eve, "carl")
	stopped := w.written(w.draft(in))
	_, no := w.claim(stopped)
	w.set(func(l *book.Limits) { l.Domain = "" })
	w.must(w.book.Ahead(ctx, leaves, out), "the last bytes without a domain")
	w.must(w.book.Close(ctx, quiet.ID, false), "the end of a promise without a domain")
	w.must(errOf(w.book.Used(ctx)), "what is used up without a domain")
	if !w.isDue(late.ID) {
		w.Error("without a domain nobody wakes an agent")
	}

	stops := func() error { return w.book.End(ctx, stopped, no, email.Outcome{Word: email.WordStop}) }
	for without, set := range map[string]func(l *book.Limits){
		"a domain": func(l *book.Limits) { l.Domain = "" }, "a domain that is one": func(l *book.Limits) { l.Domain = domain + "." },
		"windows": func(l *book.Limits) { l.Windows = coord.Windows{} },
	} {
		w.set(set)
		w.wrong(stops(), "the sentence for a stopped answer without "+without)
		w.is(stopped, email.StateChecking)
		w.set(func(l *book.Limits) { *l = whole })
	}
	w.must(stops(), "a stop once there is a domain")

	w.hand(late.ID)
	w.pass(25 * time.Hour)
	closes := func() error { return w.book.End(ctx, late.ID, "", email.Outcome{State: email.StateClosed}) }
	w.set(func(l *book.Limits) { l.Domain = "" })
	w.wrong(closes(), "the sentence after a day without a domain")
	w.is(late.ID, email.StateHanded)
	w.set(func(l *book.Limits) { l.Domain = domain })
	w.must(closes(), "the end of a day once there is a domain")
	for _, m := range []email.Message{in, late} {
		if got := len(w.sentences(m.ID)); got != 1 {
			w.Errorf("whoever wrote %q gets %d sentences, want one", m.Subject, got)
		}
	}
}
