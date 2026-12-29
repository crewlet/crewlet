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

// shares is how much of a limit each one is, the largest first, and which emails use it up. ONE MORE
// IS ONE MORE LINE: what is received, sent, stored and held for an answer counts in every share that
// it has and is held to each, and a row says by itself which those are.
//
// Strangers write from as many addresses as they like, so half is out of their reach. An agent answers
// by itself, and nobody at the company knows whom it has answered: so a quarter is out of every
// outsider's. Of the 200 emails a day that a company receives where it sets no budget (internal/config)
// it leaves fifty to its people and to what it listed. Nobody has measured the two.
var shares = []struct {
	share    Share
	whose    string
	part, of int64
	has      func(r Row) bool
}{
	{ShareAll, "everybody", 1, 1, func(Row) bool { return true }},
	// The email by which an agent begins a thread is the company's own, whoever gets it.
	{ShareOutsiders, "outsiders", 3, 4, func(r Row) bool { return r.Party.Who == email.WhoOutsider && r.Kind != email.KindFirst }},
	{ShareNew, "writers no agent has answered yet", 1, 2, func(r Row) bool { return r.New }},
}

// Shares is every [Share], the largest first.
func Shares() []Share {
	all := make([]Share, len(shares))
	for i, s := range shares {
		all[i] = s.share
	}
	return all
}

// SharesOf is what an email counts in, the largest first. rows are the email, and those that it is
// an answer to: it uses up what was theirs.
func SharesOf(rows ...Row) (its []Share) {
	for _, s := range shares {
		if slices.ContainsFunc(rows, s.has) {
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
	for _, s := range shares {
		if whole, is := strings.CutSuffix(name, s.share.Named("")); is && s.share != ShareAll {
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
		in := Row{Message: email.Message{Kind: email.KindMail, Party: email.Party{Who: p.Who}}, New: p.New}
		if slices.Contains(SharesOf(in), s) {
			n += p.Count
		}
	}
	return n
}
