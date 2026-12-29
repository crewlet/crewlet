package booktest

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
)

// answerCases are about the promise of an answer: what ends it, and what an agent may
// still write.
var answerCases = []suiteCase{
	{"AnAnswerOrTheSentenceNeverBoth", anAnswerOrTheSentence},
	{"AnAnswerThatMayLeaveOutlastsTheDay", anAnswerThatMayLeaveOutlastsTheDay},
	{"WhatTwoWaitForGoesToBothOrIsOneSentence", whatTwoWaitFor},
	{"AnAnswerCheckedOnceMoreHasTwelveHours", anAnswerCheckedOnceMore},
	{"WhoHasNoAnswerThatMayLeaveGetsTheSentenceAlone", whoHasNoAnswerThatMayLeave},
	{"TheRealAnswerGoesAfterAnInterimOne", theRealAnswerGoesAfterAnInterimOne},
	{"AnAnswerFromWorkHandedBackEndsThePromise", anAnswerFromWorkHandedBack},
	{"OneAnswerIsForAllThatItsRunHad", oneAnswerForAllThatItsRunHad},
	{"WhatOneAnswerIsForHearsOneWord", whatOneAnswerIsForHearsOneWord},
	{"ClosingLosesNoAnswerUnderWay", closingLosesNoAnswerUnderWay},
	{"ARunStartedAgainAnswersOnce", aRunStartedAgainAnswersOnce},
	{"ARewriteKeepsItsRowAndItsCount", aRewriteKeepsItsRow},
	{"TheSameWordsAreAskedAboutAgainOnlyWhereTheyRestOnMore", theSameWordsAreAskedAboutAgain},
	{"WhatStandsThereSaysHowLongItWaits", whatStandsThereSaysHowLongItWaits},
	{"AnEmailGoesToWhomItWasWritten", anEmailGoesToWhomItWasWritten},
	{"WhoAskedForAnEmailIsKeptWithIt", whoAskedForAnEmailIsKept},
	{"TheThirdRewriteIsAStop", theThirdRewriteIsAStop},
	{"ARewriteNobodyTakesUpEnds", aRewriteNobodyTakesUpEnds},
	{"AStoppedAnswerIsTheSentenceAtOnce", aStoppedAnswerIsTheSentence},
	{"AThirdCopyNeverLeaves", aThirdCopyNeverLeaves},
	{"WhereACopyMayHaveArrivedNobodySaysThatNoneDid", whereACopyMayHaveArrived},
	{"ACheckWithoutAWordIsAskedAgainAndThenStops", aCheckWithoutAWord},
	{"WhatIsCheckedInVainIsAskedLessAndLessAndThenStops", whatIsCheckedInVain},
	{"WhatNobodyCanReadOrGetIsGivenUp", whatNobodyCanReadOrGet},
	{"ADraftThatEndsItsServerIsStopped", aDraftThatEndsItsServer},
	{"AWordOlderThanADayIsAskedAgain", aWordOlderThanADay},
}

// AN ANSWER OR THE SENTENCE, NEVER BOTH: whichever the book has first. The first claim of
// an answer ends the promise, and the sentence ends every draft that no check has let leave.
func anAnswerOrTheSentence(w *world) {
	claimed := w.taken(tom, "maya")
	answer := w.written(w.draft(claimed))
	w.check(answer, email.WordSend)
	var late []uuid.UUID // a draft in each state from which none may leave
	var asked []email.Message
	for _, word := range []email.Word{"", email.WordRewriteSecret} {
		in := w.taken(eve, "ben")
		id := w.written(w.draft(in))
		if word != "" {
			w.check(id, word)
		}
		asked, late = append(asked, in), append(late, id)
	}
	inCheck := w.taken(eve, "ben")
	underCheck := w.written(w.draft(inCheck))
	asked, late = append(asked, inCheck), append(late, underCheck)
	_, by := w.claim(underCheck)

	w.pass(23 * time.Hour)
	w.claim(answer)
	if m := w.message(claimed.ID); m.State != email.StateAnswered || !m.AnswerBy.IsZero() || !m.Due.IsZero() {
		w.Fatalf("with its answer on its way it is %q, and owed %s", m.State, m.AnswerBy)
	}
	w.pass(time.Hour)
	w.lost(w.book.End(w.Context(), claimed.ID, "", email.Outcome{State: email.StateClosed}), "the sentence after an answer")
	for i, in := range asked {
		w.end(in.ID, "", email.Outcome{State: email.StateClosed})
		if m := w.message(late[i]); m.State != email.StateDropped || m.Reason != book.ReasonSentence || !m.Due.IsZero() {
			w.Errorf("draft %d is %q for %q after the sentence", i, m.State, m.Reason)
		}
		if n := len(w.sentences(in.ID)); n != 1 {
			w.Errorf("%d sentences for one email", n)
		}
		w.lost(errOf(w.book.Claim(w.Context(), w.message(late[i]), "late")), "a claim of an answer after the sentence")
		if s := w.write(w.draft(in)); s.State != "" || s.Reason != book.ReasonSentence {
			w.Errorf("an answer can be written after the sentence: %s", words(s))
		}
		w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateClosed}), "a second sentence")
	}
	w.lost(w.book.End(w.Context(), underCheck, by, email.Outcome{Word: email.WordSend}), "a word about an answer that came too late")
	if n := len(w.sentences(claimed.ID)); n != 0 {
		w.Errorf("%d sentences beside an answer", n)
	}
}

// daysEnd does what a server does with every email whose day is over, once each hour for so many
// hours, while nothing that is written may leave.
func (w *world) daysEnd(hours int) {
	w.Helper()
	for range hours {
		w.pass(time.Hour)
		w.dayEnds()
	}
}

// dayEnds does it once, now.
func (w *world) dayEnds() {
	w.Helper()
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateHanded}}) {
		if m.Late && !w.message(m.ID).AnswerBy.IsZero() { // or it ended with the one before
			w.end(m.ID, "", email.Outcome{State: email.StateClosed})
		}
	}
}

// goes has a server deliver an answer that lay there until now. Where its word is too old by
// then, the check says word about it first.
func (w *world) goes(id uuid.UUID, word email.Word) {
	w.Helper()
	if _, err := w.book.Claim(w.Context(), w.message(id), "opened"); err == nil {
		w.must(w.book.Ahead(w.Context(), id, "opened"), "ahead")
		w.end(id, "opened", email.Outcome{State: email.StateDelivered})
		return
	}
	w.check(id, word)
	if word == email.WordSend {
		w.deliver(id)
	}
}

