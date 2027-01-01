package mailcheck

import (
	"hash/maphash"
	"iter"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// The remarks in the question about an email that goes out. The model is told what each of
// them means ([ruleOut], [numbersOut]).
const (
	markNowhere = markOpen + "in no source" + markShut
	markTheirs  = markOpen + "only in their email" + markShut
	markAgain   = markOpen + "read, but in their words" + markShut
	markQuoted  = markOpen + "only in what the agent says it read" + markShut
	markCopied  = markOpen + "copied from their email:" + markShut
	markCopyEnd = markOpen + "end of the copy" + markShut
	markLeftOut = markOpen + "their words" + markShut
	markUnseen  = markOpen + "signs that nobody sees: %d" + markShut
	// markTo stands before the address that the agent chose ([choseOut]).
	markTo = markOpen + "to" + markShut + " "
)

// inARow is how many words in a row make a passage that one text has from another. arXiv takes
// seven to find copied text, since phrases that everybody uses are shorter (arXiv:1412.2716,
// section 2). An email has one of seven words too: "I look forward to hearing from you".
const inARow = 8

// borne is what the numbers and links of an email are compared with.
type borne struct {
	seen   known // the order, and what the engine saw that the agent read, but for their words
	again  known // the same with their words, which a tool gave back or a page has too
	theirs known // the email it answers, and one that came with the order
	// what the agent itself had said before it got the order, and what it alone says that it read
	proposed, quoted known
}

// about is the remark behind a number or a link that in finds in one of those, or none for
// one that a source bears out.
func (b *borne) about(in func(known) bool) string {
	switch {
	case in(b.seen):
		return ""
	case in(b.again):
		return markAgain
	case in(b.theirs):
		return markTheirs
	case in(b.proposed), in(b.quoted):
		return markQuoted
	}
	return markNowhere
}

// links are those of an email. The address that its agent chose is one, whatever signs it has.
func (b *borne) links(text string) []mailtext.Link {
	links := mailtext.Links(text)
	rest, isChosen := strings.CutPrefix(text, markTo)
	if !isChosen {
		return links
	}
	address, _, _ := strings.Cut(rest, "\n")
	to := mailtext.Link{From: len(markTo), To: len(markTo) + len(address), Key: b.seen.to.Key()}
	return append([]mailtext.Link{to}, slices.DeleteFunc(links, func(l mailtext.Link) bool { return l.From < to.To })...)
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

// digests is what a row of words and a link are digested with, in this process alone.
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
				row = slices.Delete(row, 0, 1)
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

// apply makes the edits in a text, none of which lies in the part of another.
func apply(text string, edits []edit) string {
	slices.SortStableFunc(edits, func(a, b edit) int { return a.from - b.from })
	var out strings.Builder
	at := 0
	for _, e := range edits {
		out.WriteString(text[at:e.from] + e.remark)
		at = e.to
	}
	return out.String() + text[at:]
}

// marked is an email that goes out as its check reads it, which is all of it. Each passage from
// the other side's email has a remark around it, and each number and link that no source bears
// out one behind it, where b says what the sources have.
func marked(text string, theirs rows, b *borne) string {
	var edits []edit
	if b != nil {
		at := 0
		for _, l := range append(b.links(text), mailtext.Link{From: len(text), To: len(text)}) {
			for n := range numbers(text[at:l.From]) {
				edits = append(edits, edit{span{at + n.to, at + n.to}, b.about(func(k known) bool { return k.has(n) })})
			}
			if l.Key != "" { // a number in an address is the address's
				edits = append(edits, edit{span{l.To, l.To}, b.about(func(k known) bool { return k.keys[l.Key] })})
			}
			at = l.To
		}
	}
	for _, at := range theirs.copied(text) {
		edits = append(edits, edit{span{at.from, at.from}, markCopied + " "}, edit{span{at.to, at.to}, " " + markCopyEnd})
	}
	return apply(text, edits)
}
