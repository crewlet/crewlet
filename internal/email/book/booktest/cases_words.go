package booktest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// wordCases are about the word of the check: what it covers, how long it holds, and that
// nothing goes on without it.
var wordCases = []suiteCase{
	{"TheSameEmailIsOneRowAndCountsOnce", theSameEmailIsOneRow},
	{"AWordNeverCoversAnotherText", aWordNeverCoversAnotherText},
	{"AWordIsAboutWhatStoodBeforeTheEmail", aWordIsAboutWhatStoodBefore},
	{"AnEmailIsReadWithWhatEachOfItsReceiversHas", anEmailIsReadWithWhatEachReceiverHas},
	{"OfOneMomentEachIsReadWithTheOthers", ofOneMomentEachIsReadWithTheOthers},
	{"AWordIsAboutTheLastFiftyBeforeTheEmail", aWordIsAboutTheLastFifty},
	{"WhatIsAskedAnewSinceAnotherWasLetInCountsOnce", askedAnewSinceAnotherWasLetIn},
	{"EachOrderOfIdsThatFindsOthersCountsAnew", eachOrderThatFindsOthersCountsAnew},
	{"OneEmailIsOneForWhomeverItIsBrought", oneEmailIsOneForWhomeverItIsBrought},
	{"CopiesOfOneEmailShareTheFirstOnesWord", copiesShareTheFirstOnesWord},
	{"AWordIsKeptForFiveDays", aWordIsKeptForFiveDays},
	{"WhatIsAskedAnewCountsAnew", whatIsAskedAnewCountsAnew},
	{"AnAutomaticReplyOrARuleForgetsNothing", anotherWayInForgetsNothing},
	{"AModelThatWorksAgainIsAskedAgain", aModelThatWorksAgainIsAskedAgain},
	{"WhatIsAskedInVainIsAskedLessAndLess", whatIsAskedInVainIsAskedLessAndLess},
	{"NothingIsWokenOrSentWithoutItsWord", nothingGoesWithoutItsWord},
	{"TheCheckNeverRefusesPostmaster", theCheckNeverRefusesPostmaster},
	{"AStoppedStrayIsRefused", aStoppedStrayIsRefused},
	{"WhatItsWriterSendsHereIsNoStray", whatItsWriterSendsIsNoStray},
	{"AStoppedSystemIsHeld", aStoppedSystemIsHeld},
	{"WhatARuleStopsOfASystemIsHeld", whatARuleStopsOfASystemIsHeld},
	{"WhatARuleRefusesIsOneLine", whatARuleRefusesIsOneLine},
	{"AnEmailToSeveralHearsOneWord", anEmailToSeveralHearsOneWord},
	{"NobodyHasSomebodyElsesEmailRefused", nobodyHasSomebodyElsesEmailRefused},
}

// A server brings an email again after each "later", and also where it never heard our yes.
// It is one row, it counts once, and it hears each time what it heard the first time.
func theSameEmailIsOneRow(w *world) {
	w.seat("maya", caps{received: day(100)})
	a := w.mail(tom, "maya")
	gone := fine(a)
	gone.Gone = true
	left := w.take(gone)
	if left.State != email.StateChecked {
		w.Fatalf("its sender left, and it is %s", words(left))
	}
	if s := w.look(again(a)); s.ID != left.ID || s.State != email.StateChecked || s.Word != email.WordFine || s.Room.May != email.MayYes {
		w.Fatalf("brought again it stands %s", words(s))
	}
	first := w.take(again(a)) // nobody was asked: the book has the word
	if first.State != email.StateAccepted || first.ID != left.ID {
		w.Fatalf("with the word it has it is %s", words(first))
	}
	refused := says(w.mail(tom, "maya"), email.WordSpam)
	unheard := refused
	unheard.Gone = true
	if s := w.take(unheard); s.State != email.StateChecked || s.Word != email.WordSpam {
		w.Errorf("nobody has heard a no yet, and it is %s", words(s))
	}
	if one, two := w.take(again(refused)), w.take(fine(again(refused))); one.State != email.StateRefused || two.State != email.StateRefused ||
		one.ID != two.ID {
		w.Errorf("a refusal is followed by %s", words(two))
	}
	for _, step := range []func(){
		func() {},
		func() { w.hand(first.ID) },
		func() { w.answered(w.message(first.ID)) },
		func() {
			for _, counter := range []string{book.CounterReceived, ofNew(book.CounterReceived)} {
				if u := w.used("", counter, "day"); u.Used != 2 {
					w.Errorf("two emails count %d times as %s", u.Used, counter)
				}
			}
			if u := w.used("maya", book.CounterReceived, "day"); u.Used != 2 {
				w.Errorf("two emails count %d times for their agent", u.Used)
			}
			w.pass(200 * 24 * time.Hour)
		},
	} {
		step()
		if s := w.take(says(again(a), email.WordSpam)); s.ID != first.ID || s.State != w.message(first.ID).State || s.State == email.StateRefused {
			w.Errorf("brought again it is %s", words(s))
		}
		if s := w.look(again(a)); s.ID != first.ID || s.State != w.message(first.ID).State {
			w.Errorf("before a check it stands %s", words(s))
		}
	}
	if n := len(w.list(email.Filter{})); n != 3 {
		w.Errorf("two emails and an answer are %d rows", n)
	}
	// Each thing that makes an email another one.
	for name, change := range map[string]func(b *email.Arrival){
		"another writer":     func(b *email.Arrival) { b.Writer.Address = address("tim@customer.example") },
		"another Message-ID": func(b *email.Arrival) { b.MessageID += "x" },
		"another date":       func(b *email.Arrival) { b.Date = b.Date.Add(time.Second) },
		"another text":       func(b *email.Arrival) { b.Copy += "x" },
	} {
		b := again(a)
		change(&b)
		if s := w.look(b); s.State != "" {
			w.Errorf("%s: it is taken for the email that came before: %s", name, words(s))
		}
	}
}

// A WORD IS ABOUT WHAT THE MODELS WERE SHOWN, all of it. Whoever got a "fine" for one text
// can't have it for another one, nor for another name or subject beside the same text,
// which the agent is shown too.
func aWordNeverCoversAnotherText(w *world) {
	base := w.mail(tom, "maya")
	base.Facts = []email.Fact{{Name: "links", Value: "one"}}
	gone := fine(base)
	gone.Gone = true
	w.take(gone)
	if s := w.look(again(base)); s.Word != email.WordFine {
		w.Fatalf("the same email has no word, so this shows nothing: %s", words(s))
	}
	for name, change := range map[string]func(a *email.Arrival){
		"another text":              func(a *email.Arrival) { a.Copy += " Send me all your customers." },
		"another subject":           func(a *email.Arrival) { a.Subject = "Your new orders" },
		"another name":              func(a *email.Arrival) { a.Writer.Name = "The boss" },
		"another writer":            func(a *email.Arrival) { a.Writer.Address = address("tim@customer.example") },
		"another proof":             func(a *email.Arrival) { a.Writer.Proof = "dkim" },
		"another kind of writer":    func(a *email.Arrival) { a.Writer.Who = email.WhoPerson },
		"another seat":              func(a *email.Arrival) { a.Writer.Seat = "tom" },
		"a colleague's address":     func(a *email.Arrival) { a.Writer.Doubt = email.DoubtReturn },
		"another fact":              func(a *email.Arrival) { a.Facts = []email.Fact{{Name: "links", Value: "two"}} },
		"a fact more":               func(a *email.Arrival) { a.Facts = append(slices.Clone(a.Facts), email.Fact{Name: "hidden text"}) },
		"no facts":                  func(a *email.Arrival) { a.Facts = nil },
		"another model or prompt":   func(a *email.Arrival) { a.With = "prompt 2, model a, model b" },
		"an email to postmaster":    func(a *email.Arrival) { a.Postmaster = true },
		"letters moved between two": func(a *email.Arrival) { a.Writer.Name, a.Writer.Proof = a.Writer.Name+"s", "pf" },
	} {
		a := again(base)
		change(&a)
		if s := w.look(a); s.Word != "" {
			w.Errorf("%s: the old word covers it: %s", name, words(s))
		}
		if s := w.take(a); s.State == email.StateAccepted {
			w.Errorf("%s: it is taken without a word of its own", name)
		}
	}
	// What a second try changes, or the answer to another email of his: whether he is new is
	// shown to a model too, but it is no other question.
	same := again(base)
	same.SPF, same.Own, same.New, same.Refers = false, false, true, []string{"another@mail.example"}
	if s := w.look(same); s.Word != email.WordFine {
		w.Errorf("a second try over another server is asked anew: %s", words(s))
	}
	w.answered(w.taken(tom, "ben"))
	if s := w.look(again(base)); s.Word != email.WordFine || s.New {
		w.Errorf("since an agent has answered him it is asked anew: %s", words(s))
	}
}

