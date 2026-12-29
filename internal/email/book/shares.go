package book

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
)

// Share is a part of a limit that some of those who write can use up together. What is beyond it
// they never get, however many they are: it is there for everybody else.
type Share string

// The shares.
const (
	// ShareAll is the whole limit, and everybody has it.
	ShareAll Share = ""
	// ShareOutsiders is for all outsiders together, answered or not.
	ShareOutsiders Share = "outsiders"
	// ShareNew is for those of them whom no agent had answered when they wrote.
	ShareNew Share = "new"
)

// shares is how much of a limit each one is, the largest first, and which emails use it up: by who writes
// or gets them, by their kind, and by whether he was new. A place that is held and an email that isn't in
// the book yet say no more of themselves, so ONE MORE THAT GOES BY THESE THREE IS ONE MORE LINE: what is
// received, sent, stored and held for an answer counts in every share it has and is held to each.
//
// Strangers write from as many addresses as they like, so half is out of their reach. An agent answers
// by itself, and nobody at the company knows whom it has answered: so a quarter is out of every
// outsider's. Of the 200 emails a day that a company receives where it sets no budget (internal/config)
// it leaves fifty to its people and to what it listed. Nobody has measured the two.
var shares = []struct {
	share    Share
	whose    string
	part, of int64
	has      func(who email.Who, kind email.Kind, isNew bool) bool
}{
	{ShareAll, "everybody", 1, 1, func(email.Who, email.Kind, bool) bool { return true }},
	// The email by which an agent begins a thread is the company's own, whoever gets it.
	{ShareOutsiders, "outsiders", 3, 4, func(who email.Who, kind email.Kind, _ bool) bool {
		return who == email.WhoOutsider && kind != email.KindFirst
	}},
	{ShareNew, "writers no agent has answered yet", 1, 2, func(_ email.Who, _ email.Kind, isNew bool) bool { return isNew }},
}

// Shares is every [Share], the largest first.
func Shares() []Share {
	all := make([]Share, len(shares))
	for i, s := range shares {
		all[i] = s.share
	}
	return all
}

// Parts is every [Share] but the whole, the largest first.
func Parts() []Share { return Shares()[1:] }

// SharesOf is what an email of this kind counts in, from or to who, the largest first. isNew is whether
// no agent had answered its writer when he wrote.
func SharesOf(who email.Who, kind email.Kind, isNew bool) []Share {
	return sharesOf(Row{Message: email.Message{Kind: kind, Party: email.Party{Who: who}}, New: isNew})
}

// sharesOf is [SharesOf] for an email in the book, and for one that is an answer to others, which uses up
// what was theirs: rows are itself and those.
func sharesOf(rows ...Row) (its []Share) {
	for _, s := range shares {
		if slices.ContainsFunc(rows, func(r Row) bool { return s.has(r.Party.Who, r.Kind, r.New) }) {
			its = append(its, s.share)
		}
	}
	return its
}

// Whose says in words who has the share.
func (s Share) Whose() string {
	for _, o := range shares {
		if o.share == s {
			return o.whose
		}
	}
	return ""
}

// Named is what the counter or the limit called name is called for this share of it.
func (s Share) Named(name string) string {
	if s == ShareAll {
		return name
	}
	return name + "_" + string(s)
}

// Whole is the counter or the limit that name is a share of, by its own name.
func Whole(name string) string {
	for _, s := range Parts() {
		if whole, is := strings.CutSuffix(name, s.Named("")); is {
			return whole
		}
	}
	return name
}

// Of is how much of a limit of n the share is. ROUNDED UP, so that of a budget of one email a day it
// is that one, and not a door that is shut to them. Of any other a part leaves one at least, which is
// what it is for.
func (s Share) Of(n int64) int64 {
	for _, o := range shares {
		if o.share != s {
			continue
		}
		its := partOf(n, o.part, o.of)
		if its == n && n > 1 && o.part < o.of {
			its--
		}
		return its
	}
	return 0
}

// Percent is the share's part of a limit in hundredths, for whoever is told of it.
func (s Share) Percent() int { return int(s.Of(100)) }

// partOf is so many parts of n, of the of parts that it has, rounded up. Any n that a setting can have
// has its part: whoever wants a limit out of the way writes the largest number there is.
func partOf(n, parts, of int64) int64 { return n/of*parts + (n%of*parts+of-1)/of }

// Caps is caps for the share alone.
func (s Share) Caps(caps coord.Caps) coord.Caps {
	its := make(coord.Caps, len(caps))
	for p, ceiling := range caps {
		its[p] = int(s.Of(int64(ceiling)))
	}
	return its
}

// among is how many of held have the share.
func (s Share) among(held []Places) (n int) {
	for _, p := range held {
		if slices.Contains(SharesOf(p.Who, email.KindMail, p.New), s) {
			n += p.Count
		}
	}
	return n
}
