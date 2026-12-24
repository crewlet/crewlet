package textindex

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Shown is what a hit shows of the document it found ([Show]).
type Shown struct {
	// Snippet is the window of the text that shows the most of the query.
	Snippet string

	// Matched is what the query matched in the title and the text, as they
	// write it, each once whatever its case: a word in the form written
	// ("Deployed" for a search of "deploy"), a name typed whole, or a stretch of
	// a script written without spaces. It is what a reader marks in them.
	Matched []string
}

// maxMatched bounds [Shown.Matched]: the title's first, then the text's in
// reading order. Sixty-four: eight words, the most a search is asked with
// (search_knowledge's `query`), in eight forms each, more than English has.
const maxMatched = 64

// maxMatchedBytes bounds one of [Shown.Matched]. 256: four times the longest
// word or name ([MaxTermLength]), whose letters take up to four times the bytes
// they are folded to. Past it is a blob whose opening matched, or one character
// written a hundred times.
const maxMatchedBytes = 4 * MaxTermLength

// Show reads a document for the terms of a query ([QueryTerms]) and answers what
// its hit shows, the snippet cut to limit bytes.
//
// THE SNIPPET IS THE WINDOW THAT SHOWS THE MOST OF THE QUERY, the first of those
// that show as much. Each term counts once, and for less the more often the text
// holds it, so what is written once in it is shown before what is on its every
// line. A third of the window leads up to the first of them. A text that holds
// none, of a document found by its title, keeps its opening.
//
// The limit is in bytes, a budget against a prompt billed in bytes on the wire.
func Show(title, text string, query []QueryTerm, limit int) Shown {
	terms := make([]string, len(query))
	for i, q := range query {
		terms[i] = q.Term
	}
	asked := want(terms)
	text = oneLine(text)
	held := asked.stretches(text)
	var shown Shown
	written := map[string]bool{}
	shown.Matched = asWritten(nil, written, title, asked.stretches(title))
	shown.Matched = asWritten(shown.Matched, written, text, held)
	var at stretch
	if best := mostShown(held, len(asked.terms), limit); best >= 0 {
		at = held[best]
	}
	shown.Snippet = window(text, at.from, at.to, limit)
	return shown
}

// SnippetFrom is a snippet of body, cut as [Show] cuts one, centred on the word
// first finds: first is handed body as the snippet is cut from it, its
// whitespace folded to single spaces, and answers the byte offset of the word to
// centre on in that, or -1 for none, which keeps the body's opening, as does an
// offset past the folded body's end: a caller that mistook which text it was
// handed loses the centring, never the answer.
//
// FOR A CALLER THAT DECIDED ITS HIT ON LESS THAN EVERY WORD OF THE BODY (the
// words a redaction leaves between its markers, [Reading.FindIn]), so the
// snippet shows the word the hit was found by, and not the same letters in a
// marker (`token` in `[REDACTED:github-token]`).
func SnippetFrom(body string, limit int, first func(folded string) int) string {
	body = oneLine(body)
	if len(body) <= limit {
		return body
	}
	from, to := 0, 0
	if at := first(body); at > 0 && at < len(body) {
		from, to = at, endOfWord(body, at)
	}
	return window(body, from, to, limit)
}

// oneLine is text with every run of white space in it folded to one space, and
// none at its ends. Word by word into one buffer: a list of the words first
// ([strings.Fields]) takes nineteen times the memory of a page.
func oneLine(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	for word := range strings.FieldsSeq(text) {
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(word)
	}
	return out.String()
}

// A stretch is a term of a query where a text holds it: the bytes it is written
// in, and which term it is.
type stretch struct{ from, to, term int }

// stretches is every place text holds one of the terms, as a ranked search reads
// it, in reading order, the longest of those that begin together first.
func (w *wanted) stretches(text string) []stretch {
	var out []stretch
	eachTerm(text, func(form []byte, at int) {
		if i := w.find(form); i >= 0 {
			out = append(out, stretch{from: at, to: endOfWord(text, at), term: i})
		}
	}, func(name []byte, from, to int) {
		if i := slices.IndexFunc(w.terms, func(term string) bool { return term == string(name) }); i >= 0 {
			out = append(out, stretch{from: from, to: to, term: i})
		}
	})
	slices.SortFunc(out, func(a, b stretch) int { return cmp.Or(a.from-b.from, b.to-a.to) })
	return out
}