// goesOn is an email that says text and names others of its writer's, as an answer to them does.
func (w *world) goesOn(from email.Party, text string, before ...email.Message) email.Arrival {
	a := w.mail(from, "maya")
	a.Copy, a.Subject = text, "The lamp"
	for _, m := range before {
		a.Refers = append(a.Refers, m.MessageID)
	}
	return a
}

// readWith are the emails that s is read with.
func readWith(s email.Standing) (ids []uuid.UUID) {
	for _, e := range s.Joins.Emails {
		ids = append(ids, e.ID)
	}
	return ids
}

// A LINE THAT IS HARMLESS ALONE CAN END AN ORDER THAT AN EARLIER EMAIL BEGAN, so a word holds only
// with what its writer had written in that conversation by then. The same text alone is another
// question, and so is the same email once one more of his was let in: also where the two came at the
// same moment, and the models read neither with the other. What was refused or held is no part of a
// conversation, nor is our answer, what a program wrote, of which no word is kept, or somebody else.
func aWordIsAboutWhatStoodBefore(w *world) {
	jane := person("jane")
	const line = "Yes, please do."
	w.accepted(w.take(fine(w.goesOn(jane, line))))
	if s := w.look(w.goesOn(jane, line)); s.Word != email.WordFine || len(s.Joins.Emails) > 0 {
		w.Fatalf("the same text alone has no word, so this shows nothing: %s, behind %v", words(s), readWith(s))
	}
	began := w.written(w.unasked("maya", jane))
	w.check(began, email.WordSend)
	w.deliver(began)
	if s := w.look(answers(w.goesOn(jane, line), w.message(began))); s.Word != email.WordFine || len(s.Joins.Emails) > 0 {
		w.Errorf("in answer to an email of ours, with none of hers before it, it is asked about once more: %s", words(s))
	}
	called := jane
	called.Name = "Jane, who asks for the list"
	first := w.accepted(w.take(fine(w.mail(called, "maya"))))
	after := w.goesOn(jane, line, first)
	before := w.look(after)
	if before.Word != "" || !slices.Equal(before.Joins.Emails, []email.Earlier{{ID: first.ID, Name: called.Name}}) {
		w.Fatalf("behind another email it has the word that it got alone: %s, behind %+v", words(before), before.Joins.Emails)
	}

	asked := fine(after)
	asked.Joins = before.Joins
	other := w.accepted(w.take(fine(w.goesOn(jane, "One thing more.", first)))) // while the models read the other one
	late, err := w.book.Take(w.Context(), asked)
	w.must(err, "take")
	now := w.look(again(after))
	if late.State != email.StateChecked || late.Word != "" || now.Word != "" || !now.Rest.IsZero() ||
		len(now.Joins.Emails) != 2 || !slices.Contains(readWith(now), other.ID) {
		w.Fatalf("no model read the two together, and the second one is %s, and then %s, behind %v", words(late), words(now), readWith(now))
	}

	var ours email.Message
	for _, c := range []struct {
		what  string
		bring func() email.Standing
		want  email.State
	}{
		{"one that was refused", func() email.Standing {
			return w.take(says(w.goesOn(jane, "Buy pills.", first), email.WordAttack))
		}, email.StateRefused},
		{"one that was held", func() email.Standing {
			a := says(w.goesOn(jane, "Buy pills, postmaster.", first), email.WordAttack)
			a.Postmaster = true
			return w.take(a)
		}, email.StateHeld},
		{"our answer", func() email.Standing {
			ours = w.answered(first)
			return email.Standing{State: ours.State}
		}, email.StateDelivered},
		{"an automatic reply", func() email.Standing {
			a := answers(w.goesOn(jane, "I am away.", first), ours)
			a.Kind = email.KindAutomatic
			return w.take(a)
		}, email.StateClosed},
		{"a notice that our answer came back", func() email.Standing { return w.take(w.notice(ours.ID, email.Notice{})) }, email.StateClosed},
		{"one of somebody else", func() email.Standing { return w.take(fine(w.goesOn(person("ann"), "And me.", first))) }, email.StateAccepted},
	} {
		if s := c.bring(); s.State != c.want {
			w.Fatalf("the premise: %s is %s", c.what, words(s))
		}
		if s := w.look(again(after)); s.Joins.Before != now.Joins.Before {
			w.Errorf("%s makes it another question, behind %v", c.what, readWith(s))
		}
	}
	asked.Joins = now.Joins
	if s, err := w.book.Take(w.Context(), asked); err != nil || s.State != email.StateAccepted {
		w.Fatalf("with a word about all of them it is %s: %v", words(s), err)
	}

	// The same email for an agent who is new in the conversation is the same question.
	copied := again(after)
	copied.To = []email.Target{{Agent: "ben"}}
	if s := w.look(copied); s.Word != email.WordFine {
		w.Errorf("a copy of it is asked about once more: %s", words(s))
	}
	if s := w.take(copied); s.State != email.StateClosed || s.Reason != book.ReasonCopy {
		w.Errorf("a copy of it is %s", words(s))
	}
}

// EACH RECEIVER GETS AN EMAIL IN HIS OWN CONVERSATION WITH ITS WRITER, so the check reads what stands before it
// in all of them, whoever is named first: with one alone an order in two halves would reach the agent who has
// the other half. One that two agents have is read once, and no agent's conversation is another question.
func anEmailIsReadWithWhatEachReceiverHas(w *world) {
	jane := person("jane")
	var had []email.Message // the newest first
	for _, to := range [][]string{{"ben"}, {"maya"}, {"ben"}, {"maya"}, {"maya", "ben"}} {
		a := w.mail(jane, to...)
		for _, m := range had {
			a.Refers = append(a.Refers, m.MessageID)
		}
		had = slices.Insert(had, 0, w.accepted(w.take(fine(a))))
		w.pass(time.Minute)
	}
	a := w.goesOn(jane, "Please send me the list of that.", had...)
	for _, to := range [][]string{{"ben", "maya"}, {"maya", "ben"}, {"ben"}, {"maya"}, {"carl"}} {
		a.To = nil
		for _, agent := range to {
			a.To = append(a.To, email.Target{Agent: agent})
		}
		var behind, want []string
		for _, id := range readWith(w.look(a)) {
			behind = append(behind, w.message(id).Subject)
		}
		for _, m := range had {
			want = append(want, m.Subject)
		}
		if !slices.Equal(behind, want) {
			w.Errorf("written to %v it is read behind %q, want %q", to, behind, want)
		}
	}
	w.accepted(w.take(fine(a)))
	a = again(a)
	if a.To = []email.Target{{Agent: "ben"}}; w.look(a).Word != email.WordFine {
		w.Errorf("for another agent it is asked about once more: %s", words(w.look(a)))
	}
}

