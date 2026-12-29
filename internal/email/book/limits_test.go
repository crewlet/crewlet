package book_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/period"
)

// unread is a view that must not be asked.
type unread struct {
	book.View
	t *testing.T
}

func (v unread) Key(string) string {
	v.t.Error("the book was asked")
	return ""
}

// empty is a view of a book without an email.
type empty struct{ book.View }

func (empty) Rows(book.Pick) ([]book.Row, error) { return nil, nil }

// A LIMIT THAT NOBODY GAVE IS NOT ONE THAT NOBODY SET. The zero value of Limits has no
// ceiling, no clock and no room, and every verb refuses it, and each field that is missing,
// before it reads the book. So it does with a domain that is written in a second way, by the name
// of the field. THE END OF A STEP NEEDS THE CLOCK ALONE, whatever else is missing or wrong.
//
// Mutation: pass over the domain in Validate, or hold an end to more or to less than the clock.
func TestNoDecisionIsMadeWithoutItsLimits(t *testing.T) {
	t.Parallel()
	whole := book.Limits{Now: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC), Domain: "agents.example.com", Space: 1 << 30,
		Agent: func(string) (received, sent coord.Caps) { return nil, nil }, Agents: func() []string { return nil }}
	for i, p := range period.Periods {
		whole.Windows[i] = period.At(p, whole.Now, time.UTC)
	}
	if err := whole.Validate(); err != nil {
		t.Fatalf("with everything there: %v", err)
	}
	address, err := mailtext.ParseAddress("tom@customer.example")
	if err != nil {
		t.Fatal(err)
	}
	v, id := unread{t: t}, uuid.Max
	arrival := email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoOutsider, Address: address}}, With: "both",
		To: []email.Target{{Agent: "maya"}}, Kind: email.KindMail, Word: email.WordFine}
	verbs := map[string]func(l book.Limits) error{
		"look": func(l book.Limits) error { _, err := book.Look(v, l, arrival); return err },
		"take": func(l book.Limits) error { _, _, err := book.Take(v, l, arrival); return err },
		"write": func(l book.Limits) error {
			_, _, err := book.Write(v, l, email.Draft{ID: id, Agent: "maya"})
			return err
		},
		"close": func(l book.Limits) error { _, err := book.Close(v, l, id, false); return err },
		"due":   func(l book.Limits) error { _, err := book.Due(v, l, email.Ripe{Most: 1}); return err },
		"claim": func(l book.Limits) error { _, _, err := book.Claim(v, l, email.Message{ID: id}, "a"); return err },
		"ahead": func(l book.Limits) error { _, err := book.Ahead(v, l, id, "a"); return err },
		"used":  func(l book.Limits) error { _, err := book.Used(v, l); return err },
	}
	// ends is whether an end gets as far as the book, which says that there is no such email.
	ends := func(l book.Limits) bool {
		_, err := book.End(empty{}, l, id, "a", email.Outcome{})
		return errors.Is(err, email.ErrLost)
	}
	for missing, without := range map[string]func(l *book.Limits){
		"everything":           func(l *book.Limits) { *l = book.Limits{} },
		"the clock":            func(l *book.Limits) { l.Now = time.Time{} },
		"the windows":          func(l *book.Limits) { l.Windows = coord.Windows{} },
		"an agent's ceilings":  func(l *book.Limits) { l.Agent = nil },
		"the agents":           func(l *book.Limits) { l.Agents = nil },
		"a ceiling above zero": func(l *book.Limits) { l.Received = coord.Caps{period.Day: 0} },
		"a period":             func(l *book.Limits) { l.Sent = coord.Caps{"year": 5} },
	} {
		l := whole
		without(&l)
		for name, verb := range verbs {
			if err := verb(l); err == nil || errors.Is(err, email.ErrLost) {
				t.Errorf("%s without %s: %v", name, missing, err)
			}
		}
		if ends(l) == l.Now.IsZero() {
			t.Errorf("an end without %s gets as far as the book: %t", missing, ends(l))
		}
	}
	for _, domain := range []string{"Agents.Example.com", "agents.example.com.", "agents", " "} {
		l := whole
		l.Domain = domain
		for name, verb := range verbs {
			if err := verb(l); err == nil || !strings.Contains(err.Error(), "Limits.Domain") {
				t.Errorf("%s with the domain %q: %v, want it refused by its name", name, domain, err)
			}
		}
		if !ends(l) {
			t.Errorf("an end with the domain %q doesn't get as far as the book", domain)
		}
	}
	nowhere, unsized := whole, whole
	nowhere.Domain, unsized.Space = "", 0
	for _, name := range []string{"look", "take", "write", "claim"} {
		if err := verbs[name](nowhere); err == nil || errors.Is(err, email.ErrLost) {
			t.Errorf("%s without a domain that an email of ours could be from: %v", name, err)
		}
	}
	for _, name := range []string{"look", "take", "write", "close", "due", "claim", "ahead", "used"} {
		if err := verbs[name](unsized); err == nil || errors.Is(err, email.ErrLost) {
			t.Errorf("%s without the space: %v", name, err)
		}
	}
	if !ends(book.Limits{Now: whole.Now}) {
		t.Error("an end with the clock alone doesn't get as far as the book")
	}
}
