package book_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
)

// AN EMAIL IS DECIDED ABOUT WITHOUT A WORD OF WHAT IT SAYS, and in the same way: one server has
// the text and another one the book. It is the same email to both, its words cost no second
// check, other ones that its reader does not see do, and it takes the same room.
//
// Mutation: hash the Copy or the Facts themselves in Prints, count its letters in arriving.size,
// or the Body's in writing.save, or leave more than the digest of what stood before in Unread.
func TestAnEmailIsDecidedAboutWithoutItsText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	open := func() booktest.Book {
		return booktest.New(func() book.Limits {
			l := book.Limits{Now: now, Domain: "agents.example.com", Space: 1 << 20,
				Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
				Agents: func() []string { return nil }}
			for i, p := range period.Periods {
				l.Windows[i] = period.At(p, now, time.UTC)
			}
			return l
		})
	}
	from, err := mailtext.ParseAddress("tom@customer.example")
	if err != nil {
		t.Fatal(err)
	}
	arrival := func(text string) email.Arrival {
		return email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoOutsider, Address: from}, Copy: text, Earlier: "Before",
			Joins: email.Joined{Emails: []email.Earlier{{Name: "Tom"}}, More: true},
			Facts: []email.Fact{{Name: "a link with another name", Value: "bank.example"}}},
			With: "both", Kind: email.KindMail, MessageID: "1@customer.example", Date: now, To: []email.Target{{Agent: "maya"}},
			Original: strings.NewReader(text), Size: int64(len(text)), Word: email.WordFine, Looks: []email.Look{{Word: email.WordFine}}}
	}
	draft := func(in uuid.UUID) email.Draft {
		return email.Draft{ID: uuid.UUID{7}, Answers: in, Agent: "maya", Body: email.Body{Text: "Dear Tom", Order: "answer him",
			Bytes: []byte("To: Tom"), Sources: []email.Source{{Tool: "read_page", Text: "Prices"}}}}
	}
	whole, without := open(), open()
	// history is what one book says of a few emails and an answer, each as a and d hand it over.
	history := func(b booktest.Book, a func(email.Arrival) email.Arrival, d func(email.Draft) email.Draft) (said []string) {
		t.Helper()
		say := func(what any, err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			said = append(said, fmt.Sprintf("%+v", what))
		}
		first, err := b.Take(t.Context(), a(arrival("Hello")))
		say(first, err)
		again, err := b.Look(t.Context(), a(arrival("Hello")))
		say(again, err)
		other, err := b.Look(t.Context(), a(arrival("Hallo")))
		say(other, err)
		anew := arrival("Hello")
		anew.MessageID = "2@customer.example"
		words, err := b.Look(t.Context(), a(anew))
		say(words.Word, err)
		anew.Facts = []email.Fact{{Name: "a link with another name", Value: "eve.example"}}
		words, err = b.Look(t.Context(), a(anew))
		say(words.Word, err)
		written, err := b.Write(t.Context(), d(draft(first.ID)))
		say(written, err)
		used, err := b.Used(t.Context())
		say(used, err)
		large, err := b.Look(t.Context(), a(arrival(strings.Repeat("x", 1<<18+1))))
		say(large.Room, err)
		return said
	}
	want := history(whole, func(a email.Arrival) email.Arrival { return a }, func(d email.Draft) email.Draft { return d })
	got := history(without, func(a email.Arrival) email.Arrival {
		if a = a.Unread().Unread(); a.Copy+a.Earlier != "" || a.Original != nil || len(a.Facts)+len(a.Joins.Emails) > 0 || a.Joins.More {
			t.Errorf("an arrival goes with %q, %q, %+v and %q", a.Copy, a.Earlier, a.Joins, a.Facts)
		}
		return a
	}, func(d email.Draft) email.Draft {
		if d = d.Unread().Unread(); d.Body.Text != "" || len(d.Body.Bytes)+len(d.Body.Sources) > 0 {
			t.Errorf("a draft goes with %+v", d.Body)
		}
		return d
	})
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("answer %d without the text is\n%s\nand with it\n%s", i, got[i], want[i])
		}
	}
	if !strings.Contains(want[1], string(email.StateAccepted)) || strings.Contains(want[2], string(email.StateAccepted)) ||
		want[3] != string(email.WordFine) || want[4] != "" ||
		!strings.Contains(want[6], fmt.Sprint(2*len("Hello")+len("Dear Tom"+"answer him"+"To: Tom"+"read_page"+"Prices"))) ||
		!strings.Contains(want[7], book.ShareNew.Named(book.LimitSpace)) {
		t.Errorf("the premise: %s", strings.Join(want, "\n"))
	}
}