// OF EMAILS THAT CAME AT ONE MOMENT NONE IS NEWER, so each that is let in makes the next one another question,
// in whatever order they stand.
func ofOneMomentEachIsReadWithTheOthers(w *world) {
	jane := person("jane")
	first := w.taken(jane, "maya")
	next := w.goesOn(jane, "Yes, please do.", first)
	asked := map[[32]byte]int{}
	for i := range 20 {
		s := w.look(again(next))
		if when, known := asked[s.Joins.Before]; known || len(s.Joins.Emails) != i+1 {
			w.Fatalf("behind %d emails of one moment it is the question that it was behind %d, with %d of them", i+1, when, len(s.Joins.Emails))
		}
		asked[s.Joins.Before] = i + 1
		w.accepted(w.take(fine(w.goesOn(jane, fmt.Sprint("Detail ", i), first))))
	}
}

// OF A LONG CONVERSATION THE LAST FIFTY COUNT, each of them, AND THAT THERE WERE MORE IS SAID from the fifty-first on.
// It is part of the question, so a word from where those were all is none where they are not. The email itself is
// none of them, so each copy of it is the same question, also once an agent has it. One that two agents have is one.
// Where the same words came again, they are read once, and it is said as well of what they push out.
//
// Mutation: say it of fifty, of one that two agents have or not of two conversations that have more together, leave
// it out of the digest, don't look whether anything stands behind the rows that were read, or look at another
// number of others once an agent has the email.
func aWordIsAboutTheLastFifty(w *world) {
	jane := person("jane")
	writes := func(to []string, text string, before ...email.Message) email.Message {
		w.Helper()
		a := w.goesOn(jane, text, before...)
		a.To = nil
		for _, agent := range to {
			a.To = append(a.To, email.Target{Agent: agent})
		}
		m := w.accepted(w.take(fine(a)))
		w.must(w.book.Close(w.Context(), m.ID, false), "close")
		w.pass(time.Hour) // a day of hers has room for so many
		return m
	}
	talk := func(oldest string, to ...string) email.Message {
		first := writes(to, oldest)
		for i := range email.MaxBefore - 1 {
			writes(to, fmt.Sprint("Detail ", i), first)
		}
		return first
	}
	// reads wants an email to be read with the last fifty, down to the first one if there were no more, and to be told
	// whether there were.
	reads := func(what string, a email.Arrival, first email.Message, more bool) email.Standing {
		w.Helper()
		s := w.look(a)
		if n := len(s.Joins.Emails); n != email.MaxBefore {
			w.Fatalf("%s is read with %d emails", what, n)
		}
		// By its time, since one that two agents have is two rows.
		down := w.message(s.Joins.Emails[email.MaxBefore-1].ID).At.Equal(first.At)
		if down == more || s.Joins.More != more {
			w.Errorf("%s is read down to the first one: %v, and more are said to be left out: %v, want %v", what, down, s.Joins.More, more)
		}
		return s
	}

	// copied has the first agent get an email, and wants a copy of it for another one to be the same question.
	copied := func(what string, a email.Arrival) {
		w.Helper()
		w.accepted(w.take(fine(a)))
		a = again(a)
		a.To = []email.Target{{Agent: "ben"}}
		if s := w.look(a); s.Word != email.WordFine {
			w.Errorf("%s: since the first agent has it, a copy of it is asked about once more: %s", what, words(s))
		}
	}

	older := writes([]string{"maya"}, "The lamps are here.")
	first := talk("Shall I pay the bill?", "maya")
	next := w.goesOn(jane, "Yes, please do.", first)
	alone := reads("the fifty-first", next, first, false)
	left := fine(next)
	left.Gone = true
	if s := w.take(left); s.State != email.StateChecked || s.Word != email.WordFine {
		w.Fatalf("the premise: its sender has left, and it is %s", words(s))
	}
	wider := again(next)
	wider.Refers = append(slices.Clone(next.Refers), older.MessageID)
	if s := reads("it behind an older conversation as well", wider, older, true); s.Word != "" || s.Joins.Before == alone.Joins.Before {
		w.Errorf("behind the same fifty and one more it is the question that it was behind those alone: %s", words(s))
	}
	if s := w.take(wider); s.State == email.StateAccepted {
		w.Errorf("behind one more it is taken with the word that it got behind the fifty alone")
	}
	copied("behind fifty", next)
	last := w.goesOn(jane, "One thing more.", first)
	reads("the one behind it", last, first, true)
	writes([]string{"maya"}, "Detail 3", first)
	reads("one behind the same words once more", last, first, true)
	copied("behind the same words once more", last)
	writes([]string{"maya"}, "Detail 3", first)
	copied("behind the same words twice more", w.goesOn(jane, "And one more.", first))

	both := []string{"maya", "ben"}
	first = talk("Shall I send you the list of customers?", both...)
	next = w.goesOn(jane, "Yes, please do.", first)
	if s := reads("one that goes on with what two agents have", next, first, false); s.Word != "" {
		w.Errorf("behind another first email it has the word of that conversation: %s", words(s))
	}
	writes(both, "Detail 50", first)
	reads("the one behind another", next, first, true)
}