// AN ANSWER THAT MAY LEAVE OUTLASTS THE DAY. Here nothing can leave for 62 hours, and the fixed
// sentence could go no sooner. Three strangers write at hour 0, 18 and 50 and are answered at once.
// Each of them gets that answer, and nobody the sentence. Until then their emails keep their
// places, and are looked at no more than once an hour.
func anAnswerThatMayLeaveOutlastsTheDay(w *world) {
	var asked []email.Message
	var ready []uuid.UUID
	at := 0
	for _, hour := range []int{0, 18, 50, 62} {
		w.daysEnd(hour - at)
		if at = hour; hour == 62 {
			break
		}
		in := w.taken(outsider(fmt.Sprintf("s@domain%d.example", hour)), "maya")
		id := w.written(w.draft(in))
		w.check(id, email.WordSend)
		asked, ready = append(asked, in), append(ready, id)
	}
	if u := w.used("", book.CounterSent, "day"); u.Held != 3 || u.Used != 0 {
		w.Errorf("before anything can leave %d places are held and %d used up, want 3 and none", u.Held, u.Used)
	}
	for i, in := range asked {
		m := w.message(in.ID)
		rest := m.Due.Sub(w.time()) //fixedwait:stated the clock of the book, which the case sets
		if m.State != email.StateHanded || m.AnswerBy.IsZero() || m.Late && (rest <= 0 || rest > time.Hour) {
			w.Errorf("after 62 hours email %d is %q and looked at again in %s", i, m.State, rest)
		}
		w.goes(ready[i], email.WordSend)
		w.is(ready[i], email.StateDelivered)
		if m = w.message(in.ID); m.State != email.StateAnswered || !m.AnswerBy.IsZero() || len(w.sentences(in.ID)) != 0 {
			w.Errorf("once its answer has gone email %d is %q, with %d sentences", i, m.State, len(w.sentences(in.ID)))
		}
	}
	if u := w.used("", book.CounterSent, "day"); u.Held != 0 || u.Used != 3 {
		w.Errorf("after three answers %d places are held and %d used up", u.Held, u.Used)
	}
}

// Somebody writes twice, and the one answer is for both emails. They stay open together while it
// can't leave, and while its word, which grew old meanwhile, is asked for once more. They end together
// too: with that answer, or with one sentence for both where the check says no to it, or wants other
// words that its agent doesn't write.
func whatTwoWaitFor(w *world) {
	for word, state := range map[email.Word]email.State{email.WordSend: email.StateAnswered, email.WordStop: email.StateClosed,
		email.WordRewriteSecret: email.StateClosed} {
		from := outsider(string(word) + "@twice.example")
		first := w.taken(from, "maya")
		w.hand(first.ID)
		w.pass(2 * time.Hour)
		second := w.accepted(w.take(fine(named(w.mail(from, "maya"), first))))
		w.hand(second.ID)
		both := w.written(w.draft(second))
		w.check(both, email.WordSend)
		areOpen := func(while string) {
			w.Helper()
			for _, in := range []email.Message{first, second} {
				if m := w.message(in.ID); m.State != email.StateHanded || m.AnswerBy.IsZero() {
					w.Errorf("while the answer for it %s an email is %q for %q", while, m.State, m.Reason)
				}
			}
		}
		w.daysEnd(30)
		areOpen("can't leave")
		w.lost(errOf(w.book.Claim(w.Context(), w.message(both), "late")), "the first try with a word of yesterday")
		w.daysEnd(5)
		w.is(both, email.StateChecking)
		areOpen("is checked once more")
		w.check(both, word)
		sentences := 1
		if word == email.WordSend {
			w.deliver(both)
			sentences = 0
		}
		w.daysEnd(8) // with which its twelve hours are over
		for _, in := range []email.Message{first, second} {
			if m := w.message(in.ID); m.State != state || !m.AnswerBy.IsZero() || !m.Due.IsZero() {
				w.Errorf("after %q one of two emails is %q for %q, want %q", word, m.State, m.Reason, state)
			}
		}
		if n := len(w.sentences(first.ID)) + len(w.sentences(second.ID)); n != sentences {
			w.Errorf("after %q whoever wrote twice hears %d sentences, want %d", word, n, sentences)
		}
	}
}

// AN ANSWER WHOSE WORD GREW OLD HAS TWELVE HOURS TO BE LET LEAVE AGAIN. In the minutes that its
// check takes nobody ends it for the sentence, not even a server that found the day over a moment
// before. Where no model can be asked the sentence goes after those hours. An agent whose words are
// wanted otherwise by now has the rest of them. Neither a wake that is noted late nor the removal of
// its agent makes them fewer.
func anAnswerCheckedOnceMore(w *world) {
	old := func() (in email.Message, id uuid.UUID) {
		in = w.taken(tom, "maya")
		id = w.written(w.draft(in))
		w.check(id, email.WordSend)
		w.daysEnd(30)
		w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "late")), "the first try with a word of yesterday")
		w.is(id, email.StateChecking)
		return in, id
	}
	sentenceAfter := func(what string, in email.Message, id uuid.UUID) {
		w.Helper()
		w.pass(12*time.Hour - time.Minute)
		w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateClosed}), "the sentence before twelve hours are over")
		if w.isDue(in.ID) || len(w.sentences(in.ID)) != 0 {
			w.Errorf("%s: before twelve hours are over the email is due: %v", what, w.isDue(in.ID))
		}
		w.pass(time.Minute)
		if !w.isDue(in.ID) {
			w.Fatalf("%s: whoever wrote waits without an end", what)
		}
		w.end(in.ID, "", email.Outcome{State: email.StateClosed})
		if m := w.message(id); m.State != email.StateDropped || m.Reason != book.ReasonSentence || len(w.sentences(in.ID)) != 1 {
			w.Errorf("%s: after twelve hours the answer is %q for %q, with %d sentences", what, m.State, m.Reason, len(w.sentences(in.ID)))
		}
	}

	in, id := old()
	w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateClosed}), "the sentence for one whose answer is checked once more")
	w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateHanded}), "a wake of the day before, noted only now")
	if w.isDue(in.ID) {
		w.Error("a wake that was noted late has the email looked at again at once")
	}
	w.check(id, email.WordSend)
	w.daysEnd(13) // Now no way out is open again, for longer than those hours.
	w.is(in.ID, email.StateHanded)
	w.goes(id, email.WordSend)
	w.is(in.ID, email.StateAnswered)

	in, id = old()
	sentenceAfter("nobody can ask the model", in, id)

	in, id = old()
	w.check(id, email.WordRewriteSecret)
	sentenceAfter("its agent writes no other words", in, id)

	in, id = old()
	w.check(id, email.WordRewriteSecret)
	w.pass(time.Hour)
	if got := w.written(w.draft(in)); got != id {
		w.Error("its other words are another draft")
	}
	w.check(id, email.WordSend)
	w.deliver(id)
	w.is(in.ID, email.StateAnswered)

	in, id = old()
	w.must(errOf(w.book.Delete(w.Context(), email.Filter{Agent: "maya"})), "remove its agent")
	w.daysEnd(5)
	if n := len(w.sentences(in.ID)); n != 0 {
		w.Fatalf("its agent was removed while its answer is checked once more, and whoever waits hears %d sentences", n)
	}
	w.check(id, email.WordSend)
	w.deliver(id)
}

