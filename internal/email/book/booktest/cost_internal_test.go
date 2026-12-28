package booktest

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
)

// counting is a view that counts the questions about one column, and what they find.
type counting struct {
	book.View
	column      book.Column
	asked, rows int
}

func (v *counting) Rows(p book.Pick) ([]book.Row, error) {
	rows, err := v.View.Rows(p)
	if p.Column == v.column {
		v.asked++
		v.rows += len(rows)
	}
	return rows, err
}

// NOBODY MAKES A DECISION LONGER BY WHAT HE SENT BEFORE. Whoever writes chooses the
// Message-ID, and all of his emails can have the same one. Here the book has 300 rows under
// one, and an email that names it fifty times has it looked up once and finds as many rows as
// one email can have. Somebody else who names it finds none of them.
//
// Mutation: look up each id that an email names, leave Most out, or the other side out of
// messageKey.
func TestNobodyMakesADecisionLongerByWhatHeSentBefore(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(_ *testing.T, l func() book.Limits) Book { return New(l) })
	const id = "the.same@mail.example"
	jane := person("jane")
	for range 100 {
		a := w.mail(jane, "maya", "ben", "carl")
		a.MessageID = id
		w.must(w.book.Close(w.Context(), w.accepted(w.take(fine(a))).ID, false), "close it")
	}
	b, ok := w.book.(*twin)
	if !ok {
		t.Fatal("the premise: this is not the book in memory")
	}
	for who, c := range map[string]struct {
		from email.Party
		rows int
	}{"whoever sent them": {jane, 100}, "somebody else": {tom, 0}} {
		a, v := w.mail(c.from, "maya"), &counting{View: view{b}, column: book.ColumnMessage}
		a.Refers = slices.Repeat([]string{id}, 50)
		_, err := book.Look(v, w.current(), a)
		w.must(err, "look")
		if v.asked != 1 || v.rows != c.rows {
			t.Errorf("%s names one id fifty times: %d questions find %d rows, want one and %d", who, v.asked, v.rows, c.rows)
		}
	}
}
