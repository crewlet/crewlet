package booktest

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

var errDown = errors.New("the book can't be read")

// failing is a view that gives some answers and no more, or fails once and goes on.
type failing struct {
	book.View
	left int // how many answers it still gives
	once bool
}

func (v *failing) fails() error {
	if v.left--; v.left == -1 || v.left < 0 && !v.once {
		return errDown
	}
	return nil
}

func (v *failing) Rows(p book.Pick) ([]book.Row, error) {
	if err := v.fails(); err != nil {
		return nil, err
	}
	return v.View.Rows(p)
}

func (v *failing) Due(s book.Span) ([]book.Row, error) {
	if err := v.fails(); err != nil {
		return nil, err
	}
	return v.View.Due(s)
}

func (v *failing) Held() ([]book.Places, error) {
	if err := v.fails(); err != nil {
		return nil, err
	}
	return v.View.Held()
}

func (v *failing) Counts(scope, counter string) ([]book.Count, error) {
	if err := v.fails(); err != nil {
		return nil, err
	}
	return v.View.Counts(scope, counter)
}

func (v *failing) Blocked(address string) (string, error) {
	if err := v.fails(); err != nil {
		return "", err
	}
	return v.View.Blocked(address)
}

// WHAT CAN'T BE READ IS NEVER A YES, AND CHANGES NOTHING. Each verb is asked again and
// again, and each time one more of its questions to the book is answered before the rest
// fails. Until all of them are, there is an error, and neither a change nor a word about
// the email with it. The same holds where one question alone fails: no later one hides it.
//
// Mutation: go on after an error in any of them.
func TestABookThatCantBeReadDecidesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(_ *testing.T, l func() book.Limits) Book { return New(l) })
	first := w.taken(tom, "maya")
	notice := w.notice(w.answered(first).ID, email.Notice{Why: mailtext.NoSuchAddress, To: tom.Address})
	in := w.accepted(w.take(fine(named(w.mail(tom, "maya"), first))))
	draft := w.written(w.draft(in))
	ready := w.written(w.draft(w.taken(eve, "ben")))
	w.check(ready, email.WordSend)
	tried := w.written(w.draft(w.taken(eve, "ben")))
	w.check(tried, email.WordSend)
	_, by := w.claim(tried)
	other := w.taken(eve, "ben")
	closing, writes := w.taken(tom, "maya"), w.draft(w.taken(tom, "maya"))
	coming := answers(w.mail(tom, "maya", "ben"), first)
	coming.Joins = w.look(coming).Joins
	postmaster := says(w.mail(eve, "ben"), email.WordSpam)
	postmaster.Postmaster = true
	judged := w.mail(outsider("new@fresh.example"), "ben") // of a new writer, and its word is in the book
	left := fine(judged)
	left.Gone = true
	w.take(left)
	w.stoppedAt("spam.example", "n1", "n2", "n3")
	for i := range 2 {
		w.take(says(w.mail(outsider(fmt.Sprintf("n%d@almost.example", i)), "ben"), email.WordSpam))
	}
	refused, third := w.mail(outsider("n4@spam.example"), "ben"), says(w.mail(outsider("n3@almost.example"), "ben"), email.WordSpam)

	var change book.Change
	var stands email.Standing
	for name, verb := range map[string]func(v book.View, l book.Limits) error{
		"look": func(v book.View, l book.Limits) (err error) { stands, err = book.Look(v, l, coming); return err },
		"look at what has its word": func(v book.View, l book.Limits) (err error) {
			stands, err = book.Look(v, l, again(judged))
			return err
		},
		"look at one that is shut out": func(v book.View, l book.Limits) (err error) {
			stands, err = book.Look(v, l, refused)
			return err
		},
		"take the last of three": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, third)
			return err
		},
		"take": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, fine(coming))
			return err
		},
		"take what is stopped": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, says(coming, email.WordSpam))
			return err
		},
		"take what is held": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, postmaster)
			return err
		},
		"take a line": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, ruled(coming, "macros"))
			return err
		},
		"take a notice": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Take(v, l, notice)
			return err
		},
		"returned": func(v book.View, _ book.Limits) (err error) {
			stands.ID, err = book.Returned(v, w.message(draft).Return)
			return err
		},
		"write": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Write(v, l, writes)
			return err
		},
		"write first": func(v book.View, l book.Limits) (err error) {
			change, stands, err = book.Write(v, l, w.unasked("maya", outsider("new@fresh.example")))
			return err
		},
		"close": func(v book.View, l book.Limits) (err error) {
			change, err = book.Close(v, l, closing.ID, true)
			return err
		},
		"due": func(v book.View, l book.Limits) error {
			due, err := book.Due(v, l, email.Ripe{States: email.States, Known: true, Most: 10})
			if err != nil && len(due) > 0 {
				t.Errorf("due: %d beside an error", len(due))
			}
			return err
		},
		"claim a check": func(v book.View, l book.Limits) (err error) {
			change, _, err = book.Claim(v, l, w.message(draft), "me")
			return err
		},
		"claim a try": func(v book.View, l book.Limits) (err error) {
			change, _, err = book.Claim(v, l, w.message(ready), "me")
			return err
		},
		"claim a try with a word of yesterday": func(v book.View, l book.Limits) (err error) {
			l.Now = l.Now.Add(25 * time.Hour)
			if change, _, err = book.Claim(v, l, w.message(ready), "me"); errors.Is(err, email.ErrLost) {
				return nil // It goes back to its check, which the change says.
			}
			return err
		},
		"end a day": func(v book.View, l book.Limits) (err error) {
			l.Now = l.Now.Add(25 * time.Hour)
			change, err = book.End(v, l, in.ID, "", email.Outcome{State: email.StateClosed})
			return err
		},
		"end a day with an answer that may leave": func(v book.View, l book.Limits) (err error) {
			l.Now = l.Now.Add(25 * time.Hour)
			change, err = book.End(v, l, w.message(ready).Answers, "", email.Outcome{State: email.StateClosed})
			return err
		},
		"ahead": func(v book.View, l book.Limits) (err error) {
			change, err = book.Ahead(v, l, tried, by)
			return err
		},
		"end a wake": func(v book.View, l book.Limits) (err error) {
			change, err = book.End(v, l, other.ID, "", email.Outcome{State: email.StateHanded})
			return err
		},
		"end a try": func(v book.View, l book.Limits) (err error) {
			change, err = book.End(v, l, tried, by, email.Outcome{State: email.StateDelivered})
			return err
		},
		"used": func(v book.View, l book.Limits) error {
			used, err := book.Used(v, l)
			if err != nil && len(used) > 0 {
				t.Errorf("used: %d beside an error", len(used))
			}
			return err
		},
		"delete": func(v book.View, l book.Limits) (err error) {
			rows, _ := view{w.book.(*twin)}.Rows(book.Pick{Column: book.ColumnAgent, Key: "maya"})
			change, err = book.Delete(v, email.Filter{Agent: "maya"}, rows)
			return err
		},
	} {
		asks := 0
		for _, once := range []bool{false, true} {
			for given := 0; !once || given < asks; given++ {
				if change, stands = (book.Change{}), (email.Standing{}); given > 200 {
					t.Fatalf("%s: it asks for ever", name)
				}
				err := verb(&failing{View: view{w.book.(*twin)}, left: given, once: once}, w.current())
				if err == nil && !once {
					asks = given
					break
				}
				if !errors.Is(err, errDown) {
					t.Errorf("%s: after %d answers, once %v, the error is %v", name, given, once, err)
				}
				if !change.Empty() || !reflect.DeepEqual(stands, email.Standing{}) {
					t.Errorf("%s: after %d answers, once %v, something is decided: %s, %d rows", name, given, once, words(stands), len(change.Rows))
				}
			}
		}
		if asks == 0 {
			t.Errorf("%s: it never asked the book", name)
		}
	}
}