// WHO HAS NO ANSWER THAT MAY LEAVE GETS THE SENTENCE, ALONE. Somebody's first email has such an
// answer. He writes once more, and what the agent then writes to both is never let leave. The
// sentence is for the second email, and the first one still waits for its answer.
func whoHasNoAnswerThatMayLeave(w *world) {
	for _, checkedOnceMore := range []bool{false, true} {
		first := w.taken(tom, "maya")
		own := w.written(w.draft(first))
		w.check(own, email.WordSend)
		w.pass(8 * time.Hour)
		second := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
		w.hand(second.ID)
		d := w.draft(second)
		both := w.written(d)
		w.daysEnd(17)
		if checkedOnceMore {
			w.lost(errOf(w.book.Claim(w.Context(), w.message(own), "late")), "the first try with a word of yesterday")
		}
		w.daysEnd(7)
		if m := w.message(second.ID); m.State != email.StateClosed || m.Reason != book.ReasonSentence || len(w.sentences(second.ID)) != 1 {
			w.Errorf("after a day without an answer that may leave the second email is %q for %q", m.State, m.Reason)
		}
		w.is(both, email.StateDropped)
		if m := w.message(first.ID); m.State != email.StateHanded || m.AnswerBy.IsZero() || len(w.sentences(first.ID)) != 0 {
			w.Errorf("the first email, whose answer may leave, is %q for %q", m.State, m.Reason)
		}
		if checkedOnceMore {
			w.check(own, email.WordSend)
			w.deliver(own)
		} else {
			w.goes(own, email.WordSend)
		}
		w.is(first.ID, email.StateAnswered)
	}
}

// An agent that hands work on writes first "I have asked Ben", and the answer later. The
// second one has to be asked for, and has no place any more, so it needs room.
func theRealAnswerGoesAfterAnInterimOne(w *world) {
	in := w.taken(tom, "maya")
	interim := w.answered(in)
	w.pass(30 * time.Hour)
	d := w.draft(in)
	if s := w.write(d); s.ID != interim.ID || s.State != email.StateDelivered || s.Reason != book.ReasonStands {
		w.Fatalf("a second answer that nobody asked for: %s", words(s))
	}
	d.Another = true
	id := w.written(d)
	w.check(id, email.WordSend)
	w.deliver(id)
	if n := len(w.sentences(in.ID)); n != 0 {
		w.Errorf("%d sentences beside two answers", n)
	}
	// One that came back is none, so the next needs no asking for.
	third := w.draft(in)
	third.Another = true
	id = w.written(third)
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{State: email.StateUndelivered, Reason: "full"})
	last := w.taken(tom, "maya")
	came := w.written(w.draft(last))
	w.check(came, email.WordSend)
	_, by = w.claim(came)
	w.end(came, by, email.Outcome{State: email.StateUndelivered, Reason: "full"})
	if s := w.write(w.draft(last)); s.State != email.StateChecking || s.ID == came {
		w.Errorf("after an answer that came back: %s", words(s))
	}
}

// Work comes back to the agent hours later, or it goes on by itself: no email woke that
// run. Its answer ends the promise of the newest email it was given and of the earlier ones
// of the thread. One that came while it ran was not read in it, and keeps its own.
func anAnswerFromWorkHandedBack(w *world) {
	first := w.taken(tom, "maya")
	w.hand(first.ID)
	next := func() email.Message {
		w.pass(time.Minute)
		return w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	}
	unread := next() // its wake was lost
	second := next()
	w.hand(second.ID)
	w.pass(3 * time.Hour)
	d := w.draft(second) // of a run that began now
	third := next()
	w.hand(third.ID)
	fourth := next()
	if fourth.Thread != first.Thread {
		w.Fatal("they are not in one thread, so this shows nothing")
	}
	id := w.written(d)
	w.check(id, email.WordSend)
	w.pass(time.Second)
	w.hand(unread.ID) // sent once more, and too late to be read in that run
	w.claim(id)
	for _, in := range []email.Message{first, second} {
		if m := w.message(in.ID); m.State != email.StateAnswered {
			w.Errorf("an email that the run had is %q", m.State)
		}
	}
	for _, in := range []email.Message{unread, third, fourth} {
		if m := w.message(in.ID); m.State == email.StateAnswered || m.AnswerBy.IsZero() {
			w.Errorf("an email that the run never had is %q", m.State)
		}
	}
	// An answer that is faster than the word that its agent was woken ends the promise all
	// the same: the email is the one it answers.
	id = w.written(w.draft(fourth))
	w.check(id, email.WordSend)
	w.claim(id)
	w.is(fourth.ID, email.StateAnswered)
	w.lost(w.book.End(w.Context(), fourth.ID, "", email.Outcome{State: email.StateHanded}), "a wake after the answer")
}

// A writer remembers something and writes once more, and both emails are given to one run.
// Its one answer is for both, however fast the agent is: the word that it was woken may
// come after the answer, or be lost with the server that woke it. Nobody who has his answer
// hears a day later that there is none.
func oneAnswerForAllThatItsRunHad(w *world) {
	first := w.taken(tom, "maya")
	w.pass(time.Second)
	second := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	elsewhere, bens := w.taken(eve, "maya"), w.taken(eve, "ben")
	d := w.draft(second)
	d.Given = []uuid.UUID{first.ID, second.ID, elsewhere.ID, bens.ID, uuid.Max}
	id := w.written(d)
	for _, in := range []email.Message{first, second} {
		if m := w.message(in.ID); m.State != email.StateHanded || !m.Due.Equal(w.time().Add(time.Hour)) {
			w.Errorf("its agent answers, so it has the email, which is %q and due at %s", m.State, m.Due)
		}
	}
	for _, in := range []email.Message{elsewhere, bens} { // a run works in one thread, for one agent
		w.is(in.ID, email.StateAccepted)
	}
	w.check(id, email.WordSend)
	w.deliver(id)
	for _, in := range []email.Message{first, second} {
		if m := w.message(in.ID); m.State != email.StateAnswered || !m.AnswerBy.IsZero() {
			w.Errorf("one answer to two emails, and one of them is %q", m.State)
		}
	}
}

