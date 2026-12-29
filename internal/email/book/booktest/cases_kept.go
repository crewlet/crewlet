package booktest

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// keptCases are about what is kept, listed and deleted.
var keptCases = []suiteCase{
	{"TheListFindsWhatAFilterNames", theListFindsWhatAFilterNames},
	{"TheWayInIsSeenByAnEmailThatSPFProves", theWayInIsSeen},
	{"AnErasedAddressIsNowhere", anErasedAddressIsNowhere},
	{"ADeletionNamesSomething", aDeletionNamesSomething},
	{"ACompanyWithoutEmailStillErases", aCompanyWithoutEmailStillErases},
	{"AnEmailErasedInTheMiddleIsOver", anEmailErasedInTheMiddle},
	{"AnAnswerOutlivesItsAgent", anAnswerOutlivesItsAgent},
	{"WhatAGoneAgentLeavesComesToRest", whatAGoneAgentLeaves},
}

func theListFindsWhatAFilterNames(w *world) {
	first := w.taken(tom, "maya")
	w.pass(time.Minute)
	ours := w.answered(first)
	w.pass(time.Minute)
	large := w.mail(eve, "ben")
	large.Copy += string(make([]byte, 5000))
	large.SPF, large.Own = false, false
	second := w.accepted(w.take(fine(large)))
	w.pass(time.Minute)
	refused := w.take(says(w.mail(eve, "maya"), email.WordSpam))
	all := []uuid.UUID{refused.ID, second.ID, ours.ID, first.ID}
	most := slices.DeleteFunc(slices.Clone(email.States), func(s email.State) bool { return s == email.StateRefused })
	for name, tc := range map[string]struct {
		f    email.Filter
		want []uuid.UUID
	}{
		"everything, the newest first": {email.Filter{}, all},
		"the largest first":            {email.Filter{Largest: true, States: []email.State{email.StateAccepted, email.StateAnswered}}, []uuid.UUID{second.ID, first.ID}},
		"one":                          {email.Filter{ID: ours.ID}, []uuid.UUID{ours.ID}},
		"a thread":                     {email.Filter{Thread: first.Thread}, []uuid.UUID{ours.ID, first.ID}},
		"an agent's":                   {email.Filter{Agent: "maya"}, []uuid.UUID{refused.ID, ours.ID, first.ID}},
		"an address, in any spelling":  {email.Filter{Address: address("Tom@Customer.example")}, []uuid.UUID{ours.ID, first.ID}},
		"a state":                      {email.Filter{States: []email.State{email.StateDelivered, email.StateRefused}}, []uuid.UUID{refused.ID, ours.ID}},
		"every state but one":          {email.Filter{States: most}, []uuid.UUID{second.ID, ours.ID, first.ID}},
		"a kind":                       {email.Filter{Kinds: []email.Kind{email.KindAnswer}}, []uuid.UUID{ours.ID}},
		"a kind of an agent's":         {email.Filter{Agent: "maya", Kinds: []email.Kind{email.KindMail, email.KindFirst}}, []uuid.UUID{refused.ID, first.ID}},
		"older than":                   {email.Filter{Before: second.At}, []uuid.UUID{ours.ID, first.ID}},
		"two things at once":           {email.Filter{Agent: "maya", Before: ours.At}, []uuid.UUID{first.ID}},
		"a refusal by its signs":       {email.Filter{Ref: email.Ref(refused.ID)}, []uuid.UUID{refused.ID}},
		"nothing":                      {email.Filter{Agent: "carl"}, nil},
	} {
		var got []uuid.UUID
		for _, m := range w.list(tc.f) {
			got = append(got, m.ID)
		}
		if !slices.Equal(got, tc.want) {
			w.Errorf("%s: %d emails, want %d: %v", name, len(got), len(tc.want), got)
		}
	}
	// Whoever makes room has to see which emails take it.
	if large, small := w.message(second.ID).Size, w.message(first.ID).Size; small <= 0 || large < small+5000 || w.message(refused.ID).Size != 0 {
		w.Errorf("the large email is shown with %d bytes, the small one with %d and one without a file with %d", large, small, w.message(refused.ID).Size)
	}
	// A list goes on behind any of its emails, also among those of one moment: an email to
	// several agents is several.
	w.pass(time.Minute)
	w.taken(tom, "maya", "ben", "carl")
	for shown := w.list(email.Filter{}); len(shown) > 1; shown = shown[1:] {
		next := w.list(email.Filter{Before: shown[0].At, BeforeID: shown[0].ID})
		if len(next) != len(shown)-1 || next[0].ID != shown[1].ID {
			w.Errorf("behind the last %d emails but one are %d", len(shown), len(next))
		}
	}
	if m := w.message(second.ID); m.Late {
		w.Error("an email that came just now is late")
	}
	// The first one whose domain lists who brought it proves that the way in is open.
	if !w.message(first.ID).SPF || w.message(second.ID).SPF {
		w.Error("nobody is shown whether the domain of an email lists who brought it")
	}
	w.pass(24 * time.Hour)
	if m := w.message(second.ID); !m.Late {
		w.Error("after a day it is not late")
	}
}