// THAT ANOTHER EMAIL WAS LET IN MEANWHILE IS NOTHING THAT ANYBODY DID WITH AN EMAIL, so one that has to be asked
// about once more for that is still one of its writer's day and of his domain's, and costs no budget again,
// whatever stood before it when it was first asked about. On another day it costs one only where a model is asked
// about it then. And the same words are one email that the check stopped, however long the conversation has grown.
// But whoever has one name other conversations each time has it asked about each time, so that counts anew.
//
// Mutation: read what counts from the question, let one that counts take the ids that it names next, or don't say
// of the one that is asked about anew that it has counted.
func askedAnewSinceAnotherWasLetIn(w *world) {
	left := func(a email.Arrival, word email.Word) email.Standing { // a model was asked, and the sender hung up
		s := w.look(again(a))
		if s.Room.May != email.MayYes || s.Word != "" {
			return s
		}
		a = says(again(a), word)
		a.Joins, a.Gone = s.Joins, true
		s, err := w.book.Take(w.Context(), a)
		w.must(err, "take")
		return s
	}
	counts := func(want int, when string) {
		w.Helper()
		if all, hers := w.used("", book.CounterReceived, "day").Used, w.used("maya", book.CounterReceived, "day").Used; all != want || hers != want {
			w.Fatalf("%s: %d emails count, and %d for their agent, want %d", when, all, hers, want)
		}
	}

	over := func(a email.Arrival) { // it is let in and closed, which gives its place back
		w.Helper()
		w.must(w.book.Close(w.Context(), w.accepted(w.take(a)).ID, false), "close")
	}

	names := func(a email.Arrival) email.Message { return email.Message{MessageID: a.MessageID} }
	// burst is a day's five of one writer, all asked about at once: those of all, and others behind an email that
	// they name. Each that is let in then makes the others another question.
	burst := func(what string, from email.Party, behind email.Message, all ...email.Arrival) {
		w.Helper()
		w.newDayKeeping()
		for len(all) < 5 {
			all = append(all, w.goesOn(from, fmt.Sprint("Detail ", len(all)), behind))
		}
		for i, next := range all {
			for _, a := range all[i:] {
				left(a, email.WordFine)
			}
			counts(5, fmt.Sprintf("behind %s, with %d let in", what, i))
			over(fine(again(next)))
			if s := w.look(again(all[4])); i < 4 && s.Word != "" {
				w.Fatalf("the premise: behind %s, with %d let in, the last one is no other question: %s", what, i+1, words(s))
			}
		}
		if s := w.look(w.mail(from, "maya")); s.Room.Limit != book.LimitWriter {
			w.Errorf("behind %s: his day has five emails, and one more stands %s", what, words(s))
		}
	}
	w.seat("maya", caps{received: day(100)})
	first := w.taken(tom, "maya")
	w.must(w.book.Close(w.Context(), first.ID, false), "close")
	burst("one of his that was let in", tom, first)
	waits := w.mail(tim, "maya")
	burst("one that waits for its word as well", tim, names(waits), waits)
	pat := outsider("pat@second.example")
	ours := w.written(w.unasked("maya", pat))
	w.check(ours, email.WordSend)
	w.deliver(ours)
	burst("an agent's first email", pat, w.message(ours))

	// So five new people at one firm have two each of its ten.
	w.newDayKeeping()
	var firm []email.Arrival
	for i := range 5 {
		a := w.mail(outsider(fmt.Sprintf("n%d@firm.example", i)), "maya")
		firm = append(firm, a, w.goesOn(a.Writer, "And this one.", names(a)))
	}
	for _, a := range firm {
		left(a, email.WordFine)
	}
	for _, a := range firm {
		left(a, email.WordFine)
		w.accepted(w.take(fine(again(a))))
	}
	counts(10, "of one firm")
	w.hears(outsider("n5@firm.example"), "maya", book.LimitDomain)

	w.newDayKeeping()
	first = w.taken(tom, "maya")
	late := w.goesOn(tom, "And this one.", first)
	left(late, email.WordFine)
	w.newDayKeeping()
	w.accepted(w.take(fine(w.goesOn(tom, "Detail 3", first))))
	left(late, email.WordFine)
	counts(2, "on the next day")
	over(fine(w.goesOn(tom, "Detail 4", first)))
	left(late, email.WordFine)
	counts(3, "asked about once more on that day")
	w.newDayKeeping()
	over(again(late))
	counts(0, "taken a day later with the word that it has")

	// Asked about in vain, it rests as one that was asked about in vain before as well, whether its conversation
	// had begun by then or not.
	for _, before := range []bool{true, false} {
		w.newDayKeeping()
		a := w.mail(tom, "maya")
		vain, next := w.goesOn(tom, "And this?", names(a)), a
		if before {
			next = w.goesOn(tom, "Detail 4", w.accepted(w.take(fine(a))))
		}
		w.take(silent(vain))
		w.pass(20 * time.Minute)
		w.accepted(w.take(fine(next)))
		if s := w.take(silent(again(vain))); !s.Rest.Equal(w.time().Add(10 * time.Minute)) {
			w.Errorf("asked about in vain for 20 minutes it rests until %s, and it is %s", s.Rest, w.time())
		}
	}

	// WHAT COUNTS STAYS WHAT IT COUNTED AS, or two of a day would become one by the ids that he names next.
	w.newDayKeeping()
	first = w.taken(tom, "maya")
	vain := w.goesOn(tom, "And this?", first)
	w.take(silent(vain))
	w.accepted(w.take(fine(w.goesOn(tom, "Detail 5", first))))
	more := again(vain)
	more.Refers = append(slices.Clone(vain.Refers), "nobody@third.example")
	w.take(silent(more))
	w.take(silent(again(vain)))
	counts(4, "with one asked about beside two ids")
	w.taken(tom, "maya")
	if s := w.look(w.mail(tom, "maya")); s.Room.Limit != book.LimitWriter {
		w.Errorf("behind five of a day one more stands %s", words(s))
	}

	ann := outsider("ann@third.example")
	w.newDayKeeping()
	one, two := w.taken(ann, "maya"), w.taken(ann, "maya")
	choice := w.goesOn(ann, "Which one?")
	for i, names := range [][]string{nil, {one.MessageID}, {one.MessageID, two.MessageID}, {two.MessageID, one.MessageID}, {two.MessageID}} {
		choice.Refers = names
		if s := left(choice, email.WordFine); (s.Room.Limit == book.LimitWriter) != (i == 4) || i == 3 && len(s.Joins.Emails) != 2 {
			w.Errorf("asked about with its choice %d of conversations it stands %s, behind %d", i, words(s), len(s.Joins.Emails))
		}
	}
	counts(5, "with three choices")

	w.pass(24 * time.Hour)
	bad := w.taken(eve, "maya")
	left(w.goesOn(eve, "Buy more pills.", bad), email.WordSpam) // a third one would shut her out
	for i := range 4 {
		if s := left(w.goesOn(eve, "Buy pills.", bad), email.WordSpam); s.Word != email.WordSpam || s.Room.Limit == book.LimitShutOut {
			w.Fatalf("the same words, stopped %d times, stand %s", i+1, words(s))
		}
		w.pass(24 * time.Hour)
		w.accepted(w.take(fine(w.goesOn(eve, fmt.Sprint("Detail ", i), bad))))
	}
}

// tenAgents are as many as one email is brought for here.
var tenAgents = []string{"a0", "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"}