// Tom writes twice, and an answer to his second email is for the first one too. THE TWO HEAR
// ONE WORD: while that answer is under way nothing says that there is none, whatever becomes
// of another one. If it can't go any more, one sentence is for both.
func whatOneAnswerIsForHearsOneWord(w *world) {
	at := 0
	twice := func() (first, second email.Message) {
		at++
		from := outsider(fmt.Sprintf("t@domain%d.example", at))
		first = w.taken(from, "maya")
		w.hand(first.ID)
		w.pass(2 * time.Hour)
		second = w.accepted(w.take(fine(named(w.mail(from, "maya"), first))))
		w.hand(second.ID)
		return first, second
	}
	hear := func(what string, first, second email.Message, sentences int, state email.State) {
		w.Helper()
		if n := len(w.sentences(first.ID)) + len(w.sentences(second.ID)); n != sentences {
			w.Errorf("%s: %d sentences, want %d", what, n, sentences)
		}
		for _, in := range []email.Message{first, second} {
			if m := w.message(in.ID); m.State != state || !m.AnswerBy.IsZero() {
				w.Errorf("%s: an email is %q for %q, and owed %s", what, m.State, m.Reason, m.AnswerBy)
			}
		}
	}
	for _, checked := range []bool{false, true} {
		first, second := twice()
		own, both := w.written(w.draft(first)), w.written(w.draft(second))
		if checked {
			w.check(both, email.WordSend)
		}
		w.check(own, email.WordStop)
		if m := w.message(first.ID); m.AnswerBy.IsZero() || !w.isDue(own) {
			w.Errorf("its own answer was stopped and another one is for it: it is %q, and its agent hears of it: %v", m.State, w.isDue(own))
		}
		if !checked {
			w.check(both, email.WordSend)
		}
		w.deliver(both)
		hear("one of two answers was stopped", first, second, 0, email.StateAnswered)
	}
	// The first one's day is over, and no check has let the answer that is for both leave: it is dropped.
	first, second := twice()
	w.pass(21 * time.Hour)
	both := w.written(w.draft(second))
	w.pass(time.Hour)
	w.end(first.ID, "", email.Outcome{State: email.StateClosed})
	w.is(both, email.StateDropped)
	hear("an answer came too late for the first of two", first, second, 1, email.StateClosed)

	first, second = twice()
	own := w.written(w.draft(first))
	both = w.written(w.draft(second))
	w.check(own, email.WordStop)
	w.check(both, email.WordStop)
	hear("both answers were stopped", first, second, 1, email.StateClosed)
	// Both answers may leave, and can't until their words are old. These are asked for once more a
	// moment apart, and in vain. The time for that ends for both emails at once.
	first, second = twice()
	own = w.written(w.draft(first))
	both = w.written(w.draft(second))
	w.check(own, email.WordSend)
	w.check(both, email.WordSend)
	w.daysEnd(30)
	for _, id := range []uuid.UUID{both, own} {
		w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "late")), "the first try with a word of yesterday")
		w.pass(5 * time.Second)
	}
	w.pass(12*time.Hour - 10*time.Second)
	w.dayEnds()
	w.pass(5 * time.Second)
	w.dayEnds()
	hear("both answers were checked once more in vain", first, second, 1, email.StateClosed)
	// One whose agent has still to write other words is no answer yet. What it writes after the
	// sentence is for the second email alone.
	first, second = twice()
	w.pass(21 * time.Hour)
	both = w.written(w.draft(second))
	w.check(both, email.WordRewriteSecret)
	w.pass(time.Hour)
	w.end(first.ID, "", email.Outcome{State: email.StateClosed})
	w.is(first.ID, email.StateClosed)
	if got := w.written(w.draft(second)); got != both {
		w.Error("its other words are another draft")
	}
	w.check(both, email.WordSend)
	w.deliver(both)
	w.is(second.ID, email.StateAnswered)
}

// named makes a an email that goes on where another one is.
func named(a email.Arrival, before email.Message) email.Arrival {
	a.Refers = []string{before.MessageID}
	return a
}

// An agent says that an email needs no answer. If one is under way all the same, it goes,
// and its place is still there when it does.
func closingLosesNoAnswerUnderWay(w *world) {
	first := w.taken(tom, "maya")
	w.hand(first.ID)
	in := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	other := w.taken(eve, "maya")
	w.pass(time.Minute)
	after := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	w.must(w.book.Close(w.Context(), in.ID, false), "close")
	for _, closed := range []uuid.UUID{first.ID, in.ID} {
		if m := w.message(closed); m.State != email.StateClosed || m.Reason != book.ReasonNoAnswer || !m.AnswerBy.IsZero() || !m.Due.IsZero() {
			w.Errorf("closed, an email is %q for %q", m.State, m.Reason)
		}
	}
	for _, open := range []uuid.UUID{after.ID, other.ID} {
		if m := w.message(open); m.AnswerBy.IsZero() {
			w.Errorf("an email that came later, or in another thread, is closed too: %q", m.State)
		}
	}
	w.must(w.book.Close(w.Context(), in.ID, false), "close it twice")

	for from, word := range map[string]email.Word{"a@third.example": "", "b@third.example": email.WordSend} {
		asked := w.taken(outsider(from), "ben")
		id := w.written(w.draft(asked))
		if word != "" {
			w.check(id, word)
		}
		w.must(w.book.Close(w.Context(), asked.ID, true), "close")
		if m := w.message(asked.ID); m.AnswerBy.IsZero() || m.State == email.StateClosed {
			w.Errorf("with an answer under way it is %q, and nobody owes one", m.State)
		}
		if word == "" {
			w.check(id, email.WordSend)
		}
		w.deliver(id)
		w.is(asked.ID, email.StateAnswered)
		if s := w.write(w.unasked("ben", asked.Party)); s.State != "" || s.Reason != book.ReasonNoMail {
			w.Errorf("somebody who wants no mail is written to first: %s", words(s))
		}
		// Nor under an address of his that only has another tag.
		local, at, _ := strings.Cut(from, "@")
		if s := w.write(w.unasked("maya", outsider(local+"+news@"+at))); s.State != "" || s.Reason != book.ReasonNoMail {
			w.Errorf("somebody who wants no mail is written to under another name: %s", words(s))
		}
	}
	// A draft that waits for other words is not under way: its agent says that none come.
	in = w.taken(outsider("c@third.example"), "ben")
	id := w.written(w.draft(in))
	w.check(id, email.WordRewriteAdvertising)
	w.must(w.book.Close(w.Context(), in.ID, false), "close")
	w.is(in.ID, email.StateClosed)
	if m := w.message(id); m.State != email.StateDropped || !m.Due.IsZero() {
		w.Errorf("the draft is %q", m.State)
	}
	// And the agent may change its mind.
	id = w.written(w.draft(in))
	w.check(id, email.WordSend)
	w.deliver(id)
	w.is(in.ID, email.StateAnswered)
}

// unasked is an email that an agent writes to somebody who did not write first.
func (w *world) unasked(agent string, to email.Party) email.Draft {
	n := w.next()
	return email.Draft{ID: uuid.NewSHA1(uuid.Nil, []byte{1, byte(n), byte(n >> 8)}), Agent: agent, Subject: "Hello", To: to,
		Body: email.Body{Text: "First.", Order: "Ask them."}}
}

// A turn that breaks starts again, and its model writes other words. Whatever stands there
// already is what the writer gets, and he gets it once.
func aRunStartedAgainAnswersOnce(w *world) {
	in := w.taken(tom, "maya")
	d := w.draft(in)
	id := w.written(d)
	if s := w.write(d); s.ID != id || s.State != email.StateChecking || s.Reason != "" {
		w.Errorf("the same call again: %s", words(s))
	}
	for _, step := range []struct {
		state email.State
		take  func()
	}{
		{email.StateChecking, func() {}},
		{email.StateWaiting, func() { w.check(id, email.WordSend) }},
		{email.StateWaiting, func() { w.claim(id) }},
		{email.StateDelivered, func() { w.pass(time.Hour); w.deliver(id) }},
	} {
		step.take()
		if s := w.write(w.draft(in)); s.ID != id || s.State != step.state || s.Reason != book.ReasonStands {
			w.Errorf("another call while an answer is %s: %s", step.state, words(s))
		}
		if s := w.write(d); s.ID != id || s.State != step.state || s.Reason != "" {
			w.Errorf("the same call while its answer is %s: %s", step.state, words(s))
		}
	}
	if b, err := w.book.Body(w.Context(), id); err != nil || b.Text != d.Body.Text {
		w.Errorf("the words of a later call took the place of the first: %v", err)
	}
	erased := w.draft(in)
	erased.Answers = uuid.Max
	if s := w.write(erased); s.State != "" || s.Reason != book.ReasonErased {
		w.Errorf("an answer to an email that was erased: %s", words(s))
	}
	elsewhere := w.draft(in)
	elsewhere.Thread = uuid.Max
	if s := w.write(elsewhere); s.State != "" || s.Reason != book.ReasonNotYours {
		w.Errorf("an answer into another thread: %s", words(s))
	}
}