// PORT 25 IS SEEN TO BE OPEN BY AN EMAIL THAT A SERVER OF ITS WRITER'S DOMAIN BROUGHT, also where it
// can be a copy, and by one that a rule refused. Any server can bring a signed one, and an email of
// an agent's shows nothing.
func theWayInIsSeen(w *world) {
	seen := func(what string, want time.Time) {
		w.Helper()
		last, err := w.book.WayIn(w.Context())
		w.must(err, "way in")
		if !last.Equal(want) {
			w.Errorf("%s: a server outside was seen at %s, want %s", what, last, want)
		}
	}
	seen("an empty book", time.Time{})
	signed := func(from email.Party) email.Arrival {
		a := w.mail(from, "maya")
		a.SPF, a.Own = false, false
		return a
	}
	w.accepted(w.take(fine(signed(eve))))
	seen("a signature alone", time.Time{})
	w.pass(time.Minute)
	sentOn := w.mail(tom, "maya")
	sentOn.Own = false
	first := w.accepted(w.take(fine(sentOn)))
	seen("SPF", first.At)
	w.pass(time.Minute)
	w.answered(first)
	w.pass(time.Minute)
	w.take(fine(signed(tom)))
	seen("an answer and a signed one since", first.At)
	w.pass(time.Minute)
	refused := w.mail(eve, "maya")
	refused.Rule = "bulk"
	w.take(refused)
	seen("one that a rule refused", w.time())
	if _, err := w.book.Delete(w.Context(), email.Filter{Address: eve.Address}); err != nil {
		w.Fatalf("erase: %v", err)
	}
	seen("that one is erased", first.At)
}

// One command erases somebody: every email to and from his address, with its text, and
// nothing of anybody else's. That he wants no mail stays, which is what he asked for. The
// budgets stay used up.
func anErasedAddressIsNowhere(w *world) {
	first := w.taken(tom, "maya")
	w.answered(first)
	w.must(w.book.Close(w.Context(), first.ID, true), "close")
	w.check(w.another(first).ID, email.WordStop)
	unsure := w.another(first).ID
	w.check(unsure, email.WordSend)
	for range 2 {
		_, by := w.claim(unsure)
		w.must(w.book.Ahead(w.Context(), unsure, by), "the last bytes")
		w.end(unsure, by, email.Outcome{Unsure: true})
		w.pass(5 * time.Minute)
	}
	w.taken(tom, "ben")
	needless := w.taken(tom, "ben")
	w.check(w.written(w.draft(needless)), email.WordRewriteSecret)
	w.must(w.book.Close(w.Context(), needless.ID, false), "close, which drops the draft")
	w.take(says(w.mail(tom, "ben"), email.WordSpam))
	w.take(ruled(w.mail(tom, "ben"), "macros"))
	other := w.taken(tim, "maya")
	used, bytes := w.used("", book.CounterReceived, "day").Used, w.used("", book.CounterBytes, "").Used
	n, err := w.book.Delete(w.Context(), email.Filter{Address: tom.Address})
	if err != nil || n != 9 {
		w.Fatalf("%d emails went: %v", n, err)
	}
	if left := w.list(email.Filter{}); len(left) != 1 || left[0].ID != other.ID {
		w.Errorf("%d emails are left", len(left))
	}
	w.lost(errOf(w.book.Body(w.Context(), first.ID)), "the text of an erased email")
	if now := w.used("", book.CounterReceived, "day").Used; now != used {
		w.Errorf("a deletion gives %d emails of the budget back", used-now)
	}
	if now := w.used("", book.CounterBytes, "").Used; now >= bytes || now == 0 {
		w.Errorf("the space was %d bytes and is %d", bytes, now)
	}
	if s := w.write(w.unasked("maya", tom)); s.Reason != book.ReasonNoMail {
		w.Errorf("he is written to again: %s", words(s))
	}
	// He is a new writer, and nothing is known of him.
	if s := w.look(w.mail(tom, "maya")); !s.New || s.Room.May != email.MayYes {
		w.Errorf("erased, he stands %s, new %v", words(s), s.New)
	}
	if _, err := w.book.Delete(w.Context(), email.Filter{Before: w.time().Add(time.Second)}); err != nil {
		w.Fatal(err)
	}
	if now := w.used("", book.CounterBytes, "").Used; now != 0 {
		w.Errorf("an empty book takes %d bytes", now)
	}
}

