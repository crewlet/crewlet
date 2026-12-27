package mailcheck

import (
	"fmt"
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
	markCopied  = markOpen + "copied from their email, %d words:" + markShut
	markCut     = markOpen + "copied from their email, %d words, the first %d of them:" + markShut
	markCopyEnd = markOpen + "end of the copy" + markShut
	markLeftOut = markOpen + "their words" + markShut
)

const (
	// inARow is how many words in a row make a passage that one text has from another. arXiv
	// takes seven to find copied text, since shorter ones are phrases that everybody uses
	// (arXiv:1412.2716, appendix A). An email has one of seven words too: "I look forward to
	// hearing from you".
	inARow = 8
	// maxCopied is how many words of such a passage the check is shown: two sentences of
	// twenty, as an answer repeats them. Nobody has to read more of it to see what the
	// agent does, and more would be an email of the other side's inside ours.
	maxCopied = 40
)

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

// rows are all the runs of [inARow] words in some texts.
type rows map[string]bool

// remarks are what the program that made a reading copy says in it, among the words of the
// writer (internal/email/mailread).
var remarks = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(markOpen + "[^" + markShut + "]*" + markShut)
})

// rowsIn are the rows of an email that came in. A link's address stands between the words
// of its sentence there, and whoever copies the sentence leaves it out.
func rowsIn(reading string) rows {
	r := rows{}
	for _, text := range []string{reading, remarks().ReplaceAllString(reading, " ")} {
		all := words(text)
		for i := range all {
			if row := rowOf(all[i:]); row != nil {
				r[keyOf(row)] = true
			}
		}
	}
	return r
}

// rowOf is the row that all begins with, or nothing where too few words are left for one.
func rowOf(all []word) []word {
	halves := 0
	for i, w := range all {
		if halves += w.halves; halves >= 2*inARow {
			return all[:i+1]
		}
	}
	return nil
}

func keyOf(row []word) string {
	keys := make([]string, len(row))
	for i, w := range row {
		keys[i] = w.key
	}
	return strings.Join(keys, " ")
}

// copied are the passages of a text that stand in the email which the rows are of.
func (r rows) copied(text string) [][]word {
	if len(r) == 0 {
		return nil
	}
	var found [][]word
	all := words(text)
	from, to := 0, -1 // of the last passage
	for i := range all {
		row := rowOf(all[i:])
		if row == nil {
			break
		}
		if !r[keyOf(row)] {
			continue
		}
		if i > to {
			from, found = i, append(found, nil)
		}
		to = i + len(row)
		found[len(found)-1] = all[from:to]
	}
	return found
}

// without is a text with a remark in place of each such passage.
func (r rows) without(text string) string {
	var edits []edit
	for _, p := range r.copied(text) {
		edits = append(edits, edit{span{p[0].from, p[len(p)-1].to}, markLeftOut})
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
	var copies, addresses []span
	for _, p := range theirs.copied(text) {
		from, to := p[0].from, p[len(p)-1].to
		size, shown, end := 0, 0, to
		for _, w := range p {
			if size += w.halves; size <= 2*maxCopied {
				shown, end = size, w.to
			}
		}
		opening := fmt.Sprintf(markCopied, size/2)
		if shown < size {
			opening = fmt.Sprintf(markCut, size/2, shown/2)
		}
		copies = append(copies, span{from, to})
		edits = append(edits, edit{span{from, from}, opening + " "}, edit{span{end, to}, " " + markCopyEnd})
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