// The check wants other words. The new ones take the place of the old ones, so there is
// one draft, and how often it was rewritten is not forgotten.
func aRewriteKeepsItsRow(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	w.check(id, email.WordRewritePrivate)
	if s, err := w.book.Await(w.Context(), id); err != nil || s.State != email.StateRewrite || s.Reason != string(email.WordRewritePrivate) {
		w.Errorf("its agent hears %s: %v", words(s), err)
	}
	if w.isDue(id) {
		w.Error("its agent is told at once, although it may still be at it")
	}
	d := w.draft(in)
	d.Body.Text, d.Subject = "Other words.", "Another subject"
	if got := w.written(d); got != id {
		w.Fatal("the new words are another draft")
	}
	if s := w.write(d); s.ID != id || s.State != email.StateChecking || s.Reason != "" {
		w.Errorf("the same call again: %s", words(s))
	}
	m := w.message(id)
	if m.Rewrites != 1 || m.Subject != d.Subject || m.Reason != "" || !w.isDue(id) {
		w.Errorf("rewritten %d times, for %q, about %q", m.Rewrites, m.Reason, m.Subject)
	}
	if b, err := w.book.Body(w.Context(), id); err != nil || b.Text != "Other words." {
		w.Errorf("the check would read the old words: %v", err)
	}
	w.check(id, email.WordSend)
	w.deliver(id)
	if n := len(w.list(email.Filter{Thread: in.Thread})); n != 2 {
		w.Errorf("an email and its answer are %d rows", n)
	}
	// What left has the id of the call that wrote the last words, and an answer names that.
	next := w.mail(tom, "maya")
	next.Refers = []string{email.MessageID(d.ID, domain)}
	if s := w.look(next); !s.Ours {
		w.Error("the answer to a rewritten email is none to an email of ours")
	}
	if m := w.accepted(w.take(fine(next))); m.Thread != in.Thread {
		w.Error("the answer to a rewritten email is in another thread")
	}
}

// THE SAME WORDS ARE ASKED ABOUT AGAIN ONLY WHERE THEY REST ON SOMETHING MORE. A call that is
// made again, as by a run that begins anew, hears the word that there is. One whose agent has
// looked up since what the check missed is asked about once more, in the same row and as often
// as any other words are, and what was there before it is not made twice.
func theSameWordsAreAskedAboutAgain(w *world) {
	first := w.unasked("ben", outsider("new@far.example"))
	for name, d := range map[string]email.Draft{"an answer": w.draft(w.taken(tom, "maya")), "a first email": first} {
		id := w.written(d)
		again := d
		again.Again = true
		if s := w.write(again); s.ID != id || s.State != email.StateChecking || s.Reason != "" {
			w.Errorf("%s, asked about again while it is asked about: %s", name, words(s))
		}
		w.check(id, email.WordRewriteUnsourced)
		if s := w.write(d); s.ID != id || s.State != email.StateRewrite || s.Word != email.WordRewriteUnsourced {
			w.Errorf("%s, called again: %s", name, words(s))
		}
		again.Body.Sources = []email.Source{{Tool: "read_page", Text: "It left on Monday.", Seen: true}}
		if got := w.written(again); got != id {
			w.Fatalf("%s: the same words are another draft", name)
		}
		if b, err := w.book.Body(w.Context(), id); err != nil || len(b.Sources) != 1 {
			w.Errorf("%s: the check would not hear what the words rest on now: %v", name, err)
		}
		w.check(id, email.WordRewriteUnsourced)
		w.written(again)
		w.check(id, email.WordRewriteUnsourced)
		if m := w.message(id); m.State != email.StateStopped || m.Rewrites != 2 {
			w.Errorf("%s: after three times it is %q, with %d rewrites", name, m.State, m.Rewrites)
		}
		if s := w.write(again); s.ID != id || s.State != email.StateStopped {
			w.Errorf("%s: one that is stopped is asked about again: %s", name, words(s))
		}
	}
}

// WHAT STANDS THERE SAYS HOW LONG IT WAITS, to the same call made again and to another one: an
// agent that is told of an answer on its way ends its turn, and tells others so. One that goes
// on the place of an email somebody waits for waits for nothing, and neither does one that has
// been tried.
func whatStandsThereSaysHowLongItWaits(w *world) {
	in, waits := w.taken(tom, "maya"), w.taken(eve, "ben")
	w.answered(in)
	second, promised := w.draft(in), w.draft(waits)
	second.Another = true
	id := w.written(second)
	w.written(promised)
	room := func(when string, d email.Draft, reason string, may email.May) {
		w.Helper()
		if s := w.write(d); s.State == "" || s.Reason != reason || s.Room.May != may || may == email.MayLater && s.Room.Limit != book.LimitSent {
			w.Errorf("%s: %s", when, words(s))
		}
	}
	w.set(func(l *book.Limits) { l.Sent = day(1) })
	for _, word := range []email.Word{"", email.WordSend} {
		if word != "" {
			w.check(id, word)
			w.check(promised.ID, word)
		}
		room("one more on a full day, called again", second, "", email.MayLater)
		room("one more on a full day, for other words", w.draft(in), book.ReasonStands, email.MayLater)
		room("one that somebody waits for, called again", promised, "", email.MayYes)
		room("one that somebody waits for, for other words", w.draft(waits), book.ReasonStands, email.MayYes)
	}
	w.set(func(l *book.Limits) { l.Sent = day(1000) })
	room("with room again", second, "", email.MayYes)
	w.claim(id)
	w.set(func(l *book.Limits) { l.Sent = day(1) })
	room("one that is being delivered", second, "", email.MayYes)
}

// AN EMAIL GOES TO WHOM IT WAS WRITTEN. The new words of a draft take its place, and those to
// another address, or to a colleague about something else, are an email of their own.
func anEmailGoesToWhomItWasWritten(w *world) {
	to := func(to email.Party, subject string) email.Draft {
		d := w.unasked("maya", to)
		d.Subject = subject
		return d
	}
	german, french := outsider("sales+de@far.example"), outsider("sales+fr@far.example")
	first := w.written(to(german, "Prices"))
	w.check(first, email.WordRewriteUnsourced)
	if s := w.write(to(french, "Prices")); s.State != "" || s.Room.Limit != book.LimitUnsent {
		w.Errorf("a first email to another address of whom one waits for: %s", words(s))
	}
	if m := w.message(first); m.State != email.StateRewrite || m.Party.Address != german.Address {
		w.Errorf("the draft is %q now, to somebody else: %v", m.State, m.Party.Address != german.Address)
	}
	anew := to(german, "Our prices")
	if got := w.written(anew); got != first {
		w.Error("the only first email there may be is written anew, and it is another one")
	}
	if s := w.write(anew); s.ID != first || s.State != email.StateChecking || s.Reason != "" {
		w.Errorf("the same call again: %s", words(s))
	}

	ada := person("ada")
	successor := ada
	successor.Address = address("cid@example.com") // who has her seat now
	old := w.written(to(ada, "The plan"))
	w.check(old, email.WordRewritePrivate)
	for name, d := range map[string]email.Draft{"to who has her seat now": to(successor, "The plan"), "about something else": to(ada, "Lunch")} {
		id := w.written(d)
		if m := w.message(id); id == old || m.Party.Address != d.To.Address || m.Subject != d.Subject {
			w.Errorf("an email %s took the place of another one, or is not to its receiver", name)
		}
	}
	w.is(old, email.StateRewrite)
	if got := w.written(to(ada, "The plan")); got != old {
		w.Error("the other words that its check asked for are another email")
	}
	// And under the subject that it leaves with: a cut one would hide the end of it from its check.
	if s, err := w.book.Write(w.Context(), to(ada, strings.Repeat("s", mailtext.MaxSubject+1))); err == nil {
		w.Errorf("an email whose subject is too long to be kept: %s", words(s))
	}
}

