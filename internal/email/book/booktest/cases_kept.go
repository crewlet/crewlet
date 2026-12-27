package booktest

import (
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// keptCases are about what is kept, listed and deleted.
var keptCases = []suiteCase{
	{"TheListFindsWhatAFilterNames", theListFindsWhatAFilterNames},
	{"AnErasedAddressIsNowhere", anErasedAddressIsNowhere},
	{"ADeletionNamesSomething", aDeletionNamesSomething},
	{"AnEmailErasedInTheMiddleIsOver", anEmailErasedInTheMiddle},
	{"AnAnswerOutlivesItsAgent", anAnswerOutlivesItsAgent},
}

func theListFindsWhatAFilterNames(w *world) {
	first := w.taken(tom, "maya")
	w.pass(time.Minute)
	ours := w.answered(first)
	w.pass(time.Minute)
	large := w.mail(eve, "ben")
	large.Copy += string(make([]byte, 5000))
	second := w.accepted(w.take(fine(large)))
	w.pass(time.Minute)
	refused := w.take(says(w.mail(eve, "maya"), email.WordSpam))
	all := []uuid.UUID{refused.ID, second.ID, ours.ID, first.ID}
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
	if m := w.message(second.ID); m.Late {
		w.Error("an email that came just now is late")
	}
	w.pass(24 * time.Hour)
	if m := w.message(second.ID); !m.Late {
		w.Error("after a day it is not late")
	}
}

// One command erases somebody: every email to and from his address, with its text, and
// nothing of anybody else's. That he wants no mail stays, which is what he asked for. The
// budgets stay used up.
func anErasedAddressIsNowhere(w *world) {
	first := w.taken(tom, "maya")
	w.answered(first)
	w.must(w.book.Close(w.Context(), first.ID, true), "close")
	w.taken(tom, "ben")
	w.take(says(w.mail(tom, "ben"), email.WordSpam))
	w.take(ruled(w.mail(tom, "ben"), "macros"))
	other := w.taken(outsider("tim@customer.example"), "maya")
	used, bytes := w.used("", book.CounterReceived, "day").Used, w.used("", book.CounterBytes, "").Used
	n, err := w.book.Delete(w.Context(), email.Filter{Address: tom.Address})
	if err != nil || n != 5 {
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

func aDeletionNamesSomething(w *world) {
	in := w.taken(tom, "maya")
	for _, f := range []email.Filter{{}, {Largest: true}} {
		if n, err := w.book.Delete(w.Context(), f); !errors.Is(err, book.ErrNoFilter) || n != 0 {
			w.Errorf("a deletion that names nothing took %d: %v", n, err)
		}
	}
	w.is(in.ID, email.StateAccepted)
	if n, err := w.book.Delete(w.Context(), email.Filter{Agent: "ben", Before: w.time()}); err != nil || n != 0 {
		w.Errorf("nothing to delete: %d, %v", n, err)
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
	w.answered(w.taken(tom, "maya"))
	sent := w.written(w.draft(w.taken(tom, "maya")))
	w.check(sent, email.WordSend)
	w.claim(sent)
	unchecked := w.written(w.draft(w.taken(tom, "maya")))
	rewrite := w.written(w.draft(w.taken(eve, "maya")))
	w.check(rewrite, email.WordRewriteSecret)
	waits := w.taken(eve, "maya")
	bens := w.taken(eve, "ben")
	n, err := w.book.Delete(w.Context(), email.Filter{Agent: "maya"})
	w.must(err, "delete an agent's email")
	if n != 4 {
		w.Errorf("%d emails went, want the two that were answered, their answer and the draft nobody will rewrite", n)
	}
	nothing := func() {
		w.Helper()
		if list := w.list(email.Filter{Agent: "maya"}); len(list) != 0 {
			w.Errorf("the next Maya has %d emails", len(list))
		}
		for _, counter := range []string{book.CounterSent, book.CounterReceived} {
			w.seat("maya", caps{received: day(9), sent: day(9)})
			if u := w.used("maya", counter, "day"); u.Used != 0 || u.Held != 0 {
				w.Errorf("the next Maya begins with %+v", u)
			}
		}
	}
	nothing()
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
	nothing()
	for _, id := range []uuid.UUID{waits.ID, said[0].ID} {
		if _, found := w.find(id); found {
			w.Error("an email at rest is kept for nobody")
		}
	}
	if u := w.used("", book.CounterSent, "day"); u.Held != 0 {
		w.Errorf("%d places are held for nobody", u.Held)
	}
}