// NO DELETION TAKES EVERYTHING BY MISTAKE. A filter whose fields are there and say nothing, as a
// request with an empty list has them, names nothing either.
func aDeletionNamesSomething(w *world) {
	in := w.taken(tom, "maya")
	for _, f := range []email.Filter{{}, {Largest: true}, {States: []email.State{}}, {Before: time.Time{}.In(time.FixedZone("east", 3600))},
		{States: []email.State{}, Kinds: []email.Kind{}, Largest: true}} {
		if n, err := w.book.Delete(w.Context(), f); !errors.Is(err, book.ErrNoFilter) || n != 0 {
			w.Errorf("a deletion that names nothing took %d: %v", n, err)
		}
	}
	w.is(in.ID, email.StateAccepted)
	if n, err := w.book.Delete(w.Context(), email.Filter{Agent: "ben", Before: w.time()}); err != nil || n != 0 {
		w.Errorf("nothing to delete: %d, %v", n, err)
	}
}

// A company that has taken email out of its settings still has what came before, and erases it
// as before: for somebody who asks for it, for its age, and for an agent that has gone. It has
// no domain then, and nobody says how much room its emails have.
func aCompanyWithoutEmailStillErases(w *world) {
	w.taken(tom, "maya")
	w.taken(eve, "maya")
	w.taken(eve, "ben")
	w.set(func(l *book.Limits) { l.Domain, l.Space = "", 0 })
	for _, f := range []email.Filter{{Address: tom.Address}, {Agent: "ben", States: email.States}, {Before: w.time().Add(time.Second)}} {
		if n, err := w.book.Delete(w.Context(), f); err != nil || n != 1 {
			w.Errorf("%d emails went: %v", n, err)
		}
	}
	if left := w.list(email.Filter{}); len(left) != 0 {
		w.Errorf("%d emails are left", len(left))
	}
}

// Somebody erases an email while a server works at it. The server finds no row, so nothing
// of it goes on: no last bytes, no answer, and no row that comes back.
func anEmailErasedInTheMiddle(w *world) {
	in := w.taken(tom, "maya")
	id := w.written(w.draft(in))
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	if _, err := w.book.Delete(w.Context(), email.Filter{Address: tom.Address}); err != nil {
		w.Fatal(err)
	}
	w.lost(w.book.Ahead(w.Context(), id, by), "the last bytes of an erased email")
	w.lost(w.book.End(w.Context(), id, by, email.Outcome{State: email.StateDelivered}), "the end of an erased email")
	w.lost(w.book.End(w.Context(), in.ID, "", email.Outcome{State: email.StateHanded}), "the wake of an erased email")
	w.lost(errOf(w.book.Await(w.Context(), id)), "the word about an erased email")
	if n := len(w.list(email.Filter{})); n != 0 {
		w.Errorf("%d rows are back", n)
	}
	if u := w.used("", book.CounterSent, "day"); u.Used != 1 || u.Held != 0 {
		w.Errorf("one answer was on its way: %+v", u)
	}
}