// endOfWord is where the word a [wordReader] reads at the byte at ends. All of
// it, though its term is its first [MaxTermLength] bytes.
func endOfWord(text string, at int) int {
	first, _ := utf8.DecodeRuneInString(text[at:])
	is, left := kindOf(first), len(text)
	if is == unspaced {
		left = 2
	}
	for i, c := range text[at:] {
		switch kindOf(c) {
		case mark:
		case is:
			if left--; left < 0 {
				return at + i
			}
		default:
			return at + i
		}
	}
	return len(text)
}

// mostShown is the stretch the snippet of [Show] leads up to, an index into in,
// or -1 where the text holds none of the terms.
func mostShown(in []stretch, terms, limit int) int {
	times, seen := make([]int, terms), make([]int, terms)
	for _, s := range in {
		times[s.term]++
	}
	best, most := -1, 0.0
	for i, first := range in {
		end := max(0, first.from-limit/3) + limit
		shows := 0.0
		for _, s := range in[i:] {
			if s.from >= end {
				break
			}
			if s.to <= end && seen[s.term] != i+1 {
				seen[s.term] = i + 1
				shows += 1 / float64(times[s.term])
			}
		}
		// MORE BY MORE THAN A ROUNDING, or two windows that show the same terms
		// in another order would not be equal.
		if best < 0 || shows > most+1e-9 {
			best, most = i, shows
		}
	}
	return best
}

// asWritten adds to out what text writes in its stretches in, leaving out what
// is written already. Those that run into one another are one: a name and its
// words, or the pairs of a phrase in Chinese.
func asWritten(out []string, written map[string]bool, text string, in []stretch) []string {
	for i := 0; i < len(in) && len(out) < maxMatched; {
		from, to := in[i].from, in[i].to
		for i++; i < len(in) && in[i].from < to && in[i].to-from <= maxMatchedBytes; i++ {
			to = max(to, in[i].to)
		}
		if to-from > maxMatchedBytes {
			continue
		}
		if key := caseless(text[from:to]); !written[key] {
			written[key] = true
			out = append(out, text[from:to])
		}
	}
	return out
}

// caseless is text with each letter as the first of its cases, so two texts are
// the same in it where a browser's pattern that ignores case finds one by the
// other. [strings.ToLower] says more are: it makes Turkish "İ" an "i", which such
// a pattern does not, and "iş" would go unnamed and unmarked beside "İş".
func caseless(text string) string {
	return strings.Map(func(c rune) rune {
		first := c
		for other := unicode.SimpleFold(c); other != c; other = unicode.SimpleFold(other) {
			first = min(first, other)
		}
		return first
	}, text)
}

// window is the limit bytes of text around its bytes from to to, or its opening
// where from is 0. An end that text was cut at is moved to the nearest place a
// word is not cut in two, never into from to to, and marked with an ellipsis.
func window(text string, from, to, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	start := min(max(0, from-limit/3), len(text)-limit)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	end := min(start+limit, len(text))
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	opening, closing := "", ""
	if start > 0 {
		opening, start = "…", cutAfter(text, start, from)
	}
	if end < len(text) {
		closing, end = "…", cutBefore(text, end, max(to, start+1))
	}
	shown := strings.TrimSpace(text[start:end])
	if shown == "" {
		return ""
	}
	return opening + shown + closing
}

// cutAfter is the first place from at to last that text can be cut at ([cuts]),
// or at where there is none.
func cutAfter(text string, at, last int) int {
	before, _ := utf8.DecodeLastRuneInString(text[:at])
	for i, c := range text[at:] {
		if at+i > last {
			break
		}
		if cuts(before, c) {
			return at + i
		}
		before = c
	}
	return at
}

// cutBefore is the last place from first to at that text can be cut at, or at
// where there is none.
func cutBefore(text string, at, first int) int {
	after, _ := utf8.DecodeRuneInString(text[at:])
	for i := at; i >= first; {
		before, n := utf8.DecodeLastRuneInString(text[:i])
		if cuts(before, after) {
			return i
		}
		after, i = before, i-n
	}
	return at
}

// cuts reports whether a text can be cut between a and b, which it writes one
// after the other: at a space, and beside any letter of a script written without
// them, whose words no space ends. Never before a mark, which is a's.
func cuts(a, b rune) bool {
	if kindOf(b) == mark {
		return false
	}
	return a == ' ' || b == ' ' || isUnspaced(a) || isUnspaced(b)
}