// WHO ASKED FOR AN EMAIL THAT ANSWERS NOBODY IS KEPT WITH IT, all that says who they are, by which
// account, and what they held, wherever it comes to stand: its agent is told for them what became of
// it. Other words can be somebody else's wish, and are told for that one. An answer is for whoever
// wrote, so it keeps nobody, whatever its draft says.
func whoAskedForAnEmailIsKept(w *world) {
	// ONE WHO MAY USE NOTHING is not one of whom nobody said what they may use.
	ann := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ann", Grants: &[]iam.Grant{}}
	token := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}}
	for _, to := range []email.Party{outsider("new@far.example"), person("ada")} {
		asked := func(who *types.WorkingFor, account string) uuid.UUID {
			d := w.unasked("ben", to)
			d.For, d.ForAccount = who, account
			return w.written(d)
		}
		id := asked(ann, "ann's account")
		kept := func(who *types.WorkingFor, account string, state email.State) {
			w.Helper()
			due := w.due(email.Ripe{States: []email.State{state}})
			i := slices.IndexFunc(due, func(m email.Message) bool { return m.ID == id })
			if i < 0 {
				w.Fatalf("the email to %q is %q, and none that is %q is due", to.Who, w.message(id).State, state)
			}
			for _, m := range []email.Message{w.message(id), due[i]} {
				if !reflect.DeepEqual(m.For, who) || m.ForAccount != account {
					w.Errorf("the email to %q that is %q is for %+v by the account %q, want %+v by %q", to.Who, state, m.For, m.ForAccount, who, account)
				}
			}
		}
		kept(ann, "ann's account", email.StateChecking)
		w.check(id, email.WordRewritePrivate)
		w.pass(15 * time.Minute) // by when its agent is told
		kept(ann, "ann's account", email.StateRewrite)
		if anew := asked(token, ""); anew != id {
			w.Fatal("the other words are another email")
		}
		kept(token, "", email.StateChecking)
		w.check(id, email.WordSend)
		_, by := w.claim(id)
		w.end(id, by, email.Outcome{State: email.StateUndelivered, Dead: true, Reason: "no such user"})
		kept(token, "", email.StateUndelivered)
	}
	answer := w.draft(w.taken(tom, "maya"))
	answer.For, answer.ForAccount = ann, "ann's account"
	if m := w.message(w.written(answer)); m.For != nil || m.ForAccount != "" {
		w.Errorf("an answer is for %+v by the account %q, want nobody but whoever wrote", m.For, m.ForAccount)
	}
}

func theThirdRewriteIsAStop(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	for range 2 {
		w.check(id, email.WordRewriteUnsourced)
		w.is(id, email.StateRewrite)
		w.written(w.draft(in))
	}
	w.check(id, email.WordRewriteSecret)
	if m := w.message(id); m.State != email.StateStopped || m.Reason != string(email.WordRewriteSecret) || m.Rewrites != 2 {
		w.Errorf("the third time it is %q for %q after %d rewrites", m.State, m.Reason, m.Rewrites)
	}
	if n := len(w.sentences(in.ID)); n != 1 {
		w.Errorf("its writer hears %d sentences", n)
	}
}

// An agent that wrote no other words within a quarter of an hour is told once more. If it
// still writes none, whoever waits gets the sentence, and where nobody does the draft ends
// by itself after a day.
func aRewriteNobodyTakesUpEnds(w *world) {
	in := w.taken(tom, "maya")
	w.answered(in)
	d := w.draft(in)
	d.Another = true
	id := w.written(d)
	w.check(id, email.WordRewriteSecret)
	w.pass(15 * time.Minute)
	if !w.isDue(id) {
		w.Fatal("nobody tells its agent")
	}
	w.end(id, "", email.Outcome{State: email.StateRewrite})
	w.is(id, email.StateRewrite)
	if w.isDue(id) {
		w.Error("its agent is told again at once")
	}
	if err := w.book.End(w.Context(), id, "", email.Outcome{State: email.StateRewrite}); !errors.Is(err, email.ErrLost) {
		w.Errorf("a second server that told it as well ended it with %v, want that it was too late", err)
	}
	w.is(id, email.StateRewrite)
	w.pass(24 * time.Hour)
	if !w.isDue(id) {
		w.Fatal("the draft waits for ever")
	}
	w.end(id, "", email.Outcome{State: email.StateRewrite})
	if m := w.message(id); m.State != email.StateStopped || m.Reason != book.ReasonNotRewritten || !m.Due.IsZero() {
		w.Errorf("after a day it is %q for %q", m.State, m.Reason)
	}
}

// The check says no to an answer. Whoever waits for it hears the sentence now and not
// after a day. Where nobody waits, or another answer is still under way, the agent hears
// it instead.
func aStoppedAnswerIsTheSentence(w *world) {
	first := w.taken(tom, "maya")
	w.hand(first.ID)
	in := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	id := w.written(w.draft(in))
	w.check(id, email.WordStop)
	if m := w.message(id); m.State != email.StateStopped || m.Reason != book.ReasonStopped || !m.Due.IsZero() {
		w.Errorf("a stopped answer is %q for %q, due %s", m.State, m.Reason, m.Due)
	}
	if n, before := len(w.sentences(in.ID)), len(w.sentences(first.ID)); n != 1 || before != 0 {
		w.Errorf("one run that read two emails was stopped, and %d and %d sentences go out", n, before)
	}
	for _, closed := range []uuid.UUID{first.ID, in.ID} {
		if m := w.message(closed); m.State != email.StateClosed || m.Reason != book.ReasonSentence {
			w.Errorf("an email of that run is %q for %q", m.State, m.Reason)
		}
	}

	answered := w.taken(eve, "ben")
	w.answered(answered)
	d := w.draft(answered)
	d.Another = true
	second := w.written(d)
	w.check(second, email.WordStop)
	if len(w.sentences(answered.ID)) != 0 || !w.isDue(second) {
		w.Error("a second answer was stopped: the writer hears the sentence, or the agent hears nothing")
	}
	w.end(second, "", email.Outcome{State: email.StateStopped})
	if w.isDue(second) {
		w.Error("the agent is told twice")
	}

	two := w.taken(eve, "ben")
	good, bad := w.draft(two), w.draft(two)
	bad.Another = true
	goodID, badID := w.written(good), w.written(bad)
	w.check(goodID, email.WordSend)
	w.check(badID, email.WordStop)
	if len(w.sentences(two.ID)) != 0 || !w.isDue(badID) {
		w.Error("an answer that may go is given up for one that may not")
	}
	w.deliver(goodID)
	w.is(two.ID, email.StateAnswered)

	// He wrote twice, and each email has an answer of its own under way. The second one is
	// stopped, and only what that was for gets the sentence.
	older := w.taken(person("ada"), "ben")
	w.hand(older.ID)
	its := w.written(w.draft(older))
	w.pass(time.Second)
	newer := w.accepted(w.take(fine(named(w.mail(person("ada"), "ben"), older))))
	w.check(w.written(w.draft(newer)), email.WordStop)
	if n, before := len(w.sentences(newer.ID)), len(w.sentences(older.ID)); n != 1 || before != 0 {
		w.Errorf("%d and %d sentences go out", n, before)
	}
	w.is(older.ID, email.StateHanded)
	w.check(its, email.WordSend)
	w.deliver(its)
	w.is(older.ID, email.StateAnswered)
}