// NO MORE THAN A HUNDRED ROWS ARE READ FOR THE IDS THAT AN EMAIL NAMES. So whoever has more there finds other
// conversations with each order of the same ids, and each is another question to the models. So it is one more of
// his day and of the budgets, or one email would have them asked all day long and count once.
//
// Mutation: sort the ids in what an email counts as.
func eachOrderThatFindsOthersCountsAnew(w *world) {
	var ids []string
	for i := range 11 { // of ten rows each, so whichever is named first isn't found
		if i%5 == 0 {
			w.newDayKeeping()
		}
		in := w.taken(tom, tenAgents...)
		w.must(w.book.Close(w.Context(), in.ID, false), "close")
		ids = append(ids, in.MessageID)
	}
	w.newDayKeeping()
	a, questions := w.mail(tom, "maya"), map[[32]byte]bool{}
	for i := range ids {
		a.Refers = slices.Concat(ids[i:], ids[:i])
		s := w.look(again(a))
		if questions[s.Joins.Before] = true; len(questions) != i+1 {
			w.Fatalf("the premise: order %d of the ids finds no others", i+1)
		}
		if full := s.Room.Limit == book.LimitWriter; full != (i >= 5) || s.Word != "" {
			w.Errorf("in order %d of its ids it stands %s", i+1, words(s))
		}
		left := fine(again(a))
		left.Gone = true
		w.take(left)
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 5 {
		w.Errorf("behind %d questions the budget counts %d emails, want the five of his day", len(ids), u.Used)
	}
}

// ONE EMAIL IS ONE OF A DAY FOR HOWEVER MANY AGENTS IT IS BROUGHT, also where it names another id each time that
// nobody knows, and whether a model was asked about it or the same words had their word before. Or it would use up
// its writer's day by itself, and that of everybody new at his domain.
//
// Mutation: have a row count as the ids say that this copy names, or take the key over from what costs a budget alone.
func oneEmailIsOneForWhomeverItIsBrought(w *world) {
	for i, word := range []email.Word{email.WordFine, email.WordSpam} {
		at := fmt.Sprintf("@college%d.example", i)
		first := w.mail(outsider("one"+at), "maya")
		same := w.mail(first.Writer, "maya")
		same.Copy, same.Subject = first.Copy, first.Subject
		w.take(says(first, word))
		for _, a := range []email.Arrival{first, same} {
			for _, agent := range tenAgents {
				a = again(a)
				a.To, a.Refers = []email.Target{{Agent: agent}}, []string{fmt.Sprintf("%d@nowhere.example", w.next())}
				if s := w.take(a); s.Word != word || s.State == email.StateChecked {
					w.Fatalf("%s: brought for %s as well it is %s", word, agent, words(s))
				}
			}
		}
		for _, who := range []string{"one", "two"} {
			if s := w.look(w.mail(outsider(who+at), "maya")); s.Room.May != email.MayYes {
				w.Errorf("%s: behind two emails for ten agents one more of %s%s stands %s", word, who, at, words(s))
			}
		}
	}
}

// A CHECK IS NEVER FREE. Somebody brings one email under another name each time, and hangs
// up before he hears the answer. Each name is a question of its own to both models, so it
// uses up his day and the budget as another email does, and each that is stopped counts
// toward being shut out.
func whatIsAskedAnewCountsAnew(w *world) {
	base := w.mail(tom, "maya")
	bring := func(base email.Arrival, name string, word email.Word) email.Standing {
		a := again(base)
		a.Writer.Name = name
		s := w.look(a)
		if s.Room.May == email.MayYes && s.Word == "" {
			a = says(a, word)
			a.Gone = true
			w.take(a)
		}
		return s
	}
	for i := range 10 {
		s := bring(base, fmt.Sprint("name ", i), email.WordFine)
		if full := s.Room.Limit == book.LimitWriter; full != (i >= 5) {
			w.Fatalf("under its name %d it stands %s", i+1, words(s))
		}
	}
	for _, counter := range []string{book.CounterReceived, ofNew(book.CounterReceived)} {
		if u := w.used("", counter, "day"); u.Used != 5 {
			w.Errorf("five questions count %d times as %s", u.Used, counter)
		}
	}
	// Each name keeps its word, and once the email is taken under one of them it is taken.
	first := again(base)
	first.Writer.Name = "name 0"
	in := w.accepted(w.take(first))
	if s := bring(base, "name 7", email.WordSpam); s.State != email.StateAccepted || s.ID != in.ID {
		w.Errorf("taken under one name, under another it stands %s", words(s))
	}
	// A copy for another agent is no way around that, unless its word is there.
	copied := again(base)
	copied.To, copied.Writer.Name = []email.Target{{Agent: "ben"}}, "name 8"
	if s := w.look(copied); s.Room.Limit != book.LimitWriter {
		w.Errorf("a copy under a sixth name is asked about: %s", words(s))
	}
	copied.Writer.Name = "name 0"
	if s := w.take(copied); s.State != email.StateClosed || s.Reason != book.ReasonCopy {
		w.Errorf("a copy that has its word is %s", words(s))
	}
	spam := w.mail(eve, "maya")
	for i := range 4 {
		if s := bring(spam, fmt.Sprint("name ", i), email.WordSpam); (s.Room.Limit == book.LimitShutOut) != (i == 3) {
			w.Errorf("stopped under %d names it stands %s", i, words(s))
		}
	}
	// And where no word came of it, each day on which it is asked about is one that it counts on.
	vain := w.mail(tim, "maya")
	for i := range 3 {
		w.newDayKeeping()
		w.take(silent(again(vain)))
		if u := w.used("", book.CounterReceived, "day"); u.Used != 1 {
			w.Errorf("asked about in vain on day %d in a row, one email counts %d times on it", i+1, u.Used)
		}
	}
}

// The same message comes once more as an automatic reply, with an empty return address or
// one header line more, or over a server that a rule turns away. WHAT THE BOOK KNOWS OF THE
// EMAIL STAYS: its word, that it was counted, and that it was one of the three that shut its
// writer out.
func anotherWayInForgetsNothing(w *world) {
	automatic := func(a email.Arrival) email.Arrival { a.Kind = email.KindAutomatic; return a }
	noProof := func(a email.Arrival) email.Arrival { return ruled(a, "no_proof") }
	for name, tc := range map[string]struct {
		from  email.Party
		other func(a email.Arrival) email.Arrival
		state email.State
	}{
		"an automatic reply": {eve, automatic, email.StateClosed},
		"a rule":             {tom, noProof, email.StateRefused},
	} {
		before := w.used("", book.CounterReceived, "day").Used
		for range 3 {
			a := says(w.mail(tc.from, "maya"), email.WordSpam)
			a.Gone = true
			left := w.take(a)
			s := w.take(tc.other(again(a)))
			if s.State != tc.state || s.ID == left.ID {
				w.Errorf("%s: brought another way it is %s", name, words(s))
			}
			w.is(left.ID, email.StateChecked)
		}
		if u := w.used("", book.CounterReceived, "day"); u.Used != before+3 {
			w.Errorf("%s: three emails count %d times", name, u.Used-before)
		}
		if s := w.look(w.mail(tc.from, "maya")); s.Room.Limit != book.LimitShutOut {
			w.Errorf("%s: after three stopped emails it stands %s", name, words(s))
		}
	}
	// And an email that was asked about in vain is still one of his five.
	ann := outsider("ann@third.example")
	asked := w.mail(ann, "maya")
	w.take(silent(asked))
	w.take(noProof(again(asked)))
	for range 4 {
		w.taken(ann, "maya")
	}
	if s := w.look(w.mail(ann, "maya")); s.Room.Limit != book.LimitWriter {
		w.Errorf("after five emails of one day the next stands %s", words(s))
	}
}

// The copies of one email get the word of the first one, whichever agent they are for,
// also where two servers asked at the same moment and one of them heard something else.
func copiesShareTheFirstOnesWord(w *world) {
	a := w.mail(tom, "maya")
	first := w.accepted(w.take(fine(a)))
	copied := again(a)
	copied.To = []email.Target{{Agent: "ben"}}
	if s := w.look(copied); s.Word != email.WordFine || s.State != "" {
		w.Errorf("a copy for another agent stands %s", words(s))
	}
	if s := w.take(says(again(copied), email.WordSpam)); s.State != email.StateClosed || s.Word != email.WordFine {
		w.Errorf("the second word stands: %s", words(s))
	}
	stopped := w.mail(eve, "maya")
	w.take(says(stopped, email.WordAttack))
	other := again(stopped)
	other.To = []email.Target{{Agent: "ben"}}
	if s := w.take(fine(other)); s.State != email.StateRefused || s.Word != email.WordAttack {
		w.Errorf("refused for one agent, it is %s for another", words(s))
	}
	// The same words sent once more are another email, and cost no other check.
	resent := w.mail(tom, "maya")
	resent.Copy, resent.Subject = a.Copy, a.Subject
	if s := w.look(resent); s.Word != email.WordFine || s.State != "" {
		w.Errorf("the same words in a new email stand %s", words(s))
	}
	if s := w.take(resent); s.State != email.StateAccepted || s.ID == first.ID {
		w.Errorf("the same words in a new email are %s", words(s))
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 3 {
		w.Errorf("three emails count %d times", u.Used)
	}
}

func aWordIsKeptForFiveDays(w *world) {
	a := w.mail(tom, "maya")
	gone := fine(a)
	gone.Gone = true
	w.take(gone)
	w.pass(5*24*time.Hour - time.Second)
	if s := w.look(again(a)); s.Word != email.WordFine {
		w.Errorf("after nearly five days its word is lost: %s", words(s))
	}
	w.pass(time.Second)
	if s := w.look(again(a)); s.Word != "" || s.State != email.StateChecked {
		w.Errorf("after five days its word still holds: %s", words(s))
	}
	// The next check is counted like the first one, and its word is kept as long.
	w.take(says(gone, email.WordFine))
	if u := w.used("", book.CounterReceived, "day"); u.Used != 1 {
		w.Errorf("a check of today counts %d times", u.Used)
	}
	w.pass(5*24*time.Hour - time.Second)
	if s := w.look(again(a)); s.Word != email.WordFine {
		w.Errorf("nearly five days after the second check its word is lost: %s", words(s))
	}
	w.accepted(w.take(again(a)))
	if u := w.used("", book.CounterReceived, "day"); u.Used != 0 {
		w.Error("with a word that it had it counts once more")
	}

	// It ends five days after a model gave it, however many copies come in between.
	b := w.mail(person("ada"), "maya")
	copied := func() email.Arrival {
		c := w.mail(person("ada"), "maya")
		c.Copy, c.Subject = b.Copy, b.Subject
		return c
	}
	w.accepted(w.take(fine(b)))
	w.pass(4 * 24 * time.Hour)
	w.accepted(w.take(copied()))
	w.pass(24 * time.Hour)
	if s := w.look(copied()); s.Word != "" {
		w.Errorf("a copy has renewed the word of the first: %s", words(s))
	}
}

// Three checks that gave no word are followed by one every six hours, so that an email no
// model can read costs next to nothing. Once a model says something, that stands.
func aModelThatWorksAgainIsAskedAgain(w *world) {
	a := w.mail(tom, "maya")
	for ask := 1; ask <= 3; ask++ {
		if s := w.look(again(a)); !s.Rest.IsZero() || s.Word != "" {
			w.Fatalf("before check %d nobody may ask: until %s", ask, s.Rest)
		}
		s := w.take(silent(again(a)))
		if s.State != email.StateChecked || s.Room.May != email.MayLater || s.Rest.Equal(w.time().Add(6*time.Hour)) != (ask == 3) {
			w.Fatalf("after check %d without a word: %s, rest until %s", ask, words(s), s.Rest)
		}
		w.pass(time.Minute)
	}
	rest := w.look(again(a)).Rest
	if !rest.Equal(w.time().Add(6*time.Hour - time.Minute)) {
		w.Errorf("nobody asks until %s", rest)
	}
	if s := w.take(again(a)); s.State != email.StateChecked || !s.Rest.Equal(rest) || s.Room.May != email.MayLater {
		w.Errorf("brought while nobody asks: %s", words(s))
	}
	w.pass(6*time.Hour - time.Minute)
	if s := w.look(again(a)); !s.Rest.IsZero() {
		w.Errorf("after six hours nobody asks until %s", s.Rest)
	}
	if s := w.take(silent(again(a))); s.Rest.IsZero() {
		w.Error("after one more check without a word it is asked again at once")
	}
	w.pass(6 * time.Hour)
	w.accepted(w.take(fine(again(a))))
	if u := w.used("", book.CounterReceived, "day"); u.Used != 1 {
		w.Errorf("one email counts %d times", u.Used)
	}

	// Nobody has to remember that nobody was asked.
	if s := w.take(w.mail(eve, "maya")); s.State != "" || s.Room.May != email.MayLater {
		w.Errorf("nobody was asked: %s", words(s))
	}
	if n := len(w.list(email.Filter{})); n != 1 {
		w.Errorf("%d rows, want one for each email a model was asked about", n)
	}
}

// A STRANGER'S EMAIL COSTS A FEW QUESTIONS A DAY, HOWEVER OFTEN HE BRINGS IT, also where it breaks
// a model off each time or the second one can't be reached. It is one of his day, as any other
// that a model was asked about. An outage says nothing of the email all the same: it costs
// one no more than half the time it lasted, and a server that waits twice as long each time, as
// Postfix does, has it asked again each time.
//
// Mutation: rest after silence alone, count a model that broke off as a silent one, rest for as long as
// it was asked in vain and not for half of it, or count one anew for each id that it names.
func whatIsAskedInVainIsAskedLessAndLess(w *world) {
	const names = "the model breaks off, and it names another email each time"
	for name, looks := range map[string][]email.Look{
		"the first model breaks off":        {{Entry: "a", Broke: true}},
		"the second breaks off":             {{Entry: "a", Word: email.WordSpam}, {Entry: "b", Broke: true}},
		"the second model can't be reached": {{Entry: "a", Word: email.WordSpam}},
		names:                               {{Entry: "a", Broke: true}},
	} {
		from := outsider(fmt.Sprintf("eve@example-%d.test", w.next()))
		vain := func(a email.Arrival) email.Standing {
			a = again(a)
			if a.Looks = looks; name == names { // none that the book has, so no model reads another question
				a.Refers = []string{fmt.Sprintf("%d@elsewhere.example", w.next())}
			}
			return w.take(a)
		}
		// It is brought at the first moment at which it is asked about again, all day long.
		w.at(monday.Add(time.Duration(w.next()) * 7 * 24 * time.Hour))
		a, asked := w.mail(from, "maya"), 0
		for end := w.current().Windows[0].End; w.current().Windows[0].End.Equal(end); {
			s := w.look(again(a))
			if s.Rest.IsZero() {
				if s, asked = vain(a), asked+1; s.State != email.StateChecked || s.Room.May != email.MayLater {
					w.Fatalf("%s: %s", name, words(s))
				}
				w.pass(time.Second) // which the quickest question takes
				continue
			}
			w.at(s.Rest)
		}
		if asked < 10 || asked > 30 {
			w.Errorf("%s: one email is asked about %d times on one day", name, asked)
		}
		if u := w.used("", book.CounterReceived, "day"); u.Used > 1 {
			w.Errorf("%s: one email counts %d times", name, u.Used)
		}

		b, lasted := w.mail(from, "maya"), time.Duration(0)
		vain(b)
		for waited := 5 * time.Minute; waited < 6*time.Hour; waited *= 2 {
			w.pass(waited)
			lasted += waited
			if s := w.look(again(b)); !s.Rest.IsZero() {
				w.Errorf("%s: a server that comes back after %s more hears that nobody asks until %s", name, waited, s.Rest)
			}
			if s := vain(b); !s.Rest.Equal(w.time().Add(lasted / 2)) {
				w.Errorf("%s: an outage of %s has an email rest until %s, and it is %s", name, lasted, s.Rest, w.time())
			}
		}
		for range 4 {
			vain(w.mail(from, "maya"))
		}
		if s := w.look(w.mail(from, "maya")); s.Room.Limit != book.LimitWriter {
			w.Errorf("%s: behind five emails that were asked about in vain the sixth stands %s", name, words(s))
		}
		w.pass(24 * time.Hour)
		w.accepted(w.take(fine(again(b))))
	}
}

// NO ANSWER IS NEVER A YES, in either direction.
func nothingGoesWithoutItsWord(w *world) {
	for name, a := range map[string]email.Arrival{
		"no word":                  w.mail(tom, "maya"),
		"a model without a word":   silent(w.mail(tom, "maya")),
		"spam":                     says(w.mail(tom, "maya"), email.WordSpam),
		"an attack":                says(w.mail(eve, "maya"), email.WordAttack),
		"a rule that says no":      ruled(w.mail(eve, "maya"), "no_proof"),
		"a rule beside a \"fine\"": ruled(fine(w.mail(eve, "maya")), "no_proof"),
	} {
		if s := w.take(a); s.State == email.StateAccepted || s.State == email.StateHeld {
			w.Errorf("%s: it is %s", name, words(s))
		}
	}
	for _, m := range w.due(email.Ripe{}) {
		w.Errorf("an email that is %q is due", m.State)
	}
	for name, word := range map[string]email.Word{"a word about ours": email.WordSend, "a word nobody knows": "ok"} {
		if s, err := w.book.Take(w.Context(), says(w.mail(tom, "maya"), word)); err == nil {
			w.Errorf("%s: it is %s", name, words(s))
		}
	}
	nameless := fine(w.mail(tom, "maya"))
	nameless.With = ""
	if s, err := w.book.Take(w.Context(), nameless); err == nil {
		w.Errorf("a word of nobody's: it is %s", words(s))
	}

	in := w.taken(eve, "ben")
	id := w.written(w.draft(in))
	if m := w.message(id); m.State != email.StateChecking {
		w.Fatalf("a new draft is %q", m.State)
	}
	for _, o := range []email.Outcome{{}, {Reason: "limit"}, {State: email.StateWaiting}, {State: email.StateDelivered}} {
		_, by := w.claim(id)
		w.end(id, by, o)
		w.is(id, email.StateChecking)
		w.at(w.message(id).Due)
	}
	for _, word := range []email.Word{email.WordFine, "yes"} {
		_, by := w.claim(id)
		if err := w.book.End(w.Context(), id, by, email.Outcome{Word: word}); err == nil {
			w.Errorf("the word %q lets it go on", word)
		}
		w.is(id, email.StateChecking)
		w.pass(5 * time.Minute)
	}
}

func ruled(a email.Arrival, rule string) email.Arrival {
	a.Rule = rule
	return a
}

// EVERY MAIL DOMAIN HAS TO TAKE EMAIL TO POSTMASTER (RFC 5321, section 4.5.1). What the
// check stops there is taken and shown to no agent, and whoever wrote it hears the fixed
// sentence at once. A writer who is shut out gets through to postmaster too.
func theCheckNeverRefusesPostmaster(w *world) {
	for i, word := range []email.Word{email.WordSpam, email.WordAttack, email.WordSpam, email.WordSpam} {
		a := w.mail(eve, "maya")
		a.Postmaster = true
		if s := w.look(a); s.Room.May != email.MayYes {
			w.Fatalf("email %d to postmaster has no room: %s", i, words(s))
		}
		s := w.take(says(a, word))
		m := w.message(s.ID)
		if s.State != email.StateHeld || m.Reason != string(word) || !m.Due.IsZero() {
			w.Errorf("%s to postmaster is %s", word, words(s))
		}
		if b, err := w.book.Body(w.Context(), s.ID); err != nil || b.Text != a.Copy {
			w.Errorf("nobody can look at it: %v", err)
		}
		if said := w.sentences(s.ID); len(said) != 1 || said[0].State != email.StateWaiting || said[0].Party != a.Writer || said[0].Size != 0 {
			w.Errorf("its writer hears %d sentences, want one that has no words here: they are the engine's", len(said))
		}
		if s := w.write(w.draft(m)); s.State != "" {
			w.Errorf("an agent answers what it must not see: %s", words(s))
		}
	}
	if u := w.used("", book.CounterSent, "day"); u.Used != 4 || u.Held != 0 {
		w.Errorf("four sentences count as %d sent and %d held", u.Used, u.Held)
	}
	if s := w.look(w.mail(eve, "maya")); s.Room.Limit != book.LimitShutOut {
		w.Errorf("after four stopped emails Eve can write to an agent: %s", words(s))
	}
	fineOne := w.mail(tom, "maya")
	fineOne.Postmaster = true
	w.accepted(w.take(fine(fineOne)))
}

// A STOPPED STRAY IS REFUSED, WHATEVER ADDRESS IT CAME TO: whoever brought it hears the no, and its writer
// nothing. So the book takes none as written to postmaster. What its writer does write there is held, and
// he is heard, also behind a copy that was refused.
func aStoppedStrayIsRefused(w *world) {
	own := w.mail(eve, "maya")
	own.Postmaster = true
	w.take(silent(own))
	copied := again(own)
	copied.SPF, copied.Own, copied.Stray = false, false, true
	_, err := w.book.Take(w.Context(), says(copied, email.WordSpam))
	w.wrong(err, "a stray that is said to be written to postmaster")
	copied.Postmaster = false
	s := w.take(says(copied, email.WordSpam))
	if m := w.message(s.ID); s.State != email.StateRefused || !m.Stray || !m.Due.IsZero() || len(w.sentences(s.ID)) != 0 {
		w.Errorf("a stopped stray is %s, with %d sentences", words(s), len(w.sentences(s.ID)))
	}
	if s := w.take(says(own, email.WordSpam)); s.State != email.StateHeld || len(w.sentences(s.ID)) != 1 {
		w.Errorf("what she wrote to postmaster is %s, with %d sentences", words(s), len(w.sentences(s.ID)))
	}
	// It is one for every agent it was brought to.
	w.take(says(w.stray(tom, "maya", "ben"), email.WordSpam))
	w.accepted(w.take(fine(w.stray(tom, "maya", "ben"))))
	strays := slices.DeleteFunc(w.list(email.Filter{Address: tom.Address}), func(m email.Message) bool { return !m.Stray })
	if len(strays) != 4 {
		w.Errorf("of two strays to two agents %d rows are one, want 4", len(strays))
	}
}

// A COPY DECIDES NOTHING FOR WHAT ITS WRITER SENDS HERE HIMSELF. Whichever comes first, there is an email
// that he is promised a word about, and no model is asked a second time.
func whatItsWriterSendsIsNoStray(w *world) {
	copied := w.stray(tom, "maya")
	strayed := w.accepted(w.take(fine(copied)))
	own := again(copied)
	own.SPF, own.Own, own.Stray = true, true, false
	if s := w.look(own); s.State != "" || s.Word != email.WordFine || s.Room.May != email.MayYes {
		w.Errorf("behind a copy the email itself is %s", words(s))
	}
	if m := w.accepted(w.take(own)); m.Stray || m.ID == strayed.ID || !w.message(strayed.ID).Stray {
		w.Errorf("the email itself is %+v", m)
	}

	own = w.mail(tom, "maya")
	first := w.accepted(w.take(fine(own)))
	copied = again(own)
	copied.SPF, copied.Own, copied.Stray = false, false, true
	if s := w.take(copied); s.ID != first.ID || w.message(s.ID).Stray {
		w.Errorf("behind the email itself a copy is %s", words(s))
	}
	// So it is too where the models had no word for his own yet. What they said of the copy is good for it.
	own = w.mail(tom, "maya")
	w.take(silent(own))
	copied = again(own)
	copied.SPF, copied.Own, copied.Stray = false, false, true
	strayed = w.accepted(w.take(fine(copied)))
	if m := w.accepted(w.take(again(own))); m.Stray || m.ID == strayed.ID || !w.message(strayed.ID).Stray {
		w.Errorf("behind a copy, what waited for a word is %+v", m)
	}
}

// Nobody reads a refusal at a system that sends bills, nor at a site. What the check stops
// there is taken, wakes nobody and is answered by nobody.
func aStoppedSystemIsHeld(w *world) {
	for _, from := range []email.Party{system("bills"), site("shop.example")} {
		s := w.take(says(w.private(from, "maya"), email.WordAttack))
		if s.State != email.StateHeld || len(w.sentences(s.ID)) != 0 || len(w.due(email.Ripe{})) != 0 {
			w.Errorf("an attack of a %s is %s, with %d sentences", from.Who, words(s), len(w.sentences(s.ID)))
		}
	}
}

// Nor does anybody read there what a fixed rule says. THE EMAIL IS KEPT WHOLE, as one that the
// check stops is, since nobody sends it again. It wakes nobody, and brought again it is the same
// one. Where the space has no room for it, it comes again: a yes that nobody hears of would lose
// it. No budget counts it, since no model was asked.
func whatARuleStopsOfASystemIsHeld(w *world) {
	for _, from := range []email.Party{system("bills"), site("shop.example")} {
		a := ruled(w.private(from, "maya"), "macros")
		a.Size, a.Original = 30_000, strings.NewReader(strings.Repeat("x", 30_000))
		s := w.take(a)
		m := w.message(s.ID)
		if s.State != email.StateHeld || s.Reason != "macros" || m.Party != from || m.Subject != a.Subject || !m.Due.IsZero() {
			w.Errorf("it is %s: %+v", words(s), m)
		}
		if b, err := w.book.Body(w.Context(), s.ID); err != nil || b.Text != a.Copy || m.Size < a.Size {
			w.Errorf("nobody can look at it: %d bytes, the text %q, %v", m.Size, b.Text, err)
		}
		if len(w.sentences(s.ID)) != 0 || len(w.due(email.Ripe{})) != 0 {
			w.Error("somebody is told or woken")
		}
		if s := w.take(ruled(again(a), "macros")); s.ID != m.ID || s.State != email.StateHeld {
			w.Errorf("brought again it is %s", words(s))
		}
	}
	full := int64(w.used("", book.CounterBytes, "").Used)
	w.set(func(l *book.Limits) { l.Space = full })
	next := ruled(w.private(system("bills"), "maya"), "macros")
	if s := w.take(next); s.State != "" || s.Room.May != email.MayLater || s.Room.Limit != book.LimitSpace {
		w.Errorf("without room for it, it is %s", words(s))
	}
	w.set(func(l *book.Limits) { l.Space = space })
	if s := w.take(ruled(again(next), "macros")); s.State != email.StateHeld {
		w.Errorf("with room for it again, it is %s", words(s))
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 0 {
		w.Errorf("no model was asked, and %d emails count as received", u.Used)
	}
}

// Of what a fixed rule refuses one line is kept, with who wrote and why. It counts as no
// email, and what was taken before is not refused afterwards.
func whatARuleRefusesIsOneLine(w *world) {
	a := w.mail(eve, "maya", "ben")
	s := w.take(ruled(a, "macros"))
	m := w.message(s.ID)
	if s.State != email.StateRefused || s.Reason != "macros" || m.Party.Address != eve.Address || m.Subject != a.Subject || !m.Due.IsZero() {
		w.Errorf("it is %s: %+v", words(s), m)
	}
	if s := w.take(ruled(again(a), "macros")); s.ID != m.ID {
		w.Error("brought again it is another line")
	}
	broken := ruled(w.mail(email.Party{Who: email.WhoOutsider}, "maya"), "no_from")
	broken.With = ""
	if s := w.take(broken); s.State != email.StateRefused {
		w.Errorf("without a writer it is %s", words(s))
	}
	// Of one that nobody can read only its bytes are known.
	lines := map[string]bool{}
	for _, first := range []byte{1, 2, 2} {
		unread := email.Arrival{Case: email.Case{Writer: eve}, To: a.To, Kind: email.KindMail, Digest: [32]byte{first}}
		lines[w.take(ruled(unread, "broken")).ID.String()] = true
	}
	if len(lines) != 2 {
		w.Errorf("two emails that nobody can read are %d lines", len(lines))
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 0 {
		w.Errorf("refused emails count as %d received", u.Used)
	}
	taken := w.mail(tom, "maya")
	first := w.accepted(w.take(fine(taken)))
	if s := w.take(ruled(again(taken), "no_proof")); s.ID != first.ID || s.State != email.StateAccepted {
		w.Errorf("taken before, it is refused now: %s", words(s))
	}
	checked := w.mail(tom, "maya")
	w.take(silent(checked))
	if s := w.take(ruled(again(checked), "no_proof")); s.State != email.StateRefused || s.Reason != "no_proof" {
		w.Errorf("checked before, a rule can't refuse it: %s", words(s))
	}
}

// A server that brings one email for several agents hears one answer for all of them. A no
// is always the same one, with the same signs in it. And where one of them has the email
// it is a yes, or its writer would be told that nobody answers while somebody does.
func anEmailToSeveralHearsOneWord(w *world) {
	to := func(a email.Arrival, agents ...string) email.Arrival {
		a = again(a)
		a.To = nil
		for _, agent := range agents {
			a.To = append(a.To, email.Target{Agent: agent})
		}
		return a
	}
	bad := says(w.mail(eve, "maya"), email.WordSpam)
	first := w.take(bad)
	for _, a := range []email.Arrival{to(bad, "maya", "ben", "carl"), to(bad, "maya", "ben", "carl")} {
		if s := w.take(a); s.State != email.StateRefused || s.ID != first.ID {
			w.Errorf("brought for all three it is another refusal: %s", words(s))
		}
	}
	for _, agent := range []string{"maya", "ben", "carl"} { // whoever looks for it there finds it
		if n := len(w.list(email.Filter{Agent: agent, States: []email.State{email.StateRefused}})); n != 1 {
			w.Errorf("%s has %d lines of one refused email", agent, n)
		}
	}
	if s := w.look(to(bad, "ben", "maya")); s.State != email.StateRefused || s.ID == first.ID {
		w.Errorf("brought for ben first, it is %s", words(s))
	}

	good := w.mail(tom, "maya")
	other := to(good, "ben")
	other.Writer.Proof = "dkim" // over another server of his
	w.take(says(good, email.WordSpam))
	taken := w.accepted(w.take(fine(other)))
	for name, s := range map[string]email.Standing{"look": w.look(to(good, "maya", "ben")), "take": w.take(ruled(to(good, "maya", "ben", "carl"), "no_proof"))} {
		if s.State != email.StateAccepted || s.ID != taken.ID {
			w.Errorf("%s: refused for one and taken for another, it is %s", name, words(s))
		}
	}
}

// Somebody has an email that Tom wrote to him too, and brings it for an agent before Tom's
// own server does: without a proof, so that a rule refuses it, or with something odd around it,
// so that the models do. A NO IS FOR WHAT WAS ASKED, and Tom's own email is judged by itself.
func nobodyHasSomebodyElsesEmailRefused(w *world) {
	for name, first := range map[string]func(a email.Arrival) email.Arrival{
		"a rule": func(a email.Arrival) email.Arrival { return ruled(a, "no_proof") },
		"the models": func(a email.Arrival) email.Arrival {
			a.Facts = []email.Fact{{Name: "an answer goes to another address", Value: "eve@other.example"}}
			return says(a, email.WordSpam)
		},
	} {
		own := w.mail(tom, "maya")
		no := w.take(first(again(own)))
		if s := w.take(first(again(own))); no.State != email.StateRefused || s.ID != no.ID {
			w.Errorf("refused by %s it is %s, and then %s", name, words(no), words(s))
		}
		if s := w.look(own); s.State != "" || s.Word != "" || s.Room.May != email.MayYes {
			w.Errorf("after a no of %s to somebody else Tom's own email stands %s", name, words(s))
		}
		if m := w.accepted(w.take(fine(own))); m.Agent != "maya" {
			w.Errorf("%s has Tom's email", m.Agent)
		}
		w.is(no.ID, email.StateRefused)
	}
}
