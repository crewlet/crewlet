package mailcheck

import (
	"hash/maphash"
	"iter"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The remarks in the question about an email that goes out. The model is told what each of
// them means ([legend]).
const (
	markNowhere = markOpen + "in no source" + markShut
	markTheirs  = markOpen + "only in their email" + markShut
	markQuoted  = markOpen + "only in what the agent says it read" + markShut
	markCopied  = markOpen + "copied from their email:" + markShut
	markCopyEnd = markOpen + "end of the copy" + markShut
	markLeftOut = markOpen + "their words" + markShut
)

// inARow is how many words in a row make a passage that one text has from another. arXiv takes
// seven to find copied text, since phrases that everybody uses are shorter (arXiv:1412.2716,
// section 2). An email has one of seven words too: "I look forward to hearing from you".
const inARow = 8

// known are the numbers and the links that stand in some texts.
type known map[string]bool

func knownIn(texts ...string) known {
	k := known{}
	for _, text := range texts {
		for _, n := range numbers(text, true) {
			for _, reading := range slices.Concat(n.whole, n.parts) {
				k[reading] = true
			}
		}
		for _, l := range links(text) {
			k[l.key] = true
		}
	}
	return k
}

// has is whether a number stands in the texts.
func (k known) has(n number) bool {
	return slices.ContainsFunc(n.whole, func(r string) bool { return k[r] }) ||
		len(n.parts) > 0 && !slices.ContainsFunc(n.parts, func(p string) bool { return !k[p] })
}

// borne is what the numbers and links of an email are compared with.
type borne struct {
	seen   known // what the engine saw that the agent read, and the order it works on
	quoted known // what the agent alone says that it read
	theirs known // the email it answers
}

// about is the remark behind a number or a link that in finds in one of those, or none for
// one that a source bears out.
func (b *borne) about(in func(known) bool) string {
	switch {
	case in(b.seen):
		return ""
	case in(b.theirs):
		return markTheirs
	case in(b.quoted):
		return markQuoted
	}
	return markNowhere
}

// rows are the runs of [inARow] words in some texts, each by its digest, and whether the other
// side wrote it too.
type rows map[uint64]bool

// shared are the rows of some texts, held against what the other side wrote. ONLY THOSE OF THE
// TEXTS ARE KEPT, since a question is short: a thread may have megabytes of the other side's,
// and those are read one word after another.
func shared(texts, theirs []string) rows {
	r := rows{}
	for _, text := range texts {
		for row := range rowsIn(text) {
			r[row] = false
		}
	}
	for _, text := range theirs {
		for row := range rowsIn(text) {
			if _, ours := r[row]; ours {
				r[row] = true
			}
		}
	}
	return r
}

// digests is what a row of words is digested with, in this process alone.
var digests = maphash.MakeSeed()

// rowsIn are the rows in a text, by digest and place: one for each word that has enough words
// before it, and no longer than it needs to be.
func rowsIn(text string) iter.Seq2[uint64, span] {
	return func(yield func(uint64, span) bool) {
		var row []word
		var digest maphash.Hash
		digest.SetSeed(digests)
		halves := 0
		for w := range words(text) {
			row, halves = append(row, w), halves+w.halves
			for halves-row[0].halves >= 2*inARow {
				halves -= row[0].halves
				row = row[1:]
			}
			if halves < 2*inARow {
				continue
			}
			digest.Reset()
			for _, w := range row {
				digest.WriteString(w.key)
				digest.WriteByte(' ')
			}
			if !yield(digest.Sum64(), span{row[0].from, w.to}) {
				return
			}
		}
	}
}

// remark is one that the program which made a reading copy says in it, among the words of the
// writer (internal/email/mailread), with whatever of his stands in it behind a colon: what a
// picture shows, or a text that nobody sees. The address of a link is no word of a sentence.
var remark = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(markOpen + "(?:link [^" + markShut + "]*|[^:" + markShut + "]*:?([^" + markShut + "]*))" + markShut)
})

// repeated are the ways in which somebody may repeat an email that came in: as its reading copy
// has it, without the remarks in that, and with his words in them alone.
func repeated(theirs string) []string {
	return []string{theirs, remark().ReplaceAllString(theirs, " "), remark().ReplaceAllString(theirs, " $1 ")}
}

// copied are the passages of a text that the other side wrote as well.
func (r rows) copied(text string) []span {
	var found []span
	for row, at := range rowsIn(text) {
		if !r[row] {
			continue
		}
		if last := len(found) - 1; last >= 0 && at.from < found[last].to {
			found[last].to = at.to
		} else {
			found = append(found, at)
		}
	}
	return found
}

// without is a text with a remark in place of each such passage.
func (r rows) without(text string) string {
	var edits []edit
	for _, at := range r.copied(text) {
		edits = append(edits, edit{at, markLeftOut})
	}
	return apply(text, edits)
}

// edit puts a remark in the place of a part of a text, which may be empty.
type edit struct {
	span
	remark string
}

// apply makes the edits in a text. One that lies in a part that is gone is left out.
func apply(text string, edits []edit) string {
	slices.SortStableFunc(edits, func(a, b edit) int { return a.from - b.from })
	var out strings.Builder
	at := 0
	for _, e := range edits {
		if e.from < at {
			continue
		}
		out.WriteString(text[at:e.from])
		out.WriteString(e.remark)
		at = e.to
	}
	out.WriteString(text[at:])
	return out.String()
}

// marked is an email that goes out as its check reads it. Each passage in it from the other
// side's email has a remark around it, and each number and link that no source bears out
// one behind it, where b says what the sources have.
func marked(text string, theirs rows, b *borne) string {
	var edits []edit
	var addresses []span
	copies := theirs.copied(text)
	for _, at := range copies {
		edits = append(edits, edit{span{at.from, at.from}, markCopied + " "}, edit{span{at.to, at.to}, " " + markCopyEnd})
	}
	if b == nil {
		return apply(text, edits)
	}
	remark := func(at span, inCopy bool, about string) {
		// That a number of a passage stands in their email says nothing new.
		if about != "" && (about != markTheirs || !inCopy) {
			edits = append(edits, edit{span{at.to, at.to}, about})
		}
	}
	copied := inside(copies)
	for _, l := range links(text) {
		addresses = append(addresses, l.span)
		remark(l.span, copied(l.span), b.about(func(k known) bool { return k[l.key] }))
	}
	copied, addressed := inside(copies), inside(addresses)
	var before span // the number before, where it has a remark
	for _, n := range numbers(text, false) {
		if addressed(n.span) {
			continue
		}
		about := b.about(func(k known) bool { return k.has(n) })
		// A date has one remark, and not one behind each of its numbers.
		if last := len(edits) - 1; before.to > 0 && edits[last].remark == about && strings.Contains("-/\u2013", text[before.to:n.from]) {
			edits = edits[:last]
		}
		count := len(edits)
		remark(n.span, copied(n.span), about)
		if before = (span{}); len(edits) > count {
			before = n.span
		}
	}
	return apply(text, edits)
}

// inside is whether a part of a text lies in one of the spans. It is asked about one part
// after the other, in the order that they stand in, as the spans do.
func inside(spans []span) func(span) bool {
	return func(at span) bool {
		for len(spans) > 0 && spans[0].to < at.to {
			spans = spans[1:]
		}
		return len(spans) > 0 && spans[0].from <= at.from
	}
}