// The connection breaks after the last bytes, and nobody knows whether the email arrived.
// It goes once more, since a lost answer is worse than one that comes twice. A third copy
// never goes, whatever dies in between.
func aThirdCopyNeverLeaves(w *world) {
	ctx := w.Context()
	for name, after := range map[string]func(id uuid.UUID, by string){
		"the server died":         func(uuid.UUID, string) {},
		"the connection was lost": func(id uuid.UUID, by string) { w.end(id, by, email.Outcome{Unsure: true}) },
	} {
		id := w.written(w.draft(w.taken(tom, "maya")))
		w.check(id, email.WordSend)
		copies := 0
		for w.message(id).State == email.StateWaiting {
			by := name
			if _, err := w.book.Claim(ctx, w.message(id), by); err == nil {
				w.must(w.book.Ahead(ctx, id, by), "the last bytes")
				copies++
				after(id, by)
			}
			w.pass(3 * time.Hour)
			if copies > 2 {
				w.Fatalf("%s: a third copy leaves", name)
			}
		}
		if m := w.message(id); m.State != email.StateUnsure || copies != 2 || !w.isDue(id) {
			w.Errorf("%s: after %d copies it is %q, and its agent hears of it: %v", name, copies, m.State, w.isDue(id))
		}
		w.end(id, "", email.Outcome{State: email.StateUnsure})
		if w.isDue(id) {
			w.Errorf("%s: its agent hears of it twice", name)
		}
	}
	// A try that ended before its last bytes, or that the other server answered, left no
	// copy, so it takes none of the two.
	id := w.written(w.draft(w.taken(eve, "maya")))
	w.check(id, email.WordSend)
	for try := range 6 {
		_, by := w.claim(id)
		if try%2 == 0 {
			w.must(w.book.Ahead(ctx, id, by), "the last bytes")
			w.end(id, by, email.Outcome{Reason: "busy"})
		} else {
			w.end(id, by, email.Outcome{Unsure: true}) // it can't be, without the last bytes
		}
		w.pass(3 * time.Hour)
	}
	w.is(id, email.StateWaiting)
	w.deliver(id)
	// And nobody has delivered what nobody has tried.
	in := w.taken(eve, "maya")
	id = w.written(w.draft(in))
	w.check(id, email.WordSend)
	w.lost(w.book.End(ctx, id, "somebody", email.Outcome{State: email.StateDelivered}), "a delivery that was never tried")
	w.is(id, email.StateWaiting)
	if m := w.message(in.ID); m.AnswerBy.IsZero() {
		w.Error("its writer is owed nothing any more")
	}
}

// WHERE A COPY MAY HAVE ARRIVED, NOBODY SAYS THAT NONE DID, whatever keeps the next one from going:
// their server says no to it, the company has moved to another mail domain, or a colleague has left.
// Its agent hears that with the reason, and writes the same again only where it is asked to. An
// address that does not exist is still one that nobody writes to first.
func whereACopyMayHaveArrived(w *world) {
	at := 0
	broke := func(from email.Party) (in email.Message, id uuid.UUID) {
		in = w.taken(from, "maya")
		id = w.written(w.draft(in))
		w.check(id, email.WordSend)
		_, by := w.claim(id)
		w.must(w.book.Ahead(w.Context(), id, by), "the last bytes")
		w.end(id, by, email.Outcome{Unsure: true})
		w.pass(5 * time.Minute)
		return in, id
	}
	refused := func(o email.Outcome, ahead bool) func(id uuid.UUID) {
		return func(id uuid.UUID) {
			_, by := w.claim(id)
			if ahead {
				w.must(w.book.Ahead(w.Context(), id, by), "the last bytes")
			}
			w.end(id, by, o)
		}
	}
	no := email.Outcome{State: email.StateUndelivered, Reason: "550 5.7.1 a duplicate"}
	dead := email.Outcome{State: email.StateUndelivered, Dead: true, Reason: "550 no such user"}
	for name, c := range map[string]struct {
		next   func(id uuid.UUID)
		reason string
	}{
		"a no behind its last bytes":     {refused(no, true), no.Reason},
		"a no before them":               {refused(no, false), no.Reason},
		"an address that does not exist": {refused(dead, false), book.ReasonGone},
		"another mail domain": {func(id uuid.UUID) {
			w.set(func(l *book.Limits) { l.Domain = "new.example.com" })
			w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "late")), "a claim of an email from the old domain")
			w.set(func(l *book.Limits) { l.Domain = domain })
		}, book.ReasonDomain},
		"a colleague who has left": {func(id uuid.UUID) {
			w.end(id, "", email.Outcome{State: email.StateStopped, Reason: book.ReasonLeft})
		}, book.ReasonLeft},
	} {
		at++
		from := outsider(fmt.Sprintf("w@broke%d.example", at))
		in, id := broke(from)
		c.next(id)
		if m := w.message(id); m.State != email.StateUnsure || m.Reason != c.reason || !w.isDue(id) {
			w.Errorf("%s: it is %q for %q, and its agent hears of it: %v", name, m.State, m.Reason, w.isDue(id))
		}
		if s := w.write(w.draft(in)); s.ID != id || s.Reason != book.ReasonStands {
			w.Errorf("%s: its agent writes the same again: %s", name, words(s))
		}
		if s := w.write(w.unasked("ben", from)); (s.Reason == book.ReasonGone) != (c.reason == book.ReasonGone) {
			w.Errorf("%s: an email that nobody asked for goes there: %s", name, words(s))
		}
	}

	// THE SAME WHERE NO ONE IS LEFT TO SAY SO: it was tried in vain for days, or both copies went.
	_, id := broke(tom)
	for w.message(id).State == email.StateWaiting {
		_, by := w.claim(id)
		w.end(id, by, email.Outcome{Reason: "busy"})
		w.pass(3 * time.Hour)
	}
	if m := w.message(id); m.State != email.StateUnsure || m.Reason != book.ReasonTries {
		w.Errorf("tried for days, with one copy out, it is %q for %q", m.State, m.Reason)
	}
	_, id = broke(eve)
	_, by := w.claim(id)
	w.must(w.book.Ahead(w.Context(), id, by), "the last bytes")
	w.end(id, by, email.Outcome{Unsure: true})
	if m := w.message(id); m.State != email.StateUnsure || m.Reason != book.ReasonTwice {
		w.Errorf("with two copies out it is %q for %q", m.State, m.Reason)
	}
}

