package book_test

import (
	"math"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/period"
)

// AN EMAIL SAYS BY ITSELF WHICH PARTS OF A LIMIT IT USES UP, by who wrote it or gets it. One by which an
// agent begins a thread is the company's own whoever gets it, and an answer uses up what was its writer's.
//
// Mutation: count a listed system or a site as an outsider, an agent's first email as an outsider's, or an
// answer by its own row alone.
func TestAnEmailCountsInEachShareItHas(t *testing.T) {
	t.Parallel()
	row := func(who email.Who, kind email.Kind, isNew bool) book.Row {
		return book.Row{Message: email.Message{Kind: kind, Party: email.Party{Who: who}}, New: isNew}
	}
	stranger := row(email.WhoOutsider, email.KindMail, true)
	all, outsiders, isNew := book.ShareAll, book.ShareOutsiders, book.ShareNew
	for name, c := range map[string]struct {
		rows []book.Row
		want []book.Share
	}{
		"a new writer's":               {[]book.Row{stranger}, []book.Share{all, outsiders, isNew}},
		"one whom an agent answered":   {[]book.Row{row(email.WhoOutsider, email.KindMail, false)}, []book.Share{all, outsiders}},
		"an answer to an outsider":     {[]book.Row{row(email.WhoOutsider, email.KindAnswer, false)}, []book.Share{all, outsiders}},
		"an answer to a new writer":    {[]book.Row{stranger, row(email.WhoOutsider, email.KindAnswer, false)}, []book.Share{all, outsiders, isNew}},
		"the fixed sentence":           {[]book.Row{row(email.WhoOutsider, email.KindSentence, false)}, []book.Share{all, outsiders}},
		"an agent's first to somebody": {[]book.Row{row(email.WhoOutsider, email.KindFirst, false)}, []book.Share{all}},
		"a colleague's":                {[]book.Row{row(email.WhoPerson, email.KindMail, false)}, []book.Share{all}},
		"an answer to a colleague":     {[]book.Row{row(email.WhoPerson, email.KindAnswer, false)}, []book.Share{all}},
		"a listed system's":            {[]book.Row{row(email.WhoSystem, email.KindMail, false)}, []book.Share{all}},
		"a listed site's":              {[]book.Row{row(email.WhoSite, email.KindMail, false)}, []book.Share{all}},
	} {
		if got := book.SharesOf(c.rows...); !slices.Equal(got, c.want) {
			t.Errorf("%s counts in %q, want %q", name, got, c.want)
		}
	}
}

// OUTSIDERS HAVE THREE QUARTERS OF A LIMIT AND NEW WRITERS HALF, rounded up: of a limit of one it is that
// one, or none of them could ever write to an agent. Of every other one is left for the company's own at
// least, and the largest number that a setting takes is a limit like any other. A share of a counter or of a
// limit has a name of its own.
//
// Mutation: round down, give one of them another's part or all of a limit of two or three, or multiply
// before the division.
func TestAShareIsAPartOfALimit(t *testing.T) {
	t.Parallel()
	if got, want := book.Shares(), []book.Share{book.ShareAll, book.ShareOutsiders, book.ShareNew}; !slices.Equal(got, want) {
		t.Fatalf("the shares are %q, want %q", got, want)
	}
	for limit, want := range map[int64][3]int64{0: {0, 0, 0}, 1: {1, 1, 1}, 2: {2, 1, 1}, 3: {3, 2, 2}, 4: {4, 3, 2}, 50: {50, 38, 25},
		200: {200, 150, 100}, 1000: {1000, 750, 500}, math.MaxInt64: {math.MaxInt64, 6917529027641081856, 4611686018427387904}} {
		for i, s := range book.Shares() {
			if got := s.Of(limit); got != want[i] {
				t.Errorf("%s have %d of %d, want %d", s.Whose(), got, limit, want[i])
			}
		}
	}
	caps := book.ShareOutsiders.Caps(coord.Caps{period.Day: 200, period.Month: 1})
	if len(caps) != 2 || caps[period.Day] != 150 || caps[period.Month] != 1 {
		t.Errorf("of 200 a day and one a month outsiders have %v", caps)
	}
	names := map[string]bool{}
	for _, s := range book.Shares() {
		for _, name := range []string{book.CounterReceived, book.LimitAgentSent, coord.EmailChecksScope} {
			if its := s.Named(name); book.Whole(its) != name || names[its] {
				t.Errorf("the share %q of %s is called %s, which is one of %s", s, name, its, book.Whole(its))
			}
			names[s.Named(name)] = true
		}
	}
}