// A store with indexes reads the rows in one column and holds only those to the filter. So
// that column has to hold every row the filter names.
func TestTheColumnOfAFilterHoldsAllThatItNames(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(_ *testing.T, l func() book.Limits) Book { return New(l) })
	first := w.taken(tom, "maya")
	w.answered(first)
	w.taken(eve, "ben")
	refused := w.take(says(w.mail(eve, "maya"), email.WordSpam))
	b := w.book.(*twin)
	v := view{b}
	for name, f := range map[string]email.Filter{
		"nothing":            {},
		"an id":              {ID: first.ID, Agent: "maya"},
		"a thread":           {Thread: first.Thread, Address: tom.Address},
		"a refusal":          {Ref: email.Ref(refused.ID)},
		"an address":         {Address: address("TOM@customer.example"), Agent: "maya"},
		"an agent":           {Agent: "maya", States: []email.State{email.StateRefused}},
		"an agent, nothing":  {Agent: "carl"},
		"what is older":      {Before: w.time().AddDate(0, 0, 1)},
		"the largest of all": {Largest: true},
	} {
		column, key := book.Where(v, f)
		named := b.named(f)
		if len(named) == 0 && name != "an agent, nothing" {
			t.Errorf("%s: the filter names no row, so this shows nothing", name)
		}
		if column == "" {
			if f.ID != uuid.Nil || f.Agent != "" || f.Ref != "" || f.Thread != uuid.Nil || !f.Address.IsZero() {
				t.Errorf("%s: no column for a filter that has one", name)
			}
			continue
		}
		for _, r := range named {
			if r.Key(column) != key {
				t.Errorf("%s: a row that it names is not in column %q", name, column)
			}
		}
	}
}