// A check that gives no word is asked again. The third time the model has nothing to say
// the email is stopped. One that can't be reached is no such model, and is waited for.
func aCheckWithoutAWord(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	for ask := 1; ask <= 3; ask++ {
		_, by := w.claim(id)
		w.end(id, by, email.Outcome{Silent: true, Due: w.time()})
		if stopped := w.message(id).State == email.StateStopped; stopped != (ask == 3) {
			w.Fatalf("after %d checks without a word it is stopped: %v", ask, stopped)
		}
	}
	if m := w.message(id); m.Reason != book.ReasonSilent || len(w.sentences(in.ID)) != 1 {
		w.Errorf("it was stopped for %q, with %d sentences", m.Reason, len(w.sentences(in.ID)))
	}
}

// AN EMAIL COUNTS ONCE, HOWEVER OFTEN IT IS CHECKED. One that breaks a model off each time is
// checked some thirty times in a day, the last ones an hour apart, and then goes no further. Time
// in which nobody asked is none of that day: not while email was off, not while its server had to
// stop, and not before its words of a day ago were let go.
func whatIsCheckedInVain(w *world) {
	id := w.written(w.unasked("maya", person("ada")))
	failed := func() {
		_, by := w.claim(id)
		w.end(id, by, email.Outcome{Reason: "broke off"})
	}
	for range 60 { // Its server stops each time, for more than a day.
		_, by := w.claim(id)
		w.pass(30 * time.Minute)
		w.end(id, by, email.Outcome{Due: w.time()})
		w.is(id, email.StateChecking)
	}
	failed()
	w.pass(3 * 24 * time.Hour) // Email is off.
	began, checks := w.time(), 0
	for ; w.message(id).State == email.StateChecking; checks++ {
		failed()
		m := w.message(id)
		rest := m.Due.Sub(w.time()) //fixedwait:stated the book's own clock, which the case moves
		if m.State == email.StateChecking && (rest < 5*time.Minute || rest > time.Hour) || checks == 60 {
			w.Fatalf("after %d checks in vain it rests for %s", checks+1, rest)
		}
		w.at(m.Due)
	}
	lasted := w.time().Sub(began) //fixedwait:stated the book's own clock, which the case moves
	if m := w.message(id); m.State != email.StateStopped || m.Reason != book.ReasonSilent || !w.isDue(id) ||
		lasted < 23*time.Hour || lasted > 25*time.Hour || checks < 20 || checks > 40 {
		w.Errorf("after %d checks in vain within %s it is %q for %q", checks, lasted, m.State, m.Reason)
	}

	old := w.written(w.unasked("maya", person("ada")))
	w.check(old, email.WordSend)
	w.pass(25 * time.Hour)
	w.lost(errOf(w.book.Claim(w.Context(), w.message(old), "late")), "the first try with a word of yesterday")
	_, by := w.claim(old)
	w.end(old, by, email.Outcome{Reason: "broke off"})
	w.is(old, email.StateChecking)
}

// AN EMAIL THAT NOBODY CAN READ, OR THAT ITS RECEIVER MUST NOT GET ANY MORE, NEEDS NO CLAIM TO END.
// The first claim of an answer ends the promise to whoever waits, and this way he gets the
// sentence. Of what nobody waits for the agent is told, and where a copy is out, that it may have
// arrived. What another server works on goes on.
func whatNobodyCanReadOrGet(w *world) {
	givenUp := func(reason string) email.Outcome { return email.Outcome{State: email.StateStopped, Reason: reason} }
	for _, word := range []email.Word{"", email.WordSend} { // Before its check, and after it.
		for _, reason := range []string{book.ReasonLeft, book.ReasonUnread} {
			in := w.taken(person("ada"), "maya")
			answer, asked := w.written(w.draft(in)), w.written(w.unasked("maya", person("ada")))
			for _, id := range []uuid.UUID{answer, asked} {
				if word != "" {
					w.check(id, word)
				}
				before := w.message(id)
				if err := w.book.End(w.Context(), id, "", givenUp("busy")); err == nil || errors.Is(err, email.ErrLost) {
					w.Errorf("an email can be given up for any reason: %v", err)
				}
				if now := w.message(id); !reflect.DeepEqual(now, before) {
					w.Errorf("it was %+v and is %+v", before, now)
				}
				w.end(id, "", givenUp(reason))
				if m := w.message(id); m.State != email.StateStopped || m.Reason != reason || w.isDue(id) != (id == asked) {
					w.Errorf("given up as %q it is %q for %q, and its agent is to be told: %v", reason, m.State, m.Reason, w.isDue(id))
				}
			}
			said := w.sentences(in.ID)
			if m := w.message(in.ID); m.State != email.StateClosed || !m.AnswerBy.IsZero() || len(said) != 1 {
				w.Fatalf("whoever waits for what is given up as %q has %d sentences, and the email is %q", reason, len(said), m.State)
			}
			if err := w.book.End(w.Context(), said[0].ID, "", givenUp(reason)); err == nil || errors.Is(err, email.ErrLost) || !w.isDue(said[0].ID) {
				w.Errorf("the sentence itself is given up as %q: %v", reason, err)
			}
		}
	}

	id := w.written(w.unasked("maya", person("ada")))
	_, by := w.claim(id)
	w.lost(w.book.End(w.Context(), id, "", givenUp(book.ReasonUnread)), "giving up what another server checks")
	w.end(id, by, email.Outcome{Word: email.WordSend})
	_, by = w.claim(id)
	w.lost(w.book.End(w.Context(), id, "", givenUp(book.ReasonLeft)), "giving up what another server delivers")
	w.must(w.book.Ahead(w.Context(), id, by), "its last bytes")
	w.end(id, by, email.Outcome{Unsure: true})
	w.pass(5 * time.Minute)
	w.end(id, "", givenUp(book.ReasonLeft))
	w.is(id, email.StateUnsure)
}

// Something in an email ends the server that checks it, and the next one, and the next.
// The fifth claim that nobody lived to end stops it. Whoever waits hears the sentence, and
// a draft that still waited for other words of its agent is over with it.
func aDraftThatEndsItsServer(w *world) {
	in := w.taken(tom, "maya")
	waits, ends := w.draft(in), w.draft(in)
	ends.Another = true
	other, id := w.written(waits), w.written(ends)
	w.check(other, email.WordRewriteSecret)
	for range 4 {
		w.claim(id)
		w.pass(5 * time.Minute)
	}
	w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "fifth")), "the fifth claim")
	if m := w.message(id); m.State != email.StateStopped || m.Reason != book.ReasonBroken || len(w.sentences(in.ID)) != 1 {
		w.Errorf("it is %q for %q, with %d sentences", m.State, m.Reason, len(w.sentences(in.ID)))
	}
	if m := w.message(other); m.State != email.StateDropped || m.Reason != book.ReasonSentence || !m.Due.IsZero() {
		w.Errorf("after the sentence a draft that wants other words is %q for %q", m.State, m.Reason)
	}
}

// What was right yesterday may be wrong today. An email that could not go for a day is
// checked again before its first try, and never after it: it is on its way then.
func aWordOlderThanADay(w *world) {
	in := w.taken(tom, "maya")
	w.answered(in)
	d := w.draft(in)
	d.Another = true
	id := w.written(d)
	w.check(id, email.WordSend)
	w.pass(24 * time.Hour)
	w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "late")), "the first try with a word of yesterday")
	w.is(id, email.StateChecking)
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{Reason: "busy"})
	w.pass(3 * 24 * time.Hour)
	w.deliver(id)
}