// AN AGENT IS REMOVED, AND ITS EMAIL GOES WITH IT. But whoever wrote to it was promised a
// word: what is on its way still arrives, and who waits gets the sentence. Nobody who gets
// its handle next finds any of that.
func anAnswerOutlivesItsAgent(w *world) {
	w.written(w.unasked("maya", outsider("o@before.example")))
	w.answered(w.taken(tom, "maya"))
	sent := w.written(w.draft(w.taken(tom, "maya")))
	w.check(sent, email.WordSend)
	w.claim(sent)
	unchecked := w.written(w.draft(w.taken(tom, "maya")))
	rewrite := w.written(w.draft(w.taken(eve, "maya")))
	w.check(rewrite, email.WordRewriteSecret)
	waits := w.taken(eve, "maya")
	bens := w.taken(eve, "ben")
	n, err := w.book.Delete(w.Context(), email.Filter{Agent: "maya", States: []email.State{}}) // which leaves no state out
	w.must(err, "delete an agent's email")
	if n != 4 {
		w.Errorf("%d emails went, want the two that were answered, their answer and the draft nobody will rewrite", n)
	}
	nothing := func(but int) {
		w.Helper()
		if list := w.list(email.Filter{Agent: "maya"}); len(list) != but {
			w.Errorf("the next Maya has %d emails, and wrote %d", len(list), but)
		}
		w.seat("maya", caps{received: day(9), sent: day(9)})
		for _, share := range book.Shares() {
			for _, counter := range []string{book.CounterSent, book.CounterReceived} {
				if u := w.used("maya", share.Named(counter), "day"); u.Used != 0 || u.Held != 0 {
					w.Errorf("the next Maya begins with %+v", u)
				}
			}
		}
	}
	nothing(0)
	for i := range 5 {
		w.written(w.unasked("maya", outsider(fmt.Sprintf("o@first%d.example", i)))) // as many as an agent has a day
	}
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateAccepted, email.StateHanded}}) {
		if m.ID != bens.ID {
			w.Error("a wake is due for an agent that has gone")
		}
	}
	w.check(unchecked, email.WordSend)
	w.deliver(unchecked)
	w.pass(time.Hour)
	w.deliver(sent)
	for _, id := range []uuid.UUID{unchecked, sent} {
		if _, found := w.find(id); found {
			w.Error("an answer that has arrived is kept for nobody")
		}
	}
	w.pass(24 * time.Hour)
	due := w.due(email.Ripe{States: []email.State{email.StateAccepted, email.StateHanded}, Agents: []string{"maya"}})
	if !slices.ContainsFunc(due, func(m email.Message) bool { return m.ID == waits.ID && m.Late }) {
		w.Fatal("nobody says a word to who waits")
	}
	for _, m := range due {
		w.end(m.ID, "", email.Outcome{State: email.StateClosed})
	}
	said := w.sentences(waits.ID)
	if len(said) != 1 || said[0].Agent != "maya" {
		w.Fatalf("%d sentences, want one from Maya's address", len(said))
	}
	w.deliver(said[0].ID)
	nothing(5)
	for _, id := range []uuid.UUID{waits.ID, said[0].ID} {
		if _, found := w.find(id); found {
			w.Error("an email at rest is kept for nobody")
		}
	}
	if u := w.used("", book.CounterSent, "day"); u.Held != 0 {
		w.Errorf("%d places are held for nobody", u.Held)
	}
}

// What an agent that has gone had under way comes to rest one way or another, and is
// deleted then. Nobody is left to be told, and whoever waited has heard something.
func whatAGoneAgentLeaves(w *world) {
	waits := map[string]email.Message{}
	drafts := map[string]uuid.UUID{}
	for _, name := range []string{"stopped by its check", "in need of other words", "ending its server", "from an old domain"} {
		waits[name] = w.taken(person("ada"), "maya")
		drafts[name] = w.written(w.draft(waits[name]))
	}
	stopped, ending, old := drafts["stopped by its check"], drafts["ending its server"], drafts["from an old domain"]
	w.check(old, email.WordSend)
	if _, err := w.book.Delete(w.Context(), email.Filter{Agent: "maya"}); err != nil {
		w.Fatal(err)
	}
	w.check(stopped, email.WordStop)
	w.check(drafts["in need of other words"], email.WordRewriteSecret)
	for _, name := range []string{"stopped by its check", "in need of other words"} { // which nobody will write
		if _, found := w.find(drafts[name]); found || len(w.sentences(waits[name].ID)) != 1 {
			w.Errorf("a draft %s keeps whoever waits waiting", name)
		}
	}
	for range 4 {
		w.claim(ending)
		w.pass(5 * time.Minute)
	}
	w.lost(errOf(w.book.Claim(w.Context(), w.message(ending), "fifth")), "the fifth claim")
	w.set(func(l *book.Limits) { l.Domain = "new.example.com" })
	w.lost(errOf(w.book.Claim(w.Context(), w.message(old), "late")), "a claim of an email from the old domain")
	w.pass(24 * time.Hour)
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateHanded}}) {
		w.end(m.ID, "", email.Outcome{State: email.StateClosed})
	}
	for name, in := range waits {
		if _, found := w.find(drafts[name]); found {
			w.Errorf("a draft %s is kept for nobody", name)
		}
		said := w.sentences(in.ID)
		if len(said) != 1 {
			w.Fatalf("with a draft %s whoever waited hears %d sentences", name, len(said))
		}
		w.deliver(said[0].ID)
	}
	if left := w.list(email.Filter{}); len(left) != 0 {
		w.Errorf("%d emails are kept for nobody", len(left))
	}
}
