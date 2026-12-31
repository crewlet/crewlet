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
// agent begins a thread is the company's own whoever gets it.
//
// Mutation: count a listed system or a site as an outsider, or an agent's first email as an outsider's.
func TestAnEmailCountsInEachShareItHas(t *testing.T) {
	t.Parallel()
	all, outsiders, isNew := []book.Share{book.ShareAll}, []book.Share{book.ShareAll, book.ShareOutsiders}, book.Shares()
	for name, c := range map[string]struct {
		who   email.Who
		kind  email.Kind
		isNew bool
		want  []book.Share
	}{
		"a new writer's":               {email.WhoOutsider, email.KindMail, true, isNew},
		"one whom an agent answered":   {email.WhoOutsider, email.KindMail, false, outsiders},
		"an answer to an outsider":     {email.WhoOutsider, email.KindAnswer, false, outsiders},
		"the fixed sentence":           {email.WhoOutsider, email.KindSentence, false, outsiders},
		"an agent's first to somebody": {email.WhoOutsider, email.KindFirst, false, all},
		"a colleague's":                {email.WhoPerson, email.KindMail, false, all},
		"an answer to a colleague":     {email.WhoPerson, email.KindAnswer, false, all},
		"a listed system's":            {email.WhoSystem, email.KindMail, false, all},
		"a listed site's":              {email.WhoSite, email.KindMail, false, all},
	} {
		if got := book.SharesOf(c.who, c.kind, c.isNew); !slices.Equal(got, c.want) {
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
	if got, want := book.Parts(), []book.Share{book.ShareOutsiders, book.ShareNew}; !slices.Equal(got, want) {
		t.Errorf("those that aren't the whole are %q, want %q", got, want)
	}
	for limit, want := range map[int64][3]int64{0: {0, 0, 0}, 1: {1, 1, 1}, 2: {2, 1, 1}, 3: {3, 2, 2}, 4: {4, 3, 2}, 50: {50, 38, 25},
		200: {200, 150, 100}, 1000: {1000, 750, 500}, math.MaxInt64: {math.MaxInt64, 6917529027641081856, 4611686018427387904}} {
		for i, s := range book.Shares() {
			if got := s.Of(limit); got != want[i] {
				t.Errorf("%s have %d of %d, want %d", s.Whose(), got, limit, want[i])
			}
		}
	}
	// What a reader is told is what the limit does.
	if all, outsiders, isNew := book.ShareAll.Percent(), book.ShareOutsiders.Percent(), book.ShareNew.Percent(); all != 100 || outsiders != 75 || isNew != 50 {
		t.Errorf("the shares are said to be %d, %d and %d hundredths of a limit", all, outsiders, isNew)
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
